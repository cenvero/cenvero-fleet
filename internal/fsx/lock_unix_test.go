// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package fsx

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A program that is being started has a copy of the open lock file until it
// runs. The lock must not last that long.
func TestUnlockDoesNotWaitForAStartingProgram(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.lock")
	held := openLockFile(t, path)
	wantLock(t, "a free lock", TryLock, held, true)
	inherited, err := unix.Dup(int(held.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(inherited) }()
	if err := Unlock(held); err != nil {
		t.Fatal(err)
	}
	wantLock(t, "the released lock", TryLock, openLockFile(t, path), true)
}
