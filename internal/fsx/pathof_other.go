// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !darwin && !windows

package fsx

import (
	"os"
	"strconv"
)

func openedPath(f *os.File) (string, error) {
	return os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd()))) // #nosec G115 -- a descriptor fits an int
}
