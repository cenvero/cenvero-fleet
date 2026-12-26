// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import "os"

// chmodLocalEntry sets the mode of the entry name of dir. Windows only has the
// read-only attribute, which os.Root changes on the entry itself, never on what
// a link points at.
func chmodLocalEntry(dir *os.Root, name string, _ os.FileInfo, mode uint32) error {
	return dir.Chmod(name, chmodFileMode(mode))
}

// openedFolderPath returns "": Windows has no path for an open folder that a
// child process could be started in.
func openedFolderPath(*os.File) string { return "" }

// ownLink cannot tell whose a link is from an os.FileInfo. Creating one needs a
// privilege or developer mode on Windows.
func ownLink(os.FileInfo) bool { return true }
