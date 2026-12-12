package writeback

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"telecloud-capcut/internal/storage"
)

// Pin saves a read-only snapshot, including ancestors needed to browse offline.
// Each completed file survives interruption. Repeating skips matching versions.
func (s *Store) Pin(ctx context.Context, p string) error {
	p = storage.CleanRemotePath(p)
	e, err := s.Provider.Stat(ctx, p)
	if err != nil {
		return err
	}
	if !e.IsDir {
		return storage.ErrUnsupported
	}
	for parent := path.Dir(p); parent != "/"; parent = path.Dir(parent) {
		a, err := s.Provider.Stat(ctx, parent)
		if err != nil {
			return err
		}
		if err = s.pinOne(ctx, a); err != nil {
			return err
		}
	}
	return s.pinTree(ctx, e)
}
func (s *Store) pinTree(ctx context.Context, e storage.Entry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Path != "/" {
		if err := s.pinOne(ctx, e); err != nil {
			return err
		}
	}
	if !e.IsDir {
		return nil
	}
	children, err := s.Provider.List(ctx, e.Path)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Path == e.Path || path.Dir(child.Path) != e.Path || strings.ContainsAny(child.Name, "/\\") || child.Path != storage.CleanRemotePath(child.Path) {
			return storage.ErrConflict
		}
		if err = s.pinTree(ctx, child); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) pinOne(ctx context.Context, e storage.Entry) error {
	// The UNIQUE path constraint arbitrates concurrent pin and create operations.
	// Avoid blocking local writes during long downloads.
	j, err := s.lookup(e.Path)
	if err == nil {
		if j.State != Pinned || j.Base != e.ETag {
			return storage.ErrConflict
		}
		_, err = s.entry(j)
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.materialize(ctx, e.Path, e, Pinned, true)
	return err
}
func (s *Store) Snapshot(p string) (string, error) {
	j, err := s.lookup(p)
	if err != nil {
		return "", err
	}
	if j.State != Pinned || !strings.HasPrefix(j.ID, "data-") {
		return "", storage.ErrUnsupported
	}
	return s.file(j.ID), nil
}
