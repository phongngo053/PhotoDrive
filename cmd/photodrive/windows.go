package main

import (
	"archive/zip"
	"context"
	_ "embed"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protect(data []byte, decrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty credential")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if decrypt {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return append([]byte(nil), buf...), nil
}
func saveSecret(dir, password string) error {
	b, err := protect([]byte(password), false)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "password.dpapi"))
}
func loadSecret(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "password.dpapi"))
	if err != nil {
		return "", err
	}
	plain, err := protect(b, true)
	defer clear(plain)
	return string(plain), err
}

func powershell(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd
}

//go:embed taskbar.ps1
var taskbarScript string

func windowCommand(ctx context.Context, script, mount string) *exec.Cmd {
	cmd := powershell(ctx, taskbarScript+"\n"+script)
	exe, _ := os.Executable()
	args := ""
	if driveLetter(mount) {
		args = " -desktop -mount " + mount
	}
	cmd.Env = append(os.Environ(), "PD_EXE="+exe, "PD_RELAUNCH_ARGS="+args)
	return cmd
}
func installShortcut(mount string) error {
	if len(mount) != 2 || mount[1] != ':' || !strings.Contains("ABCDEFGHIJKLMNOPQRSTUVWXYZ", strings.ToUpper(mount[:1])) {
		return errors.New("Send To requires a drive letter")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := powershell(context.Background(), `
 $ErrorActionPreference='Stop'
 $s=(New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path ([Environment]::GetFolderPath('SendTo')) 'PhotoDrive.lnk'))
 $s.TargetPath=$env:PD_EXE
 $s.Arguments='-mount '+$env:PD_MOUNT+' -send --'
 $s.Save()`)
	cmd.Env = append(os.Environ(), "PD_EXE="+exe, "PD_MOUNT="+mount)
	return cmd.Run()
}

// Send files to an already-mounted writable drive. Folder selections become ZIPs.
func send(mount, src string) error {
	root, err := windows.UTF16PtrFromString(mount + "\\")
	if err != nil {
		return err
	}
	var label [256]uint16
	if err = windows.GetVolumeInformation(root, &label[0], uint32(len(label)), nil, nil, nil, nil, 0); err != nil {
		return err
	}
	if windows.UTF16ToString(label[:]) != "PhotoDrive" {
		return errors.New("destination is not PhotoDrive")
	}
	return sendSelection(mount, src)
}
func sendSelection(mount, src string) error {
	src = filepath.Clean(src)
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("links are not supported")
	}
	name := filepath.Base(src)
	if st.IsDir() {
		name += ".zip"
	}
	tmp, err := os.CreateTemp("", "photodrive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if st.IsDir() {
		z := zip.NewWriter(tmp)
		err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return errors.New("project contains a link")
			}
			rel, err := filepath.Rel(filepath.Dir(src), p)
			if err != nil {
				return err
			}
			out, err := z.Create(filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(out, f)
			return err
		})
		if err = errors.Join(err, z.Close()); err != nil {
			return err
		}
		_, err = tmp.Seek(0, 0)
		if err != nil {
			return err
		}
	} else {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		return copyNew(mount, name, f)
	}
	return copyNew(mount, name, tmp)
}
func copyNew(mount, name string, in *os.File) error {
	out, err := os.OpenFile(filepath.Join(mount+"\\", name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err != nil {
		err = errors.Join(err, out.Truncate(0))
	}
	return errors.Join(err, out.Sync(), out.Close())
}

// Only hide a console owned solely by a double-clicked PhotoDrive process.
func hidePrivateConsole() func() {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	var pid uint32
	count, _, _ := kernel.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pid)), 1)
	hwnd, _, _ := kernel.NewProc("GetConsoleWindow").Call()
	if count != 1 || pid != uint32(os.Getpid()) || hwnd == 0 {
		return func() {}
	}
	show := windows.NewLazySystemDLL("user32.dll").NewProc("ShowWindow")
	show.Call(hwnd, windows.SW_HIDE)
	return func() { show.Call(hwnd, windows.SW_SHOW) }
}
