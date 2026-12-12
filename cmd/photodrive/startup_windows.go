package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func driveLetter(mount string) bool {
	return len(mount) == 2 && mount[1] == ':' &&
		(mount[0] >= 'A' && mount[0] <= 'Z' || mount[0] >= 'a' && mount[0] <= 'z')
}

// Only the executable and drive letter belong in a login command. In particular,
// don't replay credentials, write-back or other options from the current session.
func startupCommand(exe, mount string) (string, error) {
	if !driveLetter(mount) || !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\"\r\n\x00") {
		return "", errors.New("invalid startup path or drive")
	}
	command := `"` + exe + `" -startup -mount ` + strings.ToUpper(mount)
	if len(utf16.Encode([]rune(command))) > 260 {
		return "", errors.New("startup command exceeds Windows Run limit")
	}
	return command, nil
}

type startupEntry struct {
	path, command string
}

func (s startupEntry) enabled() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, s.path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	value, _, err := key.GetStringValue("PhotoDrive")
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return strings.EqualFold(value, s.command), err
}

func (s startupEntry) set(enable bool) error {
	if s.command == "" {
		return errors.New("startup unavailable")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, s.path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if enable {
		return key.SetStringValue("PhotoDrive", s.command)
	}
	// An instance for another drive may have replaced our registration.
	value, _, err := key.GetStringValue("PhotoDrive")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil || !strings.EqualFold(value, s.command) {
		return err
	}
	return key.DeleteValue("PhotoDrive")
}

func configureStartup(ui *trayOptions) startupEntry {
	if ui.Writable || ui.Offline || !driveLetter(ui.Mount) {
		return startupEntry{}
	}
	entry := startupEntry{path: runKey}
	exe, err := os.Executable()
	if err == nil {
		entry.command, err = startupCommand(exe, ui.Mount)
	}
	if err == nil {
		ui.StartupEnabled, err = entry.enabled()
	}
	ui.StartupAvailable = err == nil
	return entry
}

// A pinned PhotoDrive shortcut should raise the existing window, even when
// the user has hidden it in the notification area.
func showRunningDrive(mount string, background bool) bool {
	if !driveLetter(mount) {
		return false
	}
	name, _ := windows.UTF16PtrFromString(`Local\PhotoDrive.Show.` + strings.ToUpper(mount[:1]))
	handle, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	return background || windows.SetEvent(handle) == nil
}
