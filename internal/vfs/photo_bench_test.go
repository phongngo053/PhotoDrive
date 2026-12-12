package vfs

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/telecloud"
)

// Simulated network only. This measures reads through PhotoFS, not image decoding.
func BenchmarkPhotoSwitch(b *testing.B) {
	b.Run("immediate", func(b *testing.B) { benchmarkPhotoSwitch(b, 0) })
	b.Run("after500ms", func(b *testing.B) { benchmarkPhotoSwitch(b, 500*time.Millisecond) })
}
func benchmarkPhotoSwitch(b *testing.B, pause time.Duration) {
	const size = 4 << 20
	block := make([]byte, 1<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files" {
			fmt.Fprint(w, `{"files":[{"id":1,"filename":"01.jpg","size":4194304},{"id":2,"filename":"02.jpg","size":4194304}]}`)
			return
		}
		var lo, hi int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &lo, &hi); err != nil || hi-lo+1 > len(block) {
			http.Error(w, "invalid range", 400)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", lo, hi, size))
		w.WriteHeader(206)
		w.Write(block[:hi-lo+1])
	}))
	defer srv.Close()
	var first, full, next time.Duration
	for range b.N {
		p, err := telecloud.NewProvider(telecloud.Config{BaseURL: srv.URL})
		if err != nil {
			b.Fatal(err)
		}
		sc, err := cache.NewSmartCache(cache.DefaultConfig(""), p)
		if err != nil {
			b.Fatal(err)
		}
		fs := NewPhotoFS(p, sc)
		if rc := fs.Readdir("/", func(string, *fuse.Stat_t, int64) bool { return true }, 0, 0); rc != 0 {
			b.Fatal(rc)
		}
		read := func(name string) (time.Duration, time.Duration) {
			start := time.Now()
			rc, fh := fs.Open(name, fuse.O_RDONLY)
			if rc != 0 {
				b.Fatal(rc)
			}
			defer fs.Release(name, fh)
			buf := make([]byte, 64<<10)
			var header time.Duration
			for off := 0; off < size; off += len(buf) {
				if n := fs.Read(name, buf, int64(off), fh); n != len(buf) {
					b.Fatal(n)
				}
				if off == 0 {
					header = time.Since(start)
				}
			}
			return header, time.Since(start)
		}
		h, f := read("/01.jpg")
		first += h
		full += f
		time.Sleep(pause)
		_, f = read("/02.jpg")
		next += f
		sc.Close()
	}
	b.ReportMetric(float64(first.Microseconds())/1000/float64(b.N), "ms/header")
	b.ReportMetric(float64(full.Microseconds())/1000/float64(b.N), "ms/cold")
	b.ReportMetric(float64(next.Microseconds())/1000/float64(b.N), "ms/next")
}
