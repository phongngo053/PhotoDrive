package vfs

import (
	"context"
	"fmt"
	"os"

	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
)

type slowAlbum struct {
	*storage.MockProvider
	stats atomic.Int64
}

func (p *slowAlbum) Stat(ctx context.Context, path string) (storage.Entry, error) {
	p.stats.Add(1)
	return p.MockProvider.Stat(ctx, path)
}
func (p *slowAlbum) ReadRangeExact(ctx context.Context, e storage.Entry, off, n int64) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(120 * time.Millisecond):
	}
	return p.MockProvider.ReadRangeExact(ctx, e, off, n)
}

func processCPU(t *testing.T) (time.Duration, time.Duration) {
	var c, x, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &c, &x, &k, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(k.Nanoseconds()), time.Duration(u.Nanoseconds())
}

// Opt-in only. No access to P: or a remote provider.
func TestWinFspPhotoLoad(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_ALBUM") != "1" {
		t.Skip("set PHOTODRIVE_TEST_ALBUM=1 with R: free")
	}
	if _, err := os.Stat("R:\\"); !os.IsNotExist(err) {
		t.Skip("R: not available")
	}
	p := &slowAlbum{MockProvider: storage.NewMockProvider()}
	for i := range 24 {
		p.PutFile(fmt.Sprintf("/album/img%d.jpg", i), make([]byte, 2<<20))
	}
	sc, err := cache.NewSmartCache(cache.DefaultConfig(t.TempDir()), p)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	host, opts := NewPhotoFS(p, sc).MountConfig()
	done := make(chan bool, 1)
	go func() { done <- host.Mount("R:", opts) }()
	defer func() {
		host.Unmount()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("unmount timeout")
		}
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat("R:\\album"); err == nil {
			break
		}
		if i == 60 {
			t.Fatal("mount timeout")
		}
		time.Sleep(50 * time.Millisecond)
	}
	k, u := processCPU(t)
	start := time.Now()
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			entries, err := os.ReadDir("R:\\album")
			if err != nil || len(entries) != 24 {
				t.Errorf("listing: %d %v", len(entries), err)
				return
			}
			b, err := os.ReadFile(fmt.Sprintf("R:\\album\\img%d.jpg", i))
			if err != nil || len(b) != 2<<20 {
				t.Errorf("read: %d %v", len(b), err)
			}
		})
	}
	wg.Wait()
	k2, u2 := processCPU(t)
	t.Logf("wall=%s kernel=%s user=%s stat=%d reads=%d", time.Since(start), k2-k, u2-u, p.stats.Load(), p.ReadCalls())
	// Simulate a decoder keeping a mapped image while another handle reads it.
	k, u = processCPU(t)
	start = time.Now()
	name := "R:\\album\\img1.jpg"
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := windows.CreateFileMapping(windows.Handle(f.Fd()), nil, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(m)
	ptr, err := windows.MapViewOfFile(m, windows.FILE_MAP_READ, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(ptr)
	for range 10 {
		if _, err := os.ReadFile(name); err != nil {
			t.Fatal(err)
		}
	}
	k2, u2 = processCPU(t)
	t.Logf("mapped handle wall=%s kernel=%s user=%s", time.Since(start), k2-k, u2-u)
}
