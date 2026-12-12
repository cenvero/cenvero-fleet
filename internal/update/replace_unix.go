// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package update

import (
	"os"
	"path/filepath"
)

// replaceFilePlatform renames stagedPath over targetPath. Once the rename has
// happened the replacement is done: a failure to flush the directory
// afterwards is reported as *replacedNotDurableError, not as a failed
// replacement.
func replaceFilePlatform(stagedPath, targetPath string) error {
	if err := os.Rename(stagedPath, targetPath); err != nil {
		return err
	}
	if err := syncParentDir(targetPath); err != nil {
		return &replacedNotDurableError{err: err}
	}
	return nil
}

func renameReplacePlatform(sourcePath, targetPath string) error {
	return os.Rename(sourcePath, targetPath)
}

// cleanupReplacedExecutables is a no-op on Unix: a rename replaces a running
// executable directly, so nothing is moved aside.
func cleanupReplacedExecutables(string) {}

func syncParentDir(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
