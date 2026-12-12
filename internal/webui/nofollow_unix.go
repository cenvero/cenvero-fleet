// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package webui

import (
	"os"
	"syscall"
)

// oNoFollow makes a local write/upload open refuse to follow a symlinked final
// component (fails with ELOOP), so a symlink at the destination can't redirect a
// clobber outside the intended path. A no-op on platforms without O_NOFOLLOW.
const oNoFollow = syscall.O_NOFOLLOW

// oNonBlock keeps a read-only open of a FIFO (or a device) from waiting for a
// writer: the open returns at once and the handle's type is checked before
// anything is read from it. It has no effect on regular files.
const oNonBlock = syscall.O_NONBLOCK

// fileID is a file's identity: the device and inode it lives on.
type fileID struct{ dev, ino uint64 }

// fileIdentity returns info's device and inode when the platform reports them.
func fileIdentity(info os.FileInfo) (fileID, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fileID{}, false
	}
	return fileID{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true // #nosec G115 -- Dev is a device number; only compared for equality
}
