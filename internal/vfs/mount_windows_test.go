package vfs

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
)

func TestRealWinFspMountPDrive(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_MOUNT") != "1" {
		t.Skip("set PHOTODRIVE_TEST_MOUNT=1 to run live WinFsp P: drive mount test")
	}

	mock := storage.NewMockProvider()
	payload := make([]byte, 6*1024*1024+4096)
	_, _ = rand.Read(payload)
	mock.PutFile("/CapCut Projects/Video Tiếng Việt 4K.mp4", payload)

	cfg := cache.DefaultConfig(t.TempDir())
	cfg.ChunkSize = 2 * 1024 * 1024
	sc, err := cache.NewSmartCache(cfg, mock)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	pfs := NewPhotoFS(mock, sc)
	host := fuse.NewFileSystemHost(pfs)

	mountDone := make(chan bool, 1)
	go func() {
		mountDone <- host.Mount("P:", []string{"-o", "volname=PhotoDrive", "-o", "FileSystemName=PhotoDrive", "-o", "ro"})
	}()
	defer func() {
		host.Unmount()
		select {
		case <-mountDone:
		case <-time.After(5 * time.Second):
		}
	}()

	// Wait up to 5s for P:\ to appear in Windows
	ready := false
	for i := 0; i < 50; i++ {
		if _, err := os.ReadDir(`P:\`); err == nil {
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("P:\\ did not become ready via WinFsp")
	}

	// Verify directory listing via Windows OS
	entries, err := os.ReadDir(`P:\CapCut Projects`)
	if err != nil {
		t.Fatalf("ReadDir P:\\CapCut Projects failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "Video Tiếng Việt 4K.mp4" {
		t.Fatalf("unexpected entries on P:\\: %+v", entries)
	}

	// Verify random seek & read directly via Windows file handle
	f, err := os.Open(filepath.Join(`P:\CapCut Projects`, "Video Tiếng Việt 4K.mp4"))
	if err != nil {
		t.Fatalf("os.Open on P:\\ failed: %v", err)
	}
	defer f.Close()

	for _, off := range []int64{0, 3*1024*1024 + 123, int64(len(payload)) - 4096} {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			t.Fatalf("Seek(%d) failed: %v", off, err)
		}
		buf := make([]byte, 4096)
		if _, err := io.ReadFull(f, buf); err != nil {
			t.Fatalf("ReadFull(%d) failed: %v", off, err)
		}
		if !bytes.Equal(buf, payload[off:off+4096]) {
			t.Fatalf("byte mismatch at offset %d via P:\\", off)
		}
	}
}
