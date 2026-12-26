// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// chmodLocalEntry sets the mode of the entry name of dir, which was listed as
// want and is not a symlink. The entry is pinned first with a descriptor that
// needs no permission on it (a file nobody may read can still be given a new
// mode by its owner), and the change goes to what was pinned.
func chmodLocalEntry(dir *os.Root, name string, want os.FileInfo, mode uint32) error {
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	fd, err := unix.Openat(int(d.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0) // #nosec G115 -- a descriptor fits an int
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name) // #nosec G115 -- a descriptor is never negative here
	defer f.Close()
	if got, err := f.Stat(); err != nil {
		return err
	} else if !os.SameFile(want, got) {
		return errors.New("the entry was replaced meanwhile")
	}
	// fchmod refuses such a descriptor. Its /proc path works on every kernel;
	// without /proc there is fchmodat2 (Linux 6.6).
	err = unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
	if errors.Is(err, unix.ENOENT) {
		return unix.Fchmodat(fd, "", mode, unix.AT_EMPTY_PATH)
	}
	return err
}

// openedFolderPath returns a path that leads to the opened folder f itself,
// also in a child process while f is open.
func openedFolderPath(f *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10)
}
