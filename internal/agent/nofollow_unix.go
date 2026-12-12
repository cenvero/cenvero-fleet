// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"os"
	"syscall"
)

// oNoFollow is passed to the agent's os.Root.OpenFile calls, where it adds
// nothing: os.Root already opens every component with O_NOFOLLOW, and when the
// final component is a symlink it reads the link and follows it anyway, as
// long as the target stays inside the root. So it does NOT refuse a symlink
// swapped in at the final name. What actually protects those opens is
// os.Root's refusal of absolute links and of links that leave the root, the
// O_CREATE|O_EXCL flag on temp-file creates (which fails on any existing name,
// link or not), and the identity checks the callers make on the opened
// descriptor.
const oNoFollow = syscall.O_NOFOLLOW

// agentEUID is the agent's effective uid; a variable so tests can make links
// they create count as another user's.
var agentEUID = os.Geteuid

func init() { linkOwnerTrusted = unixLinkOwnerTrusted }

// unixLinkOwnerTrusted trusts a symlink owned by root or by the agent's user:
// nobody else can have created it or can change where it points.
func unixLinkOwnerTrusted(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == 0 || int64(st.Uid) == int64(agentEUID())
}
