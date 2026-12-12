package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	appVersion  = "v0.2.2"
	releaseAPI  = "https://api.github.com/repos/phongngo053/PhotoDrive/releases/latest"
	releaseBase = "https://github.com/phongngo053/PhotoDrive/releases/download/"
)

//go:embed update.ps1
var updateScript string

//go:embed replace.ps1
var replaceScript string

type releaseAsset struct {
	Name, Digest string
	URL          string `json:"browser_download_url"`
	Size         int64
}

type release struct {
	Tag               string `json:"tag_name"`
	Draft, Prerelease bool
	Assets            []releaseAsset
}

// Accept only stable vMAJOR.MINOR[.PATCH] tags, including multi-digit versions.
func versionParts(tag string) ([3]int, bool) {
	var parts [3]int
	s, ok := strings.CutPrefix(tag, "v")
	fields := strings.Split(s, ".")
	if !ok || len(fields) < 2 || len(fields) > 3 {
		return parts, false
	}
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || strconv.Itoa(n) != f {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

func (r release) upgrade(installed string) (releaseAsset, error) {
	next, ok := versionParts(r.Tag)
	current, valid := versionParts(installed)
	if !ok || !valid || r.Draft || r.Prerelease {
		return releaseAsset{}, errors.New("invalid release")
	}
	if slices.Compare(next[:], current[:]) <= 0 {
		return releaseAsset{}, nil
	}
	for _, a := range r.Assets {
		if a.Name != "PhotoDrive.exe" {
			continue
		}
		digest, ok := strings.CutPrefix(a.Digest, "sha256:")
		raw, err := hex.DecodeString(digest)
		if !ok || err != nil || len(raw) != sha256.Size || a.Size <= 0 || a.Size > 128<<20 ||
			a.URL != releaseBase+r.Tag+"/PhotoDrive.exe" {
			return releaseAsset{}, errors.New("invalid release asset")
		}
		return a, nil
	}
	return releaseAsset{}, errors.New("missing release asset")
}

// Dedicated client, without TeleCloud headers, cookies or credentials.
var updateClient = &http.Client{
	Timeout: 3 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || req.URL.Scheme != "https" || req.URL.User != nil ||
			(req.URL.Host != "release-assets.githubusercontent.com" && req.URL.Host != "objects.githubusercontent.com") {
			return errors.New("unexpected release redirect")
		}
		return nil
	},
}

func getUpdate(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "PhotoDrive/"+appVersion)
	resp, err := updateClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, errors.New(resp.Status)
	}
	return resp.Body, nil
}

func latestRelease(ctx context.Context) (release, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var r release
	body, err := getUpdate(ctx, releaseAPI)
	if err != nil {
		return r, err
	}
	defer body.Close()
	err = json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&r)
	return r, err
}

type pendingUpdate struct {
	exe, path, digest, version string
}

func (a releaseAsset) stage(exe string, src io.Reader) (pendingUpdate, error) {
	f, err := os.CreateTemp(filepath.Dir(exe), ".PhotoDrive-*.tmp")
	if err != nil {
		return pendingUpdate{}, err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(src, a.Size+1))
	err = errors.Join(err, f.Close())
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	if err != nil || n != a.Size || a.Digest != "sha256:"+digest {
		os.Remove(f.Name())
		return pendingUpdate{}, errors.New("incomplete or corrupt release")
	}
	return pendingUpdate{exe: exe, path: f.Name(), digest: digest}, nil
}

// Run only after the filesystem, cache and journal have closed. Windows locks
// the running EXE until exit, so the helper waits and verifies both files.
func (p pendingUpdate) replace(mount string) {
	cmd := powershell(context.Background(), replaceScript)
	configureLoginWindow(cmd.SysProcAttr)
	cmd.Dir = filepath.Dir(p.exe)
	cmd.Env = append(os.Environ(), "PD_CURRENT="+p.exe, "PD_NEXT="+p.path, "PD_SHA="+p.digest, "PD_NEW_VERSION="+p.version,
		"PD_OWNER="+strconv.Itoa(os.Getpid()), "PD_DRIVE="+mount, "PD_VERSION="+strings.TrimPrefix(appVersion, "v"))
	if err := cmd.Start(); err != nil {
		os.Remove(p.path)
		_, _ = driveDialog("Không thể khởi động trình cập nhật. Bản hiện tại vẫn được giữ nguyên.", 0)
	}
}

func updateDialog(ctx context.Context, message, tag string) bool {
	cmd := windowCommand(ctx, updateScript, "")
	configureLoginWindow(cmd.SysProcAttr)
	cmd.Env = append(cmd.Env, "PD_MESSAGE="+message, "PD_TAG="+tag)
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "install"
}

func checkForUpdate(ctx context.Context, manual bool) (pendingUpdate, bool) {
	r, err := latestRelease(ctx)
	var asset releaseAsset
	if err == nil {
		asset, err = r.upgrade(appVersion)
	}
	if err != nil || asset.URL == "" {
		if manual && ctx.Err() == nil {
			msg := "Bạn đang dùng bản mới nhất (PhotoDrive " + appVersion + ")."
			if err != nil {
				msg = "Không kiểm tra được phiên bản trên GitHub. Hãy thử lại sau."
			}
			updateDialog(ctx, msg, "")
		}
		return pendingUpdate{}, false
	}
	if !updateDialog(ctx, "PhotoDrive "+r.Tag+" đã có trên GitHub. Hãy đóng các tệp đang mở trên ổ đĩa. Sau khi tải và kiểm tra xong, ứng dụng sẽ tháo ổ và mở lại.", r.Tag) {
		return pendingUpdate{}, false
	}
	exe, err := os.Executable()
	if err == nil {
		body, err := getUpdate(ctx, asset.URL)
		if err == nil {
			defer body.Close()
			if p, err := asset.stage(exe, body); err == nil {
				p.version = strings.TrimPrefix(r.Tag, "v")
				return p, true
			}
		}
	}
	if ctx.Err() == nil {
		updateDialog(ctx, "Không tải hoặc xác minh được bản cập nhật. Kiểm tra mạng và quyền ghi thư mục PhotoDrive. Bản hiện tại vẫn hoạt động.", "")
	}
	return pendingUpdate{}, false
}

func watchUpdates(ctx context.Context, manual <-chan struct{}, pending chan<- pendingUpdate, unmount func() bool) {
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		requested := false
		select {
		case <-ctx.Done():
			return
		case <-manual:
			requested = true
		case <-timer.C:
		}
		if p, ok := checkForUpdate(ctx, requested); ok {
			if ctx.Err() == nil && unmount() {
				pending <- p
				return
			}
			os.Remove(p.path)
			if ctx.Err() == nil {
				updateDialog(ctx, "Không thể tháo ổ. Hãy đóng tệp đang dùng rồi thử lại.", "")
			}
		}
		timer.Reset(24 * time.Hour)
	}
}
