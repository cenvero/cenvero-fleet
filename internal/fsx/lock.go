// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import "os"

// TryLock takes an exclusive advisory lock on f without waiting, and reports
// whether it got it. The lock belongs to the open file: another open of the same
// path is excluded, in this process or another, and the system drops the lock
// when the holder dies. Lock a file next to the one that is protected, not that
// one itself (on Windows nobody else could read it), and leave it in place: a
// process that made a new one would not see who holds the old one.
func TryLock(f *os.File) (bool, error) { return tryLock(f, false) }

// TryLockShared takes a shared lock, which only an exclusive one excludes. f may
// be open for reading only.
func TryLockShared(f *os.File) (bool, error) { return tryLock(f, true) }

// Unlock releases the lock on f and closes f. Closing alone is not enough: a
// program that is being started at that moment has a copy of every open file
// until it runs, and the lock would last until then.
func Unlock(f *os.File) error {
	unlock(f) // if this fails, closing still does it
	return f.Close()
}
