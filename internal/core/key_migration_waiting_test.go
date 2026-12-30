// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A server is named once it has held up the retirement of the previous key for
// days, counted from the first run that had to leave it behind.
func TestServersThatHoldUpTheKeyMigrationAreNamed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	begun := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	note := func(at time.Time, pending, failed string) {
		t.Helper()
		result := KeyMigrationResult{Complete: pending == "" && failed == ""}
		if pending != "" {
			result.PendingAgentUpdate = []string{pending}
		}
		if failed != "" {
			result.Failed = []KeyMigrationFailure{{Server: failed}}
		}
		if err := noteKeyMigrationWaiting(dir, "id_ed25519", result, at); err != nil {
			t.Fatal(err)
		}
	}
	held := func(at time.Time) string { return keyMigrationHeldUp(dir, "id_ed25519", at) }
	day := 24 * time.Hour

	note(begun, "old", "gone")
	note(begun.Add(2*day), "new", "gone")
	if got := held(begun.Add(2 * day)); got != "" {
		t.Fatalf("too early: %q", got)
	}
	got := held(begun.Add(4 * day))
	if !strings.Contains(got, "gone (since 2026-12-01)") || strings.Contains(got, "old") || strings.Contains(got, "new (") {
		t.Fatalf("after four days: %q", got)
	}
	if got := keyMigrationHeldUp(dir, "id_rsa4096", begun.Add(4*day)); got != "" {
		t.Fatalf("for another key: %q", got)
	}
	note(begun.Add(5*day), "", "")
	if got := held(begun.Add(9 * day)); got != "" {
		t.Fatalf("after the end: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "key-migration.json")); !os.IsNotExist(err) {
		t.Fatalf("the list was left behind: %v", err)
	}
}
