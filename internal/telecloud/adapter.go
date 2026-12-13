package telecloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
)

const (
	remoteSubBlockSize int64 = 1 << 20 // 1 MiB matches TeleCloud tgFileReader block size
	maxReadAttempts          = 4
	dirCacheTTL              = 5 * time.Second
)

// Config configures a TeleCloudProvider instance.
type Config struct {
	BaseURL      string
	Username     string
	Password     string
	DirCacheTTL  time.Duration
	SubBlockSize int64
}

type dirCacheEntry struct {
	byName    map[string]int
	items     []storage.Entry
	expiresAt time.Time
}

type dirLoad struct {
	done chan struct{}
	dir  dirCacheEntry
	err  error
}

// Provider implements storage.Provider for TeleCloud servers.
type Provider struct {
	cfg      Config
	http     *http.Client
	jar      *cookiejar.Jar
	authMu   sync.Mutex
	lastAuth time.Time

	mkdirMu  sync.Mutex
	dirMu    sync.Mutex
	dirCache map[string]dirCacheEntry
	loading  map[string]*dirLoad
}

// NewProvider initializes a TeleCloud storage provider.
func NewProvider(cfg Config) (*Provider, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		return nil, errors.New("telecloud: BaseURL is required")
	}
	if cfg.DirCacheTTL <= 0 {
		cfg.DirCacheTTL = dirCacheTTL
	}
	if cfg.SubBlockSize <= 0 {
		cfg.SubBlockSize = remoteSubBlockSize
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
	}
	return &Provider{
		cfg:      cfg,
		jar:      jar,
		dirCache: make(map[string]dirCacheEntry),
		loading:  make(map[string]*dirLoad),
		http: &http.Client{
			Jar:       jar,
			Transport: transport,
			Timeout:   90 * time.Second,
		},
	}, nil
}

func (p *Provider) Name() string { return "telecloud" }

func (p *Provider) csrfToken() string {
	u, err := url.Parse(p.cfg.BaseURL)
	if err != nil {
		return ""
	}
	for _, ck := range p.jar.Cookies(u) {
		if ck.Name == "csrf_token" {
			return ck.Value
		}
	}
	return ""
}

// Login authenticates against TeleCloud and stores session cookies.
func (p *Provider) Login(ctx context.Context) error {
	p.authMu.Lock()
	defer p.authMu.Unlock()
	return p.loginLocked(ctx)
}

func (p *Provider) loginLocked(ctx context.Context) error {
	if p.cfg.Username == "" || p.cfg.Password == "" {
		return fmt.Errorf("%w: missing credentials", storage.ErrUnauthorized)
	}
	// Guard against hammering /login and triggering the 5-attempt IP lockout.
	if !p.lastAuth.IsZero() && time.Since(p.lastAuth) < 2*time.Second {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.BaseURL+"/login", nil)
	if err != nil {
		return err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("username", p.cfg.Username)
	_ = mw.WriteField("password", p.cfg.Password)
	_ = mw.Close()

	loginReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/login", &body)
	if err != nil {
		return err
	}
	loginReq.Header.Set("Content-Type", mw.FormDataContentType())
	if tok := p.csrfToken(); tok != "" {
		loginReq.Header.Set("X-CSRF-Token", tok)
	}

	loginResp, err := p.http.Do(loginReq)
	if err != nil {
		return err
	}
	defer loginResp.Body.Close()
	_, _ = io.Copy(io.Discard, loginResp.Body)

	if loginResp.StatusCode == http.StatusTooManyRequests {
		return storage.ErrRateLimited
	}
	if loginResp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: HTTP %d", storage.ErrUnauthorized, loginResp.StatusCode)
	}
	p.lastAuth = time.Now()
	return nil
}

func (p *Provider) doAuthRequest(ctx context.Context, build func() (*http.Request, error)) (*http.Response, error) {
	req, err := build()
	if err != nil {
		return nil, err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if err := p.Login(ctx); err != nil {
			return nil, err
		}
		req2, err := build()
		if err != nil {
			return nil, err
		}
		return p.http.Do(req2)
	}
	return resp, nil
}

type apiFileItem struct {
	ID        int64     `json:"id"`
	Filename  string    `json:"filename"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	MimeType  *string   `json:"mime_type"`
	IsFolder  bool      `json:"is_folder"`
	CreatedAt time.Time `json:"created_at"`
}

// List returns directory entries for remotePath, using a short TTL cache.
func (p *Provider) List(ctx context.Context, remotePath string) ([]storage.Entry, error) {
	dir, err := p.directory(ctx, remotePath)
	if err != nil {
		return nil, err
	}
	out := make([]storage.Entry, len(dir.items))
	copy(out, dir.items)
	return out, nil
}

// directory returns an immutable snapshot. Windows may stat every file in an
// album; avoid copying and scanning the entire directory on every lookup.
func (p *Provider) directory(ctx context.Context, remotePath string) (dirCacheEntry, error) {
	remotePath = storage.CleanRemotePath(remotePath)
	for {
		p.dirMu.Lock()
		if cached, ok := p.dirCache[remotePath]; ok && time.Now().Before(cached.expiresAt) {
			p.dirMu.Unlock()
			return cached, nil
		}
		// Explorer and Photos often request the same folder simultaneously.
		if load := p.loading[remotePath]; load != nil {
			p.dirMu.Unlock()
			select {
			case <-ctx.Done():
				return dirCacheEntry{}, ctx.Err()
			case <-load.done:
				if ctx.Err() == nil && (errors.Is(load.err, context.Canceled) || errors.Is(load.err, context.DeadlineExceeded)) {
					continue
				}
				return load.dir, load.err
			}
		}
		load := &dirLoad{done: make(chan struct{})}
		p.loading[remotePath] = load
		p.dirMu.Unlock()
		load.dir, load.err = p.fetchDirectory(ctx, remotePath)
		p.dirMu.Lock()
		// An invalidation during this request must not restore stale data.
		if p.loading[remotePath] == load {
			delete(p.loading, remotePath)
			if load.err == nil {
				p.dirCache[remotePath] = load.dir
			}
		}
		close(load.done)
		p.dirMu.Unlock()
		return load.dir, load.err
	}
}

func (p *Provider) fetchDirectory(ctx context.Context, remotePath string) (dirCacheEntry, error) {
	u := fmt.Sprintf("%s/api/files?path=%s", p.cfg.BaseURL, url.QueryEscape(remotePath))
	resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	})
	if err != nil {
		return dirCacheEntry{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return dirCacheEntry{}, storage.ErrNotFound
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return dirCacheEntry{}, storage.ErrRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return dirCacheEntry{}, fmt.Errorf("telecloud list %s failed: HTTP %d", remotePath, resp.StatusCode)
	}

	var parsed struct {
		Files []apiFileItem `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return dirCacheEntry{}, err
	}

	entries := make([]storage.Entry, 0, len(parsed.Files))
	for _, f := range parsed.Files {
		mimeStr := "application/octet-stream"
		if f.MimeType != nil && *f.MimeType != "" {
			mimeStr = *f.MimeType
		}
		fullPath := storage.CleanRemotePath(path.Join(remotePath, f.Filename))
		entries = append(entries, storage.Entry{
			ID:       strconv.FormatInt(f.ID, 10),
			Name:     f.Filename,
			Path:     fullPath,
			IsDir:    f.IsFolder,
			Size:     f.Size,
			ModTime:  f.CreatedAt,
			MimeType: mimeStr,
			ETag:     fmt.Sprintf("%d-%d-%d", f.ID, f.Size, f.CreatedAt.UnixNano()),
		})
	}

	byName := make(map[string]int, len(entries))
	for i, e := range entries {
		if _, exists := byName[e.Name]; !exists {
			byName[e.Name] = i
		}
	}
	return dirCacheEntry{items: entries, byName: byName, expiresAt: time.Now().Add(p.cfg.DirCacheTTL)}, nil
}

// InvalidateDir clears cached listings for dirPath (or all if empty).
func (p *Provider) InvalidateDir(dirPath string) {
	p.dirMu.Lock()
	defer p.dirMu.Unlock()
	if dirPath == "" {
		p.dirCache = make(map[string]dirCacheEntry)
		clear(p.loading)
		return
	}
	delete(p.loading, storage.CleanRemotePath(dirPath))
	delete(p.dirCache, storage.CleanRemotePath(dirPath))
}

// Stat resolves metadata for remotePath via parent directory lookup.
func (p *Provider) Stat(ctx context.Context, remotePath string) (storage.Entry, error) {
	remotePath = storage.CleanRemotePath(remotePath)
	if remotePath == "/" {
		return storage.Entry{
			ID:    "0",
			Name:  "/",
			Path:  "/",
			IsDir: true,
		}, nil
	}
	parent := path.Dir(remotePath)
	base := path.Base(remotePath)
	dir, err := p.directory(ctx, parent)
	if err != nil {
		return storage.Entry{}, err
	}
	if i, ok := dir.byName[base]; ok {
		return dir.items[i], nil
	}
	return storage.Entry{}, storage.ErrNotFound
}

// OpenRange returns an io.ReadCloser streaming [offset, offset+length) in verified sub-blocks.
func (p *Provider) OpenRange(ctx context.Context, entry storage.Entry, offset, length int64) (io.ReadCloser, error) {
	b, err := p.ReadRangeExact(ctx, entry, offset, length)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// ReadRangeExact reads [offset, offset+length) using 1 MB sub-blocks with retry and exact-length checks
// so backend mid-stream EOF/HTTP2 errors do not corrupt cached chunks or crash callers.
func (p *Provider) ReadRangeExact(ctx context.Context, entry storage.Entry, offset, length int64) ([]byte, error) {
	if offset < 0 || length < 0 {
		return nil, storage.ErrInvalidRange
	}
	if entry.IsDir {
		return nil, errors.New("telecloud: cannot read directory")
	}
	if entry.Size == 0 || offset >= entry.Size || length == 0 {
		return []byte{}, nil
	}
	if offset+length > entry.Size {
		length = entry.Size - offset
	}

	out := make([]byte, 0, length)
	remaining := length
	curr := offset

	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		want := p.cfg.SubBlockSize
		if remaining < want {
			want = remaining
		}
		chunk, err := p.fetchSubRangeWithRetry(ctx, entry, curr, want)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		curr += int64(len(chunk))
		remaining -= int64(len(chunk))
	}
	return out, nil
}

func (p *Provider) fetchSubRangeWithRetry(ctx context.Context, entry storage.Entry, offset, length int64) ([]byte, error) {
	downloadURL := fmt.Sprintf("%s/download/%s", p.cfg.BaseURL, url.PathEscape(entry.ID))
	end := offset + length - 1
	rangeHeader := fmt.Sprintf("bytes=%d-%d", offset, end)

	var lastErr error
	attempts := maxReadAttempts
	if stream.IsInteractiveRead(ctx) {
		attempts = 2
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Range", rangeHeader)
			return req, nil
		})
		if err != nil {
			lastErr = err
		} else {
			if resp.StatusCode == http.StatusTooManyRequests {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				lastErr = storage.ErrRateLimited
			} else if resp.StatusCode == http.StatusNotFound {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				return nil, storage.ErrNotFound
			} else if resp.StatusCode == http.StatusPartialContent {
				cr := resp.Header.Get("Content-Range")
				gotStart, gotEnd, gotTotal, ok := parseContentRange(cr)
				if !ok || gotStart != offset || gotEnd != end || (gotTotal >= 0 && entry.Size > 0 && gotTotal != entry.Size) {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					return nil, fmt.Errorf("telecloud invalid Content-Range %q (want bytes %d-%d/%d)", cr, offset, end, entry.Size)
				}
				if resp.ContentLength >= 0 && resp.ContentLength != length {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					lastErr = fmt.Errorf("%w: Content-Length %d want %d", storage.ErrTruncatedRead, resp.ContentLength, length)
				} else {
					data, readErr := io.ReadAll(io.LimitReader(resp.Body, length+1))
					resp.Body.Close()
					if readErr != nil {
						lastErr = readErr
					} else if int64(len(data)) != length {
						lastErr = fmt.Errorf("%w: got %d want %d", storage.ErrTruncatedRead, len(data), length)
					} else {
						return data, nil
					}
				}
			} else if resp.StatusCode == http.StatusOK {
				data, readErr := io.ReadAll(io.LimitReader(resp.Body, offset+length+1))
				resp.Body.Close()
				if readErr != nil {
					lastErr = readErr
				} else if int64(len(data)) < offset+length {
					lastErr = fmt.Errorf("%w: got %d bytes", storage.ErrTruncatedRead, len(data))
				} else {
					return data[offset : offset+length], nil
				}
			} else {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode >= 500 {
					lastErr = fmt.Errorf("%w: HTTP %d", storage.ErrBackendBusy, resp.StatusCode)
				} else {
					lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
				}
			}
		}

		if errors.Is(lastErr, storage.ErrRateLimited) || errors.Is(lastErr, storage.ErrBackendBusy) ||
			strings.Contains(lastErr.Error(), "INTERNAL_ERROR") {
			stream.ReportPressure(ctx)
		}
		if attempt < attempts {
			wait := time.Duration(attempt*attempt) * 250 * time.Millisecond
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			}
		}
	}
	return nil, fmt.Errorf("telecloud read failed at offset %d len %d: %w", offset, length, lastErr)
}

// parseContentRange parses "bytes <start>-<end>/<total|*>".
func parseContentRange(header string) (start, end, total int64, ok bool) {
	if !strings.HasPrefix(header, "bytes ") {
		return 0, 0, 0, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, "bytes "))
	slash := strings.IndexByte(spec, '/')
	if slash <= 0 {
		return 0, 0, 0, false
	}
	rangePart := spec[:slash]
	totalPart := spec[slash+1:]
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(rangePart[:dash], 10, 64)
	e, err2 := strconv.ParseInt(rangePart[dash+1:], 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, 0, false
	}
	if totalPart == "*" {
		return s, e, -1, true
	}
	tot, err3 := strconv.ParseInt(totalPart, 10, 64)
	if err3 != nil || tot <= e {
		return 0, 0, 0, false
	}
	return s, e, tot, true
}

// Mkdir creates each missing segment along remotePath.
func (p *Provider) Mkdir(ctx context.Context, remotePath string) error {
	remotePath = storage.CleanRemotePath(remotePath)
	if remotePath == "/" {
		return nil
	}
	// TeleCloud auto-renames duplicate folders. Serialize local creators and
	// double-check a cache miss before issuing a non-idempotent POST.
	p.mkdirMu.Lock()
	defer p.mkdirMu.Unlock()
	var missing []string
	for dir := remotePath; dir != "/"; dir = path.Dir(dir) {
		entry, err := p.Stat(ctx, dir)
		if errors.Is(err, storage.ErrNotFound) {
			p.InvalidateDir(path.Dir(dir))
			entry, err = p.Stat(ctx, dir)
		}
		if errors.Is(err, storage.ErrNotFound) {
			missing = append(missing, dir)
			continue
		}
		if err != nil {
			return err
		}
		if !entry.IsDir {
			return storage.ErrConflict
		}
		break
	}
	for i := len(missing) - 1; i >= 0; i-- {
		curr, seg := path.Dir(missing[i]), path.Base(missing[i])
		resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			_ = mw.WriteField("name", seg)
			_ = mw.WriteField("path", curr)
			_ = mw.Close()

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/api/folders", &body)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", mw.FormDataContentType())
			if tok := p.csrfToken(); tok != "" {
				req.Header.Set("X-CSRF-Token", tok)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		p.InvalidateDir(curr)
		switch resp.StatusCode {
		case http.StatusOK, http.StatusCreated:
		case http.StatusUnauthorized, http.StatusForbidden:
			return storage.ErrUnauthorized
		case http.StatusConflict:
			return storage.ErrConflict
		case http.StatusTooManyRequests:
			return storage.ErrRateLimited
		default:
			return fmt.Errorf("create folder failed: HTTP %d", resp.StatusCode)
		}
		if entry, err := p.Stat(ctx, missing[i]); err != nil {
			return err
		} else if !entry.IsDir {
			return storage.ErrConflict
		}
	}
	return nil
}

// Rename moves or renames an entry on TeleCloud.
func (p *Provider) Rename(ctx context.Context, oldPath, newPath string) error {
	oldPath = storage.CleanRemotePath(oldPath)
	newPath = storage.CleanRemotePath(newPath)
	if oldPath == newPath {
		return nil
	}
	entry, err := p.Stat(ctx, oldPath)
	if err != nil {
		return err
	}
	oldDir, oldName := path.Dir(oldPath), path.Base(oldPath)
	newDir, newName := path.Dir(newPath), path.Base(newPath)

	if oldDir != newDir {
		idNum, err := strconv.Atoi(entry.ID)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{
			"action":      "move",
			"item_ids":    []int{idNum},
			"destination": newDir,
		})
		resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/api/actions/paste", bytes.NewReader(payload))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			if tok := p.csrfToken(); tok != "" {
				req.Header.Set("X-CSRF-Token", tok)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("move failed: HTTP %d", resp.StatusCode)
		}
		p.InvalidateDir(oldDir)
		p.InvalidateDir(newDir)
	}

	if oldName != newName {
		u := fmt.Sprintf("%s/api/files/%s/rename", p.cfg.BaseURL, url.PathEscape(entry.ID))
		resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			_ = mw.WriteField("new_name", newName)
			_ = mw.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, &body)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", mw.FormDataContentType())
			if tok := p.csrfToken(); tok != "" {
				req.Header.Set("X-CSRF-Token", tok)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("rename failed: HTTP %d", resp.StatusCode)
		}
		p.InvalidateDir(newDir)
	}
	return nil
}

// Delete soft-deletes a file or folder into TeleCloud Trash.
func (p *Provider) Delete(ctx context.Context, remotePath string) error {
	remotePath = storage.CleanRemotePath(remotePath)
	entry, err := p.Stat(ctx, remotePath)
	if err != nil {
		return err
	}
	return p.moveToTrash(ctx, entry)
}

// DeleteFile refreshes the listing before sending the checked ID. A stale
// path must never target a replacement file or a whole folder.
func (p *Provider) DeleteFile(ctx context.Context, expected storage.Entry) error {
	if expected.IsDir {
		return storage.ErrIsDir
	}
	p.InvalidateDir(path.Dir(expected.Path))
	current, err := p.Stat(ctx, expected.Path)
	if err != nil {
		return err
	}
	if current.IsDir || current.ID != expected.ID || current.ETag != expected.ETag {
		return storage.ErrConflict
	}
	return p.moveToTrash(ctx, current)
}

func (p *Provider) moveToTrash(ctx context.Context, entry storage.Entry) error {
	u := fmt.Sprintf("%s/api/files/%s", p.cfg.BaseURL, url.PathEscape(entry.ID))
	resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
		if err != nil {
			return nil, err
		}
		if tok := p.csrfToken(); tok != "" {
			req.Header.Set("X-CSRF-Token", tok)
		}
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	p.InvalidateDir(path.Dir(entry.Path))
	switch resp.StatusCode {
	case http.StatusOK:
		var result struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.Status != "moved_to_trash" {
			return errors.New("telecloud: trash move not confirmed")
		}
		return nil
	case http.StatusNotFound:
		return storage.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return storage.ErrUnauthorized
	case http.StatusTooManyRequests:
		return storage.ErrRateLimited
	default:
		return fmt.Errorf("delete failed: HTTP %d", resp.StatusCode)
	}
}

// Upload uploads a local file using TeleCloud's resumable /api/uploads chunked session API.
func (p *Provider) Upload(ctx context.Context, req storage.UploadRequest) (storage.Entry, error) {
	info, err := os.Stat(req.LocalPath)
	if err != nil {
		return storage.Entry{}, err
	}
	if info.Size() == 0 {
		return storage.Entry{}, storage.ErrZeroByteFile
	}
	remoteDir := storage.CleanRemotePath(req.RemoteDir)
	if err := p.Mkdir(ctx, remoteDir); err != nil {
		return storage.Entry{}, err
	}
	filename := req.Filename
	if filename == "" {
		filename = filepath.Base(req.LocalPath)
	}

	var chunkSize int64 = 16 * 1024 * 1024
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(filename)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	f, err := os.Open(req.LocalPath)
	if err != nil {
		return storage.Entry{}, err
	}
	defer f.Close()

	fullHasher := sha256.New()
	if _, err := io.Copy(fullHasher, f); err != nil {
		return storage.Entry{}, err
	}
	fullSHA := hex.EncodeToString(fullHasher.Sum(nil))

	var sess struct {
		Filename  string   `json:"filename"`
		Size      int64    `json:"total_size"`
		Chunk     int64    `json:"chunk_size"`
		SHA       string   `json:"expected_sha256"`
		Ranges    [][2]int `json:"confirmed_ranges"`
		ID        string   `json:"id"`
		State     string   `json:"state"`
		FileID    int64    `json:"file_id"`
		FinalName string   `json:"final_name"`
		Error     string   `json:"failure_reason"`
	}

	if req.SessionID != "" {
		r, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, "GET", p.cfg.BaseURL+"/api/uploads/"+url.PathEscape(req.SessionID), nil)
		})
		if err != nil {
			return storage.Entry{}, err
		}
		err = json.NewDecoder(r.Body).Decode(&sess)
		r.Body.Close()
		if r.StatusCode != 200 || err != nil || sess.ID != req.SessionID || sess.Filename != filename || sess.Size != info.Size() || sess.SHA != fullSHA {
			return storage.Entry{}, fmt.Errorf("cannot resume upload (HTTP %d): session missing or changed", r.StatusCode)
		}
	} else {
		createPayload, _ := json.Marshal(map[string]any{
			"filename":   filename,
			"path":       remoteDir,
			"sha256":     fullSHA,
			"size":       info.Size(),
			"mime_type":  mimeType,
			"overwrite":  req.Overwrite,
			"chunk_size": chunkSize,
		})
		createResp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/api/uploads", bytes.NewReader(createPayload))
			if err != nil {
				return nil, err
			}
			r.Header.Set("Content-Type", "application/json")
			if tok := p.csrfToken(); tok != "" {
				r.Header.Set("X-CSRF-Token", tok)
			}
			return r, nil
		})
		if err != nil {
			return storage.Entry{}, err
		}
		raw, _ := io.ReadAll(createResp.Body)
		createResp.Body.Close()
		if createResp.StatusCode != http.StatusOK && createResp.StatusCode != http.StatusCreated {
			return storage.Entry{}, fmt.Errorf("create upload session failed (%d): %s", createResp.StatusCode, strings.TrimSpace(string(raw)))
		}
		if err := json.Unmarshal(raw, &sess); err != nil {
			return storage.Entry{}, err
		}

		if sess.ID == "" {
			return storage.Entry{}, errors.New("empty session id")
		}
		if req.SaveSession != nil {
			if err := req.SaveSession(sess.ID); err != nil {
				return storage.Entry{}, err
			}
		}
	}
	if sess.Chunk > 0 {
		chunkSize = sess.Chunk
	}
	if chunkSize > 50<<20 {
		return storage.Entry{}, storage.ErrInvalidRange
	}
	if sess.State == "open" || sess.State == "" {
		numChunks := int((info.Size() + chunkSize - 1) / chunkSize)
		var uploaded int64
		for idx := 0; idx < numChunks; idx++ {
			off := int64(idx) * chunkSize
			ln := chunkSize
			if off+ln > info.Size() {
				ln = info.Size() - off
			}
			confirmed := false
			for _, r := range sess.Ranges {
				if idx >= r[0] && idx <= r[1] {
					confirmed = true
					break
				}
			}
			if confirmed {
				uploaded += ln
				continue
			}
			buf := make([]byte, ln)
			if _, err := f.ReadAt(buf, off); err != nil {
				return storage.Entry{}, err
			}
			csum := sha256.Sum256(buf)
			csumHex := hex.EncodeToString(csum[:])
			putURL := fmt.Sprintf("%s/api/uploads/%s/chunks/%d", p.cfg.BaseURL, url.PathEscape(sess.ID), idx)
			putResp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
				r, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(buf))
				if err != nil {
					return nil, err
				}
				r.ContentLength = ln
				r.Header.Set("Content-Type", "application/octet-stream")
				r.Header.Set("X-Chunk-SHA256", csumHex)
				if tok := p.csrfToken(); tok != "" {
					r.Header.Set("X-CSRF-Token", tok)
				}
				return r, nil
			})
			if err != nil {
				return storage.Entry{}, err
			}
			_, _ = io.Copy(io.Discard, putResp.Body)
			putResp.Body.Close()
			if putResp.StatusCode != http.StatusOK {
				return storage.Entry{}, fmt.Errorf("chunk %d upload failed: HTTP %d", idx, putResp.StatusCode)
			}
			uploaded += ln
			if req.OnProgress != nil {
				req.OnProgress(uploaded, info.Size())
			}
		}

		finPayload, _ := json.Marshal(map[string]string{"sha256": fullSHA})
		finURL := fmt.Sprintf("%s/api/uploads/%s/finalize", p.cfg.BaseURL, url.PathEscape(sess.ID))
		finResp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, finURL, bytes.NewReader(finPayload))
			if err != nil {
				return nil, err
			}
			r.Header.Set("Content-Type", "application/json")
			if tok := p.csrfToken(); tok != "" {
				r.Header.Set("X-CSRF-Token", tok)
			}
			return r, nil
		})
		if err != nil {
			return storage.Entry{}, err
		}
		finRaw, _ := io.ReadAll(finResp.Body)
		finResp.Body.Close()
		if finResp.StatusCode != http.StatusOK && finResp.StatusCode != http.StatusAccepted {
			return storage.Entry{}, fmt.Errorf("finalize failed (%d): %s", finResp.StatusCode, strings.TrimSpace(string(finRaw)))
		}
		if err := json.Unmarshal(finRaw, &sess); err != nil {
			return storage.Entry{}, err
		}
	}

	deadline := time.Now().Add(30 * time.Minute)
	for sess.State != "finalized" {
		if sess.State == "failed" || sess.State == "canceled" || sess.State == "cancelled" {
			return storage.Entry{}, fmt.Errorf("upload finalize %s: %s", sess.State, sess.Error)
		}
		if time.Now().After(deadline) {
			return storage.Entry{}, errors.New("upload finalize timed out")
		}
		select {
		case <-ctx.Done():
			return storage.Entry{}, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
		pollURL := fmt.Sprintf("%s/api/uploads/%s", p.cfg.BaseURL, url.PathEscape(sess.ID))
		pr, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
		})
		if err != nil {
			continue
		}
		pb, _ := io.ReadAll(pr.Body)
		pr.Body.Close()
		if pr.StatusCode == http.StatusOK {
			_ = json.Unmarshal(pb, &sess)
		}
	}

	p.InvalidateDir(remoteDir)
	finalName := sess.FinalName
	if finalName == "" {
		finalName = filename
	}
	e, err := p.Stat(ctx, path.Join(remoteDir, finalName))
	if err == nil && sess.FileID != 0 && e.ID != strconv.FormatInt(sess.FileID, 10) {
		return storage.Entry{}, storage.ErrConflict
	}
	return e, err
}

// Health verifies connectivity and authenticated session against TeleCloud.
func (p *Provider) Health(ctx context.Context) error {
	resp, err := p.doAuthRequest(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.BaseURL+"/api/system/status", nil)
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check HTTP %d", resp.StatusCode)
	}
	return nil
}
