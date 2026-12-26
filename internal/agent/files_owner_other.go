// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix && !windows

package agent

import "os"

const oNonBlock = 0

// privateToAgent cannot establish who owns a file or how many names it has on
// this platform, so a leftover upload sidecar is never trusted: an upload
// always starts in a fresh temp file (resume within one agent process still
// works through the in-memory upload state).
func privateToAgent(os.FileInfo) bool { return false }

// privateFile, exclusiveFile, staleTempOurs and sameInode have nothing to ask
// here either. Fleet is not released for these systems.
func privateFile(*os.File, os.FileInfo) bool            { return false }
func exclusiveFile(_ *os.File, info os.FileInfo) bool   { return exclusivelyOwned(info) }
func staleTempOurs(*os.Root, string) bool               { return true }
func sameInode(*os.Root, os.FileInfo, os.FileInfo) bool { return true }

// sameOwnerAndChangeTime has no owner, group or status-change time in an
// os.FileInfo to compare here, so only what originalUnchanged compares besides it (identity,
// size, modification time and mode) is checked.
func sameOwnerAndChangeTime(os.FileInfo, os.FileInfo) bool { return true }

// fileVersion cannot tell here: an os.FileInfo has no file ID or change time.
func fileVersion(os.FileInfo) string { return "" }

// exclusivelyOwned has no owner or link count in an os.FileInfo to inspect here.
func exclusivelyOwned(info os.FileInfo) bool { return info.Mode().IsRegular() }
