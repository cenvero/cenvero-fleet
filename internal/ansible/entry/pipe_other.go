// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !linux

package entry

// widenOutput is for Linux, where the size of a pipe can be set.
func widenOutput() {}
