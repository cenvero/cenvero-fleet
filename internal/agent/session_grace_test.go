// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

func TestExtractSessionGrace(t *testing.T) {
	t.Parallel()

	// Present: parsed to a duration AND stripped from the shell env.
	grace, cleaned := extractSessionGrace([]string{"FOO=bar", "FLEET_SESSION_GRACE=600", "BAZ=qux"})
	if grace != 600*time.Second {
		t.Fatalf("grace = %v, want 600s", grace)
	}
	if len(cleaned) != 2 {
		t.Fatalf("cleaned env len = %d, want 2", len(cleaned))
	}
	for _, kv := range cleaned {
		if strings.HasPrefix(kv, transport.ShellGraceEnvVar+"=") {
			t.Fatalf("%s leaked into the shell env: %v", transport.ShellGraceEnvVar, cleaned)
		}
	}

	// Absent: zero grace, env unchanged.
	if g, c := extractSessionGrace([]string{"A=1"}); g != 0 || len(c) != 1 {
		t.Fatalf("absent => grace=%v len=%d, want 0/1", g, len(c))
	}

	// Invalid values yield zero grace (caller uses the default). "0" turns the
	// keep-alive off, and large values are capped instead of overflowing.
	for value, want := range map[string]time.Duration{
		"abc": 0, "-5": 0, "": 0,
		"0": sessionGraceOff, "00": sessionGraceOff,
		"1": time.Second, "2592000": maxSessionGrace,
		"2592001": maxSessionGrace, "9300000000": maxSessionGrace, "99999999999999999999999": maxSessionGrace,
	} {
		if g, _ := extractSessionGrace([]string{transport.ShellGraceEnvVar + "=" + value}); g != want {
			t.Fatalf("%q => grace %v, want %v", value, g, want)
		}
	}
}

func TestSessionIdleGrace(t *testing.T) {
	t.Parallel()
	s := &persistentSession{}
	if got := s.idleGrace(); got != sessionIdleTimeout {
		t.Fatalf("default idleGrace = %v, want %v", got, sessionIdleTimeout)
	}
	s.grace = 5 * time.Minute
	if got := s.idleGrace(); got != 5*time.Minute {
		t.Fatalf("custom idleGrace = %v, want 5m", got)
	}
	s.grace = sessionGraceOff
	if got := s.idleGrace(); got != 0 {
		t.Fatalf("idleGrace with the keep-alive off = %v, want 0", got)
	}
}
