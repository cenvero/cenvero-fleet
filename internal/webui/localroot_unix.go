// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package webui

import (
	"errors"
	"os"
	"slices"

	"golang.org/x/sys/unix"
)

// openedInside reports whether the opened folder dir is a protected location or
// lies below one, by the identity of every folder above it. They are reached
// from the handle (".." of a folder is where it really is), so no name that
// could have been swapped is used.
func (g localGuard) openedInside(dir *os.Root) (bool, error) {
	protected := map[fileID][]pathLink{}
	for _, chain := range g.ids {
		for _, link := range chain {
			if len(link.rest) > 0 {
				continue
			}
			if id, ok := fileIdentity(link.info); ok {
				protected[id] = append(protected[id], link)
			}
		}
	}
	f, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer f.Close()
	var last fileID
	for up, n := ".", 0; ; up, n = up+"/..", n+1 {
		var st unix.Stat_t
		if err := unix.Fstatat(int(f.Fd()), up, &st, 0); err != nil { // #nosec G115 -- a descriptor fits an int
			if errors.Is(err, unix.ENAMETOOLONG) {
				return false, errPathTooLong
			}
			return false, &os.PathError{Op: "stat", Path: dir.Name() + "/" + up, Err: err}
		}
		id := fileID{dev: uint64(st.Dev), ino: uint64(st.Ino)} // #nosec G115 -- Dev is a device number; only compared for equality
		if slices.ContainsFunc(protected[id], g.unchanged) {
			return true, nil
		}
		if n > 0 && id == last {
			return false, nil // the file system root is its own parent
		}
		last = id
	}
}

// renameBetween renames the entry fromName of from to toName in to. The paths
// are only needed on Windows.
func renameBetween(from *os.Root, fromName, _ string, to *os.Root, toName, _ string) error {
	src, err := from.Open(".")
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := to.Open(".")
	if err != nil {
		return err
	}
	defer dst.Close()
	for {
		err := unix.Renameat(int(src.Fd()), fromName, int(dst.Fd()), toName) // #nosec G115 -- descriptors fit an int
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
