// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package cli

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// pathResolvers turn an existing path into the one it really leads to; see
// localPathForms. EvalSymlinks does not follow junctions, and every Windows
// profile has some: "Application Data" and "Local Settings" in the home folder
// lead into AppData.
var pathResolvers = []func(string) (string, error){filepath.EvalSymlinks, finalPath}

// finalPath returns the path Windows gives for what p opens.
func finalPath(p string) (string, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	// No access is asked for, so a file that is in use or that this user may
	// not read has a path too. The flag is what opening a folder takes.
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h) //nolint:errcheck // nothing was written
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0) // #nosec G115 -- a small buffer
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			break
		}
		buf = make([]uint16, n+1)
	}
	final := windows.UTF16ToString(buf)
	if rest, ok := strings.CutPrefix(final, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(final, `\\?\`), nil
}
