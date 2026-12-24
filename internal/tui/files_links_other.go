// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix && !windows

package tui

import "os"

// localLinkCount is not available here; files are treated as singly linked.
func localLinkCount(*os.File, os.FileInfo) (uint64, error) { return 1, nil }
