// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func tryAdvisoryFileLock(file *os.File) (bool, error) {
	return tryLockFile(file, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

// trySharedAdvisoryFileLock takes the lock unless a process holds it
// exclusively. file may be open for reading only.
func trySharedAdvisoryFileLock(file *os.File) (bool, error) {
	return tryLockFile(file, 0)
}

func tryLockFile(file *os.File, flags uint32) (bool, error) {
	overlapped := new(windows.Overlapped)
	err := windows.LockFileEx(
		windows.Handle(file.Fd()),
		flags|windows.LOCKFILE_FAIL_IMMEDIATELY,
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
