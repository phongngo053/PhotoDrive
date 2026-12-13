package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testAsset(tag, data string) releaseAsset {
	return releaseAsset{Name: "PhotoDrive.exe", URL: releaseBase + tag + "/PhotoDrive.exe",
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(data))), Size: int64(len(data))}
}

func TestStableRelease(t *testing.T) {
	for _, tc := range []struct {
		tag            string
		newer, invalid bool
	}{
		{"v0.1", false, false}, {"v0.2", false, false}, {"v0.2.0", false, false},
		{"v0.2.1", true, false}, {"v0.10", true, false}, {"v1.0", true, false},
		{"v0.3-rc1", false, true}, {"v0.3/../x", false, true}, {"v0.03", false, true},
	} {
		r := release{Tag: tc.tag, Assets: []releaseAsset{testAsset(tc.tag, "test")}}
		a, err := r.upgrade("v0.2")
		if (err != nil) != tc.invalid || (a.URL != "") != tc.newer {
			t.Errorf("%s: %v %v", tc.tag, a, err)
		}
	}
	for _, mutate := range []func(*release){
		func(r *release) { r.Prerelease = true }, func(r *release) { r.Draft = true },
		func(r *release) { r.Assets[0].URL = "https://example.org/PhotoDrive.exe" },
		func(r *release) { r.Assets[0].Digest = "" }, func(r *release) { r.Assets[0].Size = 1 << 30 },
		func(r *release) { r.Assets = nil },
	} {
		r := release{Tag: "v9.0", Assets: []releaseAsset{testAsset("v9.0", "data")}}
		mutate(&r)
		if _, err := r.upgrade("v0.2"); err == nil {
			t.Fatal("accepted invalid release", r)
		}
	}
	for _, url := range []string{"https://example.org/file", "http://release-assets.githubusercontent.com/file"} {
		req, _ := http.NewRequest("GET", url, nil)
		if updateClient.CheckRedirect(req, nil) == nil {
			t.Fatal("unsafe redirect", url)
		}
	}
}

func TestStageUpdate(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "PhotoDrive.exe")
	a := testAsset("v0.3", "abc")
	for _, data := range []string{"ab", "bad", "abcd"} {
		if _, err := a.stage(exe, strings.NewReader(data)); err == nil {
			t.Fatal("bad update accepted")
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	p, err := a.stage(exe, strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(p.path); err != nil || string(data) != "abc" {
		t.Fatal(err)
	}
}

func TestUpdateChoice(t *testing.T) {
	for _, choice := range []string{"OK", "Cancel"} {
		script := strings.Replace(updateScript, "$form.ShowDialog()", "'"+choice+"'", 1)
		cmd := windowCommand(t.Context(), script, "")
		cmd.Env = append(cmd.Env, "PD_TAG=v0.3", "PD_MESSAGE=Test")
		out, err := cmd.CombinedOutput()
		if err != nil || (strings.TrimSpace(string(out)) == "install") != (choice == "OK") {
			t.Fatalf("%v: %s", err, out)
		}
	}
}

func TestUpdateReplacement(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_UPDATE") != "1" {
		t.Skip("requires a built PhotoDrive.exe")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "PhotoDrive.exe"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "read-only", "tampered", "launch failed"} {
		dir := t.TempDir()
		exe := filepath.Join(dir, "PhotoDrive.exe")
		if err := os.WriteFile(exe, data, 0600); err != nil {
			t.Fatal(err)
		}
		next := string(data) + "new"
		a := testAsset(appVersion, next)
		p, err := a.stage(exe, strings.NewReader(next))
		if err != nil {
			t.Fatal(err)
		}
		if mode == "tampered" {
			p.digest = strings.Repeat("a", 64)
		}
		// Replace only temporary copies. Never start the app or show a window.
		start := "[Console]::WriteLine('launch ' + ($launchArgs -join ' '))"
		if mode == "launch failed" {
			start = "throw 'failed'"
		}
		script := strings.Replace(replaceScript, "Start-Process -FilePath $current -ArgumentList $launchArgs", start, 1)
		if strings.Contains(script, "Start-Process") {
			t.Fatal("unexpected launch")
		}
		script = strings.Replace(script, "[void][Windows.Forms.MessageBox]::Show", "[Console]::WriteLine('rejected ' + $_.Exception.ToString()); #", 1)
		cmd := powershell(t.Context(), script)
		version := strings.TrimPrefix(appVersion, "v")
		cmd.Env = append(os.Environ(), "PD_OWNER=2147483647", "PD_CURRENT="+exe, "PD_NEXT="+p.path, "PD_SHA="+p.digest, "PD_VERSION="+version, "PD_NEW_VERSION="+version, "PD_DRIVE=P:")
		cmd.Env = append(cmd.Env, fmt.Sprintf("PD_WRITE=%t", mode != "read-only"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		want, signal := data, "rejected"
		if mode == "success" || mode == "read-only" {
			want, signal = []byte(next), "launch -desktop -mount P:"
			if mode == "read-only" {
				signal += " -writeback=false"
			}
			if strings.TrimSpace(string(out)) != signal {
				t.Fatalf("%s: unexpected relaunch %s", mode, out)
			}
		}
		got, err := os.ReadFile(exe)
		if err != nil || sha256.Sum256(got) != sha256.Sum256(want) || !strings.HasPrefix(strings.TrimSpace(string(out)), signal) {
			t.Fatalf("%s: %v %s", mode, err, out)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Fatal(mode, files, err)
		}
	}
}

func TestGitHubRelease(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_GITHUB") != "1" {
		t.Skip("opt-in public release check")
	}
	r, err := latestRelease(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Assets) == 0 {
		t.Fatal("missing asset")
	}
	t.Log(r.Tag, r.Assets[0].Name, r.Assets[0].Size)
	asset, err := r.upgrade("v0.0")
	if err != nil {
		t.Fatal(err)
	}
	body, err := getUpdate(t.Context(), asset.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if _, err := asset.stage(filepath.Join(t.TempDir(), "PhotoDrive.exe"), body); err != nil {
		t.Fatal(err)
	}
}
