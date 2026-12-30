// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !darwin && !windows

package fsx

import "os"

// marks reports whether this system has such a note.
const marks = false

func markForeign(*os.File) {}

func isForeign(*os.File) bool { return false }
