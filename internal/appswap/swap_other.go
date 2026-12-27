// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !darwin && !windows

// Package appswap puts a new version of the desktop app in the place of the
// running one.
package appswap

import (
	"context"
	"errors"
)

var errNoApp = errors.New("there is no desktop app for this system")

// Replace has nothing to do here.
func Replace(context.Context, string, []byte, string, string) error { return errNoApp }

// Finish has nothing to do here.
func Finish(context.Context, string, string, int) error { return errNoApp }

// Prepared has nothing to tell here.
func Prepared(string, string) (string, error) { return "", errNoApp }
