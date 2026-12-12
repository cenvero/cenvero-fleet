// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// testUninstallRegistryBase holds the test's stand-in for the Apps & Features
// Uninstall list. It is outside the real list, so nothing the test creates
// appears there or in the install manager's own lookups, even if the test is
// killed before its cleanup runs.
const testUninstallRegistryBase = `Software\Cenvero Fleet Tests`

func TestRegisteredWinGetLocationOwnsOnlyRegisteredExecutable(t *testing.T) {
	parentPath := fmt.Sprintf(`%s\Uninstall-%d-%d`, testUninstallRegistryBase, os.Getpid(), time.Now().UnixNano())
	name := WinGetPackageIdentifier + "_Test"
	keyPath := parentPath + `\` + name
	key, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		t.Fatalf("create test uninstall registration: %v", err)
	}
	t.Cleanup(func() {
		// Children before parents: DeleteKey refuses a key with subkeys.
		for _, p := range []string{keyPath, parentPath} {
			if err := registry.DeleteKey(registry.CURRENT_USER, p); err != nil && !errors.Is(err, registry.ErrNotExist) {
				t.Errorf("delete test registry key HKCU\\%s: %v", p, err)
			}
		}
		// Only succeeds when no other run's key is left under it.
		_ = registry.DeleteKey(registry.CURRENT_USER, testUninstallRegistryBase)
	})

	installDir := filepath.Join(t.TempDir(), "custom-winget-location")
	registeredExecutable := filepath.Join(installDir, "fleet.exe")
	separateExecutable := filepath.Join(t.TempDir(), ".local", "bin", "fleet.exe")
	if err := key.SetStringValue("WinGetPackageIdentifier", WinGetPackageIdentifier); err != nil {
		_ = key.Close()
		t.Fatal(err)
	}
	if err := key.SetStringValue("InstallLocation", installDir); err != nil {
		_ = key.Close()
		t.Fatal(err)
	}
	if err := key.Close(); err != nil {
		t.Fatal(err)
	}

	root := uninstallRegistryRoot{
		key:    registry.CURRENT_USER,
		path:   parentPath,
		access: registry.QUERY_VALUE | registry.ENUMERATE_SUB_KEYS,
	}
	if !registeredWinGetLocationOwns(root, name, registeredExecutable) {
		t.Fatalf("custom WinGet location did not own %s", registeredExecutable)
	}
	if registeredWinGetLocationOwns(root, name, separateExecutable) {
		t.Fatalf("WinGet registration incorrectly owned separate executable %s", separateExecutable)
	}
	if !registeredWinGetExecutableIn([]uninstallRegistryRoot{root}, registeredExecutable) {
		t.Fatal("registration enumeration did not detect the custom WinGet executable")
	}
	if registeredWinGetExecutableIn([]uninstallRegistryRoot{root}, separateExecutable) {
		t.Fatal("registration enumeration misclassified a separate self-managed executable")
	}
	if isRegisteredWinGetExecutable(registeredExecutable) {
		t.Fatal("the real Apps & Features list saw the test's registration")
	}
}
