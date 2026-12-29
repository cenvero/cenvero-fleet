// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package fsx

import (
	"errors"

	"golang.org/x/sys/windows"
)

// heldOpen reports whether a rename failed in the way it does while some
// process has the file open. "Access is denied" can also mean a lasting refusal,
// which is then reported after a moment.
func heldOpen(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

// refused reports whether err is the one that can also mean a lasting refusal.
func refused(err error) bool { return errors.Is(err, windows.ERROR_ACCESS_DENIED) }
