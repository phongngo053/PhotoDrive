package telecloud

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"telecloud-capcut/internal/storage"
	"testing"
)

func TestUploadResume(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(file, []byte("abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/uploads/s":
			fmt.Fprintf(w, `{"id":"s","state":"open","filename":"x","chunk_size":3,"total_size":6,"expected_sha256":"%x","confirmed_ranges":[[0,0]]}`, sha256.Sum256([]byte("abcdef")))
		case "/api/uploads/s/chunks/1":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "def" {
				t.Errorf("wrong chunk %q", b)
			}
			puts.Add(1)
		case "/api/uploads/s/finalize":
			fmt.Fprint(w, `{"state":"finalized","final_name":"x","file_id":1}`)
		case "/api/files":
			fmt.Fprint(w, `{"files":[{"filename":"x","id":1,"size":6}]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	p, err := NewProvider(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	e, err := p.Upload(context.Background(), storage.UploadRequest{LocalPath: file, SessionID: "s"})
	if err != nil || e.Size != 6 || puts.Load() != 1 {
		t.Fatal(e, err, puts.Load())
	}
}
