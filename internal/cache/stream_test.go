package cache

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
	"telecloud-capcut/internal/telecloud"
)

func TestSeekCancelsHTTPPrefetch(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	var stale atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var pos int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &pos); err != nil {
			http.Error(w, "range", 400)
			return
		}
		switch pos {
		case 2:
			close(started)
			<-r.Context().Done()
			close(cancelled)
			return
		case 3:
			stale.Store(true)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/10", pos, pos))
		w.WriteHeader(206)
		_, _ = w.Write([]byte{byte(pos)})
	}))
	defer srv.Close()
	p, err := telecloud.NewProvider(telecloud.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewSmartCache(Config{ChunkSize: 1, ReadAheadBytes: 2, PrefetchWorkers: 1}, p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	read := func(pos int64) {
		buf := make([]byte, 1)
		n, err := c.ReadAt(ctx, storage.Entry{ID: "42", Size: 10}, buf, pos)
		if err != nil || n != 1 || buf[0] != byte(pos) {
			t.Fatal(pos, n, buf, err)
		}
	}
	read(0)
	read(1)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no prefetch")
	}
	read(8)
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("HTTP request still active")
	}
	c.Close()
	if stale.Load() {
		t.Fatal("stale queued request reached server")
	}
}

type blockingProvider struct {
	storage.Provider
	calls int
}

func (p *blockingProvider) ReadRangeExact(ctx context.Context, _ storage.Entry, _, _ int64) ([]byte, error) {
	p.calls++
	if p.calls == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []byte{42}, nil
}

func TestCancelledPrefetchDoesNotPoisonReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &blockingProvider{}
		c, err := NewSmartCache(Config{ChunkSize: 1}, p)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		entry := storage.Entry{ID: "file", Size: 1}
		ctx, cancel := context.WithCancel(t.Context())
		go c.getChunk(ctx, entry, 0, stream.Prefetch)
		synctest.Wait()
		done := make(chan struct{})
		go func() {
			defer close(done)
			buf := make([]byte, 1)
			if _, err := c.ReadAt(t.Context(), entry, buf, 0); err != nil || buf[0] != 42 {
				t.Errorf("read %v %v", buf, err)
			}
		}()
		synctest.Wait()
		cancel()
		<-done
		if p.calls != 2 {
			t.Fatal(p.calls)
		}
	})
}
