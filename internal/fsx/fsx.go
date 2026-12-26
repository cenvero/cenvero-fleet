// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package fsx holds the few file operations that need care on Windows.
package fsx

import (
	"os"
	"time"
)

// replacePatience is how long Replace keeps trying. The files it is used for are
// read in one go, so nobody holds one for long.
const replacePatience = 2 * time.Second

// Replace renames the finished temporary file tmp to path, over an existing
// file. On Windows that fails while another process has the file open, such as a
// second fleet command reading the settings this one is saving, so it is tried
// again for a moment there.
func Replace(tmp, path string) error {
	pause := 5 * time.Millisecond
	for deadline := time.Now().Add(replacePatience); ; {
		err := os.Rename(tmp, path)
		if err == nil || !heldOpen(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(pause)
		pause = min(2*pause, 100*time.Millisecond)
	}
}

// PinIdentity makes info keep the identity of the file it describes, for a
// comparison with a later one. On Windows an info that was read by path looks
// the identity up only when it is first given to os.SameFile. By then another
// file may have the name, and the two would be taken for one.
func PinIdentity(info os.FileInfo) { _ = os.SameFile(info, info) }

// StatPinned is os.Stat with PinIdentity.
func StatPinned(path string) (os.FileInfo, error) {
	// codeql[go/path-injection] only the metadata of a path fleet built or the operator chose is read
	info, err := os.Stat(path)
	if err == nil {
		PinIdentity(info)
	}
	return info, err
}
