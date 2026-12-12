package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type mockNode struct {
	entry Entry
	data  []byte
}

// MockProvider is an in-memory StorageProvider for deterministic unit and race testing.
// It can simulate transient read errors, truncation, rate limits, and network failures.
type MockProvider struct {
	mu           sync.RWMutex
	nodes        map[string]*mockNode
	readCalls    atomic.Int64
	failNextRead atomic.Int32
	truncateNext atomic.Bool
	rateLimit    atomic.Bool
	healthErr    error
}

// NewMockProvider creates a MockProvider with an empty root directory "/".
func NewMockProvider() *MockProvider {
	return &MockProvider{
		nodes: map[string]*mockNode{
			"/": {
				entry: Entry{
					ID:      "root",
					Name:    "/",
					Path:    "/",
					IsDir:   true,
					ModTime: time.Now(),
				},
			},
		},
	}
}

func (m *MockProvider) Name() string { return "mock" }

// PutFile seeds a file directly into the mock filesystem for testing.
func (m *MockProvider) PutFile(remotePath string, data []byte) Entry {
	remotePath = CleanRemotePath(remotePath)
	parent := path.Dir(remotePath)
	m.ensureDirLocked(parent)

	m.mu.Lock()
	defer m.mu.Unlock()
	sum := sha256.Sum256(data)
	etag := hex.EncodeToString(sum[:8])
	id := fmt.Sprintf("f-%d-%s", len(m.nodes)+1, etag)
	cp := make([]byte, len(data))
	copy(cp, data)

	e := Entry{
		ID:       id,
		Name:     path.Base(remotePath),
		Path:     remotePath,
		IsDir:    false,
		Size:     int64(len(cp)),
		ModTime:  time.Now(),
		MimeType: "application/octet-stream",
		ETag:     etag,
	}
	m.nodes[remotePath] = &mockNode{entry: e, data: cp}
	return e
}

func (m *MockProvider) ensureDirLocked(dirPath string) {
	dirPath = CleanRemotePath(dirPath)
	if dirPath == "/" {
		return
	}
	m.ensureDirLocked(path.Dir(dirPath))
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[dirPath]; !ok {
		m.nodes[dirPath] = &mockNode{
			entry: Entry{
				ID:      "d-" + dirPath,
				Name:    path.Base(dirPath),
				Path:    dirPath,
				IsDir:   true,
				ModTime: time.Now(),
			},
		}
	}
}

// ReadCalls returns total remote read invocations recorded by MockProvider.
func (m *MockProvider) ReadCalls() int64 { return m.readCalls.Load() }

// SetFailNextReads causes the next n read operations to fail with ErrTruncatedRead.
func (m *MockProvider) SetFailNextReads(n int32) { m.failNextRead.Store(n) }

// SetTruncateNext causes the next read operation to return half its expected bytes.
func (m *MockProvider) SetTruncateNext(v bool) { m.truncateNext.Store(v) }

// SetRateLimited toggles ErrRateLimited for read calls.
func (m *MockProvider) SetRateLimited(v bool) { m.rateLimit.Store(v) }

func (m *MockProvider) List(ctx context.Context, remotePath string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	remotePath = CleanRemotePath(remotePath)
	m.mu.RLock()
	defer m.mu.RUnlock()

	node, ok := m.nodes[remotePath]
	if !ok {
		return nil, ErrNotFound
	}
	if !node.entry.IsDir {
		return nil, fmt.Errorf("not a directory: %s", remotePath)
	}

	var out []Entry
	for p, n := range m.nodes {
		if p == "/" || p == remotePath {
			continue
		}
		if path.Dir(p) == remotePath {
			out = append(out, n.entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MockProvider) Stat(ctx context.Context, remotePath string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	remotePath = CleanRemotePath(remotePath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	node, ok := m.nodes[remotePath]
	if !ok {
		return Entry{}, ErrNotFound
	}
	return node.entry, nil
}

func (m *MockProvider) OpenRange(ctx context.Context, entry Entry, offset, length int64) (io.ReadCloser, error) {
	b, err := m.ReadRangeExact(ctx, entry, offset, length)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *MockProvider) ReadRangeExact(ctx context.Context, entry Entry, offset, length int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.readCalls.Add(1)

	if m.rateLimit.Load() {
		return nil, ErrRateLimited
	}
	if n := m.failNextRead.Load(); n > 0 {
		m.failNextRead.Add(-1)
		return nil, ErrTruncatedRead
	}

	m.mu.RLock()
	node, ok := m.nodes[CleanRemotePath(entry.Path)]
	if !ok {
		m.mu.RUnlock()
		return nil, ErrNotFound
	}
	if offset < 0 || offset > int64(len(node.data)) {
		m.mu.RUnlock()
		return nil, ErrInvalidRange
	}
	end := offset + length
	if end > int64(len(node.data)) {
		end = int64(len(node.data))
	}
	out := make([]byte, end-offset)
	copy(out, node.data[offset:end])
	m.mu.RUnlock()

	if m.truncateNext.Swap(false) && len(out) > 1 {
		return out[:len(out)/2], ErrTruncatedRead
	}
	return out, nil
}

func (m *MockProvider) Upload(ctx context.Context, req UploadRequest) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	data, err := os.ReadFile(req.LocalPath)
	if err != nil {
		return Entry{}, err
	}
	name := req.Filename
	if name == "" {
		name = path.Base(req.LocalPath)
	}
	target := CleanRemotePath(path.Join(req.RemoteDir, name))
	e := m.PutFile(target, data)
	if req.OnProgress != nil {
		req.OnProgress(e.Size, e.Size)
	}
	return e, nil
}

func (m *MockProvider) Mkdir(ctx context.Context, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.ensureDirLocked(remotePath)
	return nil
}

func (m *MockProvider) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	oldPath = CleanRemotePath(oldPath)
	newPath = CleanRemotePath(newPath)
	m.mu.Lock()
	defer m.mu.Unlock()
	node, ok := m.nodes[oldPath]
	if !ok {
		return ErrNotFound
	}
	delete(m.nodes, oldPath)
	node.entry.Path = newPath
	node.entry.Name = path.Base(newPath)
	m.nodes[newPath] = node
	return nil
}

func (m *MockProvider) Delete(ctx context.Context, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	remotePath = CleanRemotePath(remotePath)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[remotePath]; !ok {
		return ErrNotFound
	}
	delete(m.nodes, remotePath)
	return nil
}

func (m *MockProvider) Health(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.healthErr
}
