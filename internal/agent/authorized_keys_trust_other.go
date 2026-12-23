// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix

package agent

// authorizedKeysTrust checks nothing here: os.FileInfo carries neither the
// owner nor the access list.
func authorizedKeysTrust(string) (warnings []string, refuse error) { return nil, nil }
