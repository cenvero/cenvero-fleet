// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix

package agent

import "os"

const oNonBlock = 0

// privateToAgent cannot establish who owns a file or how many names it has on
// this platform, so a leftover upload sidecar is never trusted: an upload
// always starts in a fresh temp file (resume within one agent process still
// works through the in-memory upload state).
func privateToAgent(os.FileInfo) bool { return false }

// sameInode is not checked here, and callers that compare two stats of open
// handles (file.edit) call os.SameFile instead. On Windows a stat taken from a
// handle (os.Root.Lstat, File.Stat) always carries the file's ID, but one
// taken from a directory listing carries it only on volumes that support
// object IDs (NTFS does; FAT-family volumes do not), and os.SameFile then
// reports two stats of one file as different files. The upload, file.tree and
// stale-temp callers pass listing stats in some paths, so a strict check here
// would refuse every tree walk and upload cleanup on those volumes. Until they
// pass handle stats only, the upload, cleanup and tree identity checks are
// not made on these platforms.
func sameInode(os.FileInfo, os.FileInfo) bool { return true }

// sameOwnerAndChangeTime has no owner, group or status-change time in an
// os.FileInfo to compare here (Windows keeps the owner in the security
// descriptor), so only what originalUnchanged compares besides it (identity,
// size, modification time and mode) is checked.
func sameOwnerAndChangeTime(os.FileInfo, os.FileInfo) bool { return true }

// fileVersion cannot tell here: an os.FileInfo has no file ID or change time.
func fileVersion(os.FileInfo) string { return "" }

// exclusivelyOwned has no owner or link count in an os.FileInfo to inspect
// here, so it checks only that the temp file is a regular file. It does not
// establish that only the agent can reach the file: on Windows a file created
// with mode 0600 still inherits its folder's ACL.
func exclusivelyOwned(info os.FileInfo) bool { return info.Mode().IsRegular() }
