// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

// DialKeepaliveRunning reports whether DialContext started a keepalive on s.
func DialKeepaliveRunning(s *Session) bool { return s.stopKeepalive != nil }
