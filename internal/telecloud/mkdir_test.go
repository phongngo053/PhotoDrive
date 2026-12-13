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

func TestMkdirSkipsExistingFoldersAndChecksResponse(t *testing.T) {
	var created atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			switch r.URL.Query().Get("path") {
			case "/":
				fmt.Fprint(w, `{"files":[{"filename":"Album","is_folder":true},{"filename":"file"}]}`)
			case "/Album":
				if created.Load() > 0 {
					fmt.Fprint(w, `{"files":[{"filename":"Mới","is_folder":true}]}`)
				} else {
					fmt.Fprint(w, `{"files":[]}`)
				}
			default:
				t.Errorf("unexpected list %s", r.URL)
			}
		case "/api/folders":
			if r.Method != "POST" || r.FormValue("path") != "/Album" {
				t.Errorf("unexpected folder request %s %v", r.Method, r.Form)
			}
			switch r.FormValue("name") {
			case "Mới":
				created.Add(1)
			case "denied":
				w.WriteHeader(http.StatusForbidden)
			default:
				t.Errorf("unexpected folder %v", r.Form)
			}
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
		}
	}))
	defer srv.Close()
	p, err := NewProvider(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/Album", "/Album/Mới", "/Album/Mới"} {
		if err := p.Mkdir(t.Context(), dir); err != nil {
			t.Fatal(dir, err)
		}
	}
	if created.Load() != 1 {
		t.Fatalf("created %d folders", created.Load())
	}
	if err := p.Mkdir(t.Context(), "/file"); !errors.Is(err, storage.ErrConflict) {
		t.Fatal("file collision", err)
	}
	if err := p.Mkdir(t.Context(), "/Album/denied"); !errors.Is(err, storage.ErrUnauthorized) {
		t.Fatal("denied folder", err)
	}
}
