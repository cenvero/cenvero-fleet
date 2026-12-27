// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package userfile

import "os"

// matchOwner does nothing: a new file inherits its folder's access rules.
func matchOwner(*os.File, os.FileInfo) error { return nil }
