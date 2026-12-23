// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

// RedactNotifyURL returns a notification target's URL without its secret
// parts, as notification logs and errors show it: the scheme and host only.
func RedactNotifyURL(raw string) string { return redactNotifyURL(raw) }
