// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestNextGuardIDIncrementsAndIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	store := NewGuardStore(dir)

	id1, err := store.NextGuardID("web-01")
	if err != nil {
		t.Fatalf("NextGuardID: %v", err)
	}
	id2, err := store.NextGuardID("web-01")
	if err != nil {
		t.Fatalf("NextGuardID: %v", err)
	}
	if id1 != "web-01-1" || id2 != "web-01-2" {
		t.Fatalf("expected incrementing ids web-01-1, web-01-2; got %q, %q", id1, id2)
	}
	// A different server has its own counter starting at 1.
	other, err := store.NextGuardID("db-02")
	if err != nil {
		t.Fatalf("NextGuardID: %v", err)
	}
	if other != "db-02-1" {
		t.Fatalf("expected db-02-1, got %q", other)
	}
	// Ids must be charset-safe.
	for _, id := range []string{id1, id2, other} {
		if err := ValidateGuardID(id); err != nil {
			t.Errorf("generated id %q failed validation: %v", id, err)
		}
	}
}

func TestNextGuardIDPersistsCounter(t *testing.T) {
	dir := t.TempDir()
	if id, err := NewGuardStore(dir).NextGuardID("web-01"); err != nil || id != "web-01-1" {
		t.Fatalf("first id: %q err=%v", id, err)
	}
	// A fresh store over the same dir must continue the counter, not reset it.
	if id, err := NewGuardStore(dir).NextGuardID("web-01"); err != nil || id != "web-01-2" {
		t.Fatalf("second id from reopened store: %q err=%v", id, err)
	}
}

func TestGuardStorePutGetSetStatus(t *testing.T) {
	dir := t.TempDir()
	store := NewGuardStore(dir)
	rec := GuardRecord{
		ID:        "web-01-1",
		Server:    "web-01",
		Status:    GuardPending,
		RevertCmd: "ufw disable",
	}
	if err := store.Put(rec); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok := store.Get("web-01-1")
	if !ok {
		t.Fatal("expected to find stored guard")
	}
	if got.Server != "web-01" || got.RevertCmd != "ufw disable" || got.Status != GuardPending {
		t.Fatalf("unexpected record: %+v", got)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatal("expected Put to stamp timestamps")
	}

	if err := store.SetStatus("web-01-1", GuardConfirmed); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	got, _ = store.Get("web-01-1")
	if got.Status != GuardConfirmed {
		t.Fatalf("expected confirmed, got %q", got.Status)
	}

	if err := store.SetStatus("missing", GuardReverted); err == nil {
		t.Fatal("expected error setting status on unknown guard")
	}
}

func TestGuardStoreList(t *testing.T) {
	dir := t.TempDir()
	store := NewGuardStore(dir)
	_ = store.Put(GuardRecord{ID: "b-1", Server: "b", Status: GuardPending})
	_ = store.Put(GuardRecord{ID: "a-1", Server: "a", Status: GuardPending})
	list, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].ID != "a-1" || list[1].ID != "b-1" {
		t.Fatalf("expected sorted [a-1 b-1], got %+v", list)
	}
}

func TestValidateGuardID(t *testing.T) {
	for _, ok := range []string{"web-01-1", "a.b_c-2", "Server99-12"} {
		if err := ValidateGuardID(ok); err != nil {
			t.Errorf("expected %q valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "has space", "semi;colon", "slash/here", "dot..dot", strings.Repeat("x", 81)} {
		if err := ValidateGuardID(bad); err == nil {
			t.Errorf("expected %q invalid", bad)
		}
	}
}

// The arm's shape: every value quoted, the revert script written through a
// quoted heredoc whose write is checked, and the risky command run last, after
// the "armed" report. (The behaviour itself is exercised in a real shell in
// deadman_shell_test.go.) The arm no longer ends in `exit $__fleet_guard_rc`,
// which reported a failed risky command and an unarmed revert alike.
func TestBuildGuardArmCommandQuotesEverything(t *testing.T) {
	cmd, err := BuildGuardArmCommand("web-01-1", "ufw enable", "ufw disable", 60)
	if err != nil {
		t.Fatalf("BuildGuardArmCommand: %v", err)
	}
	l := defaultGuardLayout
	script := shellQuote(l.script("web-01-1"))
	tmp := shellQuote(l.script("web-01-1") + ".tmp")
	for _, want := range []string{
		"mkdir " + shellQuote(l.dir("web-01-1")) + " 2>/dev/null || fg_refuse",
		"cat > " + tmp + " <<'FLEET_GUARD_EOF' || fg_fail",
		"mv -f " + tmp + " " + script,
		"systemctl enable --now 'fleet-guard-web-01-1.timer'",
		"systemd-run --on-active='60' --unit='fleet-guard-web-01-1' /bin/sh " + script,
		"OnActiveSec=60",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("arm command missing %q\n---\n%s", want, cmd)
		}
	}
	if !strings.HasPrefix(l.stateDir, defaultStateDir+"/") {
		t.Errorf("guard state must be persistent (under %s), got %s", defaultStateDir, l.stateDir)
	}
	armed := strings.Index(cmd, "echo \""+guardMarkerArmed)
	if armed < 0 || !strings.HasSuffix(cmd, "\nsh -c 'ufw enable'\n") || strings.Count(cmd, "sh -c 'ufw enable'") != 1 {
		t.Errorf("the risky command must run once, last, after the armed report:\n%s", cmd)
	}
	if strings.Contains(cmd, "__fleet_guard_rc") {
		t.Errorf("arm must not end with the risky command's status masking the arm's:\n%s", cmd)
	}
}

func TestParseGuardReports(t *testing.T) {
	if m, ok := ParseGuardArm("fleet-guard:armed:setsid\nout\n"); !ok || m != GuardMethodSetsid {
		t.Errorf("armed: %q %t", m, ok)
	}
	if m, ok := ParseGuardArm("fleet-guard:not-armed\n"); !ok || m != "" {
		t.Errorf("not armed: %q %t", m, ok)
	}
	// Only the first line counts: the risky command's own output cannot
	// fake a report.
	if m, ok := ParseGuardArm("hello\nfleet-guard:armed:setsid\n"); ok || m != "" {
		t.Errorf("no report: %q %t", m, ok)
	}
	if s := ParseGuardHostState("fleet-guard:state:fired\n"); s != GuardHostFired {
		t.Errorf("state: %q", s)
	}
	if s := ParseGuardHostState("undo output\n"); s != "" {
		t.Errorf("no state: %q", s)
	}
	if got := StripGuardMarker("fleet-guard:state:reverting\nundo output\n"); got != "undo output\n" {
		t.Errorf("strip: %q", got)
	}
	if got := StripGuardMarker("plain\n"); got != "plain\n" {
		t.Errorf("strip without marker: %q", got)
	}
}

// FND-0451: every CLI invocation opens its own store, so the in-process mutex
// serialized nothing. Concurrent allocations must still get distinct ids, and
// concurrent writes must not lose each other's records.
func TestGuardStoreConcurrentStoresDoNotCollide(t *testing.T) {
	dir := t.TempDir()
	const n = 12
	ids := make([]string, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ids[i], errs[i] = NewGuardStore(dir).NextGuardID("web-01")
			if errs[i] == nil {
				errs[i] = NewGuardStore(dir).Put(GuardRecord{ID: ids[i], Server: "web-01", Status: GuardPending})
			}
		}(i)
	}
	close(start)
	wg.Wait()
	seen := map[string]bool{}
	for i, id := range ids {
		if errs[i] != nil {
			t.Fatalf("store %d: %v", i, errs[i])
		}
		if seen[id] {
			t.Fatalf("id %q handed out twice: %v", id, ids)
		}
		seen[id] = true
	}
	list, err := NewGuardStore(dir).List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != n {
		t.Fatalf("%d records survived, want %d", len(list), n)
	}
	if next, err := NewGuardStore(dir).NextGuardID("web-01"); err != nil || next != fmt.Sprintf("web-01-%d", n+1) {
		t.Fatalf("counter lost an update: next=%q err=%v", next, err)
	}
}

func TestBuildGuardArmCommandValidation(t *testing.T) {
	if _, err := BuildGuardArmCommand("web-01-1", "", "undo", 60); err == nil {
		t.Error("expected error for empty risky command")
	}
	if _, err := BuildGuardArmCommand("web-01-1", "x", "", 60); err == nil {
		t.Error("expected error for empty revert script")
	}
	if _, err := BuildGuardArmCommand("web-01-1", "x", "y", -1); err == nil {
		t.Error("expected error for negative delay")
	}
	if _, err := BuildGuardArmCommand("bad id", "x", "y", 60); err == nil {
		t.Error("expected error for invalid id")
	}
}

func TestDefaultRevertCommand(t *testing.T) {
	cmd := DefaultRevertCommand("web-01-1")
	if !strings.Contains(cmd, "web-01-1") {
		t.Errorf("expected default revert to mention the id:\n%s", cmd)
	}
	if !strings.Contains(cmd, "logger") {
		t.Errorf("expected default revert to log a warning:\n%s", cmd)
	}
}

func TestGuardIDSlugSanitizes(t *testing.T) {
	if got := guardIDSlug("web/../01"); strings.Contains(got, "/") || strings.Contains(got, "..") {
		t.Errorf("slug must not contain path separators or '..': %q", got)
	}
	if got := guardIDSlug(""); got != "server" {
		t.Errorf("expected fallback slug 'server', got %q", got)
	}
}
