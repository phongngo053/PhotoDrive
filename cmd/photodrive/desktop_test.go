package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"telecloud-capcut/internal/writeback"
)

func TestSecret(t *testing.T) {
	dir := t.TempDir()
	const secret = "local test password"
	if err := saveSecret(dir, secret); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "password.dpapi"))
	if err != nil || bytes.Contains(b, []byte(secret)) {
		t.Fatal("unsafe storage", err)
	}
	got, err := loadSecret(dir)
	if err != nil || got != secret {
		t.Fatal("roundtrip", err)
	}
}
func TestDesktopOriginAndToken(t *testing.T) {
	d := dashboard{host: "127.0.0.1:9876", token: "test"}
	j, err := writeback.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	d.journal = j
	for _, tc := range []struct {
		host, origin, auth string
		want               int
	}{
		{d.host, "", "Bearer test", 403}, {d.host, "https://other", "Bearer test", 403},
		{d.host, "http://" + d.host, "", 403}, {"other", "http://" + d.host, "Bearer test", 403},
		{d.host, "http://" + d.host, "Bearer test", 200},
	} {
		req := httptest.NewRequest("POST", "http://"+tc.host+"/status", nil)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		d.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatal(tc, w.Code)
		}
	}
}
func TestRAWPreview(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg.exe"); err != nil {
		t.Skip(err)
	}
	var b bytes.Buffer
	b.WriteString("synthetic container")
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 800, 600)), nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "picture")
	if err := os.WriteFile(file, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := thumbnail(context.Background(), file, ".nef")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 720 {
		t.Fatal(cfg, err)
	}
}
func TestSendProject(t *testing.T) {
	mount := t.TempDir()
	src := filepath.Join(t.TempDir(), "Dự án")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "draft.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sendSelection(mount, src); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(filepath.Join(mount, "Dự án.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 1 || z.File[0].Name != "Dự án/draft.json" {
		t.Fatal(z.File)
	}
	if err = sendSelection(mount, src); err == nil {
		t.Fatal("overwrote existing archive")
	}
}

func TestSyncSummary(t *testing.T) {
	jobs := []writeback.Job{{State: writeback.Failed}, {State: writeback.Uploading}, {State: writeback.Queued}, {State: writeback.Synced}, {State: writeback.Empty}}
	got := syncSummary(jobs, nil)
	for _, want := range []string{"1 tệp đồng bộ lỗi", "2 tệp đang chờ", "1 tệp trống"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}

func TestTrayMenu(t *testing.T) {
	// Exercise the actual WPF picker and tray without opening any windows.
	script := strings.Replace(trayScript, "$tray.Visible = $true", "$tray.Visible = $false", 1)
	script = strings.Replace(script, "$window.Show()", "[void][Windows.Interop.WindowInteropHelper]::new($window).EnsureHandle()", 1)
	script = strings.Replace(script, "[void]$window.Activate()", "", 1)
	script = strings.Replace(script, "[Windows.Threading.Dispatcher]::Run()", `
        if ([Windows.PresentationSource]::FromVisual($window) -or $choices.Children[1].IsChecked) { throw 'opened during startup' }
        $menu.Items[0].PerformClick()
        if (!$window.Icon -or $window.Icon.PixelWidth -lt 32 -or !$showEvent) { throw 'missing shell integration' }
        if ($choices.Children.Count -ne 4 -or !$choices.Children[1].IsChecked -or $menu.Items.Count -ne 3) { throw 'initial mode' }
        if ($window.FindName('Drive').Text -notlike '*Ghi và xóa tệp' -or $window.FindName('StartupPanel').Visibility -ne 'Visible') { throw 'writable drive' }
        if ($notice.Text -ne 'Đang đồng bộ') { throw 'missing sync status' }
        if (!$startup.IsEnabled -or $startup.IsChecked) { throw 'initial startup state' }
        $startup.IsChecked = $true
        $startup.RaiseEvent([Windows.RoutedEventArgs]::new([Windows.Controls.Button]::ClickEvent))
        $startup.IsChecked = $false
        $startup.RaiseEvent([Windows.RoutedEventArgs]::new([Windows.Controls.Button]::ClickEvent))
        if (!$startup.IsChecked) { throw 'did not roll back failed change' }
        $choices.Children[2].IsChecked = $true
        $window.FindName('Apply').RaiseEvent([Windows.RoutedEventArgs]::new([Windows.Controls.Button]::ClickEvent))
        $menu.Items[0].PerformClick()
        if (!$choices.Children[2].IsChecked) { throw 'mode not retained' }
        $menu.Items[1].PerformClick()
        $menu.Items[2].PerformClick()
`, 1)
	cmd := windowCommand(t.Context(), script, "P:")
	var input bytes.Buffer
	err := json.NewEncoder(&input).Encode(trayOptions{Owner: os.Getpid(), Icon: appIcon, Layout: modeLayout, Mode: "Photographer", Mount: "P:", Writable: true, Updates: true, Version: appVersion, Background: true, StartupAvailable: true})
	if err != nil {
		t.Fatal(err)
	}
	input.WriteString("Đang đồng bộ\nok\nerror\nok\nĐã đồng bộ\n")
	cmd.Stdin = &input
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Join(strings.Fields(string(out)), ",") != "sync,startup:on,startup:off,mode:Video,Editor,sync,update,unmount" {
		t.Fatalf("%v %.1500s", err, out)
	}
}

func TestProfilePersistence(t *testing.T) {
	dir := t.TempDir()
	for name := range profiles {
		if err := saveProfile(dir, name); err != nil {
			t.Fatal(err)
		}
		if err := saveProfile(dir, "invalid"); err == nil {
			t.Fatal("accepted invalid mode")
		}
		got, err := os.ReadFile(filepath.Join(dir, "profile"))
		if err != nil || string(got) != name {
			t.Fatal(string(got), err)
		}
	}
}

func TestDashboardPrivacy(t *testing.T) {
	j, err := writeback.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	d := dashboard{host: "localhost", token: "test", journal: j}
	r := httptest.NewRequest("POST", "http://localhost/status", nil)
	r.Header.Set("Origin", "http://localhost")
	r.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"cache"`) || bytes.Contains(page, []byte("metrics")) {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	d.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/favicon.ico", nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), appIcon) {
		t.Fatal("missing app icon")
	}
}
