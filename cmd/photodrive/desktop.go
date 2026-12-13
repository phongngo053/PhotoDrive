package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/writeback"
)

//go:embed desktop.html
var page []byte

//go:generate windres -i icon.rc -O coff -o icon_windows_amd64.syso
//go:embed photodrive.ico
var appIcon []byte

type dashboard struct {
	host, token, mount string
	writable, offline  bool
	journal            *writeback.Store
	cache              *cache.SmartCache
	previewSlots       chan struct{}
}

func (d *dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Host != d.host {
		http.Error(w, "Forbidden", 403)
		return
	}
	if r.URL.Path == "/favicon.ico" && r.Method == "GET" {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Write(appIcon)
		return
	}
	if r.URL.Path == "/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	if r.Method != "POST" || r.Header.Get("Origin") != "http://"+d.host || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+d.token)) != 1 {
		http.Error(w, "Forbidden", 403)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		http.Error(w, "Invalid input", 400)
		return
	}
	arg := string(data)
	switch r.URL.Path {
	case "/status":
		var jobs []writeback.Job
		jobs, err = d.journal.Jobs()
		if err == nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jobs": jobs, "mount": d.mount, "write": d.writable, "offline": d.offline})
			return
		}
	case "/clear":
		err = d.cache.ClearCleanCache()
	case "/retry":
		if !d.writable {
			err = errors.New("Write-back disabled")
		} else {
			err = d.journal.Retry(arg)
		}
	case "/pin":
		if d.offline || strings.TrimSpace(arg) == "" {
			err = errors.New("Enter an online album path")
		} else {
			err = d.journal.Pin(r.Context(), arg)
		}
	case "/preview":
		select {
		case d.previewSlots <- struct{}{}:
			defer func() { <-d.previewSlots }()
		default:
			http.Error(w, "Busy", 429)
			return
		}
		var file string
		file, err = d.journal.Snapshot(arg)
		if err == nil {
			var b []byte
			b, err = thumbnail(r.Context(), file, filepath.Ext(arg))
			if err == nil {
				w.Header().Set("Content-Type", "image/jpeg")
				w.Write(b)
				return
			}
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.WriteHeader(204)
}

// Decode only image streams over stdin. RAW support uses the embedded JPEG.
func thumbnail(ctx context.Context, file, ext string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var input io.Reader = io.LimitReader(f, 64<<20)
	format := "mjpeg"
	switch strings.ToLower(ext) {
	case ".png":
		format = "png_pipe"
	case ".jpg", ".jpeg":
	case ".nef", ".cr2", ".cr3", ".arw", ".dng", ".raf", ".rw2":
		b, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		var best []byte
		for len(b) > 0 {
			i := bytes.Index(b, []byte{255, 216, 255})
			if i < 0 {
				break
			}
			b = b[i:]
			end := bytes.Index(b, []byte{255, 217})
			if end < 0 {
				break
			}
			if end+2 > len(best) {
				best = b[:end+2]
			}
			b = b[end+2:]
		}
		if len(best) == 0 {
			return nil, errors.New("RAW has no embedded JPEG preview")
		}
		input = bytes.NewReader(best)
	default:
		return nil, errors.New("Unsupported preview format")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := commandWithoutConsole(ctx, "ffmpeg.exe", "-v", "error", "-max_alloc", "134217728", "-protocol_whitelist", "pipe", "-f", format, "-i", "pipe:0", "-frames:v", "1", "-vf", "scale=720:540:force_original_aspect_ratio=decrease", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
	cmd.Stdin = input
	b, err := cmd.Output()
	if err != nil || len(b) == 0 {
		return nil, errors.New("FFmpeg could not decode preview")
	}
	return b, nil
}

func startDashboard(ctx context.Context, wg *sync.WaitGroup, j *writeback.Store, c *cache.SmartCache, mount string, write, offline bool) (string, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	var key [32]byte
	rand.Read(key[:])
	d := &dashboard{ln.Addr().String(), hex.EncodeToString(key[:]), mount, write, offline, j, c, make(chan struct{}, 2)}
	srv := &http.Server{Handler: d, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	wg.Go(func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
		}
	})
	wg.Go(func() {
		<-ctx.Done()
		if err := srv.Shutdown(context.Background()); err != nil {
			log.Print(err)
		}
	})
	return "http://" + d.host + "/#" + d.token, nil
}

func saveProfile(settings, name string) error {
	if _, ok := profiles[name]; !ok {
		return errors.New("unknown profile")
	}
	if err := os.MkdirAll(settings, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(settings, "profile-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(name)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(settings, "profile"))
}

type trayOptions struct {
	Owner                                        int
	Icon                                         []byte
	Mode, Mount, Tools, Layout                   string
	Offline, Writable                            bool
	Updates                                      bool
	Background, StartupAvailable, StartupEnabled bool
	Version                                      string
}

func syncSummary(jobs []writeback.Job, err error) string {
	if err != nil {
		return "Không đọc được trạng thái đồng bộ."
	}
	var pending, failed, empty int
	for _, job := range jobs {
		switch job.State {
		case writeback.Dirty, writeback.Queued, writeback.Uploading, writeback.Verifying:
			pending++
		case writeback.Failed:
			failed++
		case writeback.Empty:
			empty++
		}
	}
	var parts []string
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d tệp đồng bộ lỗi", failed))
	}
	if pending > 0 {
		parts = append(parts, fmt.Sprintf("%d tệp đang chờ hoặc đang đồng bộ", pending))
	}
	if empty > 0 {
		parts = append(parts, fmt.Sprintf("%d tệp trống chỉ lưu trên máy", empty))
	}
	if len(parts) == 0 {
		return "Tệp tự đồng bộ lên TeleCloud sau khi đóng. Hiện không có tệp chờ đồng bộ."
	}
	return strings.Join(parts, "  ·  ")
}

func startTray(ctx context.Context, wg *sync.WaitGroup, ui trayOptions, journal *writeback.Store, apply func(string) error, unmount func(), updates chan<- struct{}) error {
	ui.Updates = updates != nil
	ui.Version = appVersion
	startup := configureStartup(&ui)
	cmd := windowCommand(ctx, trayScript, ui.Mount)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	wg.Go(func() {
		defer in.Close()
		if err := json.NewEncoder(in).Encode(ui); err != nil {
			log.Print(err)
			in.Close()
		}
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			switch msg := scanner.Text(); msg {
			case "sync":
				if _, err := fmt.Fprintln(in, syncSummary(journal.Jobs())); err != nil {
					log.Print(err)
				}
			case "update":
				select {
				case updates <- struct{}{}:
				default:
				}
			case "unmount":
				unmount()
			default:
				var changeErr error
				if msg == "startup:on" || msg == "startup:off" {
					changeErr = startup.set(msg == "startup:on")
				} else if name, ok := strings.CutPrefix(msg, "mode:"); ok {
					changeErr = apply(name)
				} else {
					continue
				}
				reply := "ok"
				if changeErr != nil {
					log.Print(changeErr)
					reply = "error"
				}
				if _, err := io.WriteString(in, reply+"\n"); err != nil {
					log.Print(err)
				}
			}
		}
		if err := cmd.Wait(); err != nil && ctx.Err() == nil {
			log.Print(err)
		}
	})
	return nil
}

//go:embed tray.ps1
var trayScript string

//go:embed mode.xaml
var modeLayout string
