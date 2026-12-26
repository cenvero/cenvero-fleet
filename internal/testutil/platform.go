// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package testutil

import "runtime"

// UnixPermissions says whether files here have Unix permission bits. Windows
// has only a read-only attribute: Go reports 0666 or 0444 for a file and 0777
// for a directory there, whatever mode was asked for.
const UnixPermissions = runtime.GOOS != "windows"
