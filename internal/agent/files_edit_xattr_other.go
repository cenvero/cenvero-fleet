// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix && !linux && !darwin

package agent

import "os"

// copyXattrs is a no-op on the BSDs and other Unix systems: their extended
// attributes are not copied (Linux and macOS have their own copyXattrs).
func copyXattrs(_, _ *os.File, _ os.FileMode, _ func(kind string) bool) ([]string, *RPCError) {
	return nil, nil
}

// dropACL has nothing to take away: an ACL is not looked for here.
func dropACL(*os.File) error { return nil }
