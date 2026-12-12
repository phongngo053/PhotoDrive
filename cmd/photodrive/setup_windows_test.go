package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestEnsureWinFsp(t *testing.T) {
	missing := windows.ERROR_FILE_NOT_FOUND
	for _, tt := range []struct {
		name                           string
		first, installErr, after, want error
		probes, installs               int
	}{
		{"installed", nil, nil, nil, nil, 1, 0},
		{"missing", missing, nil, nil, nil, 2, 1},
		{"missing DLL", windows.ERROR_MOD_NOT_FOUND, nil, nil, nil, 2, 1},
		{"denied", windows.ERROR_ACCESS_DENIED, nil, nil, windows.ERROR_ACCESS_DENIED, 1, 0},
		{"cancel", missing, context.Canceled, nil, context.Canceled, 1, 1},
		{"failed", missing, windows.ERROR_INSTALL_FAILURE, nil, windows.ERROR_INSTALL_FAILURE, 1, 1},
		{"still missing", missing, nil, missing, missing, 2, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			probes, installs := 0, 0
			err := ensureWinFsp(func() error {
				probes++
				if probes == 1 {
					return tt.first
				}
				return tt.after
			}, func() error {
				installs++
				return tt.installErr
			})
			if !errors.Is(err, tt.want) || probes != tt.probes || installs != tt.installs {
				t.Fatalf("probes=%d, installs=%d, err=%v", probes, installs, err)
			}
		})
	}
	if err := ensureWinFsp(func() error { return missing }, nil); err == nil || !strings.Contains(err.Error(), "WinFsp") {
		t.Fatal("missing noninteractive setup instructions")
	}
}

func TestCheckDriveLetter(t *testing.T) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if checkDriveLetter(strings.ToLower(filepath.VolumeName(dir))) == nil || checkDriveLetter("1:") == nil {
		t.Fatal("occupied or invalid letter accepted")
	}
	if err := checkDriveLetter(filepath.Join(dir, "mount")); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledWinFsp(t *testing.T) {
	if os.Getenv("PHOTODRIVE_TEST_ALBUM") != "1" {
		t.Skip("requires WinFsp and PHOTODRIVE_TEST_ALBUM=1")
	}
	if err := ensureWinFsp(loadWinFsp, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRejectCorruptMSI(t *testing.T) {
	if err := runBundledMSI([]byte("bad"), func(string) error {
		t.Fatal("launched invalid installer")
		return nil
	}); err == nil || !strings.Contains(err.Error(), "WinFsp") {
		t.Fatal(err)
	}
}

func TestBundle(t *testing.T) {
	if len(winfspMSI) == 0 {
		t.Skip("requires -tags winfsp_bundle")
	}
	var file string
	err := runBundledMSI(winfspMSI, func(path string) error {
		file = path
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Fatal("installer can be modified")
		}
		// Open the package as a read-only database. Never install in tests.
		cmd := powershell(t.Context(), `$ErrorActionPreference = 'Stop'
			$installer = New-Object -ComObject WindowsInstaller.Installer
			$db = $installer.OpenDatabase($env:PD_TEST_MSI,0)
			$view = $db.OpenView("SELECT Value FROM Property WHERE Property='ProductName'")
			$view.Execute()
			$view.Fetch().StringData(1)`)
		cmd.Env = append(os.Environ(), "PD_TEST_MSI="+path)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "WinFsp") {
			t.Fatalf("MSI database: %v %s", err, out)
		}
		return context.Canceled
	})
	if err != context.Canceled || file == "" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatal("installer left on disk", err)
	}
}
