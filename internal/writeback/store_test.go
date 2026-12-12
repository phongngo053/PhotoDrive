package writeback

import (
	"context"
	"errors"
	"telecloud-capcut/internal/storage"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestRecoveryAndVerification(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := storage.NewMockProvider()
	s, err := Open(dir, p)
	check(t, err)
	if other, err := Open(dir, p); err == nil {
		other.Close()
		t.Fatal("second journal owner")
	}
	e, err := s.Stage(ctx, "/scratch", true, false)
	check(t, err)
	check(t, s.Release(e.ID))
	check(t, s.SyncNext(ctx))
	if _, err = p.Stat(ctx, e.Path); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("published empty file")
	}
	e, err = s.Stage(ctx, e.Path, false, false)
	check(t, err)
	_, err = s.Write(e.ID, []byte("ABC"), 2, false)
	check(t, err)
	check(t, s.Rename(ctx, e.Path, "/new"))
	check(t, s.Close())
	s, err = Open(dir, p)
	check(t, err)
	defer s.Close()
	j, err := s.lookup("/new")
	check(t, err)
	if j.State != Failed {
		t.Fatal(j)
	}
	check(t, s.Retry(j.Path))
	p.SetTruncateNext(true)
	if err = s.SyncNext(ctx); err == nil {
		t.Fatal("truncated verification passed")
	}
	j, err = s.lookup(j.Path)
	check(t, err)
	if j.State != Failed {
		t.Fatal(j)
	}
	b := make([]byte, 5)
	_, err = s.Read(e.ID, b, 0)
	check(t, err)
	if string(b) != "\x00\x00ABC" {
		t.Fatal(b)
	}
}
func TestPartialAndConflict(t *testing.T) {
	ctx := context.Background()
	p := storage.NewMockProvider()
	p.PutFile("/x", []byte("abcdef"))
	s, err := Open(t.TempDir(), p)
	check(t, err)
	defer s.Close()
	e, err := s.Stage(ctx, "/x", false, false)
	check(t, err)
	_, err = s.Write(e.ID, []byte("XX"), 2, false)
	check(t, err)
	check(t, s.Truncate(e.ID, 5))
	check(t, s.Release(e.ID))
	check(t, s.SyncNext(ctx))
	j, err := s.lookup("/x")
	check(t, err)
	if j.State != Synced {
		t.Fatal(j)
	}
	remote, err := p.Stat(ctx, "/x")
	check(t, err)
	b, err := p.ReadRangeExact(ctx, remote, 0, 5)
	check(t, err)
	if string(b) != "abXXe" {
		t.Fatal(string(b))
	}
	e, err = s.Stage(ctx, "/x", false, false)
	check(t, err)
	_, err = s.Write(e.ID, []byte("more"), 0, true)
	check(t, err)
	check(t, s.Release(e.ID))
	p.PutFile("/x", []byte("different"))
	if !errors.Is(s.SyncNext(ctx), storage.ErrConflict) {
		t.Fatal("overwrote changed file")
	}
}
func TestOfflineAlbum(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := storage.NewMockProvider()
	p.PutFile("/Ảnh/Trip/Sub/1.jpg", []byte("photo"))
	s, err := Open(dir, p)
	check(t, err)
	check(t, s.Pin(ctx, "/Ảnh/Trip"))
	check(t, s.Pin(ctx, "/Ảnh/Trip"))
	check(t, s.Close())
	s, err = Open(dir, storage.NewMockProvider())
	check(t, err)
	defer s.Close()
	for _, path := range []string{"/", "/Ảnh", "/Ảnh/Trip", "/Ảnh/Trip/Sub"} {
		items, err := s.List(ctx, path)
		check(t, err)
		if len(items) != 1 {
			t.Fatal(path, items)
		}
	}
	e, err := s.Stat(ctx, "/Ảnh/Trip/Sub/1.jpg")
	check(t, err)
	b := make([]byte, 5)
	_, err = s.Read(e.ID, b, 0)
	check(t, err)
	if string(b) != "photo" {
		t.Fatal(b)
	}
}

func TestRestartSession(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := &sessionMock{MockProvider: storage.NewMockProvider()}
	s, err := Open(dir, p)
	check(t, err)
	e, err := s.Stage(ctx, "/open", true, false)
	check(t, err)
	_, err = s.Write(e.ID, []byte("preserved"), 0, false)
	check(t, err)
	check(t, s.Release(e.ID))
	_, err = s.db.Exec("UPDATE jobs SET state='UPLOADING',session='persisted'")
	check(t, err)
	check(t, s.Close())
	s, err = Open(dir, p)
	check(t, err)
	defer s.Close()
	check(t, s.SyncNext(ctx))
	j, err := s.lookup("/open")
	check(t, err)
	if p.received != "persisted" || j.State != Synced || j.Session != "" {
		t.Fatal(p.received, j)
	}
}

type sessionMock struct {
	*storage.MockProvider
	received string
}

func (p *sessionMock) Upload(ctx context.Context, r storage.UploadRequest) (storage.Entry, error) {
	p.received = r.SessionID
	return p.MockProvider.Upload(ctx, r)
}
