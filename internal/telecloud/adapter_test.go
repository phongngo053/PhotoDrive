package telecloud

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTeleCloudProviderListStatAndResilientRange(t *testing.T) {
	payload := make([]byte, 3*1024*1024+12345) // > 3 MB
	_, _ = rand.Read(payload)

	var truncatedOnce atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if r.Method == http.MethodGet {
				http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "tok123", Path: "/"})
				w.WriteHeader(http.StatusOK)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session_token", Value: "sess123", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		case "/api/files":
			ck, err := r.Cookie("session_token")
			if err != nil || ck.Value != "sess123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"files": []map[string]any{
					{
						"id":         42,
						"filename":   "capcut_clip.mp4",
						"path":       "/",
						"size":       len(payload),
						"is_folder":  false,
						"created_at": time.Unix(1700000000, 0).UTC(),
					},
				},
			})
		case "/download/42":
			rh := r.Header.Get("Range")
			if !strings.HasPrefix(rh, "bytes=") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			parts := strings.Split(strings.TrimPrefix(rh, "bytes="), "-")
			start, _ := strconv.ParseInt(parts[0], 10, 64)
			end, _ := strconv.ParseInt(parts[1], 10, 64)
			if end >= int64(len(payload)) {
				end = int64(len(payload)) - 1
			}
			// Simulate transient mid-stream truncation on the very first 1MB sub-block!
			if start == 1048576 && !truncatedOnce.Swap(true) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start : start+100]) // truncated!
				return
			}
			slice := payload[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.FormatInt(int64(len(slice)), 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewProvider(Config{
		BaseURL:      srv.URL,
		Username:     "user",
		Password:     "pass",
		SubBlockSize: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	entry, err := p.Stat(ctx, "/capcut_clip.mp4")
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if entry.Size != int64(len(payload)) || entry.ID != "42" {
		t.Fatalf("unexpected entry: %+v", entry)
	}

	got, err := p.ReadRangeExact(ctx, entry, 500000, 2*1024*1024)
	if err != nil {
		t.Fatalf("ReadRangeExact failed: %v", err)
	}
	if !bytes.Equal(got, payload[500000:500000+2*1024*1024]) {
		t.Fatalf("byte mismatch after sub-block retry")
	}
}

func TestTeleCloudProviderRejectsWrongContentRangeWithoutRetrying(t *testing.T) {
	payload := make([]byte, 2*1024*1024+13)
	_, _ = rand.Read(payload)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if r.Method == http.MethodGet {
				http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "tok123", Path: "/"})
				w.WriteHeader(http.StatusOK)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session_token", Value: "sess123", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		case "/api/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"files": []map[string]any{
					{
						"id":         99,
						"filename":   "bad_range.bin",
						"path":       "/",
						"size":       len(payload),
						"is_folder":  false,
						"created_at": time.Unix(1700000000, 0).UTC(),
					},
				},
			})
		case "/download/99":
			calls.Add(1)
			// Return 1 MiB from offset 0 with wrong Content-Range when offset > 0 was requested.
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", 1024*1024-1, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(1024*1024))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1024*1024])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewProvider(Config{
		BaseURL:      srv.URL,
		Username:     "user",
		Password:     "pass",
		SubBlockSize: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := p.Stat(context.Background(), "/bad_range.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ReadRangeExact(context.Background(), entry, 1024*1024, 1024*1024); err == nil {
		t.Fatalf("expected error on mismatched Content-Range, got nil")
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("expected fail-fast (1 call) on mismatched Content-Range, got %d", c)
	}
}

func TestCachedAlbumLookup(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"files":[`)
		for i := range 3000 {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"id":%d,"filename":"img%d.jpg","size":123}`, i, i)
		}
		fmt.Fprint(w, "]}")
	}))
	defer server.Close()
	p, err := NewProvider(Config{BaseURL: server.URL, DirCacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	items, err := p.List(t.Context(), "/")
	if err != nil {
		t.Fatal(err)
	}
	items[2999].ID = "changed"
	for i := range 3000 {
		e, err := p.Stat(t.Context(), fmt.Sprintf("/img%d.jpg", i))
		if err != nil || e.ID != strconv.Itoa(i) {
			t.Fatal(i, e.ID, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected listing requests", calls.Load())
	}
	p.InvalidateDir("/")
	if _, err := p.Stat(t.Context(), "/img0.jpg"); err != nil || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
}

func TestConcurrentAlbumRefresh(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := calls.Add(1)
		if id == 1 {
			close(started)
			<-release
		}
		fmt.Fprintf(w, `{"files":[{"id":%d,"filename":"test.jpg","size":100}]}`, id)
	}))
	defer srv.Close()
	p, err := NewProvider(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, err := p.List(t.Context(), "/"); first <- err }()
	<-started
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Stat(ctx, "/test.jpg"); err != context.Canceled {
		t.Errorf("waiter did not cancel: %v", err)
	}
	p.InvalidateDir("/")
	check := func() {
		e, err := p.Stat(t.Context(), "/test.jpg")
		if err != nil || e.ID != "2" {
			t.Fatalf("stale snapshot: %+v %v", e, err)
		}
	}
	check()
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	release = nil
	check()
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}
