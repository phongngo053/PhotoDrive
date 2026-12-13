package vfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/writeback"
)

func TestRealWinFspWrite(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_MOUNT") != "1" {
		t.Skip("mount test disabled")
	}
	const root = `R:\`
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Skip("R: in use")
	}
	p := storage.NewMockProvider()
	p.PutFile("/Album/original.txt", []byte("original"))
	p.PutFile("/Album/Xóa.txt", []byte("cloud"))
	sc, err := cache.NewSmartCache(cache.DefaultConfig(t.TempDir()), p)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	s, err := writeback.Open(t.TempDir(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	host, opts := NewLocalFS(s, sc, true).MountConfig()
	done := make(chan bool, 1)
	go func() { done <- host.Mount(filepath.VolumeName(root), opts) }()
	defer func() {
		host.Unmount()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("unmount timeout")
		}
	}()
	for i := 0; i < 50; i++ {
		select {
		case <-done:
			t.Fatal("mount failed")
		default:
		}
		if _, err = os.Stat(root + `Album\original.txt`); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(root + `Album\original.txt`); err != nil || string(b) != "original" {
		t.Fatal("read original", string(b), err)
	}
	if jobs, err := s.Jobs(); err != nil || len(jobs) != 0 {
		t.Fatal("read-only access staged a file", jobs, err)
	}
	removeFile := func(name string) {
		t.Helper()
		full := filepath.Join(root, name)
		if err := os.Remove(full); err != nil {
			t.Fatal("delete", name, err)
		}
		for i := 0; i < 50; i++ {
			_, localErr := os.Stat(full)
			_, remoteErr := p.Stat(t.Context(), name)
			if os.IsNotExist(localErr) && errors.Is(remoteErr, storage.ErrNotFound) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		jobs, _ := s.Jobs()
		t.Fatalf("file still present after delete %s: %v", name, jobs)
	}
	removeFile("Album/Xóa.txt")
	if err := os.WriteFile(root+"queued.txt", []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	removeFile("queued.txt")
	if err := os.WriteFile(root+`Album\original.txt`, []byte("edit"), 0600); err != nil {
		t.Fatal("overwrite", err)
	}
	if err := os.Mkdir(root+`Album\Mới`, 0700); err != nil {
		t.Fatal("create folder", err)
	}
	src := filepath.Join(t.TempDir(), "source.txt")
	if err := os.WriteFile(src, []byte("copy"), 0600); err != nil {
		t.Fatal(err)
	}
	from, _ := windows.UTF16PtrFromString(src)
	to, _ := windows.UTF16PtrFromString(root + `Album\Mới\Bản sao.txt`)
	copyFile := windows.NewLazySystemDLL("kernel32.dll").NewProc("CopyFileW")
	if ok, _, err := copyFile.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), 1); ok == 0 {
		t.Fatal("CopyFileW", err)
	}
	f, err := os.OpenFile(root+"test.tmp", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("XYZ"), 1); err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(5); err != nil {
		t.Fatal(err)
	}
	if err = f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(root+"test.tmp", root+"done.txt"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(root + "done.txt")
	if err != nil || string(b) != "aXYZe" {
		t.Fatalf("local %q %v", b, err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if err = s.SyncNext(ctx); err != nil {
			t.Fatal(err)
		}
		jobs, err := s.Jobs()
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 3 && jobs[0].State == writeback.Synced && jobs[1].State == writeback.Synced && jobs[2].State == writeback.Synced {
			for name, want := range map[string]string{"/done.txt": "aXYZe", "/Album/Mới/Bản sao.txt": "copy", "/Album/original.txt": "edit"} {
				e, err := p.Stat(ctx, name)
				if err != nil {
					t.Fatal(name, err)
				}
				b, err = p.ReadRangeExact(ctx, e, 0, e.Size)
				if err != nil || string(b) != want {
					t.Fatalf("%s: %q %v", name, b, err)
				}
			}
			removeFile("done.txt")
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	jobs, _ := s.Jobs()
	t.Fatal(jobs)
}
