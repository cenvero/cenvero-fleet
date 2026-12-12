// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// tryAgentFileLock takes a non-blocking exclusive byte-range lock on the
// sidecar lock file. The lock lives on the sidecar (never on the protected
// file itself), so Windows' mandatory range-lock semantics cannot block
// readers. Same primitive as internal/transport's known_hosts.lock.
func tryAgentFileLock(file *os.File) (bool, error) {
	overlapped := new(windows.Overlapped)
	err := windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		overlapped,
	)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return false, err
}
