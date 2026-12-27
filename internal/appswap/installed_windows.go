// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appswap

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
	"golang.org/x/sys/windows/registry"
)

// entry is what the installer has written into the list of installed apps; its
// name comes from AppId in apps/windows/installer/Fleet.iss.
const entry = `Software\Microsoft\Windows\CurrentVersion\Uninstall\{242A1CF2-1AE2-4E7F-B56A-18FFFD8FF3A3}_is1`

// noteInstalled puts the version and the size of app into the list of installed
// apps. An app that was only unpacked has no entry there, and needs none.
func noteInstalled(name, app, version string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, name, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open the entry under installed apps: %w", err)
	}
	defer key.Close()
	// The entry of the installed copy is no business of another one.
	if place, _, err := key.GetStringValue("InstallLocation"); err != nil || !sameFolder(place, filepath.Dir(app)) {
		return nil
	}
	var size int64
	err = filepath.WalkDir(app, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err == nil {
			size += info.Size()
		}
		return err
	})
	if err != nil {
		return err
	}
	var major, minor uint32
	if _, err := fmt.Sscanf(strings.TrimPrefix(semver.MajorMinor("v"+version), "v"), "%d.%d", &major, &minor); err != nil {
		return fmt.Errorf("the version %q cannot be read: %w", version, err)
	}
	return errors.Join(
		key.SetStringValue("DisplayVersion", version),
		key.SetDWordValue("VersionMajor", major), key.SetDWordValue("MajorVersion", major),
		key.SetDWordValue("VersionMinor", minor), key.SetDWordValue("MinorVersion", minor),
		key.SetDWordValue("EstimatedSize", uint32(size>>10)), // #nosec G115 -- limited by maxUnpacked
	)
}
