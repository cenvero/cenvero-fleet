// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/update"
)

func TestDetectInstallManager(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want InstallManager
	}{
		{name: "apple silicon homebrew", path: "/opt/homebrew/bin/fleet", want: InstallManagerHomebrew},
		{name: "intel homebrew cellar", path: "/usr/local/Cellar/cenvero-fleet/2.4.1/bin/fleet", want: InstallManagerHomebrew},
		{name: "linuxbrew", path: "/home/linuxbrew/.linuxbrew/bin/fleet", want: InstallManagerHomebrew},
		{name: "winget user package", path: `C:\Users\operator\AppData\Local\Microsoft\WinGet\Packages\Cenvero.Fleet_Microsoft.Winget.Source_8wekyb3d8bbwe\fleet.exe`, want: InstallManagerWinGet},
		{name: "winget user alias", path: `C:\Users\operator\AppData\Local\Microsoft\WinGet\Links\fleet.exe`, want: InstallManagerWinGet},
		{name: "winget machine package", path: `C:\Program Files\WinGet\Packages\Cenvero.Fleet\fleet.exe`, want: InstallManagerWinGet},
		{name: "powershell installer", path: `C:\Users\operator\.local\bin\fleet.exe`, want: InstallManagerSelfManaged},
		{name: "home linuxbrew", path: "/home/op/.linuxbrew/bin/fleet", want: InstallManagerHomebrew},
		{name: "homebrew cask", path: "/usr/local/Caskroom/cenvero-fleet/2.4.0/fleet", want: InstallManagerHomebrew},
		{name: "winget x86 machine alias", path: `C:\Program Files (x86)\WinGet\Links\fleet.exe`, want: InstallManagerWinGet},
		// FND-0429: a directory that only shares a name with a package manager's.
		{name: "own directory named homebrew", path: "/home/op/src/homebrew/bin/fleet", want: InstallManagerSelfManaged},
		{name: "own directory named cellar", path: "/Users/op/Cellar/fleet/fleet", want: InstallManagerSelfManaged},
		{name: "own directory named linuxbrew", path: "/srv/linuxbrew/fleet", want: InstallManagerSelfManaged},
		{name: "own directory named winget links", path: `D:\tools\winget\links\fleet.exe`, want: InstallManagerSelfManaged},
		{name: "unix self managed", path: "/usr/local/bin/fleet", want: InstallManagerSelfManaged},
	}

	// These paths are classified by name alone. The machine's own files and
	// registry must not take part: on a host where /usr/local/bin/fleet is a
	// Homebrew link, the real lookups would answer Homebrew.
	noSymlinks := func(p string) (string, error) { return p, nil }
	notRegistered := func(string) bool { return false }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := detectInstallManager(tt.path, noSymlinks, notRegistered); got != tt.want {
				t.Fatalf("detectInstallManager(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestInstallManagerCommands(t *testing.T) {
	t.Parallel()

	if got := InstallManagerHomebrew.UpgradeCommand(); got != "brew update && brew upgrade cenvero-fleet" {
		t.Fatalf("Homebrew upgrade command = %q", got)
	}
	if got := InstallManagerWinGet.UpgradeCommand(); !strings.Contains(got, "winget upgrade") || !strings.Contains(got, WinGetPackageIdentifier) {
		t.Fatalf("WinGet upgrade command = %q", got)
	}
	if got := InstallManagerWinGet.UninstallCommand(); !strings.Contains(got, "winget uninstall") || !strings.Contains(got, WinGetPackageIdentifier) {
		t.Fatalf("WinGet uninstall command = %q", got)
	}
	if got := InstallManagerSelfManaged.UpgradeCommand(); got != "fleet update apply" {
		t.Fatalf("self-managed upgrade command = %q", got)
	}
	if InstallManagerSelfManaged.ManagesController() {
		t.Fatal("self-managed install unexpectedly reports external controller ownership")
	}
}

func TestWindowsPathDetectionIsHostIndependent(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("covered by Windows path semantics directly")
	}
	path := `C:\Users\operator\AppData\Local\Microsoft\WinGet\Packages\Cenvero.Fleet\fleet.exe`
	if got := DetectInstallManager(path); got != InstallManagerWinGet {
		t.Fatalf("Windows path detection on %s host = %q", runtime.GOOS, got)
	}
}

func TestPackageManagerAllowsManagedAgentAutoUpdatePolicy(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig(t.TempDir())
	cfg.Updates.Channel = "stable"
	cfg.Updates.Policy = update.PolicyAutoUpdate
	for _, manager := range []InstallManager{InstallManagerHomebrew, InstallManagerWinGet} {
		for _, issue := range configStructuralIssues(&cfg, manager) {
			if issue.Field == "updates.policy" {
				t.Fatalf("%s install incorrectly rejected managed-agent auto-update: %s", manager, issue.Description)
			}
		}
	}
}

func TestDetectInstallManagerResolvesHomebrewSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := filepath.Join(root, "usr", "local", "Cellar", "cenvero-fleet", "2.4.1", "bin", "fleet")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("test"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "usr", "local", "bin", "fleet")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := DetectInstallManager(link); got != InstallManagerHomebrew {
		t.Fatalf("DetectInstallManager(Homebrew symlink) = %q, want %q", got, InstallManagerHomebrew)
	}
}

// FND-0429: the file decides, not the package manager's directory it is linked
// from.
func TestDetectInstallManagerJudgesTheLinkedFile(t *testing.T) {
	t.Parallel()
	notRegistered := func(string) bool { return false }
	for link, target := range map[string]string{
		"/opt/homebrew/bin/fleet":                                    "/Users/op/src/fleet/fleet",
		`C:\Users\op\AppData\Local\Microsoft\WinGet\Links\fleet.exe`: `D:\src\fleet\fleet.exe`,
	} {
		resolve := func(string) (string, error) { return target, nil }
		if got := detectInstallManager(link, resolve, notRegistered); got != InstallManagerSelfManaged {
			t.Errorf("%s linked to %s = %q, want %q", link, target, got, InstallManagerSelfManaged)
		}
		// Without an answer about the target, the link's place is all there is.
		unresolved := func(string) (string, error) { return "", os.ErrPermission }
		if got := detectInstallManager(link, unresolved, notRegistered); !got.ManagesController() {
			t.Errorf("%s with an unknown target = %q, want its package manager", link, got)
		}
	}
}
