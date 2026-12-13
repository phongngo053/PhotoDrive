// Package writeback keeps local files outside the evictable read cache.
package writeback

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	_ "modernc.org/sqlite"
	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
)

const (
	Dirty     = "DIRTY"
	Empty     = "EMPTY"
	Queued    = "QUEUED"
	Uploading = "UPLOADING"
	Verifying = "VERIFYING"
	Synced    = "SYNCED"
	Failed    = "FAILED"
	Pinned    = "PINNED"
)

type Job struct {
	Path, State, Error string
	ID, Base, Session  string `json:"-"`
}
type Store struct {
	storage.Provider
	db       *sql.DB
	dir      string
	lock     *os.File
	mu       sync.Mutex
	writers  map[string]int
	Schedule func(context.Context, stream.Priority, func(context.Context) error) error
}

func Open(dir string, p storage.Provider) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "owner.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "queue.db"))
	if err != nil {
		f.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{Provider: p, db: db, dir: dir, lock: f, writers: map[string]int{}}
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY,path TEXT UNIQUE,state TEXT,base TEXT,session TEXT DEFAULT '',error TEXT DEFAULT '');
 UPDATE jobs SET state='QUEUED' WHERE state IN ('UPLOADING','VERIFYING');
 UPDATE jobs SET state='FAILED',error='Interrupted write. Inspect local file before retry.' WHERE state='DIRTY';`)
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return errors.Join(s.db.Close(), s.lock.Close()) }

const columns = "SELECT path,state,error,id,base,session FROM jobs "

func scan(r interface{ Scan(...any) error }) (j Job, err error) {
	err = r.Scan(&j.Path, &j.State, &j.Error, &j.ID, &j.Base, &j.Session)
	return
}
func (s *Store) Jobs() ([]Job, error) {
	rows, err := s.db.Query(columns + "ORDER BY rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
func (s *Store) lookup(p string) (Job, error) { return scan(s.db.QueryRow(columns+"WHERE path=?", p)) }
func (s *Store) file(id string) string        { return filepath.Join(s.dir, id) }
func (s *Store) Info(id string) (storage.Entry, error) {
	j, err := scan(s.db.QueryRow(columns+"WHERE id=?", id))
	if err != nil {
		return storage.Entry{}, err
	}
	return s.entry(j)
}
func (s *Store) entry(j Job) (storage.Entry, error) {
	fi, err := os.Stat(s.file(j.ID))
	if err != nil {
		return storage.Entry{}, err
	}
	return storage.Entry{Path: j.Path, Name: path.Base(j.Path), ID: j.ID, Size: fi.Size(), ModTime: fi.ModTime(), IsDir: fi.IsDir()}, nil
}

// Cloud-only entries have no journal row. Local entries use an empty ETag.
func (s *Store) Stat(ctx context.Context, p string) (storage.Entry, error) {
	j, err := s.lookup(p)
	if err == nil {
		return s.entry(j)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return storage.Entry{}, err
	}
	return s.Provider.Stat(ctx, p)
}
func (s *Store) List(ctx context.Context, p string) ([]storage.Entry, error) {
	remote, remoteErr := s.Provider.List(ctx, p)
	jobs, err := s.Jobs()
	if err != nil {
		return nil, err
	}
	local := map[string]bool{}
	var out []storage.Entry
	for _, j := range jobs {
		if path.Dir(j.Path) != p || j.Path == p {
			continue
		}
		e, err := s.entry(j)
		if err != nil {
			return nil, err
		}
		local[e.Path] = true
		out = append(out, e)
	}
	if remoteErr != nil && len(out) == 0 {
		if j, e := s.lookup(p); e != nil || j.State != Pinned {
			return nil, remoteErr
		}
	}
	for _, e := range remote {
		if !local[e.Path] {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *Store) copyCloud(ctx context.Context, e storage.Entry, f *os.File, verify bool, priority stream.Priority) error {
	for off := int64(0); off < e.Size; {
		n := min(int64(1<<20), e.Size-off)
		var b []byte
		fetch := func(ctx context.Context) error {
			var err error
			b, err = s.Provider.ReadRangeExact(ctx, e, off, n)
			return err
		}
		var err error
		if s.Schedule != nil {
			err = s.Schedule(ctx, priority, fetch)
		} else {
			err = fetch(ctx)
		}
		if err != nil {
			return err
		}
		if int64(len(b)) != n {
			return storage.ErrTruncatedRead
		}
		if verify {
			a := make([]byte, n)
			if _, err = f.ReadAt(a, off); err != nil {
				return err
			}
			if !bytes.Equal(a, b) {
				return fmt.Errorf("verification mismatch at %d", off)
			}
		} else if _, err = f.Write(b); err != nil {
			return err
		}
		off += n
	}
	return nil
}

// Stage hydrates an existing file before partial edits. A new row becomes
// visible only after the backing file is durable.
func (s *Store) Stage(ctx context.Context, p string, create, trunc bool) (storage.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var zero storage.Entry
	j, err := s.lookup(p)
	if err == nil {
		if create || j.State == Uploading || j.State == Verifying || j.State == Pinned || j.Session != "" {
			return zero, storage.ErrConflict
		}
		if j.State == Queued {
			if err = s.dirty(j.ID); err != nil {
				return zero, err
			}
		}
		if trunc {
			if err = s.dirty(j.ID); err != nil {
				return zero, err
			}
			if err = os.Truncate(s.file(j.ID), 0); err != nil {
				return zero, err
			}
		}
	} else {
		if !errors.Is(err, sql.ErrNoRows) {
			return zero, err
		}
		e, err := s.Provider.Stat(ctx, p)
		if create {
			if err == nil {
				return zero, storage.ErrConflict
			}
			if !errors.Is(err, storage.ErrNotFound) {
				return zero, err
			}
		} else if err != nil {
			return zero, err
		}
		if e.IsDir {
			return zero, storage.ErrConflict
		}
		state := Synced
		if create || trunc {
			state = Dirty
		}
		j, err = s.materialize(ctx, p, e, state, !create && !trunc)
		if err != nil {
			return zero, err
		}
	}
	e, err := s.entry(j)
	if err == nil {
		s.writers[j.ID]++
	}
	return e, err
}
func (s *Store) materialize(ctx context.Context, p string, e storage.Entry, state string, copyData bool) (Job, error) {
	j := Job{Path: p, Base: e.ETag, State: state}
	var name string
	var err error
	if e.IsDir {
		name, err = os.MkdirTemp(s.dir, "dir-")
	} else {
		var f *os.File
		f, err = os.CreateTemp(s.dir, "data-")
		if err == nil {
			name = f.Name()
			if copyData {
				priority := stream.Foreground
				if state == Pinned {
					priority = stream.Background
				}
				err = s.copyCloud(ctx, e, f, false, priority)
			}
			err = errors.Join(err, f.Sync(), f.Close())
		}
	}
	if err == nil && state == Pinned && !e.IsDir {
		// Pin downloads without holding mu. Do not publish a snapshot if
		// Delete removed its source while the download was in progress.
		s.mu.Lock()
		defer s.mu.Unlock()
		var current storage.Entry
		current, err = s.Provider.Stat(ctx, p)
		if err == nil && (current.IsDir || current.ID != e.ID || current.ETag != e.ETag) {
			err = storage.ErrConflict
		}
	}
	if err == nil {
		j.ID = filepath.Base(name)
		_, err = s.db.Exec("INSERT INTO jobs(id,path,state,base) VALUES (?,?,?,?)", j.ID, p, state, e.ETag)
	}
	if err != nil && name != "" {
		os.Remove(name)
	}
	return j, err
}
func (s *Store) dirty(id string) error {
	_, err := s.db.Exec("UPDATE jobs SET state='DIRTY',error='' WHERE id=? AND state!='DIRTY'", id)
	return err
}
func (s *Store) failWrite(id string, err error) error {
	if err == nil {
		return nil
	}
	_, dbErr := s.db.Exec("UPDATE jobs SET state='FAILED',error=? WHERE id=?", err.Error(), id)
	return errors.Join(err, dbErr)
}
func (s *Store) Write(id string, b []byte, off int64, appendMode bool) (n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writers[id] == 0 {
		return 0, storage.ErrUnauthorized
	}
	if err := s.dirty(id); err != nil {
		return 0, err
	}
	defer func() { err = s.failWrite(id, err) }()
	f, err := os.OpenFile(s.file(id), os.O_WRONLY, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if appendMode {
		off, err = f.Seek(0, io.SeekEnd)
		if err != nil {
			return 0, err
		}
	}
	return f.WriteAt(b, off)
}
func (s *Store) Truncate(id string, size int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writers[id] == 0 {
		return storage.ErrUnauthorized
	}
	if err := s.dirty(id); err != nil {
		return err
	}
	return s.failWrite(id, os.Truncate(s.file(id), size))
}
func (s *Store) Read(id string, b []byte, off int64) (int, error) {
	f, err := os.Open(s.file(id))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.ReadAt(b, off)
	if err == io.EOF {
		err = nil
	}
	return n, err
}
func (s *Store) Flush(id string) error {
	f, err := os.OpenFile(s.file(id), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
func (s *Store) Release(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writers[id] == 0 {
		return storage.ErrUnauthorized
	}
	if s.writers[id] > 1 {
		s.writers[id]--
		return nil
	}
	delete(s.writers, id)
	e, err := s.Info(id)
	if errors.Is(err, sql.ErrNoRows) {
		// WinFsp can issue Unlink before closing the last write handle.
		return os.Remove(s.file(id))
	}
	if err != nil {
		return err
	}
	if err := s.Flush(id); err != nil {
		return s.failWrite(id, err)
	}
	if e.Size == 0 {
		_, err = s.db.Exec("UPDATE jobs SET state='EMPTY' WHERE id=? AND state='DIRTY'", id)
		return err
	}
	_, err = s.db.Exec("UPDATE jobs SET state='QUEUED' WHERE id=? AND state='DIRTY'", id)
	return err
}
func (s *Store) Retry(p string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookup(p)
	if err != nil {
		return err
	}
	e, err := s.entry(j)
	if err != nil {
		return err
	}
	if j.State != Failed || e.Size == 0 || s.writers[j.ID] > 0 {
		return storage.ErrConflict
	}
	_, err = s.db.Exec("UPDATE jobs SET state='QUEUED',error='' WHERE id=?", j.ID)
	return err
}

// Restrict atomic renames to unpublished files. TeleCloud cannot atomically
// replace a remote destination or move and rename in one request.
func (s *Store) Rename(ctx context.Context, from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookup(from)
	if err != nil {
		return storage.ErrUnsupported
	}
	if j.Base != "" || j.Session != "" || j.State == Uploading || j.State == Verifying || j.State == Pinned {
		return storage.ErrConflict
	}
	if _, err = s.Stat(ctx, to); err == nil {
		return storage.ErrConflict
	} else if !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	_, err = s.db.Exec("UPDATE jobs SET path=? WHERE id=?", to, j.ID)
	return err
}

// Delete serializes unlink with staging, rename and the worker claiming a job.
// Unpublished files never own a same-name object created by another client.
func (s *Store) Delete(ctx context.Context, p string) error {
	p = storage.CleanRemotePath(p)
	if p == "/" {
		return storage.ErrIsDir
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	j, err := s.lookup(p)
	if errors.Is(err, sql.ErrNoRows) {
		return s.deleteRemote(ctx, p, "")
	}
	if err != nil {
		return err
	}
	if !strings.HasPrefix(j.ID, "data-") || filepath.Base(j.ID) != j.ID {
		return storage.ErrIsDir
	}
	if j.State == Pinned {
		return storage.ErrUnsupported
	}
	if j.State == Uploading || j.State == Verifying {
		return storage.ErrBusy
	}
	if j.Base != "" {
		if err := s.deleteRemote(ctx, p, j.Base); err != nil {
			return err
		}
	}
	// Commit queue removal first so a restart cannot re-upload the file.
	if _, err := s.db.Exec("DELETE FROM jobs WHERE id=?", j.ID); err != nil {
		return err
	}
	if s.writers[j.ID] > 0 {
		return nil // Release will remove the backing file.
	}
	if err := os.Remove(s.file(j.ID)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *Store) deleteRemote(ctx context.Context, p, base string) error {
	e, err := s.Provider.Stat(ctx, p)
	if err != nil {
		return err
	}
	if e.IsDir {
		return storage.ErrIsDir
	}
	if base != "" && e.ETag != base {
		return storage.ErrConflict
	}
	if byID, ok := s.Provider.(interface {
		DeleteFile(context.Context, storage.Entry) error
	}); ok {
		return byID.DeleteFile(ctx, e)
	}
	return s.Provider.Delete(ctx, p)
}

func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.SyncNext(ctx)
		}
	}
}
func (s *Store) SyncNext(ctx context.Context) error {
	s.mu.Lock()
	j, err := scan(s.db.QueryRow(columns + "WHERE state='QUEUED' ORDER BY rowid LIMIT 1"))
	if err == nil && s.writers[j.ID] == 0 {
		_, err = s.db.Exec("UPDATE jobs SET state='UPLOADING' WHERE id=?", j.ID)
	} else if err == nil || errors.Is(err, sql.ErrNoRows) {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	e, err := s.publish(ctx, j)
	if err != nil {
		state := Failed
		if ctx.Err() != nil {
			state = Queued
		}
		_, dbErr := s.db.Exec("UPDATE jobs SET state=?,error=? WHERE id=?", state, err.Error(), j.ID)
		return errors.Join(err, dbErr)
	}
	_, err = s.db.Exec("UPDATE jobs SET state='SYNCED',base=?,session='',error='' WHERE id=?", e.ETag, j.ID)
	return err
}
func (s *Store) publish(ctx context.Context, j Job) (storage.Entry, error) {
	var zero storage.Entry
	if inv, ok := s.Provider.(interface{ InvalidateDir(string) }); ok {
		inv.InvalidateDir(path.Dir(j.Path))
	}
	old, err := s.Provider.Stat(ctx, j.Path)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return zero, err
	}
	if j.Session == "" && ((err == nil && (j.Base == "" || old.ETag != j.Base)) || (err != nil && j.Base != "")) {
		return zero, storage.ErrConflict
	}
	e, err := s.Provider.Upload(ctx, storage.UploadRequest{LocalPath: s.file(j.ID), RemoteDir: path.Dir(j.Path), Filename: path.Base(j.Path), Overwrite: j.Base != "", SessionID: j.Session, SaveSession: func(id string) error {
		_, err := s.db.Exec("UPDATE jobs SET session=? WHERE id=?", id, j.ID)
		return err
	}})
	if err != nil {
		return zero, err
	}
	if _, err = s.db.Exec("UPDATE jobs SET state='VERIFYING' WHERE id=?", j.ID); err != nil {
		return zero, err
	}
	local, err := s.entry(j)
	if err != nil {
		return zero, err
	}
	if e.Path != j.Path || e.Size != local.Size || e.Size == 0 {
		return zero, storage.ErrConflict
	}
	f, err := os.Open(s.file(j.ID))
	if err != nil {
		return zero, err
	}
	defer f.Close()
	return e, s.copyCloud(ctx, e, f, true, stream.Background)
}
