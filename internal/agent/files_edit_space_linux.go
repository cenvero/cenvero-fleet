// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build linux

package agent

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func init() {
	fileCapability = linuxFileCapability
	setFileCapability = linuxSetFileCapability
}

// Filesystems that write every changed block to a new place (copy on write),
// by statfs f_type. Overwriting a file there needs free space for what is
// rewritten, and fallocate cannot reserve it.
const (
	zfsSuperMagic      = 0x2fc12fc1
	bcachefsSuperMagic = 0xca451a4e
)

// copyOnWriteFS takes f_type as uint32: it is int32 on some 32-bit
// platforms, where the magic numbers above 0x7fffffff would come out negative.
func copyOnWriteFS(fsType uint32) bool {
	switch fsType {
	case unix.BTRFS_SUPER_MAGIC, zfsSuperMagic, bcachefsSuperMagic:
		return true
	}
	return false
}

// reserveFileSpace makes sure the n bytes from offset off in f can be written
// without running out of space halfway, as far as the filesystem allows,
// without changing the file's size. Where blocks are rewritten in place
// (ext4, XFS without shared extents) fallocate allocates every hole and every
// byte past the end of the file in the range, which is then a real
// reservation. On a copy-on-write filesystem (btrfs, ZFS, bcachefs) the
// rewritten blocks need new space that fallocate does not reserve, so the
// filesystem must have n bytes free; that is a check, not a reservation, and
// XFS extents shared by a reflink copy are not detected. A write that still
// runs out of space is undone by installInPlace. Filesystems without
// fallocate skip that part.
func reserveFileSpace(f *os.File, off, n int64) error {
	if n <= 0 {
		return nil
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) {
		var sfs unix.Statfs_t
		if err := unix.Fstatfs(int(fd), &sfs); err == nil && copyOnWriteFS(uint32(sfs.Type)) { // #nosec G115 -- a file descriptor fits in int
			if free := sfs.Bavail * uint64(sfs.Bsize); free < uint64(n) { // #nosec G115 -- n > 0 and a block size is positive
				ferr = fmt.Errorf("%w: the filesystem rewrites every block to a new place and has %d bytes free, %d needed", unix.ENOSPC, free, n)
				return
			}
		}
		ferr = unix.Fallocate(int(fd), unix.FALLOC_FL_KEEP_SIZE, off, n) // #nosec G115 -- a file descriptor fits in int
	}); err != nil {
		return err
	}
	if errors.Is(ferr, unix.EOPNOTSUPP) || errors.Is(ferr, unix.ENOSYS) {
		return nil
	}
	return ferr
}

// capabilityXattr holds a file's capability set.
const capabilityXattr = "security.capability"

// linuxFileCapability reads f's capability set, or nil when it has none (or
// the filesystem keeps no extended attributes).
func linuxFileCapability(f *os.File) ([]byte, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return nil, err
	}
	var val []byte
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		val, gerr = getXattr(int(fd), capabilityXattr) // #nosec G115 -- a file descriptor fits in int
	}); err != nil {
		return nil, err
	}
	if errors.Is(gerr, unix.ENODATA) || errors.Is(gerr, unix.ENOTSUP) {
		return nil, nil
	}
	return val, gerr
}

// linuxSetFileCapability gives f the capability set caps.
func linuxSetFileCapability(f *os.File, caps []byte) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) {
		serr = unix.Fsetxattr(int(fd), capabilityXattr, caps, 0) // #nosec G115 -- a file descriptor fits in int
	}); err != nil {
		return err
	}
	return serr
}
