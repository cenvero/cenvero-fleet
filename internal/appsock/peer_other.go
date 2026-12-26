// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows && !linux && !darwin

package appsock

import "errors"

// peerUID fails, so the endpoint refuses every connection on a system where
// fleet cannot tell who is at the other end.
func peerUID(int) (int, error) {
	return -1, errors.New("not supported on this system")
}
