// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

func init() {
	// Tests that run the job launcher in a real shell must never reach the
	// test machine's own systemd; the systemd-run path is tested with a fake.
	jobScopeRunner = ""
}
