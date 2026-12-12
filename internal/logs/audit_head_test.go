// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAuditHeadFollowsAppends: every append moves the head record forward.
func TestAuditHeadFollowsAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	for i := 0; i < 3; i++ {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := log.ReadAll()
	info, _ := os.Stat(path)
	head, err := readAuditHead(log.HeadPath())
	if err != nil || head == nil || head.Entries != 3 || head.Hash != entries[2].Hash || head.Size != info.Size() || head.Mismatch != nil {
		t.Fatalf("head = %+v, %v", head, err)
	}
	res, err := log.VerifyReport()
	if err != nil || !res.Intact || res.Entries != 3 || res.BrokenAt != -1 || len(res.Problems) != 0 {
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
}

// TestAuditHeadIsCreatedForAnExistingLog: a log written before head records
// existed is reported as unanchored until the next append creates the head,
// which counts what is already there.
func TestAuditHeadIsCreatedForAnExistingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	for i := 0; i < 3; i++ {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(log.HeadPath()); err != nil {
		t.Fatal(err)
	}
	res, err := log.VerifyReport()
	if err != nil || res.Intact || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "no head record") {
		t.Fatalf("hashed log without a head: %+v, %v", res, err)
	}
	if err := log.Append(AuditEntry{Action: "next", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	head, _ := readAuditHead(log.HeadPath())
	if head == nil || head.Entries != 4 {
		t.Fatalf("head after the first append = %+v", head)
	}
	if res, err := log.VerifyReport(); err != nil || !res.Intact {
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
}

// TestAuditHeadBehindTheLogIsNotAnAlarm: a crash between writing the entry and
// the head, or entries appended by an older fleet that does not know the head,
// leave the head behind the log. That still verifies, and the next append
// catches the head up without recording a mismatch.
func TestAuditHeadBehindTheLogIsNotAnAlarm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	if err := log.Append(AuditEntry{Action: "a0", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	stale, err := os.ReadFile(log.HeadPath())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 3; i++ {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	// An older fleet appends a legacy entry, and the head is two appends old.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(legacyLine(t, "old-binary") + "\n")
	_ = f.Close()
	if err := os.WriteFile(log.HeadPath(), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := log.VerifyReport(); err != nil || res.BrokenAt != 3 {
		// The legacy line after the chain is itself reported by the chain check.
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
	// Without the legacy line the lagging head alone is fine.
	entries, _ := log.ReadAll()
	rewriteAudit(t, path, entries[:3])
	if err := os.WriteFile(log.HeadPath(), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := log.VerifyReport(); err != nil || !res.Intact {
		t.Fatalf("a head behind the log: %+v, %v", res, err)
	}
	if err := NewAuditLog(path).Append(AuditEntry{Action: "a3", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	head, _ := readAuditHead(log.HeadPath())
	if head == nil || head.Entries != 4 || head.Mismatch != nil {
		t.Fatalf("head after catching up = %+v", head)
	}
	if res, err := log.VerifyReport(); err != nil || !res.Intact {
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
}

// TestAuditResealClearsARecordedMismatch: after a mismatch the head records
// it until an operator reseals; reseal anchors the head to the log as it is.
func TestAuditResealClearsARecordedMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	for i := 0; i < 4; i++ {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := log.ReadAll()
	rewriteAudit(t, path, entries[:2])
	if err := log.Append(AuditEntry{Action: "after", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	res, err := log.VerifyReport()
	if err != nil || res.Intact || res.Head == nil || res.Head.Mismatch == nil {
		t.Fatalf("VerifyReport after truncation + append = %+v, %v", res, err)
	}
	m := res.Head.Mismatch
	if m.ExpectedEntries != 4 || m.FoundEntries != 2 || m.FoundHash != entries[1].Hash || m.ExpectedHash != entries[3].Hash {
		t.Fatalf("mismatch = %+v", m)
	}
	previous, current, err := log.Reseal()
	if err != nil || previous == nil || previous.Mismatch == nil || current.Entries != 3 || current.Mismatch != nil {
		t.Fatalf("Reseal = %+v, %+v, %v", previous, current, err)
	}
	if res, err := log.VerifyReport(); err != nil || !res.Intact {
		t.Fatalf("VerifyReport after reseal = %+v, %v", res, err)
	}
}

// TestAuditVerifyMissingLogWithoutHeadIsIntact: nothing to check is not a
// problem, nor is a hand-written legacy log; once resealed, cutting it shows.
func TestAuditVerifyMissingLogWithoutHeadIsIntact(t *testing.T) {
	log := NewAuditLog(filepath.Join(t.TempDir(), "logs", "_audit.log"))
	res, err := log.VerifyReport()
	if err != nil || !res.Intact || res.Entries != 0 {
		t.Fatalf("empty: %+v, %v", res, err)
	}
	// A wholly-legacy log written by hand is intact; resealing anchors it.
	if err := os.MkdirAll(filepath.Dir(log.path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRawAudit(t, log.path, legacyLine(t, "one")+"\n"+legacyLine(t, "two")+"\n")
	if res, err := log.VerifyReport(); err != nil || !res.Intact || res.Legacy != 2 {
		t.Fatalf("legacy: %+v, %v", res, err)
	}
	if _, current, err := log.Reseal(); err != nil || current.Entries != 2 || current.Hash != "" {
		t.Fatalf("Reseal = %+v, %v", current, err)
	}
	writeRawAudit(t, log.path, legacyLine(t, "one")+"\n")
	if res, err := log.VerifyReport(); err != nil || res.Intact || res.BrokenAt != 1 {
		t.Fatalf("legacy log cut after reseal: %+v, %v", res, err)
	}
}
