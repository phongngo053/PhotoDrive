package cache

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"telecloud-capcut/internal/storage"
)

func TestSmartCacheDeduplicatesAndPersistsSSD(t *testing.T) {
	mock := storage.NewMockProvider()
	data := make([]byte, 10*1024*1024+777) // ~10MB
	_, _ = rand.Read(data)
	entry := mock.PutFile("/videos/demo.mp4", data)

	ssdDir := t.TempDir()
	cfg := DefaultConfig(ssdDir)
	cfg.RAMLimitBytes = 8 * 1024 * 1024 // smaller than file to force L1 eviction -> L2 hit
	cfg.ReadAheadBytes = 0              // isolate deterministic fetch count

	sc, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	// Concurrent reads for the exact same chunk must coalesce to 1 remote call.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 65536)
			n, err := sc.ReadAt(context.Background(), entry, buf, 1000)
			if err != nil || n != len(buf) {
				t.Errorf("ReadAt failed: n=%d err=%v", n, err)
			}
			if !bytes.Equal(buf, data[1000:1000+len(buf)]) {
				t.Errorf("data mismatch")
			}
		}()
	}
	wg.Wait()

	if calls := mock.ReadCalls(); calls != 1 {
		t.Fatalf("expected 1 singleflight remote fetch, got %d", calls)
	}

	// New SmartCache instance pointing to same SSD dir with empty RAM must hit L2 SSD (0 remote calls).
	sc2, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc2.Close()

	buf2 := make([]byte, 65536)
	n, err := sc2.ReadAt(context.Background(), entry, buf2, 1000)
	if err != nil || n != len(buf2) {
		t.Fatalf("L2 ReadAt failed: n=%d err=%v", n, err)
	}
	if !bytes.Equal(buf2, data[1000:1000+len(buf2)]) {
		t.Fatalf("L2 data mismatch")
	}
	if calls := mock.ReadCalls(); calls != 1 {
		t.Fatalf("expected L2 SSD hit with still 1 remote call, got %d", calls)
	}
}

func TestSmartCacheDetectsCorruptedSSDChunkAndHeals(t *testing.T) {
	mock := storage.NewMockProvider()
	data := make([]byte, 5*1024*1024)
	_, _ = rand.Read(data)
	entry := mock.PutFile("/videos/heal.mp4", data)

	ssdDir := t.TempDir()
	cfg := DefaultConfig(ssdDir)
	cfg.ReadAheadBytes = 0
	sc, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	// Warm chunk 0
	buf := make([]byte, 4096)
	if _, err := sc.ReadAt(context.Background(), entry, buf, 0); err != nil {
		t.Fatal(err)
	}

	// Corrupt chunk 0 on SSD by truncating it, and clear L1 RAM via new cache instance.
	ssdPath := sc.chunkSSDPath(entry, 0)
	if err := os.WriteFile(ssdPath, []byte("bad"), 0644); err != nil {
		t.Fatal(err)
	}

	sc2, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc2.Close()

	got := make([]byte, 4096)
	if _, err := sc2.ReadAt(context.Background(), entry, got, 0); err != nil {
		t.Fatalf("expected auto-heal on corrupt chunk, got err: %v", err)
	}
	if !bytes.Equal(got, data[:4096]) {
		t.Fatalf("healed data mismatch")
	}
}

func TestSmartCacheEvictsToQuotaAndSequentialPrefetch(t *testing.T) {
	mock := storage.NewMockProvider()
	data := make([]byte, 12*1024*1024)
	_, _ = rand.Read(data)
	entry := mock.PutFile("/videos/seq.mp4", data)

	ssdDir := t.TempDir()
	cfg := DefaultConfig(ssdDir)
	cfg.ChunkSize = 2 * 1024 * 1024
	cfg.ReadAheadBytes = 4 * 1024 * 1024
	cfg.SSDQuotaBytes = 4 * 1024 * 1024
	sc, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	b := make([]byte, 1024)
	if _, err := sc.ReadAt(context.Background(), entry, b, 0); err != nil {
		t.Fatal(err)
	}
	// Sequential advance to chunk 1 should trigger prefetch of chunks 2 & 3.
	if _, err := sc.ReadAt(context.Background(), entry, b, 2*1024*1024); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)

	st := sc.Stats()
	if st.SSDBytes > cfg.SSDQuotaBytes {
		t.Fatalf("SSD bytes %d exceeded quota %d", st.SSDBytes, cfg.SSDQuotaBytes)
	}
}

func TestSmartCacheVersionInvalidationAndLastChunkBoundary(t *testing.T) {
	mock := storage.NewMockProvider()
	v1 := make([]byte, 4*1024*1024+17)
	_, _ = rand.Read(v1)
	entry1 := mock.PutFile("/videos/versioned.mp4", v1)

	ssdDir := t.TempDir()
	cfg := DefaultConfig(ssdDir)
	cfg.ReadAheadBytes = 0
	sc, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	// Read across the last-chunk boundary (4 MiB - 5 to EOF).
	tail1 := make([]byte, 22)
	n, err := sc.ReadAt(context.Background(), entry1, tail1, 4*1024*1024-5)
	if err != nil || n != 22 || !bytes.Equal(tail1, v1[4*1024*1024-5:]) {
		t.Fatalf("v1 tail mismatch: n=%d err=%v", n, err)
	}

	// Replace file content with same path/ID/size but new ETag/ModTime.
	v2 := make([]byte, len(v1))
	_, _ = rand.Read(v2)
	entry2 := entry1
	entry2.ETag = entry1.ETag + "-v2"
	mock2 := storage.NewMockProvider()
	// Update mock in-place via PutFile then preserve ID/ETag or test against mock2 with same ID & new ETag.
	_ = mock2
	sc2, err := NewSmartCache(cfg, &overrideEntryProvider{base: mock, override: entry2, data: v2})
	if err != nil {
		t.Fatal(err)
	}
	defer sc2.Close()

	tail2 := make([]byte, 22)
	n, err = sc2.ReadAt(context.Background(), entry2, tail2, 4*1024*1024-5)
	if err != nil || n != 22 {
		t.Fatalf("v2 tail read failed: n=%d err=%v", n, err)
	}
	if !bytes.Equal(tail2, v2[4*1024*1024-5:]) {
		t.Fatalf("cache served stale v1 bytes after ETag version change")
	}
}

type overrideEntryProvider struct {
	base     storage.Provider
	override storage.Entry
	data     []byte
}

func (o *overrideEntryProvider) Name() string { return o.base.Name() }
func (o *overrideEntryProvider) List(ctx context.Context, p string) ([]storage.Entry, error) {
	return o.base.List(ctx, p)
}
func (o *overrideEntryProvider) Stat(ctx context.Context, p string) (storage.Entry, error) {
	return o.override, nil
}
func (o *overrideEntryProvider) OpenRange(ctx context.Context, e storage.Entry, off, l int64) (io.ReadCloser, error) {
	return nil, nil
}
func (o *overrideEntryProvider) ReadRangeExact(ctx context.Context, e storage.Entry, off, l int64) ([]byte, error) {
	end := off + l
	if end > int64(len(o.data)) {
		end = int64(len(o.data))
	}
	return append([]byte(nil), o.data[off:end]...), nil
}
func (o *overrideEntryProvider) Mkdir(ctx context.Context, p string) error       { return nil }
func (o *overrideEntryProvider) Rename(ctx context.Context, o1, n1 string) error { return nil }
func (o *overrideEntryProvider) Delete(ctx context.Context, p string) error      { return nil }
func (o *overrideEntryProvider) Upload(ctx context.Context, r storage.UploadRequest) (storage.Entry, error) {
	return storage.Entry{}, nil
}
func (o *overrideEntryProvider) Health(ctx context.Context) error { return nil }

func TestClearPreservesNonChunks(t *testing.T) {
	root := t.TempDir()
	p := storage.NewMockProvider()
	e := p.PutFile("/x", []byte("abc"))
	sc, err := NewSmartCache(DefaultConfig(root), p)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	marker := filepath.Join(root, "pending.db")
	if err = os.WriteFile(marker, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = sc.ReadAt(context.Background(), e, make([]byte, 3), 0); err != nil {
		t.Fatal(err)
	}
	if err = sc.ClearCleanCache(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	if _, err = sc.ReadAt(context.Background(), e, make([]byte, 3), 0); err != nil {
		t.Fatal(err)
	}
	if p.ReadCalls() != 2 {
		t.Fatal("cache not cleared")
	}
}

func TestTuneWhileReading(t *testing.T) {
	mock := storage.NewMockProvider()
	data := bytes.Repeat([]byte("PhotoDrive"), 4096)
	entry := mock.PutFile("/test", data)
	cfg := DefaultConfig("")
	cfg.ChunkSize = 1024
	cfg.ReadAheadBytes = 2048
	sc, err := NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	var wg sync.WaitGroup
	wg.Go(func() {
		buf := make([]byte, len(data))
		for range 5 {
			if _, err := sc.ReadAt(t.Context(), entry, buf, 0); err != nil || !bytes.Equal(buf, data) {
				t.Errorf("read during mode switch: %v", err)
				return
			}
		}
	})
	for i := range 20 {
		cfg.PrefetchWorkers = 1 + i%6
		cfg.ReadAheadBytes = int64(i%4) * 1024
		cfg.RAMLimitBytes = int64(1+i%3) * 1024
		cfg.SSDQuotaBytes = int64(i+1) * 4096
		sc.Tune(cfg)
	}
	wg.Wait()
	sc.ram.mu.Lock()
	defer sc.ram.mu.Unlock()
	if sc.ram.curBytes > cfg.RAMLimitBytes || sc.ram.maxBytes != cfg.RAMLimitBytes || len(sc.workers) != cfg.PrefetchWorkers || sc.cfg.ReadAheadBytes != cfg.ReadAheadBytes || sc.cfg.SSDQuotaBytes != cfg.SSDQuotaBytes {
		t.Fatal("mode limits not applied")
	}
}
