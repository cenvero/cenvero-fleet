// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package webui

import (
	"testing"
	"time"
)

// FND-0009: a terminal session was opened with the token a reused launch
// code gave away (there is only ever one token), so replacing the token
// closes it, not only the streams attached to it.
func TestTokenRotationClosesTerminals(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	s.rotateToken()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		sess, ok := s.terminal.get(id)
		if !ok {
			return
		}
		s.terminal.mu.Lock()
		state := sess.summaryLocked().State
		s.terminal.mu.Unlock()
		if state != "running" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("a terminal opened with the replaced token is still running")
}
