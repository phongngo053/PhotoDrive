package writeback

import (
	"context"
	"errors"
	"os"
	"testing"

	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/stream"
)

func TestDeleteUnpublished(t *testing.T) {
	ctx := t.Context()
	p := storage.NewMockProvider()
	dir := t.TempDir()
	s, err := Open(dir, p)
	check(t, err)
	defer func() { s.Close() }()
	for _, name := range []string{"/empty", "/queued", "/open", "/failed"} {
		e, err := s.Stage(ctx, name, true, false)
		check(t, err)
		if name != "/empty" {
			_, err = s.Write(e.ID, []byte("local"), 0, false)
			check(t, err)
		}
		if name != "/open" {
			check(t, s.Release(e.ID))
		}
		// A later cloud upload under the same name belongs to someone else.
		other := p.PutFile(name, []byte("another upload"))
		if name == "/failed" && !errors.Is(s.SyncNext(ctx), storage.ErrConflict) {
			t.Fatal("expected upload conflict")
		}
		check(t, s.Delete(ctx, name))
		if name == "/open" {
			check(t, s.Release(e.ID))
		}
		if _, err := os.Stat(s.file(e.ID)); !os.IsNotExist(err) {
			t.Fatal("left backing file", name, err)
		}
		got, err := s.Stat(ctx, name)
		check(t, err)
		if got.ID != other.ID {
			t.Fatal("removed unrelated file", name)
		}
	}
	check(t, s.Close())
	reopened, err := Open(dir, p)
	check(t, err)
	s = reopened
	check(t, s.SyncNext(ctx))
	if jobs, err := s.Jobs(); err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
}

type deleteProvider struct {
	*storage.MockProvider
	err error
}

func (p *deleteProvider) Delete(ctx context.Context, name string) error {
	if p.err != nil {
		return p.err
	}
	return p.MockProvider.Delete(ctx, name)
}

func TestDeleteRemoteAndEditedFiles(t *testing.T) {
	ctx := t.Context()
	p := &deleteProvider{MockProvider: storage.NewMockProvider()}
	s, err := Open(t.TempDir(), p)
	check(t, err)
	defer s.Close()
	p.PutFile("/cloud", []byte("data"))
	check(t, s.Delete(ctx, "/cloud"))
	if _, err := p.Stat(ctx, "/cloud"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal(err)
	}
	for _, name := range []string{"/edit", "/synced", "/changed"} {
		p.PutFile(name, []byte("old"))
		e, err := s.Stage(ctx, name, false, true)
		check(t, err)
		_, err = s.Write(e.ID, []byte("new"), 0, false)
		check(t, err)
		check(t, s.Release(e.ID))
		if name == "/synced" {
			check(t, s.SyncNext(ctx))
		}
		if name == "/changed" {
			p.PutFile(name, []byte("replacement"))
			if err := s.Delete(ctx, name); !errors.Is(err, storage.ErrConflict) {
				t.Fatal(err)
			}
			_, err := p.Stat(ctx, name)
			check(t, err)
			_, err = s.Info(e.ID)
			check(t, err)
			continue
		}
		p.err = storage.ErrUnauthorized
		if err := s.Delete(ctx, name); !errors.Is(err, storage.ErrUnauthorized) {
			t.Fatal(err)
		}
		_, err = s.Info(e.ID)
		check(t, err)
		p.err = nil
		check(t, s.Delete(ctx, name))
		check(t, s.SyncNext(ctx))
		if _, err := s.Stat(ctx, name); !errors.Is(err, storage.ErrNotFound) {
			t.Fatal(name, err)
		}
	}
}

func TestDeleteProtectedFiles(t *testing.T) {
	ctx := t.Context()
	p := storage.NewMockProvider()
	p.PutFile("/album/pinned", []byte("photo"))
	s, err := Open(t.TempDir(), p)
	check(t, err)
	defer s.Close()
	check(t, s.Pin(ctx, "/album"))
	for name, want := range map[string]error{
		"/": storage.ErrIsDir, "/album": storage.ErrIsDir,
		"/album/pinned": storage.ErrUnsupported, "/missing": storage.ErrNotFound,
	} {
		if err := s.Delete(ctx, name); !errors.Is(err, want) {
			t.Fatal(name, err)
		}
	}
	e, err := s.Stage(ctx, "/busy", true, false)
	check(t, err)
	check(t, s.Release(e.ID))
	for _, state := range []string{Uploading, Verifying} {
		_, err = s.db.Exec("UPDATE jobs SET state=? WHERE id=?", state, e.ID)
		check(t, err)
		if err := s.Delete(ctx, e.Path); !errors.Is(err, storage.ErrBusy) {
			t.Fatal(state, err)
		}
	}
}

func TestDeleteDuringPin(t *testing.T) {
	ctx := t.Context()
	p := storage.NewMockProvider()
	p.PutFile("/album/photo", []byte("photo"))
	s, err := Open(t.TempDir(), p)
	check(t, err)
	defer s.Close()
	s.Schedule = func(ctx context.Context, _ stream.Priority, fetch func(context.Context) error) error {
		check(t, fetch(ctx))
		return s.Delete(ctx, "/album/photo")
	}
	if err := s.Pin(ctx, "/album"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, "/album/photo"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("pin restored deleted file", err)
	}
}
