package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLoginForm(t *testing.T) {
	// Exercise the embedded Windows controls without showing a dialog.
	script := strings.Replace(loginScript, "$form.ShowDialog()", "$(if ($submit.Text -ne 'Tạo ổ P:') { throw 'drive label' }; 'OK')", 1)
	cmd := windowCommand(context.Background(), script, "P:")
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("PowerShell must start without a console")
	}
	if cmd.SysProcAttr.HideWindow {
		t.Fatal("SW_HIDE hides the first login dialog")
	}
	cmd.Stdin = strings.NewReader("{\"Icon\":\"" + base64.StdEncoding.EncodeToString(appIcon) + "\",\"Mount\":\"P:\",\"URL\":\"https://example.org\",\"Username\":\"Thử\",\"Remember\":true}\n")
	data, err := cmd.CombinedOutput()
	var got loginInput
	if err != nil || json.Unmarshal(data, &got) != nil || got.Username != "Thử" || !got.Remember || got.URL != "https://example.org" {
		t.Fatalf("%v %s", err, data)
	}
}

func TestLoginRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login" {
			t.Error(r.URL)
		}
		if r.Method == "POST" && (r.FormValue("username") != "Thử" || r.FormValue("password") != " correct ") {
			w.WriteHeader(401)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	step := 0
	_, _, settings, err := connect(dir, loginInput{}, false, func(in loginInput) (loginInput, error) {
		step++
		switch step {
		case 1:
			return loginInput{account: account{"http://remote.example", "Thử"}}, nil
		case 2:
			if in.Message == "" {
				t.Fatal("missing validation")
			}
			return loginInput{account: account{server.URL + "/", "Thử"}, Password: "wrong", Remember: true}, nil
		case 3:
			if in.Message == "" || in.Password != "" {
				t.Fatal("retry")
			}
			in.Password = " correct "
			return in, nil
		default:
			t.Fatal("unexpected prompt")
			return in, context.Canceled
		}
	})
	if err != nil || step != 3 {
		t.Fatal(step, err)
	}
	pass, err := loadSecret(settings)
	if err != nil || pass != " correct " {
		t.Fatal("password not saved", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "last-account.json"))
	if err != nil || strings.Contains(string(b), "correct") {
		t.Fatal("invalid saved account", err)
	}
	if _, _, resumed, err := connect(dir, loginInput{}, false, resumeLogin); err != nil || resumed != settings {
		t.Fatal("resume saved account", err)
	}
	_, _, _, err = connect(dir, loginInput{}, false, func(in loginInput) (loginInput, error) {
		if in.URL != server.URL || in.Username != "Thử" || in.Password != "" {
			t.Fatal("prefill")
		}
		return in, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = connect(dir, loginInput{}, false, func(loginInput) (loginInput, error) { return loginInput{}, context.Canceled })
	if err != context.Canceled {
		t.Fatal(err)
	}
}
