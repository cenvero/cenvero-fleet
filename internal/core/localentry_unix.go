// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix && !linux

package core

import (
	"fmt"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// chmodLocalEntry sets the mode of the entry name of dir, which was listed as a
// non-symlink. AT_SYMLINK_NOFOLLOW makes a link that has taken its place since
// get the mode itself, not what it points at.
func chmodLocalEntry(dir *os.Root, name string, _ os.FileInfo, mode uint32) error {
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return unix.Fchmodat(int(d.Fd()), name, mode, unix.AT_SYMLINK_NOFOLLOW) // #nosec G115 -- a descriptor fits an int
}

// openedFolderPath returns a path that leads to the opened folder f itself,
// also in a child process while f is open, or "" where there is none. macOS
// finds an entry by device and inode number below /.vol.
func openedFolderPath(f *os.File) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
}
