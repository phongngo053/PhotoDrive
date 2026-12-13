package telecloud

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"telecloud-capcut/internal/storage"
)

func TestDeleteFileChecksIdentityAndTrashResponse(t *testing.T) {
	var id, status atomic.Int32
	id.Store(23)
	status.Store(http.StatusForbidden)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/files" && r.URL.Query().Get("path") == "/Album":
			http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "test", Path: "/"})
			if n := id.Load(); n != 0 {
				fmt.Fprintf(w, `{"files":[{"id":%d,"filename":"Ảnh.jpg"}]}`, n)
			} else {
				fmt.Fprint(w, `{"files":[]}`)
			}
		case r.Method == "DELETE" && r.URL.Path == "/api/files/23" && id.Load() == 23:
			if r.Header.Get("X-CSRF-Token") != "test" {
				t.Error("missing CSRF token")
			}
			switch n := status.Load(); n {
			case 200:
				id.Store(0)
				fmt.Fprint(w, `{"status":"moved_to_trash"}`)
			case 0:
				fmt.Fprint(w, `{"error":"failed"}`)
			default:
				w.WriteHeader(int(n))
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	p, err := NewProvider(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	e, err := p.Stat(ctx, "/Album/Ảnh.jpg")
	if err != nil {
		t.Fatal(err)
	}
	id.Store(24)
	if err := p.DeleteFile(ctx, e); !errors.Is(err, storage.ErrConflict) {
		t.Fatal("deleted replacement", err)
	}
	id.Store(23)
	if err := p.DeleteFile(ctx, e); !errors.Is(err, storage.ErrUnauthorized) {
		t.Fatal("permission denied", err)
	}
	status.Store(0)
	if err := p.DeleteFile(ctx, e); err == nil {
		t.Fatal("accepted unconfirmed deletion")
	}
	status.Store(200)
	if err := p.DeleteFile(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, e.Path); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("stale listing", err)
	}
}
