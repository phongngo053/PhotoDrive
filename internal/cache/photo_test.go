package cache

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"telecloud-capcut/internal/storage"
	"testing"
	"testing/synctest"
	"time"
)

func TestPhotoPageBoundariesAndLegacySSD(t *testing.T) {
	p := storage.NewMockProvider()
	data := make([]byte, 5<<20+19)
	for i := range data {
		data[i] = byte(i % 251)
	}
	e := p.PutFile("/photo.JPG", data)
	cfg := DefaultConfig(t.TempDir())
	cfg.ReadAheadBytes = 0
	sc, err := NewSmartCache(cfg, p)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	path := sc.chunkSSDPath(e, 0)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "00000000.chk"), data[:4<<20], 0600); err != nil {
		t.Fatal(err)
	}
	check := func(offset, n int) {
		buf := make([]byte, n)
		got, err := sc.ReadAt(t.Context(), e, buf, int64(offset))
		if err != nil || got != n || !bytes.Equal(buf, data[offset:offset+n]) {
			t.Fatalf("offset %d size %d got %d %v", offset, n, got, err)
		}
	}
	check(0, 64<<10)
	check(1<<20-77, 2<<20)
	if p.ReadCalls() != 0 {
		t.Fatal("redownloaded a cached photo")
	}
	check(4<<20-77, 1<<20+96)
	if p.ReadCalls() != 2 {
		t.Fatal(p.ReadCalls())
	}
}

type photoBlocker struct {
	storage.Provider
	cancelled chan struct{}
}

func (p *photoBlocker) ReadRangeExact(ctx context.Context, e storage.Entry, off, n int64) ([]byte, error) {
	if e.Name == "old.jpg" {
		<-ctx.Done()
		close(p.cancelled)
		return nil, ctx.Err()
	}
	return p.Provider.ReadRangeExact(ctx, e, off, n)
}
func TestRapidPhotoSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := storage.NewMockProvider()
		old := m.PutFile("/old.jpg", []byte{1})
		next := m.PutFile("/next.jpg", []byte{2})
		p := &photoBlocker{m, make(chan struct{})}
		cfg := DefaultConfig("")
		cfg.PrefetchWorkers = 1
		sc, err := NewSmartCache(cfg, p)
		if err != nil {
			t.Fatal(err)
		}
		defer sc.Close()
		sc.WarmPhoto(old)
		time.Sleep(photoIdle + time.Millisecond)
		synctest.Wait()
		sc.WarmPhoto(next)
		time.Sleep(photoIdle + time.Millisecond)
		synctest.Wait()
		select {
		case <-p.cancelled:
		default:
			t.Fatal("previous photo still loading")
		}
		buf := make([]byte, 1)
		if n, err := sc.ReadAt(t.Context(), next, buf, 0); err != nil || n != 1 || buf[0] != 2 || sc.Stats().L1Hits != 1 {
			t.Fatal(n, err, sc.Stats())
		}
	})
}

func TestPhotoBurstOnlyWarmsLastHeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := storage.NewMockProvider()
		a := m.PutFile("/a.jpg", make([]byte, 4<<20))
		b := m.PutFile("/b.jpg", make([]byte, 4<<20))
		sc, err := NewSmartCache(DefaultConfig(""), m)
		if err != nil {
			t.Fatal(err)
		}
		defer sc.Close()
		for range 8 {
			sc.WarmPhoto(a)
			time.Sleep(photoIdle / 2)
		}
		sc.WarmPhoto(b)
		time.Sleep(photoIdle / 2)
		if m.ReadCalls() != 0 {
			t.Fatal("download started while navigating", m.ReadCalls())
		}
		time.Sleep(photoIdle)
		synctest.Wait()
		if m.ReadCalls() != 1 {
			t.Fatal("expected one photo page", m.ReadCalls())
		}
		if _, err := sc.ReadAt(t.Context(), b, make([]byte, 4096), 0); err != nil || sc.Stats().L1Hits != 1 {
			t.Fatal(err, sc.Stats())
		}
	})
}
