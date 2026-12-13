package vfs

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/winfsp/cgofuse/fuse"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/writeback"
)

const (
	fsBlockSize = 4096
	opTimeout   = 30 * time.Second
)

type openHandle struct {
	entry              storage.Entry
	writer, appendMode bool
	photoPrefix        atomic.Int64
}

// PhotoFS exposes a StorageProvider + SmartCache as a WinFsp/FUSE virtual filesystem.
// Writes are enabled only with an explicit journal.
type PhotoFS struct {
	fuse.FileSystemBase
	provider storage.Provider
	store    *writeback.Store
	writable bool
	cache    *cache.SmartCache

	mu      sync.RWMutex
	handles map[uint64]*openHandle
	nextFH  atomic.Uint64
	album   photoAlbum
}

// MountConfig uses the metadata already supplied by Readdir and bounds the
// Windows dispatcher pool independently of the number of logical CPUs.
func (fs *PhotoFS) MountConfig() (*fuse.FileSystemHost, []string) {
	var ops fuse.FileSystemInterface = fs
	if name := os.Getenv("PHOTODRIVE_TIMINGS"); name != "" {
		if f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600); err == nil {
			observed := &observedFS{PhotoFS: fs}
			ops = observed
			go observed.sample(f)
		}
	}
	host := fuse.NewFileSystemHost(ops)
	host.SetCapReaddirPlus(true)
	opts := []string{"-o", "volname=PhotoDrive", "-o", "FileSystemName=PhotoDrive"}
	if fs.writable {
		return host, append(opts, "-o", "uid=-1,gid=-1")
	}
	return host, append(opts, "-o", "ro", "-o", "ThreadCount=4", "-o", "FileInfoTimeout=-1", "-o", "DirInfoTimeout=3000")
}

// NewPhotoFS creates a new PhotoFS virtual filesystem backed by provider and cache.
func NewPhotoFS(provider storage.Provider, smartCache *cache.SmartCache) *PhotoFS {
	return &PhotoFS{
		provider: provider,
		cache:    smartCache,
		handles:  make(map[uint64]*openHandle),
	}
}

func NewLocalFS(store *writeback.Store, sc *cache.SmartCache, writable bool) *PhotoFS {
	fs := NewPhotoFS(store, sc)
	fs.store = store
	fs.writable = writable
	return fs
}
func (fs *PhotoFS) fill(e storage.Entry, st *fuse.Stat_t) {
	fillStatFromEntry(e, st)
	if fs.writable && st != nil {
		st.Mode |= 0200
	}
}
func (fs *PhotoFS) local(e storage.Entry) bool {
	return fs.store != nil && strings.HasPrefix(e.ID, "data-")
}
func fillStatFromEntry(entry storage.Entry, stat *fuse.Stat_t) {
	if stat == nil {
		return
	}
	ts := fuse.NewTimespec(entry.ModTime)
	if entry.ModTime.IsZero() {
		ts = fuse.Now()
	}
	stat.Atim = ts
	stat.Mtim = ts
	stat.Ctim = ts
	stat.Birthtim = ts
	stat.Blksize = fsBlockSize

	if entry.IsDir {
		stat.Mode = fuse.S_IFDIR | 0555
		stat.Nlink = 2
		stat.Size = 0
		return
	}
	stat.Mode = fuse.S_IFREG | 0444
	stat.Nlink = 1
	stat.Size = entry.Size
	stat.Blocks = (entry.Size + 511) / 512
}

func mapStorageErr(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, storage.ErrConflict):
		return -fuse.EEXIST
	case errors.Is(err, storage.ErrIsDir):
		return -fuse.EISDIR
	case errors.Is(err, storage.ErrBusy):
		return -fuse.EBUSY
	case errors.Is(err, storage.ErrUnsupported):
		return -fuse.EROFS
	case errors.Is(err, storage.ErrNotFound):
		return -fuse.ENOENT
	case errors.Is(err, storage.ErrUnauthorized):
		return -fuse.EACCES
	case errors.Is(err, storage.ErrInvalidRange):
		return -fuse.EINVAL
	default:
		return -fuse.EIO
	}
}

func isWindowsNoisePath(p string) bool {
	base := strings.ToLower(path.Base(p))
	switch base {
	case "desktop.ini", "autorun.inf", "thumbs.db", ".ds_store", "system volume information", "$recycle.bin":
		return true
	}
	return strings.HasPrefix(base, "._")
}

// Statfs reports virtual filesystem capacity metrics to Windows Explorer.
func (fs *PhotoFS) Statfs(p string, stat *fuse.Statfs_t) int {
	const totalBlocks uint64 = 1024 * 1024 * 256 // 1 TB virtual capacity display (4KB blocks)
	stat.Bsize = fsBlockSize
	stat.Frsize = fsBlockSize
	stat.Blocks = totalBlocks
	stat.Bfree = totalBlocks / 2
	stat.Bavail = totalBlocks / 2
	stat.Namemax = 255
	return 0
}

// Getattr returns file or directory metadata for p.
func (fs *PhotoFS) Getattr(p string, stat *fuse.Stat_t, fh uint64) int {
	if fh != ^uint64(0) {
		fs.mu.RLock()
		h, ok := fs.handles[fh]
		fs.mu.RUnlock()
		if ok {
			e := h.entry
			if fs.local(e) {
				var err error
				e, err = fs.store.Info(e.ID)
				if err != nil {
					return mapStorageErr(err)
				}
			}
			fs.fill(e, stat)
			return 0
		}
	}

	p = storage.CleanRemotePath(p)
	if p == "/" {
		fs.fill(storage.Entry{Path: "/", Name: "/", IsDir: true, ModTime: time.Now()}, stat)
		return 0
	}
	if isWindowsNoisePath(p) {
		return -fuse.ENOENT
	}

	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	entry, err := fs.provider.Stat(ctx, p)
	if err != nil {
		return mapStorageErr(err)
	}
	fs.fill(entry, stat)
	return 0
}

// Opendir validates that p is a directory.
func (fs *PhotoFS) Opendir(p string) (int, uint64) {
	p = storage.CleanRemotePath(p)
	if p != "/" {
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		entry, err := fs.provider.Stat(ctx, p)
		if err != nil {
			return mapStorageErr(err), ^uint64(0)
		}
		if !entry.IsDir {
			return -fuse.ENOTDIR, ^uint64(0)
		}
	}
	fh := fs.nextFH.Add(1)
	return 0, fh
}

// Releasedir closes an open directory handle.
func (fs *PhotoFS) Releasedir(p string, fh uint64) int {
	return 0
}

// Readdir populates directory entries for p.
func (fs *PhotoFS) Readdir(p string, fill func(name string, stat *fuse.Stat_t, ofst int64) bool, ofst int64, fh uint64) int {
	p = storage.CleanRemotePath(p)
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()

	entries, err := fs.provider.List(ctx, p)
	if err != nil {
		return mapStorageErr(err)
	}
	fs.album.remember(entries, fs.local)

	fill(".", nil, 0)
	fill("..", nil, 0)

	for _, e := range entries {
		var st fuse.Stat_t
		fs.fill(e, &st)
		if !fill(e.Name, &st, 0) {
			break
		}
	}
	return 0
}

// Open opens an existing file for access and returns a file handle.
func (fs *PhotoFS) Open(p string, flags int) (int, uint64) {
	if flags&(fuse.O_WRONLY|fuse.O_RDWR|fuse.O_APPEND|fuse.O_TRUNC) != 0 {
		return fs.stage(p, flags, false)
	}
	p = storage.CleanRemotePath(p)
	if isWindowsNoisePath(p) {
		return -fuse.ENOENT, ^uint64(0)
	}

	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	entry, err := fs.provider.Stat(ctx, p)
	if err != nil {
		return mapStorageErr(err), ^uint64(0)
	}
	if entry.IsDir {
		return -fuse.EISDIR, ^uint64(0)
	}

	fh := fs.nextFH.Add(1)
	fs.mu.Lock()
	fs.handles[fh] = &openHandle{entry: entry}
	fs.mu.Unlock()
	return 0, fh
}

// Read reads len(buff) bytes starting at ofst via SmartCache.
func (fs *PhotoFS) Read(p string, buff []byte, ofst int64, fh uint64) int {
	var entry storage.Entry
	fs.mu.RLock()
	h, ok := fs.handles[fh]
	fs.mu.RUnlock()
	if ok {
		entry = h.entry
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		e, err := fs.provider.Stat(ctx, storage.CleanRemotePath(p))
		cancel()
		if err != nil {
			return mapStorageErr(err)
		}
		entry = e
	}

	if ofst < 0 {
		return -fuse.EINVAL
	}
	if fs.local(entry) {
		n, err := fs.store.Read(entry.ID, buff, ofst)
		if err != nil && n == 0 {
			return mapStorageErr(err)
		}
		return n
	}
	if ofst >= entry.Size || len(buff) == 0 {
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	n, err := fs.cache.ReadAt(ctx, entry, buff, ofst)
	if err != nil && n == 0 {
		return mapStorageErr(err)
	}
	if ok && cache.IsPhoto(entry) && n > 0 {
		// Ignore thumbnail/header probes and random reads. Only speculate once
		// the viewer has finished reading an image in order.
		end := ofst + int64(n)
		target := entry.Size
		if ofst < target && h.photoPrefix.CompareAndSwap(ofst, end) && end >= target {
			fs.album.advance(entry, fs.cache)
		}
	}
	return n
}

// Release frees an open file handle.
func (fs *PhotoFS) Release(p string, fh uint64) int {
	fs.mu.Lock()
	h := fs.handles[fh]
	delete(fs.handles, fh)
	fs.mu.Unlock()
	if h != nil && h.writer {
		return mapStorageErr(fs.store.Release(h.entry.ID))
	}
	return 0
}

func (fs *PhotoFS) stage(p string, flags int, create bool) (int, uint64) {
	if !fs.writable || isWindowsNoisePath(p) {
		return -fuse.EROFS, ^uint64(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	e, err := fs.store.Stage(ctx, storage.CleanRemotePath(p), create, flags&fuse.O_TRUNC != 0)
	if err != nil {
		return mapStorageErr(err), ^uint64(0)
	}
	fh := fs.nextFH.Add(1)
	fs.mu.Lock()
	fs.handles[fh] = &openHandle{entry: e, writer: true, appendMode: flags&fuse.O_APPEND != 0}
	fs.mu.Unlock()
	return 0, fh
}
func (fs *PhotoFS) Create(p string, flags int, _ uint32) (int, uint64) {
	return fs.stage(p, flags, true)
}
func (fs *PhotoFS) writer(fh uint64) *openHandle {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	h := fs.handles[fh]
	if h == nil || !h.writer {
		return nil
	}
	return h
}
func (fs *PhotoFS) Write(_ string, b []byte, off int64, fh uint64) int {
	h := fs.writer(fh)
	if h == nil {
		return -fuse.EROFS
	}
	if off < 0 {
		return -fuse.EINVAL
	}
	n, err := fs.store.Write(h.entry.ID, b, off, h.appendMode)
	if err != nil {
		return mapStorageErr(err)
	}
	return n
}
func (fs *PhotoFS) Truncate(p string, size int64, fh uint64) int {
	if !fs.writable {
		return -fuse.EROFS
	}
	if size < 0 {
		return -fuse.EINVAL
	}
	if fh == ^uint64(0) {
		rc, id := fs.stage(p, fuse.O_RDWR, false)
		if rc != 0 {
			return rc
		}
		rc = fs.Truncate(p, size, id)
		rel := fs.Release(p, id)
		if rc != 0 {
			return rc
		}
		return rel
	}
	h := fs.writer(fh)
	if h == nil {
		return -fuse.EROFS
	}
	return mapStorageErr(fs.store.Truncate(h.entry.ID, size))
}
func (fs *PhotoFS) Flush(_ string, fh uint64) int {
	if h := fs.writer(fh); h != nil {
		return mapStorageErr(fs.store.Flush(h.entry.ID))
	}
	return 0
}
func (fs *PhotoFS) Fsync(p string, _ bool, fh uint64) int { return fs.Flush(p, fh) }
func (fs *PhotoFS) Rename(from, to string) int {
	if !fs.writable || isWindowsNoisePath(to) {
		return -fuse.EROFS
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return mapStorageErr(fs.store.Rename(ctx, storage.CleanRemotePath(from), storage.CleanRemotePath(to)))
}
func (fs *PhotoFS) Mkdir(p string, _ uint32) int {
	p = storage.CleanRemotePath(p)
	if !fs.writable || isWindowsNoisePath(p) {
		return -fuse.EROFS
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	if _, err := fs.provider.Stat(ctx, p); err == nil {
		return -fuse.EEXIST
	} else if !errors.Is(err, storage.ErrNotFound) {
		return mapStorageErr(err)
	}
	return mapStorageErr(fs.provider.Mkdir(ctx, p))
}
func (fs *PhotoFS) Unlink(p string) int {
	p = storage.CleanRemotePath(p)
	if !fs.writable || isWindowsNoisePath(p) {
		return -fuse.EROFS
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return mapStorageErr(fs.store.Delete(ctx, p))
}
func (fs *PhotoFS) Rmdir(string) int                    { return -fuse.EROFS }
func (fs *PhotoFS) Chmod(string, uint32) int            { return -fuse.EROFS }
func (fs *PhotoFS) Utimens(string, []fuse.Timespec) int { return -fuse.EROFS }
