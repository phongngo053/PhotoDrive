package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Ordinary developer builds do not require an installer in the source tree.
var winfspMSI []byte

//go:embed winfsp.sha256
var winfspHash string

func driveDialog(message string, flags uint32) (int32, error) {
	body, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return 0, err
	}
	title, _ := windows.UTF16PtrFromString("PhotoDrive")
	return windows.MessageBox(0, body, title, flags|windows.MB_SETFOREGROUND)
}

func startupError(desktop bool, err error) {
	if desktop {
		_, _ = driveDialog(err.Error(), windows.MB_ICONERROR)
	}
	log.Fatal(err)
}

func checkDriveLetter(mount string) error {
	if len(mount) != 2 || mount[1] != ':' {
		return nil // Directory mounts are handled by WinFsp.
	}
	letter := strings.ToUpper(mount)[0]
	if letter < 'A' || letter > 'Z' {
		return fmt.Errorf("Ký tự ổ đĩa không hợp lệ (%s).", mount)
	}
	drives, err := windows.GetLogicalDrives()
	if err != nil {
		return fmt.Errorf("Không kiểm tra được ổ %s %w", mount, err)
	}
	if drives&(1<<(letter-'A')) != 0 {
		return fmt.Errorf("Ổ %s đang được sử dụng. Nếu PhotoDrive đã chạy, hãy mở ổ trong File Explorer hoặc chọn “Tháo ổ và thoát” từ biểu tượng PhotoDrive trước khi kết nối lại.", mount)
	}
	return nil
}

// cgofuse caches its first DLL lookup, even on failure. Load the registered
// runtime by absolute path before cgofuse starts and keep it for this process.
func loadWinFsp() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\WinFsp`, registry.QUERY_VALUE|registry.WOW64_32KEY)
	if err != nil {
		return err
	}
	defer k.Close()
	dir, _, err := k.GetStringValue("InstallDir")
	if err != nil {
		return err
	}
	arch := map[string]string{"amd64": "x64", "386": "x86", "arm64": "a64"}[runtime.GOARCH]
	if !filepath.IsAbs(dir) || arch == "" {
		return errors.New("Cấu hình WinFsp không hợp lệ.")
	}
	_, err = windows.LoadLibraryEx(filepath.Join(dir, "bin", "winfsp-"+arch+".dll"), 0,
		windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return err
}

func ensureWinFsp(probe func() error, install func() error) error {
	err := probe()
	if err == nil {
		return nil
	}
	if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) && !errors.Is(err, windows.ERROR_MOD_NOT_FOUND) {
		return fmt.Errorf("Không thể nạp WinFsp. Hãy kiểm tra bản cài đặt WinFsp trên máy. %w", err)
	}
	if install == nil {
		return errors.New("Cần WinFsp để tạo ổ đĩa. Hãy mở PhotoDrive.exe từ bản phát hành chính thức hoặc cài WinFsp từ https://winfsp.dev/rel/")
	}
	if err := install(); err != nil {
		return err
	}
	if err := probe(); err != nil {
		return fmt.Errorf("Chưa nạp được WinFsp sau khi cài đặt. Hãy khởi động lại Windows rồi mở lại PhotoDrive. %w", err)
	}
	return nil
}

func installWinFsp(mount string) error {
	const idYes = 6
	answer, err := driveDialog(fmt.Sprintf("Để tạo ổ %s, PhotoDrive cần cài WinFsp một lần trên máy này.\n\nBộ cài đã có sẵn. Windows có thể yêu cầu quyền quản trị. Sau khi cài xong, PhotoDrive sẽ tiếp tục kết nối.\n\nBạn muốn cài WinFsp ngay bây giờ không?", mount),
		windows.MB_YESNO|windows.MB_ICONINFORMATION|windows.MB_DEFBUTTON2)
	if err != nil {
		return err
	}
	if answer != idYes {
		return context.Canceled
	}
	return runBundledMSI(winfspMSI, func(path string) error {
		systemDir, err := windows.GetSystemDirectory()
		if err != nil {
			return err
		}
		// Only Windows Installer may request elevation. Keep the drive in
		// the same user session as Explorer and never restart automatically.
		cmd := exec.Command(filepath.Join(systemDir, "msiexec.exe"), "/i", path, "/qb", "/norestart")
		cmd.Dir = systemDir
		if err := cmd.Run(); err != nil {
			if cmd.ProcessState != nil {
				switch cmd.ProcessState.ExitCode() {
				case 1602, 1223:
					return context.Canceled
				case 3010, 1641:
					return errors.New("Đã cài WinFsp. Hãy khởi động lại Windows rồi mở lại PhotoDrive.")
				}
			}
			return fmt.Errorf("Không cài được WinFsp. Hãy kiểm tra quyền quản trị và thử lại. %w", err)
		}
		return nil
	})
}

func runBundledMSI(data []byte, run func(string) error) error {
	dir, err := os.MkdirTemp("", "PhotoDrive-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	path := filepath.Join(dir, "winfsp.msi")
	defer os.Remove(path)
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	// Verify the extracted bytes and deny writes/deletion until msiexec exits.
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if fmt.Sprintf("%X", hash.Sum(nil)) != strings.TrimSpace(winfspHash) {
		return errors.New("Bộ cài WinFsp bị lỗi. Hãy tải lại PhotoDrive từ nguồn tin cậy.")
	}
	return run(path)
}
