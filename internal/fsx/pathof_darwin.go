// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openedPath(f *os.File) (string, error) {
	buf := make([]byte, unix.PathMax)
	// The system writes into the buffer, so it has to stay where it is.
	var pin runtime.Pinner
	pin.Pin(&buf[0])
	defer pin.Unpin()
	if _, err := unix.FcntlInt(f.Fd(), unix.F_GETPATH, int(uintptr(unsafe.Pointer(&buf[0])))); err != nil { // #nosec G103 -- the call takes the address of a buffer
		return "", os.NewSyscallError("fcntl", err)
	}
	return unix.ByteSliceToString(buf), nil
}
