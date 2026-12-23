// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryAdvisoryFileLock(file *os.File) (bool, error) {
	return tryFlock(file, unix.LOCK_EX)
}

// trySharedAdvisoryFileLock takes the lock unless a process holds it
// exclusively. file may be open for reading only.
func trySharedAdvisoryFileLock(file *os.File) (bool, error) {
	return tryFlock(file, unix.LOCK_SH)
}

func tryFlock(file *os.File, how int) (bool, error) {
	err := unix.Flock(int(file.Fd()), how|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}
