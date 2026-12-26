// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Looking at a guard says who holds the claim and how long the timer has been
// running, and decides nothing.
func TestGuardStateOnlyLooks(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true})
	for _, tool := range []string{"stat", "date"} {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Skip(err)
		}
		if err := os.Symlink(real, filepath.Join(h.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	look := func(id string) (GuardHostState, time.Duration, bool) {
		t.Helper()
		cmd, err := h.layout.stateCommand(id)
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := h.run(cmd)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		age, aged := ParseGuardAge(stdout)
		return ParseGuardHostState(stdout), age, aged
	}
	if state, _, aged := look("web-01-1"); state != GuardHostUnknown || aged {
		t.Errorf("before it was armed: %q", state)
	}
	if _, stderr, code := h.arm("web-01-1", "true"); code != 0 {
		t.Fatal(stderr)
	}
	past := time.Now().Add(-90 * time.Second)
	if err := os.Chtimes(h.layout.script("web-01-1"), past, past); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		state, age, aged := look("web-01-1")
		if state != GuardHostArmed {
			t.Fatalf("armed: %q", state)
		}
		if !aged || age > 100*time.Second || age < 89*time.Second {
			t.Errorf("age %s, %t", age, aged)
		}
	}
	if stdout, _, code := h.confirm("web-01-1"); code != 0 || ParseGuardHostState(stdout) != GuardHostConfirmed {
		t.Fatalf("looking took the claim: %q", stdout)
	}
	if state, _, _ := look("web-01-1"); state != GuardHostConfirmed {
		t.Errorf("confirmed: %q", state)
	}
	h.arm("web-01-2", "true")
	h.fire("web-01-2")
	if state, _, _ := look("web-01-2"); state != GuardHostFired || h.revertRuns() != 1 {
		t.Errorf("fired: %q, %d runs", state, h.revertRuns())
	}
	if err := os.WriteFile(h.layout.legacyScript("old-1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := look("old-1"); state != GuardHostLegacy {
		t.Errorf("of an older fleet: %q", state)
	}
	if _, err := h.layout.stateCommand("a;b"); err == nil {
		t.Error("an id that is none")
	}
}
