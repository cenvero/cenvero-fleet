// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func openedPath(f *os.File) (string, error) { return HandlePath(windows.Handle(f.Fd())) }

// HandlePath returns the path Windows gives for an open file or folder. Some
// virtual drives have none.
func HandlePath(h windows.Handle) (string, error) {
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
	p := windows.UTF16ToString(buf)
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(p, `\\?\`), nil
}
