package vfs

import (
	"bytes"
	"crypto/rand"
	"sync"
	"testing"

	"github.com/winfsp/cgofuse/fuse"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/writeback"
)

func TestUnlinkAccess(t *testing.T) {
	p := storage.NewMockProvider()
	p.PutFile("/Album/Ảnh.jpg", []byte("photo"))
	s, err := writeback.Open(t.TempDir(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if rc := NewLocalFS(s, nil, false).Unlink("/Album/Ảnh.jpg"); rc != -fuse.EROFS {
		t.Fatal("read-only", rc)
	}
	fs := NewLocalFS(s, nil, true)
	for name, want := range map[string]int{
		"/Album": -fuse.EISDIR, "/": -fuse.EISDIR, "/desktop.ini": -fuse.EROFS,
		"/missing": -fuse.ENOENT, `\Album\Ảnh.jpg`: 0,
	} {
		if rc := fs.Unlink(name); rc != want {
			t.Fatal(name, rc)
		}
	}
	if rc := fs.Getattr("/Album/Ảnh.jpg", nil, ^uint64(0)); rc != -fuse.ENOENT {
		t.Fatal("visible after unlink", rc)
	}
}

func TestPhotoFSReadOnlySeekUnicodeAndConcurrentHandles(t *testing.T) {
	mock := storage.NewMockProvider()
	videoBytes := make([]byte, 6*1024*1024+513) // >6MB
	_, _ = rand.Read(videoBytes)
	mock.PutFile("/Video CapCut/Phim ngắn 4K.mp4", videoBytes)
	mock.PutFile("/Ảnh/0byte.raw", []byte{})

	cfg := cache.DefaultConfig(t.TempDir())
	cfg.ChunkSize = 2 * 1024 * 1024
	cfg.ReadAheadBytes = 4 * 1024 * 1024
	sc, err := cache.NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	fs := NewPhotoFS(mock, sc)

	// Readdir root & Vietnamese folder
	var rootNames []string
	rc := fs.Readdir("/", func(name string, stat *fuse.Stat_t, ofst int64) bool {
		rootNames = append(rootNames, name)
		return true
	}, 0, 0)
	if rc != 0 || len(rootNames) < 4 {
		t.Fatalf("Readdir root failed: rc=%d names=%v", rc, rootNames)
	}

	// Noise path check
	var st fuse.Stat_t
	if rc := fs.Getattr("/desktop.ini", &st, ^uint64(0)); rc != -fuse.ENOENT {
		t.Fatalf("expected ENOENT for desktop.ini, got %d", rc)
	}

	// Open & random seek read across multiple handles concurrently
	const p = "/Video CapCut/Phim ngắn 4K.mp4"
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			rc, fh := fs.Open(p, fuse.O_RDONLY)
			if rc != 0 {
				t.Errorf("Open failed: %d", rc)
				return
			}
			defer fs.Release(p, fh)

			offsets := []int64{0, int64(len(videoBytes)) / 2, int64(len(videoBytes)) - 4096}
			for _, off := range offsets {
				buf := make([]byte, 4096)
				n := fs.Read(p, buf, off, fh)
				if n != len(buf) {
					t.Errorf("worker %d short read at %d: %d", worker, off, n)
					continue
				}
				if !bytes.Equal(buf, videoBytes[off:off+int64(n)]) {
					t.Errorf("worker %d byte mismatch at %d", worker, off)
				}
			}
		}(i)
	}
	wg.Wait()

	// Write attempts must fail honestly with -EROFS
	if rc, _ := fs.Open(p, fuse.O_WRONLY); rc != -fuse.EROFS {
		t.Fatalf("expected EROFS on O_WRONLY, got %d", rc)
	}
	if rc, _ := fs.Create("/new.mp4", fuse.O_CREAT|fuse.O_WRONLY, 0644); rc != -fuse.EROFS {
		t.Fatalf("expected EROFS on Create, got %d", rc)
	}
	if rc := fs.Unlink(p); rc != -fuse.EROFS {
		t.Fatalf("expected EROFS on Unlink, got %d", rc)
	}
}
