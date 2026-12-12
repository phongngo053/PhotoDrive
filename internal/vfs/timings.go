package vfs

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/winfsp/cgofuse/fuse"
)

// A short, opt-in diagnostic sample of WinFsp callback timings. No paths,
// file identifiers, file data or account information are recorded.
type observedFS struct {
	*PhotoFS
	stat, open, dir, read, release opCounter
	failed                         atomic.Int64
}

type opCounter struct{ calls, busy, elapsed, max atomic.Int64 }

func (o *opCounter) start() func() {
	start := time.Now()
	o.busy.Add(1)
	return func() {
		d := time.Since(start).Microseconds()
		o.busy.Add(-1)
		o.calls.Add(1)
		o.elapsed.Add(d)
		for old := o.max.Load(); d > old; old = o.max.Load() {
			if o.max.CompareAndSwap(old, d) {
				break
			}
		}
	}
}
func (o *opCounter) report() string {
	return fmt.Sprintf("%d/%d/%d/%d", o.calls.Swap(0), o.busy.Load(), o.elapsed.Swap(0)/1000, o.max.Swap(0)/1000)
}
func (p *observedFS) Read(s string, b []byte, o int64, h uint64) int {
	defer p.read.start()()
	n := p.PhotoFS.Read(s, b, o, h)
	if n < 0 {
		p.failed.Add(1)
	}
	return n
}
func (p *observedFS) Getattr(s string, b *fuse.Stat_t, h uint64) int {
	defer p.stat.start()()
	return p.PhotoFS.Getattr(s, b, h)
}
func (p *observedFS) Open(s string, f int) (int, uint64) {
	defer p.open.start()()
	return p.PhotoFS.Open(s, f)
}
func (p *observedFS) Release(s string, h uint64) int {
	defer p.release.start()()
	return p.PhotoFS.Release(s, h)
}
func (p *observedFS) Readdir(s string, f func(string, *fuse.Stat_t, int64) bool, o int64, h uint64) int {
	defer p.dir.start()()
	return p.PhotoFS.Readdir(s, f, o, h)
}
func (p *observedFS) sample(w io.WriteCloser) {
	defer w.Close()
	fmt.Fprintln(w, "time stat open dir read close (completed/active/total_ms/max_ms), cumulative cache hits, downloads and failed reads")
	for range 180 {
		time.Sleep(time.Second)
		st := p.cache.Stats()
		fmt.Fprintf(w, "%s %s %s %s %s %s %d %d %d %d\n", time.Now().Format("15:04:05"), p.stat.report(), p.open.report(), p.dir.report(), p.read.report(), p.release.report(), st.L1Hits, st.L2Hits, st.L3Fetches, p.failed.Load())
	}
}
