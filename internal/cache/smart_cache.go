package cache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
)

// Config tunes the L1 RAM + L2 SSD smart chunk cache.
type Config struct {
	SSDDir           string
	RAMLimitBytes    int64
	SSDQuotaBytes    int64
	MinFreeDiskBytes int64
	ChunkSize        int64
	ReadAheadBytes   int64
	PrefetchWorkers  int
}

// DefaultConfig returns the Phase 3 baseline configuration.
func DefaultConfig(ssdDir string) Config {
	return Config{
		SSDDir:           ssdDir,
		RAMLimitBytes:    128 * 1024 * 1024,
		SSDQuotaBytes:    50 * 1024 * 1024 * 1024,
		MinFreeDiskBytes: 1 * 1024 * 1024 * 1024,
		ChunkSize:        4 * 1024 * 1024,
		ReadAheadBytes:   32 * 1024 * 1024,
		PrefetchWorkers:  4,
	}
}

type chunkKey struct {
	fileID   string
	etag     string
	chunkIdx int64
}

func (k chunkKey) String() string {
	return fmt.Sprintf("%s|%s|%d", k.fileID, k.etag, k.chunkIdx)
}

type ramItem struct {
	key  string
	data []byte
}

type ramLRU struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[string]*list.Element
}

func newRAMLRU(maxBytes int64) *ramLRU {
	return &ramLRU{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (r *ramLRU) get(key string) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ele, ok := r.items[key]; ok {
		r.ll.MoveToFront(ele)
		return ele.Value.(*ramItem).data, true
	}
	return nil, false
}

func (r *ramLRU) put(key string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.maxBytes <= 0 || int64(len(data)) > r.maxBytes {
		return
	}
	if ele, ok := r.items[key]; ok {
		old := ele.Value.(*ramItem)
		r.curBytes -= int64(len(old.data))
		old.data = data
		r.curBytes += int64(len(data))
		r.ll.MoveToFront(ele)
	} else {
		ele := r.ll.PushFront(&ramItem{key: key, data: data})
		r.items[key] = ele
		r.curBytes += int64(len(data))
	}
	r.trim()
}

func (r *ramLRU) trim() {
	for r.curBytes > r.maxBytes && r.ll.Len() > 0 {
		back := r.ll.Back()
		r.ll.Remove(back)
		it := back.Value.(*ramItem)
		delete(r.items, it.key)
		r.curBytes -= int64(len(it.data))
	}
}

type inflightCall struct {
	aborted bool
	request *stream.Request
	done    chan struct{}
	data    []byte
	err     error
}

type failedRead struct {
	err   error
	until time.Time
}

type seekTracker struct {
	lastChunk int64
	ctx       context.Context
	cancel    context.CancelFunc
}

type prefetchTask struct {
	entry    storage.Entry
	chunkIdx int64
	ctx      context.Context
	priority stream.Priority
}

// Stats holds live cache counters.
type Stats struct {
	L1Hits    int64
	L2Hits    int64
	L3Fetches int64
	SSDBytes  int64
}

// SmartCache provides thread-safe L1 RAM + L2 SSD chunk caching with singleflight deduplication
// and seek-aware sequential read-ahead over a storage.Provider.
type SmartCache struct {
	cfg      Config
	provider storage.Provider
	ram      *ramLRU

	inflightMu sync.Mutex
	inflight   map[string]*inflightCall
	failures   map[string]failedRead

	ssdMu    sync.Mutex
	ssdBytes int64

	seekMu          sync.Mutex
	trackers        map[string]*seekTracker
	nextPhotoCancel context.CancelFunc
	photoCtx        context.Context
	photoID         string
	photoCh         chan prefetchTask

	prefetchCh chan prefetchTask
	tuneMu     sync.Mutex
	workers    []chan struct{}
	scheduler  *stream.Scheduler
	root       context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	l1Hits    atomic.Int64
	l2Hits    atomic.Int64
	l3Fetches atomic.Int64
}

// NewSmartCache initializes L1 + L2 cache and background read-ahead workers.
func NewSmartCache(cfg Config, provider storage.Provider) (*SmartCache, error) {
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 4 * 1024 * 1024
	}
	if cfg.PrefetchWorkers <= 0 {
		cfg.PrefetchWorkers = 2
	}
	if cfg.SSDDir != "" {
		if err := os.MkdirAll(cfg.SSDDir, 0755); err != nil {
			return nil, err
		}
	}
	sc := &SmartCache{
		cfg:        cfg,
		provider:   provider,
		ram:        newRAMLRU(cfg.RAMLimitBytes),
		inflight:   make(map[string]*inflightCall),
		failures:   make(map[string]failedRead),
		trackers:   make(map[string]*seekTracker),
		prefetchCh: make(chan prefetchTask, 64),
		photoCh:    make(chan prefetchTask, 1),
		scheduler:  stream.New(cfg.PrefetchWorkers + 1),
	}
	sc.root, sc.cancel = context.WithCancel(context.Background())
	sc.scanSSDSize()
	sc.resizeWorkers(cfg.PrefetchWorkers)
	sc.wg.Add(1)
	go sc.photoWorker()
	return sc, nil
}

func (sc *SmartCache) resizeWorkers(n int) {
	for len(sc.workers) > n {
		last := len(sc.workers) - 1
		close(sc.workers[last])
		sc.workers = sc.workers[:last]
	}
	for len(sc.workers) < n {
		stop := make(chan struct{})
		sc.workers = append(sc.workers, stop)
		sc.wg.Add(1)
		go sc.prefetchWorker(stop)
	}
}

// Tune changes performance limits without replacing the cache or remounting.
// In-flight reads finish normally. Disk eviction runs on the next chunk write.
func (sc *SmartCache) Tune(cfg Config) {
	sc.tuneMu.Lock()
	defer sc.tuneMu.Unlock()
	if sc.root.Err() != nil {
		return
	}
	sc.ram.mu.Lock()
	sc.ram.maxBytes = cfg.RAMLimitBytes
	sc.ram.trim()
	sc.ram.mu.Unlock()
	sc.ssdMu.Lock()
	sc.cfg.SSDQuotaBytes = cfg.SSDQuotaBytes
	sc.ssdMu.Unlock()
	sc.seekMu.Lock()
	sc.stopPhotoLocked()
	sc.cfg.ReadAheadBytes = cfg.ReadAheadBytes
	sc.seekMu.Unlock()
	n := max(1, cfg.PrefetchWorkers)
	sc.scheduler.SetMaximum(n + 1)
	sc.resizeWorkers(n)
}

// Close shuts down background prefetch workers cleanly.
func (sc *SmartCache) Close() {
	sc.tuneMu.Lock()
	sc.cancel()
	sc.tuneMu.Unlock()
	sc.wg.Wait()
}

// Stats returns a snapshot of cache performance counters.
func (sc *SmartCache) Stats() Stats {
	sc.ssdMu.Lock()
	sb := sc.ssdBytes
	sc.ssdMu.Unlock()
	return Stats{
		L1Hits:    sc.l1Hits.Load(),
		L2Hits:    sc.l2Hits.Load(),
		L3Fetches: sc.l3Fetches.Load(),
		SSDBytes:  sb,
	}
}

// Schedule shares the remote concurrency budget with uncached file transfers.
func (sc *SmartCache) Schedule(ctx context.Context, priority stream.Priority, fetch func(context.Context) error) error {
	return sc.scheduler.Submit(priority).Run(ctx, fetch)
}

// ClearCleanCache removes all cached L2 SSD chunk files and resets L1 RAM.
func (sc *SmartCache) ClearCleanCache() error {
	sc.inflightMu.Lock()
	clear(sc.failures)
	sc.inflightMu.Unlock()
	sc.ram.mu.Lock()
	sc.ram.ll.Init()
	clear(sc.ram.items)
	sc.ram.curBytes = 0
	sc.ram.mu.Unlock()
	if sc.cfg.SSDDir == "" {
		return nil
	}
	sc.ssdMu.Lock()
	defer sc.ssdMu.Unlock()
	return filepath.Walk(sc.cfg.SSDDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && filepath.Ext(p) == ".chk" {
			if err = os.Remove(p); err != nil {
				return err
			}
			sc.ssdBytes = max(0, sc.ssdBytes-info.Size())
		}
		return nil
	})
}

// ReadAt reads up to len(dst) bytes from entry starting at offset, leveraging L1/L2 cache and read-ahead.
func (sc *SmartCache) ReadAt(ctx context.Context, entry storage.Entry, dst []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, storage.ErrInvalidRange
	}
	if offset >= entry.Size || len(dst) == 0 {
		return 0, nil
	}
	maxRead := entry.Size - offset
	wantTotal := int64(len(dst))
	if wantTotal > maxRead {
		wantTotal = maxRead
	}

	written := 0
	curr := offset
	unit := sc.chunkSize(entry)
	for int64(written) < wantTotal {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		chunkIdx := curr / unit
		inChunk := curr % unit

		// A small Explorer metadata probe should not fetch the entire image.
		bulkPhoto := chunkIdx == 0 && curr < photoReadThreshold && offset+wantTotal >= photoReadThreshold && IsPhoto(entry)
		priority := sc.recordAccessAndMaybePrefetch(entry, chunkIdx, unit, bulkPhoto)

		chunkData, err := sc.getChunk(ctx, entry, chunkIdx, priority)
		if err != nil {
			return written, err
		}
		if inChunk >= int64(len(chunkData)) {
			break
		}
		n := copy(dst[written:wantTotal], chunkData[inChunk:])
		if n == 0 {
			break
		}
		written += n
		curr += int64(n)
	}
	return written, nil
}

func (sc *SmartCache) expectedChunkLen(entry storage.Entry, chunkIdx int64) int64 {
	unit := sc.chunkSize(entry)
	start := chunkIdx * unit
	if start >= entry.Size {
		return 0
	}
	rem := entry.Size - start
	if rem > unit {
		return unit
	}
	return rem
}

func (sc *SmartCache) chunkSSDPath(entry storage.Entry, chunkIdx int64) string {
	if sc.cfg.SSDDir == "" {
		return ""
	}
	h := sha256.Sum256([]byte(entry.ID + "|" + entry.ETag))
	dir := hex.EncodeToString(h[:8])
	name := fmt.Sprintf("%08d.chk", chunkIdx)
	if sc.chunkSize(entry) != sc.cfg.ChunkSize {
		name = "photo-" + name
	}
	return filepath.Join(sc.cfg.SSDDir, dir, name)
}

func (sc *SmartCache) getChunk(ctx context.Context, entry storage.Entry, chunkIdx int64, priority stream.Priority) ([]byte, error) {
	expectedLen := sc.expectedChunkLen(entry, chunkIdx)
	if expectedLen <= 0 {
		return []byte{}, nil
	}

	key := chunkKey{fileID: entry.ID, etag: entry.ETag, chunkIdx: chunkIdx}.String()
	unit := sc.chunkSize(entry)
	if unit != sc.cfg.ChunkSize {
		key = "photo|" + key
	}

	// L1 RAM lookup
	if data, ok := sc.ram.get(key); ok && int64(len(data)) == expectedLen {
		sc.l1Hits.Add(1)
		return data, nil
	}

	// L2 SSD lookup
	ssdPath := sc.chunkSSDPath(entry, chunkIdx)
	if ssdPath != "" {
		if data, err := os.ReadFile(ssdPath); err == nil {
			if int64(len(data)) == expectedLen {
				sc.l2Hits.Add(1)
				sc.ram.put(key, data)
				return data, nil
			}
			// Corrupted / truncated chunk on disk: evict and re-fetch cleanly.
			_ = os.Remove(ssdPath)
		}
		if unit != sc.cfg.ChunkSize {
			if data := sc.legacyPhotoPage(ssdPath, entry.Size, chunkIdx*unit, expectedLen); data != nil {
				sc.l2Hits.Add(1)
				sc.ram.put(key, data)
				return data, nil
			}
		}
	}

	// A cancelled leader must not fail a live reader waiting for the same chunk.
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sc.inflightMu.Lock()
		if failed, ok := sc.failures[key]; ok {
			if time.Now().Before(failed.until) {
				sc.inflightMu.Unlock()
				return nil, failed.err
			}
			delete(sc.failures, key)
		}
		if call, ok := sc.inflight[key]; ok {
			call.request.Promote(priority)
			sc.inflightMu.Unlock()
			select {
			case <-call.done:
				if call.aborted {
					continue
				}
				return call.data, call.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		// A fetch may have finished while this caller checked the SSD.
		if data, ok := sc.ram.get(key); ok && int64(len(data)) == expectedLen {
			sc.inflightMu.Unlock()
			sc.l1Hits.Add(1)
			return data, nil
		}
		call := &inflightCall{request: sc.scheduler.Submit(priority), done: make(chan struct{})}
		sc.inflight[key] = call
		sc.inflightMu.Unlock()

		start := chunkIdx * unit
		var data []byte
		err := call.request.Run(ctx, func(fetchCtx context.Context) error {
			var e error
			if priority <= stream.Seek {
				fetchCtx = stream.InteractiveRead(fetchCtx)
			}
			data, e = sc.provider.ReadRangeExact(fetchCtx, entry, start, expectedLen)
			if e == nil && int64(len(data)) != expectedLen {
				return fmt.Errorf("%w: got %d want %d", storage.ErrTruncatedRead, len(data), expectedLen)
			}
			return e
		})
		if err == nil {
			sc.l3Fetches.Add(1)
			sc.ram.put(key, data)
			if ssdPath != "" {
				sc.writeSSDChunk(ssdPath, data)
			}
		}

		call.data = data
		call.err = err
		call.aborted = err != nil && ctx.Err() != nil

		sc.inflightMu.Lock()
		delete(sc.inflight, key)
		// Windows retries the same failing page on multiple handles. Keep the
		// error briefly, never partial data, cancellations or speculative misses.
		if err != nil && !call.aborted && priority <= stream.Seek {
			if len(sc.failures) >= 256 {
				clear(sc.failures)
			}
			sc.failures[key] = failedRead{err: err, until: time.Now().Add(12 * time.Second)}
		}
		close(call.done)
		sc.inflightMu.Unlock()

		return data, err
	}
}

func (sc *SmartCache) writeSSDChunk(ssdPath string, data []byte) {
	if !sc.hasDiskHeadroom(int64(len(data))) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(ssdPath), 0755); err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.tmp", ssdPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		_ = os.Remove(tmp)
		return
	}
	sc.ssdMu.Lock()
	if err := os.Rename(tmp, ssdPath); err != nil {
		sc.ssdMu.Unlock()
		_ = os.Remove(tmp)
		return
	}

	sc.ssdBytes += int64(len(data))
	over := sc.cfg.SSDQuotaBytes > 0 && sc.ssdBytes > sc.cfg.SSDQuotaBytes
	sc.ssdMu.Unlock()

	if over {
		sc.evictSSDToQuota()
	}
}

func (sc *SmartCache) hasDiskHeadroom(need int64) bool {
	if sc.cfg.MinFreeDiskBytes <= 0 || sc.cfg.SSDDir == "" {
		return true
	}
	free, err := freeDiskBytes(sc.cfg.SSDDir)
	if err != nil {
		return true
	}
	return int64(free)-need >= sc.cfg.MinFreeDiskBytes
}

func freeDiskBytes(dir string) (uint64, error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx := kernel32.NewProc("GetDiskFreeSpaceExW")
	ptr, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	r1, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFreeBytes)),
	)
	if r1 == 0 {
		return 0, callErr
	}
	return freeBytesAvailable, nil
}

func (sc *SmartCache) scanSSDSize() {
	if sc.cfg.SSDDir == "" {
		return
	}
	var total int64
	_ = filepath.Walk(sc.cfg.SSDDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(info.Name(), ".chk") {
			total += info.Size()
		}
		return nil
	})
	sc.ssdMu.Lock()
	sc.ssdBytes = total
	sc.ssdMu.Unlock()
}

func (sc *SmartCache) evictSSDToQuota() {
	sc.ssdMu.Lock()
	defer sc.ssdMu.Unlock()
	if sc.cfg.SSDQuotaBytes <= 0 || sc.ssdBytes <= sc.cfg.SSDQuotaBytes {
		return
	}
	type diskChunk struct {
		path  string
		size  int64
		mtime time.Time
	}
	var all []diskChunk
	_ = filepath.Walk(sc.cfg.SSDDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(info.Name(), ".chk") {
			all = append(all, diskChunk{path: p, size: info.Size(), mtime: info.ModTime()})
		}
		return nil
	})
	sort.Slice(all, func(i, j int) bool { return all[i].mtime.Before(all[j].mtime) })

	target := sc.cfg.SSDQuotaBytes * 9 / 10 // evict down to 90% watermark
	for _, c := range all {
		if sc.ssdBytes <= target {
			break
		}
		if err := os.Remove(c.path); err == nil {
			sc.ssdBytes -= c.size
			if sc.ssdBytes < 0 {
				sc.ssdBytes = 0
			}
		}
	}
}

func (sc *SmartCache) recordAccessAndMaybePrefetch(entry storage.Entry, chunkIdx, unit int64, bulkPhoto bool) stream.Priority {
	sc.seekMu.Lock()
	readAhead := sc.cfg.ReadAheadBytes
	if readAhead <= 0 {
		sc.seekMu.Unlock()
		return stream.Foreground
	}
	photo := IsPhoto(entry)
	if sc.nextPhotoCancel != nil && (sc.photoID != entry.ID || bulkPhoto) {
		sc.stopPhotoLocked()
	}
	key := entry.ID + "|" + entry.ETag
	tr := sc.trackers[key]
	if tr == nil {
		tr = &seekTracker{lastChunk: chunkIdx}
		sc.trackers[key] = tr
	}
	diff := chunkIdx - tr.lastChunk
	tr.lastChunk = chunkIdx
	if diff < 0 || diff > 2 {
		if photo {
			sc.stopPhotoLocked()
		}
		// Every task in this sequential run shares a cancellation context.
		if tr.cancel != nil {
			tr.cancel()
			tr.ctx = nil
			tr.cancel = nil
		}
		sc.seekMu.Unlock()
		return stream.Seek
	}
	if diff == 0 && !bulkPhoto {
		sc.seekMu.Unlock()
		return stream.Foreground
	}
	if photo {
		if (entry.Size-1)/unit > chunkIdx {
			sc.queuePhotoLocked(entry, chunkIdx+1, stream.Prefetch)
		}
		sc.seekMu.Unlock()
		return stream.Foreground
	}
	if tr.ctx == nil {
		tr.ctx, tr.cancel = context.WithCancel(sc.root)
	}
	ctx := tr.ctx
	sc.seekMu.Unlock()

	ahead := max(int64(1), readAhead/unit)

	last := (entry.Size - 1) / unit
	for i := int64(1); i <= min(ahead, last-chunkIdx); i++ {
		select {
		case sc.prefetchCh <- prefetchTask{entry: entry, chunkIdx: chunkIdx + i, ctx: ctx, priority: stream.Prefetch}:
		default:
			return stream.Foreground
		}
	}
	return stream.Foreground
}

func (sc *SmartCache) prefetchWorker(stop <-chan struct{}) {
	defer sc.wg.Done()
	for {
		select {
		case <-sc.root.Done():
			return
		case <-stop:
			return
		case task := <-sc.prefetchCh:
			if task.ctx.Err() != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(task.ctx, 30*time.Second)
			_, _ = sc.getChunk(ctx, task.entry, task.chunkIdx, task.priority)
			cancel()
		}
	}
}
