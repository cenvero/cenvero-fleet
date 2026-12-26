// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

const (
	advisoryLockRetry   = 10 * time.Millisecond
	advisoryLockTimeout = 10 * time.Second
)

// withAdvisoryFileLock serializes fn across processes using an advisory lock
// owned by an open file descriptor/handle. Closing that descriptor releases the
// lock, and the kernel also closes it automatically if the process exits or is
// killed. The sidecar file is intentionally retained: unlinking a lock file can
// let a new process lock a different inode while an existing holder still owns
// the old one.
//
// Acquisition is bounded and fails closed; fn is never called unless the lock
// was acquired successfully.
func withAdvisoryFileLock(path string, fn func() error) (retErr error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- callers provide fixed store sidecar paths
	if err != nil {
		return fmt.Errorf("open advisory lock %s: %w", path, err)
	}
	defer func() {
		if closeErr := fsx.Unlock(file); retErr == nil && closeErr != nil {
			retErr = fmt.Errorf("release advisory lock %s: %w", path, closeErr)
		}
	}()

	deadline := time.Now().Add(advisoryLockTimeout)
	for {
		acquired, lockErr := fsx.TryLock(file)
		if lockErr != nil {
			return fmt.Errorf("acquire advisory lock %s: %w", path, lockErr)
		}
		if acquired {
			return fn()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("acquire advisory lock: timed out waiting for %s", path)
		}
		time.Sleep(advisoryLockRetry)
	}
}

// advisoryLockHeld reports whether a process holds the lock at path, as
// withAdvisoryFileLock, ClaimDaemon and the like take it. It asks for a shared
// lock, so any number of processes can ask at once without one of them taking
// another for a holder. A lock file that does not exist is held by nobody; an
// error means that fleet cannot tell, not that the lock is free.
func advisoryLockHeld(path string) (bool, error) {
	file, err := os.Open(path) // #nosec G304 -- callers provide fixed store sidecar paths
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = fsx.Unlock(file) }()
	free, err := fsx.TryLockShared(file)
	if err != nil {
		return false, fmt.Errorf("check the lock %s: %w", path, err)
	}
	return !free, nil
}

// withFreeAdvisoryLock runs fn while holding the lock at path, so that no
// process can claim it meanwhile. It reports false, and does not run fn, if
// another process holds it.
func withFreeAdvisoryLock(path string, fn func()) (bool, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- callers provide fixed store sidecar paths
	if err != nil {
		return false, err
	}
	defer func() { _ = fsx.Unlock(file) }()
	// Someone asking whether the lock is held (advisoryLockHeld) has it for an
	// instant.
	for deadline := time.Now().Add(500 * time.Millisecond); ; time.Sleep(advisoryLockRetry) {
		acquired, err := fsx.TryLock(file)
		if err != nil {
			return false, fmt.Errorf("acquire the lock %s: %w", path, err)
		}
		if acquired {
			fn()
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}
