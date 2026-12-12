package stream

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"telecloud-capcut/internal/storage"
)

func success(context.Context) error { return nil }

func TestPriorityFIFOAndPromotion(t *testing.T) {
	s := New(1)
	first := s.Submit(Foreground)
	low := s.Submit(Background)
	thumb := s.Submit(Thumbnail)
	pre := s.Submit(Prefetch)
	seek := s.Submit(Seek)
	promoted := s.Submit(Prefetch)
	read := s.Submit(Foreground)
	promoted.Promote(Foreground)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Submit(Foreground).Run(ctx, success); err != context.Canceled {
		t.Fatal(err)
	}
	for i, r := range []*Request{first, read, promoted, seek, pre, thumb, low} {
		select {
		case <-r.ready:
		default:
			t.Fatalf("wrong admission at %d", i)
		}
		if err := r.Run(t.Context(), success); err != nil {
			t.Fatal(err)
		}
	}
	if s.active != 0 {
		t.Fatal("leaked slot")
	}
}

func TestBackoffAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(4)
		start := time.Now()
		_ = s.Submit(Prefetch).Run(t.Context(), func(ctx context.Context) error {
			ReportPressure(ctx)
			return storage.ErrRateLimited
		})
		if s.limit != 2 {
			t.Fatal(s.limit)
		}
		_ = s.Submit(Seek).Run(t.Context(), func(context.Context) error { return storage.ErrBackendBusy })
		if s.limit != 1 || time.Since(start) != 250*time.Millisecond {
			t.Fatal(s.limit, time.Since(start))
		}
		for range 6 {
			if err := s.Submit(Foreground).Run(t.Context(), success); err != nil {
				t.Fatal(err)
			}
		}
		if time.Since(start) != 750*time.Millisecond || s.limit != 4 {
			t.Fatal(s.limit, time.Since(start))
		}
	})
}

func TestChangeMaximumWithActiveReads(t *testing.T) {
	s := New(1)
	a := s.Submit(Foreground)
	b := s.Submit(Foreground)
	s.SetMaximum(2)
	select {
	case <-b.ready:
	default:
		t.Fatal("raised limit should dispatch queued read")
	}
	s.SetMaximum(1)
	c := s.Submit(Foreground)
	if err := a.Run(t.Context(), success); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.ready:
		t.Fatal("lowered limit must wait for both active reads")
	default:
	}
	if err := b.Run(t.Context(), success); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(t.Context(), success); err != nil {
		t.Fatal(err)
	}
}
