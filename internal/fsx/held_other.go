// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package fsx

// heldOpen is false here: a file that is open can be replaced.
func heldOpen(error) bool { return false }

func refused(error) bool { return false }
