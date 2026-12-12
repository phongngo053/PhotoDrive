package vfs

import (
	"context"
	"github.com/winfsp/cgofuse/fuse"
	"os"
	"telecloud-capcut/internal/storage"
	"telecloud-capcut/internal/writeback"
	"testing"
	"time"
)

func TestRealWinFspWrite(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_MOUNT") != "1" {
		t.Skip("mount test disabled")
	}
	if _, err := os.Stat(`P:\`); !os.IsNotExist(err) {
		t.Skip("P: in use")
	}
	p := storage.NewMockProvider()
	s, err := writeback.Open(t.TempDir(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fs := NewLocalFS(s, nil, true)
	host := fuse.NewFileSystemHost(fs)
	done := make(chan bool, 1)
	go func() { done <- host.Mount("P:", []string{"-o", "volname=PhotoDriveTest", "-o", "uid=-1,gid=-1"}) }()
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
		if _, err = os.ReadDir(`P:\`); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(`P:\test.tmp`, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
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
	if err = os.Rename(`P:\test.tmp`, `P:\done.txt`); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(`P:\done.txt`)
	if err != nil || string(b) != "aXYZe" {
		t.Fatalf("local %q %v", b, err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if err = s.SyncNext(ctx); err != nil {
			t.Fatal(err)
		}
		if e, err := p.Stat(ctx, "/done.txt"); err == nil {
			b, err = p.ReadRangeExact(ctx, e, 0, 5)
			if err != nil || string(b) != "aXYZe" {
				t.Fatal(b, err)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	jobs, _ := s.Jobs()
	t.Fatal(jobs)
}
