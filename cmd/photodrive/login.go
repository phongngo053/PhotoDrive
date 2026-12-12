package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/telecloud"

	"golang.org/x/sys/windows"
)

//go:embed login.ps1
var loginScript string

type account struct{ URL, Username string }
type loginInput struct {
	account
	Password string
	Remember bool
	Message  string
	Mount    string
}

func configureLoginWindow(attr *syscall.SysProcAttr) {
	// SW_HIDE also hides the first WinForms dialog. Suppress only the console.
	attr.HideWindow = false
	attr.CreationFlags |= windows.CREATE_NO_WINDOW
}

func promptLogin(in loginInput) (loginInput, error) {
	in.Password = ""
	data, err := json.Marshal(struct {
		loginInput
		Icon []byte
	}{in, appIcon})
	if err != nil {
		return loginInput{}, err
	}
	cmd := windowCommand(context.Background(), loginScript, in.Mount)
	configureLoginWindow(cmd.SysProcAttr)
	cmd.Stdin = bytes.NewReader(append(data, '\n'))
	out, err := cmd.Output()
	if err != nil {
		return loginInput{}, fmt.Errorf("PhotoDrive login window: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return loginInput{}, context.Canceled
	}
	var result loginInput
	err = json.Unmarshal(out, &result)
	return result, err
}

// Reuse only the account prefilled by connect. Failed attempts show the normal dialog.
func resumeLogin(in loginInput) (loginInput, error) {
	if in.Message == "" && in.Username != "" && validServer(in.URL) {
		return in, nil
	}
	return promptLogin(in)
}

func validServer(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\") {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()))
}

func connect(home string, in loginInput, offline bool, prompt func(loginInput) (loginInput, error)) (storage.Provider, string, string, error) {
	last := filepath.Join(home, "last-account.json")
	if prompt != nil && in.URL == "" && in.Username == "" {
		var a account
		if data, err := os.ReadFile(last); err == nil && json.Unmarshal(data, &a) == nil {
			in.account = a
		}
	}
	for {
		if prompt != nil {
			var err error
			in, err = prompt(in)
			if err != nil {
				return nil, "", "", err
			}
			if !validServer(strings.TrimSpace(in.URL)) || strings.TrimSpace(in.Username) == "" {
				in.Message = "Nhập link HTTPS của máy chủ TeleCloud và tên tài khoản."
				continue
			}
		} else if !validServer(strings.TrimSpace(in.URL)) {
			return nil, "", "", errors.New("Provide an HTTPS server URL with -url or PHOTODRIVE_URL")
		}
		in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
		in.Username = strings.TrimSpace(in.Username)
		if in.Username == "" {
			return nil, "", "", errors.New("Provide -user or PHOTODRIVE_USER")
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(in.URL+"\x00"+in.Username)))
		settings := filepath.Join(home, key)
		if offline {
			return storage.NewMockProvider(), key, settings, nil
		}
		if in.Password == "" {
			saved, err := loadSecret(settings)
			if err != nil || saved == "" {
				if prompt == nil {
					return nil, "", "", errors.New("Provide PHOTODRIVE_PASS for the first login")
				}
				in.Message = "Chưa có mật khẩu đã lưu cho tài khoản này. Hãy nhập mật khẩu."
				continue
			}
			in.Password = saved
		}
		remote, err := telecloud.NewProvider(telecloud.Config{BaseURL: in.URL, Username: in.Username, Password: in.Password})
		if err != nil {
			return nil, "", "", err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = remote.Login(ctx)
		cancel()
		if err != nil {
			if prompt == nil {
				return nil, "", "", err
			}
			in.Password = ""
			in.Message = "Không đăng nhập được. Kiểm tra link cloud, tài khoản và mật khẩu."
			if errors.Is(err, storage.ErrRateLimited) {
				in.Message = "Quá nhiều lần đăng nhập. Vui lòng thử lại sau."
			}
			continue
		}
		if in.Remember {
			if err = saveSecret(settings, in.Password); err != nil {
				return nil, "", "", err
			}
			if prompt != nil {
				data, _ := json.Marshal(in.account)
				if err = os.WriteFile(last, data, 0600); err != nil {
					return nil, "", "", err
				}
			}
		}
		return remote, key, settings, nil
	}
}
