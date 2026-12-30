// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const (
	marks      = true
	quarantine = "com.apple.quarantine"
)

// markForeign writes what the system calls quarantine: flags (0x0001 a download,
// 0x0080 not opened yet), the time in seconds as a hexadecimal number, the program,
// and the number of an entry in a list of downloads, which we don't keep.
func markForeign(f *os.File) {
	_ = unix.Fsetxattr(int(f.Fd()), quarantine, fmt.Appendf(nil, "0081;%08x;Fleet;", time.Now().Unix()), 0) // #nosec G115 -- a file descriptor fits in int
}

func isForeign(f *os.File) bool {
	_, err := unix.Fgetxattr(int(f.Fd()), quarantine, nil) // #nosec G115 -- a file descriptor fits in int
	return err == nil
}
