package cache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
)

const (
	photoPage          int64 = 1 << 20 // TeleCloud's verified network block
	photoReadThreshold       = 128 << 10
)

func IsPhoto(e storage.Entry) bool {
	if e.IsDir || e.Size <= 0 {
		return false
	}
	switch strings.ToLower(filepath.Ext(e.Name)) {
	case ".jpg", ".jpeg", ".jpe", ".png", ".webp", ".heic", ".heif", ".avif", ".gif", ".bmp", ".tif", ".tiff", ".nef", ".cr2", ".cr3", ".arw", ".dng", ".raf", ".rw2", ".orf":
		return true
	}
	return strings.HasPrefix(e.MimeType, "image/")
}

func (sc *SmartCache) chunkSize(e storage.Entry) int64 {
	if sc.cfg.ChunkSize > photoPage && e.Size > photoPage && IsPhoto(e) {
		return photoPage
	}
	return sc.cfg.ChunkSize
}

// Reuse an existing larger SSD chunk without copying it into the new namespace.
func (sc *SmartCache) legacyPhotoPage(name string, size, offset, length int64) []byte {
	unit := sc.cfg.ChunkSize
	idx := offset / unit
	if offset%unit+length > unit {
		return nil
	}
	f, err := os.Open(filepath.Join(filepath.Dir(name), fmt.Sprintf("%08d.chk", idx)))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != min(unit, size-idx*unit) {
		return nil
	}
	data := make([]byte, length)
	if _, err := f.ReadAt(data, offset%unit); err != nil {
		return nil
	}
	return data
}

const photoIdle = 300 * time.Millisecond

// One active read and at most one queued hint across the entire album.
// All changes to the prediction and channel replacement run under seekMu.
func (sc *SmartCache) stopPhotoLocked() {
	if sc.nextPhotoCancel != nil {
		sc.nextPhotoCancel()
		sc.nextPhotoCancel = nil
	}
	sc.photoID = ""
}

func (sc *SmartCache) queuePhotoLocked(e storage.Entry, idx int64, priority stream.Priority) {
	if e.ID != sc.photoID || sc.nextPhotoCancel == nil {
		sc.stopPhotoLocked()
		sc.photoID = e.ID
		sc.photoCtx, sc.nextPhotoCancel = context.WithCancel(sc.root)
	}
	select {
	case <-sc.photoCh:
	default:
	}
	sc.photoCh <- prefetchTask{ctx: sc.photoCtx, entry: e, chunkIdx: idx, priority: priority}
}

// WarmPhoto requests only the first page after navigation has paused.
func (sc *SmartCache) WarmPhoto(next storage.Entry) {
	sc.seekMu.Lock()
	defer sc.seekMu.Unlock()
	sc.stopPhotoLocked()
	if !IsPhoto(next) || sc.cfg.ReadAheadBytes <= 0 || sc.root.Err() != nil {
		return
	}
	sc.queuePhotoLocked(next, 0, stream.Thumbnail)
}

func (sc *SmartCache) photoWorker() {
	defer sc.wg.Done()
	for {
		select {
		case <-sc.root.Done():
			return
		case task := <-sc.photoCh:
			if task.ctx.Err() != nil {
				continue
			}
			if task.priority == stream.Thumbnail {
				timer := time.NewTimer(photoIdle)
				select {
				case <-task.ctx.Done():
					timer.Stop()
					continue
				case <-timer.C:
				}
			}
			// A slow speculative request must not keep a foreground reader waiting.
			ctx, cancel := context.WithTimeout(task.ctx, 2*time.Second)
			_, _ = sc.getChunk(ctx, task.entry, task.chunkIdx, task.priority)
			cancel()
		}
	}
}
