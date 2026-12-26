// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package entry

import (
	"os"

	"golang.org/x/sys/unix"
)

// widenOutput makes the pipe Ansible reads from larger. Ansible appends what
// it reads to what it has, copying all of it every time, so fetching a large
// file in the usual pieces of 64 KiB takes it minutes.
func widenOutput() {
	_, _ = unix.FcntlInt(os.Stdout.Fd(), unix.F_SETPIPE_SZ, 1<<20) // not a pipe, or not allowed: as it was
}
