// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !darwin

// Package appswap puts a new version of the desktop app in the place of the
// running one.
package appswap

import (
	"context"
	"errors"
)

// Replace is only for macOS so far.
func Replace(context.Context, string, []byte, string) error {
	return errors.New("the app cannot update itself on this system yet; download the new version")
}
