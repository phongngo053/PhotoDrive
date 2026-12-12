// Package stream controls admission to remote reads. Cache hits bypass it.
package stream

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"telecloud-capcut/internal/storage"
)

type Priority int

const (
	Foreground Priority = iota // P0
	Seek                       // P1
	Prefetch                   // P2
	Thumbnail                  // P3
	Background                 // P4
)

type Scheduler struct {
	mu                     sync.Mutex
	queues                 [Background + 1]list.List
	active, limit, maximum int
	successes              int
	delay                  time.Duration
	until                  time.Time
	timer                  *time.Timer
}

func New(maximum int) *Scheduler {
	maximum = max(1, maximum)
	return &Scheduler{limit: maximum, maximum: maximum}
}

// SetMaximum leaves running transfers alone and preserves any overload backoff.
func (s *Scheduler) SetMaximum(maximum int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maximum = max(1, maximum)
	if s.limit == s.maximum && s.delay == 0 {
		s.limit = maximum
	}
	s.maximum = maximum
	s.limit = min(s.limit, maximum)
	s.dispatch()
}

// Request can be promoted when a foreground reader joins a queued prefetch.
type Request struct {
	s        *Scheduler
	priority Priority
	elem     *list.Element
	ready    chan struct{}
}

func (s *Scheduler) Submit(p Priority) *Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &Request{s: s, priority: p, ready: make(chan struct{})}
	r.elem = s.queues[p].PushBack(r)
	s.dispatch()
	return r
}

func (r *Request) Promote(p Priority) {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.elem != nil && p < r.priority {
		s.queues[r.priority].Remove(r.elem)
		r.priority = p
		r.elem = s.queues[p].PushBack(r)
		s.dispatch()
	}
}

// dispatch runs under mu. One timer wakes the entire queue after backoff.
func (s *Scheduler) dispatch() {
	if s.timer != nil {
		return
	}
	for i := range s.queues {
		q := &s.queues[i]
		for q.Len() > 0 && s.active < s.limit {
			if wait := time.Until(s.until); wait > 0 {
				s.timer = time.AfterFunc(wait, func() {
					s.mu.Lock()
					defer s.mu.Unlock()
					s.timer = nil
					s.dispatch()
				})
				return
			}
			r := q.Remove(q.Front()).(*Request)
			r.elem = nil
			s.active++
			close(r.ready)
		}
	}
}

type pressureKey struct{}

type interactiveKey struct{}

// InteractiveRead marks requests blocking a Windows file operation. Background
// copies and consistency checks keep their full retry policy.
func InteractiveRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveKey{}, true)
}

func IsInteractiveRead(ctx context.Context) bool {
	return ctx.Value(interactiveKey{}) == true
}

// ReportPressure signals overload even when the provider's internal retry succeeds.
func ReportPressure(ctx context.Context) {
	if report, ok := ctx.Value(pressureKey{}).(func()); ok {
		report()
	}
}

func (s *Scheduler) throttle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.successes = 0
	s.limit = max(1, s.limit/2)
	s.delay = min(4*time.Second, max(250*time.Millisecond, 2*s.delay))
	s.until = time.Now().Add(s.delay)
}

// Run must be called once per submission, including when ctx is cancelled.
func (r *Request) Run(ctx context.Context, fetch func(context.Context) error) error {
	s := r.s
	select {
	case <-ctx.Done():
		s.mu.Lock()
		if r.elem != nil {
			s.queues[r.priority].Remove(r.elem)
			r.elem = nil
		} else {
			s.active--
		}
		s.dispatch()
		s.mu.Unlock()
		return ctx.Err()
	case <-r.ready:
	}

	// Count each chunk at most once, even across several sub-block retries.
	var overloaded atomic.Bool
	report := func() {
		if !overloaded.Swap(true) {
			s.throttle()
		}
	}
	err := ctx.Err()
	if err == nil {
		err = fetch(context.WithValue(ctx, pressureKey{}, report))
		if errors.Is(err, storage.ErrRateLimited) || errors.Is(err, storage.ErrBackendBusy) {
			report()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	if err == nil && !overloaded.Load() && !time.Now().Before(s.until) && (s.limit < s.maximum || s.delay > 0) {
		s.successes++
		if s.successes >= s.limit {
			s.successes = 0
			s.limit = min(s.maximum, s.limit+1)
			s.delay = 0
		}
	}
	s.dispatch()
	return err
}
