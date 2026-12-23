// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// WinGetPackageIdentifier is the stable Windows Package Manager identifier for
// the Cenvero Fleet controller.
const WinGetPackageIdentifier = "Cenvero.Fleet"

// InstallManager identifies who owns the controller executable. Package-manager
// installs must never be modified or removed by Fleet's built-in self-updater.
type InstallManager string

const (
	InstallManagerSelfManaged InstallManager = "self-managed"
	InstallManagerHomebrew    InstallManager = "homebrew"
	InstallManagerWinGet      InstallManager = "winget"
)

// DisplayName returns the name used in operator-facing guidance.
func (m InstallManager) DisplayName() string {
	switch m {
	case InstallManagerHomebrew:
		return "Homebrew"
	case InstallManagerWinGet:
		return "WinGet"
	default:
		return "Fleet"
	}
}

// ManagesController reports whether an external package manager owns the
// controller executable.
func (m InstallManager) ManagesController() bool {
	return m == InstallManagerHomebrew || m == InstallManagerWinGet
}

// UpgradeCommand returns the command that owns controller upgrades for this
// installation method.
func (m InstallManager) UpgradeCommand() string {
	switch m {
	case InstallManagerHomebrew:
		return "brew update && brew upgrade cenvero-fleet"
	case InstallManagerWinGet:
		return "winget upgrade --id " + WinGetPackageIdentifier + " --exact --source winget"
	default:
		return "fleet update apply"
	}
}

// UninstallCommand returns the package-manager command that removes the
// controller executable. Self-managed installs have no external command.
func (m InstallManager) UninstallCommand() string {
	switch m {
	case InstallManagerHomebrew:
		return "brew uninstall cenvero-fleet"
	case InstallManagerWinGet:
		return "winget uninstall --id " + WinGetPackageIdentifier + " --exact --source winget"
	default:
		return ""
	}
}

// DetectInstallManager identifies ownership from the executable location and,
// on Windows, WinGet's package registration. The registration check matters for
// portable packages installed with a custom --location outside WinGet's default
// package roots.
func DetectInstallManager(executablePath string) InstallManager {
	return detectInstallManager(executablePath, filepath.EvalSymlinks, isRegisteredWinGetExecutable)
}

// detectInstallManager is DetectInstallManager with the host lookups passed
// in: resolve follows symlinks on the filesystem and registered checks
// WinGet's registration. Tests pass stand-ins so the answer does not depend on
// what is installed on the machine running them.
func detectInstallManager(executablePath string, resolve func(string) (string, error), registered func(string) bool) InstallManager {
	// The file itself decides, not the link it was started through: Homebrew
	// and WinGet put links to their packages in a bin directory, and a user can
	// link a self-managed binary there too.
	resolvedPath, err := resolve(executablePath)
	if err != nil {
		resolvedPath = executablePath
	}
	if manager := detectInstallManagerPath(resolvedPath); manager.ManagesController() {
		return manager
	}

	// WinGet's Apps & Features registration covers portable packages installed
	// at a custom --location outside the standard package roots.
	if registered(executablePath) || (resolvedPath != executablePath && registered(resolvedPath)) {
		return InstallManagerWinGet
	}
	return InstallManagerSelfManaged
}

// The layouts of package-manager installs, matched on a lowercased path with
// forward slashes. A directory that only shares a name with one of them (a
// checkout in ~/homebrew, say) is not an install. public/install.sh knows the
// Homebrew ones too.
var (
	// A default prefix, or a keg (Cellar/<formula>/<version>/bin/fleet) or cask
	// (Caskroom/<cask>/<version>/fleet) under any prefix.
	homebrewLayout = regexp.MustCompile(`^/opt/homebrew/|/\.linuxbrew/|/cellar/[^/]+/[^/]+/bin/[^/]+$|/caskroom/[^/]+/[^/]+/[^/]+$`)
	// WinGet's portable roots: per user under LocalAppData, per machine under
	// Program Files.
	wingetLayout = regexp.MustCompile(`(/appdata/local/microsoft|^[a-z]:/program files( \(x86\))?)/winget/(packages/[^/]+|links)/`)
)

func detectInstallManagerPath(executablePath string) InstallManager {
	p := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(executablePath))))
	p = strings.ReplaceAll(p, `\`, "/")
	switch {
	case homebrewLayout.MatchString(p):
		return InstallManagerHomebrew
	case wingetLayout.MatchString(p):
		return InstallManagerWinGet
	default:
		return InstallManagerSelfManaged
	}
}

// RuntimeInstallManager checks the currently running controller executable.
func RuntimeInstallManager() InstallManager {
	executablePath, err := os.Executable()
	if err != nil {
		return InstallManagerSelfManaged
	}
	return DetectInstallManager(executablePath)
}

// Compatibility helpers retain the existing API while callers migrate to the
// generalized install-manager abstraction.
func IsHomebrewInstall(executablePath string) bool {
	return DetectInstallManager(executablePath) == InstallManagerHomebrew
}

func RuntimeIsHomebrewInstall() bool {
	return RuntimeInstallManager() == InstallManagerHomebrew
}

func IsWinGetInstall(executablePath string) bool {
	return DetectInstallManager(executablePath) == InstallManagerWinGet
}

func RuntimeIsWinGetInstall() bool {
	return RuntimeInstallManager() == InstallManagerWinGet
}

// UpgradeCommand returns the controller upgrade command for the runtime's
// installation method.
func UpgradeCommand() string {
	return RuntimeInstallManager().UpgradeCommand()
}
