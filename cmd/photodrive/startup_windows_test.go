package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func TestStartupCommand(t *testing.T) {
	exe := `C:\Ứng dụng\PhotoDrive.exe`
	got, err := startupCommand(exe, "r:", true)
	if err != nil || got != `"C:\Ứng dụng\PhotoDrive.exe" -startup -mount R:` {
		t.Fatal(got, err)
	}
	if ro, err := startupCommand(exe, "r:", false); err != nil || ro != got+" -writeback=false" {
		t.Fatal(ro, err)
	}
	for _, bad := range []string{"", "P", "1:", "P: -writeback", "P:\\"} {
		if _, err := startupCommand(exe, bad, true); err == nil {
			t.Fatal("accepted invalid drive", bad)
		}
	}
	for _, bad := range []string{"PhotoDrive.exe", exe + `" -pass`, exe + strings.Repeat("a", 260)} {
		if _, err := startupCommand(bad, "P:", true); err == nil {
			t.Fatal("accepted invalid path", bad)
		}
	}
}

func TestStartupPreference(t *testing.T) {
	// Never modify the actual Run key in tests.
	path := fmt.Sprintf(`Software\PhotoDriveTest-%d`, os.Getpid())
	s := startupEntry{path, `"C:\PhotoDrive.exe" -startup -mount R:`}
	defer registry.DeleteKey(registry.CURRENT_USER, path)
	for _, want := range []bool{true, true, false, false} {
		if err := s.set(want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.enabled(); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	other := startupEntry{path, `"C:\Other\PhotoDrive.exe" -startup -mount P:`}
	if err := other.set(true); err != nil {
		t.Fatal(err)
	}
	if err := s.set(false); err != nil {
		t.Fatal(err)
	}
	if got, err := other.enabled(); err != nil || !got {
		t.Fatal(got, err)
	}
}

func TestReopenRunningDrive(t *testing.T) {
	name, _ := windows.UTF16PtrFromString(`Local\PhotoDrive.Show.Z`)
	h, err := windows.CreateEvent(nil, 0, 0, name)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	for _, background := range []bool{true, false} {
		if !showRunningDrive("z:", background) {
			t.Fatal("running drive not found")
		}
		result, err := windows.WaitForSingleObject(h, 0)
		if err != nil || (result == windows.WAIT_OBJECT_0) == background {
			t.Fatalf("background=%v wait=%d err=%v", background, result, err)
		}
	}
}
