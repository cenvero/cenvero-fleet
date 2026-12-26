// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

func openLockFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func wantLock(t *testing.T, what string, try func(*os.File) (bool, error), f *os.File, want bool) {
	t.Helper()
	if got, err := try(f); err != nil || got != want {
		t.Fatalf("%s: got the lock = %v, %v, want %v", what, got, err, want)
	}
}

func TestLocksExcludeEachOther(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.lock")
	a, b, c := openLockFile(t, path), openLockFile(t, path), openLockFile(t, path)
	wantLock(t, "a free lock", TryLock, a, true)
	wantLock(t, "a second holder", TryLock, b, false)
	wantLock(t, "a shared lock beside it", TryLockShared, b, false)
	if err := Unlock(a); err != nil {
		t.Fatal(err)
	}
	wantLock(t, "a shared lock", TryLockShared, b, true)
	wantLock(t, "another shared lock", TryLockShared, c, true)
	if err := Unlock(b); err != nil {
		t.Fatal(err)
	}
	wantLock(t, "an exclusive lock beside a shared one", TryLock, openLockFile(t, path), false)
}
