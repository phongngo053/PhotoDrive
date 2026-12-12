package vfs

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/winfsp/cgofuse/fuse"
	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
)

func TestPhotoNavigation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := storage.NewMockProvider()
		for _, name := range []string{"/8.JPG", "/9.JPG", "/9.mp4", "/10.JPG", "/11.JPG"} {
			m.PutFile(name, make([]byte, 256<<10))
		}
		sc, err := cache.NewSmartCache(cache.DefaultConfig(""), m)
		if err != nil {
			t.Fatal(err)
		}
		defer sc.Close()
		fs := NewPhotoFS(m, sc)
		if fs.Readdir("/", func(string, *fuse.Stat_t, int64) bool { return true }, 0, 0) != 0 {
			t.Fatal("directory")
		}
		read := func(name string, size int, expected int64) {
			rc, fh := fs.Open(name, fuse.O_RDONLY)
			if rc != 0 {
				t.Fatal(rc)
			}
			defer fs.Release(name, fh)
			if n := fs.Read(name, make([]byte, size), 0, fh); n != size {
				t.Fatal(n)
			}
			time.Sleep(400 * time.Millisecond)
			synctest.Wait()
			if m.ReadCalls() != expected {
				t.Fatalf("%s: %d requests, want %d", name, m.ReadCalls(), expected)
			}
		}
		read("/9.JPG", 4096, 1)     // Metadata only.
		read("/9.JPG", 256<<10, 2)  // Warm 10, skip the video.
		read("/10.JPG", 256<<10, 3) // Warm 11.
		read("/9.JPG", 256<<10, 4)  // Reversed: warm 8.
		read("/8.JPG", 256<<10, 4)
	})
}
