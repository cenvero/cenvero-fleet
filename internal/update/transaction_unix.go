// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package update

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openUpdateLockFile opens (creating if needed) the update transaction lock
// file without following a symlink planted at its path.
func openUpdateLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600) // #nosec G304 -- fixed name under the config dir; O_NOFOLLOW refuses a planted symlink
}

// tryUpdateFileLock takes a non-blocking exclusive flock on file. flock locks
// belong to the open file description, so a second open of the same lock file
// conflicts even inside one process, and the kernel drops the lock when the
// holder exits or crashes.
func tryUpdateFileLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}

// checkTrustedOwner refuses a file or directory that someone other than the
// user running fleet (or root) could have written: it must be owned by the
// effective uid or by root and carry no group or other write bit. A regular
// file must also have exactly one link, so a hard link to a file owned by
// someone else cannot stand in for it.
func checkTrustedOwner(path string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot read file ownership", path)
	}
	euid := os.Geteuid()
	if int(st.Uid) != euid && st.Uid != 0 {
		return fmt.Errorf("%s is owned by uid %d, not by the user running fleet (uid %d) or root", path, st.Uid, euid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others (mode %04o)", path, info.Mode().Perm())
	}
	if info.Mode().IsRegular() && st.Nlink != 1 {
		return fmt.Errorf("%s has %d hard links", path, st.Nlink)
	}
	return nil
}

// preserveOwner gives path the owner and group of the file described by info.
// It is best effort: a non-root user can only keep a group they belong to,
// and the caller has already set the permission bits explicitly.
func preserveOwner(path string, info os.FileInfo) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	_ = os.Lchown(path, int(st.Uid), int(st.Gid))
}

// pathOwnerUID returns the uid that owns path.
func pathOwnerUID(path string) (int, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false, nil
	}
	return int(st.Uid), true, nil
}

// checkTrustedAncestor accepts a directory above the root-owned update state
// directory when only root or the user running fleet can rename entries in
// it: owned by one of them and not writable by group or others, or a sticky
// directory (like /tmp), where only an entry's owner can rename it.
func checkTrustedAncestor(path string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot read file ownership", path)
	}
	euid := os.Geteuid()
	if int(st.Uid) != euid && st.Uid != 0 {
		return fmt.Errorf("%s is owned by uid %d, not by the user running fleet (uid %d) or root", path, st.Uid, euid)
	}
	if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("%s is writable by group or others (mode %04o)", path, info.Mode().Perm())
	}
	return nil
}
