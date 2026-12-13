package storage

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

// Sentinel errors returned by StorageProvider implementations.
var (
	ErrNotFound      = errors.New("storage: not found")
	ErrUnauthorized  = errors.New("storage: unauthorized")
	ErrRateLimited   = errors.New("storage: rate limited")
	ErrBackendBusy   = errors.New("storage: backend temporarily unavailable")
	ErrInvalidRange  = errors.New("storage: invalid range")
	ErrTruncatedRead = errors.New("storage: truncated read")
	ErrUnsupported   = errors.New("storage: operation unsupported")
	ErrConflict      = errors.New("storage: already exists or conflict")
	ErrIsDir         = errors.New("storage: is a directory")
	ErrBusy          = errors.New("storage: file in use")
	ErrZeroByteFile  = errors.New("storage: zero byte file")
)

// Entry describes a file or directory on a remote StorageProvider.
type Entry struct {
	ID       string
	Name     string
	Path     string // POSIX path, e.g. "/share/video.mp4"
	IsDir    bool
	Size     int64
	ModTime  time.Time
	MimeType string
	ETag     string
}

// UploadRequest describes an upload operation to a StorageProvider.
type UploadRequest struct {
	LocalPath   string
	RemoteDir   string
	Filename    string
	Overwrite   bool
	SessionID   string
	SaveSession func(string) error
	OnProgress  func(uploaded, total int64)
}

// Provider abstracts remote cloud backends (TeleCloud, S3, WebDAV, Google Drive, NAS).
type Provider interface {
	Name() string
	List(ctx context.Context, remotePath string) ([]Entry, error)
	Stat(ctx context.Context, remotePath string) (Entry, error)
	OpenRange(ctx context.Context, entry Entry, offset, length int64) (io.ReadCloser, error)
	ReadRangeExact(ctx context.Context, entry Entry, offset, length int64) ([]byte, error)
	Upload(ctx context.Context, req UploadRequest) (Entry, error)
	Mkdir(ctx context.Context, remotePath string) error
	Rename(ctx context.Context, oldPath, newPath string) error
	Delete(ctx context.Context, remotePath string) error
	Health(ctx context.Context) error
}

// CleanRemotePath normalizes any path into a POSIX absolute path (e.g. "/a/b").
func CleanRemotePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "" {
		return "/"
	}
	return cleaned
}
