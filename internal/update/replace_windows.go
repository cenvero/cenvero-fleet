// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package update

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// replaceFilePlatform installs stagedPath at targetPath. A target nothing runs
// from is replaced in one MoveFileEx(REPLACE_EXISTING|WRITE_THROUGH). Windows
// refuses to replace a running executable but lets it be renamed, so a busy
// target is moved aside to a unique <exe>.old-<n> first (replaceAside). Between
// those two moves nothing is at targetPath; a crash in that window needs the
// operator to rename <exe>.old-<n> back (the update journal and the backup in
// backups/updates also record the original).
func replaceFilePlatform(stagedPath, targetPath string) error {
	cleanupReplacedFiles(targetPath, os.Remove)
	return replaceAside(stagedPath, targetPath, moveFileWriteThrough, os.Remove)
}

// cleanupReplacedExecutables removes old executables earlier updates moved
// aside next to target, once no process runs from them any more.
func cleanupReplacedExecutables(target string) {
	cleanupReplacedFiles(target, os.Remove)
}

func renameReplacePlatform(sourcePath, targetPath string) error {
	return moveFileWriteThrough(sourcePath, targetPath, true)
}

func moveFileWriteThrough(sourcePath, targetPath string, replace bool) error {
	source, err := windows.UTF16PtrFromString(sourcePath)
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(targetPath)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if replace {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	if err := windows.MoveFileEx(source, target, flags); err != nil {
		return &os.LinkError{Op: "movefileex", Old: sourcePath, New: targetPath, Err: err}
	}
	return nil
}

// syncParentDir asks Windows to flush the directory that holds path. A rename
// done with MoveFileEx(MOVEFILE_WRITE_THROUGH) is flushed by the move itself,
// but the journal, rollback state, backups and staged files are created,
// removed or put in new directories without a MoveFileEx, so their directory
// entries are flushed here. Windows has no POSIX directory fsync: this opens
// the directory with FILE_FLAG_BACKUP_SEMANTICS and calls FlushFileBuffers,
// which the file system may refuse (some file systems or missing rights). It
// is best effort and never fails the caller; NTFS also journals its own
// metadata changes in order.
func syncParentDir(path string) error {
	name, err := windows.UTF16PtrFromString(filepath.Dir(path))
	if err != nil {
		return nil
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle) //nolint:errcheck
	_ = windows.FlushFileBuffers(handle)
	return nil
}
