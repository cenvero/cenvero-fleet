// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !linux && !darwin && !windows

package agent

// systemName is the readable name of the system, "" when it has none.
func systemName() string { return "" }
