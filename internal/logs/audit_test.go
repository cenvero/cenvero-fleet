// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAuditAppendChainsEntries verifies that consecutive appended entries form a
// hash chain: each entry's PrevHash equals the previous entry's Hash, every Hash
// is non-empty and self-consistent, and Verify reports the log intact.
func TestAuditAppendChainsEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "_audit.log")
	log := NewAuditLog(path)

	for i := 0; i < 4; i++ {
		if err := log.Append(AuditEntry{Action: "act", Target: "tgt", Operator: "op", Details: "d"}); err != nil {
			t.Fatalf("Append #%d: %v", i, err)
		}
	}

	entries, err := log.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4", len(entries))
	}

	prev := ""
	for i, e := range entries {
		if e.Hash == "" {
			t.Fatalf("entry %d has empty Hash", i)
		}
		if e.PrevHash != prev {
			t.Fatalf("entry %d PrevHash = %q, want %q", i, e.PrevHash, prev)
		}
		if got := entryDigest(e); got != e.Hash {
			t.Fatalf("entry %d Hash mismatch: digest=%q stored=%q", i, got, e.Hash)
		}
		prev = e.Hash
	}

	ok, idx, err := log.Verify()
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !ok || idx != -1 {
		t.Fatalf("Verify on intact log = (ok=%v, idx=%d), want (true, -1)", ok, idx)
	}
}

// TestAuditVerifyDetectsTampering confirms editing, reordering, and deleting an
// entry all break the chain and are reported by Verify.
func TestAuditVerifyDetectsTampering(t *testing.T) {
	write := func(t *testing.T, entries []AuditEntry) *AuditLog {
		t.Helper()
		path := filepath.Join(t.TempDir(), "_audit.log")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer f.Close()
		for _, e := range entries {
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if _, err := f.Write(append(b, '\n')); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		return NewAuditLog(path)
	}

	// Build a valid 3-entry chain first via Append.
	base := NewAuditLog(filepath.Join(t.TempDir(), "_audit.log"))
	for _, a := range []string{"a", "b", "c"} {
		if err := base.Append(AuditEntry{Action: a, Operator: "op"}); err != nil {
			t.Fatalf("seed Append: %v", err)
		}
	}
	good, err := base.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	t.Run("edited-content", func(t *testing.T) {
		tampered := append([]AuditEntry(nil), good...)
		tampered[1].Details = "secretly-changed" // Hash no longer matches content
		log := write(t, tampered)
		ok, idx, err := log.Verify()
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if ok || idx != 1 {
			t.Fatalf("edited entry: Verify = (ok=%v, idx=%d), want (false, 1)", ok, idx)
		}
	})

	t.Run("reordered", func(t *testing.T) {
		tampered := []AuditEntry{good[0], good[2], good[1]}
		log := write(t, tampered)
		ok, idx, err := log.Verify()
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		// good[2].PrevHash links to good[1].Hash, but at position 1 the previous
		// entry is good[0], so the chain breaks at index 1.
		if ok || idx != 1 {
			t.Fatalf("reordered: Verify = (ok=%v, idx=%d), want (false, 1)", ok, idx)
		}
	})

	t.Run("deleted-middle", func(t *testing.T) {
		tampered := []AuditEntry{good[0], good[2]} // drop the middle entry
		log := write(t, tampered)
		ok, idx, err := log.Verify()
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if ok || idx != 1 {
			t.Fatalf("deleted middle: Verify = (ok=%v, idx=%d), want (false, 1)", ok, idx)
		}
	})
}

// TestAuditBackwardCompatLegacyLog verifies that a legacy log written before the
// hash chain (entries with no prev_hash/hash fields) still parses, Verify treats
// the wholly-legacy log as intact, and the chain begins cleanly at the next
// Append — linking to the (empty) last legacy hash and verifying from there.
// A wholly-legacy log passes only while nothing anchors it: once the chain has
// begun, the head record makes a log with every hash stripped fail (FND-0735;
// see TestAuditVerifyDetectsLogShortenedOrRehashed).
func TestAuditBackwardCompatLegacyLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "_audit.log")

	// Hand-write two legacy entries with NO hash fields (the pre-chain format).
	legacy := []AuditEntry{
		{Timestamp: time.Now().UTC().Truncate(time.Second), Action: "old1", Operator: "op"},
		{Timestamp: time.Now().UTC().Truncate(time.Second), Action: "old2", Operator: "op"},
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, e := range legacy {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		// Sanity: a legacy line must NOT contain the chain fields.
		if got := string(b); contains(got, "hash") {
			t.Fatalf("legacy entry unexpectedly serialized a hash field: %s", got)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	f.Close()

	log := NewAuditLog(path)

	// Legacy entries still parse.
	entries, err := log.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll legacy: %v", err)
	}
	if len(entries) != 2 || entries[0].Hash != "" || entries[1].Hash != "" {
		t.Fatalf("legacy entries should parse with empty Hash; got %+v", entries)
	}

	// A wholly-legacy log with no head record verifies as intact (tolerated
	// prefix): it predates the chain, so there is nothing to check it against.
	if ok, idx, err := log.Verify(); err != nil || !ok || idx != -1 {
		t.Fatalf("legacy-only Verify = (ok=%v, idx=%d, err=%v), want (true, -1, nil)", ok, idx, err)
	}

	// The chain begins at the next Append.
	if err := log.Append(AuditEntry{Action: "new1", Operator: "op"}); err != nil {
		t.Fatalf("Append new1: %v", err)
	}
	if err := log.Append(AuditEntry{Action: "new2", Operator: "op"}); err != nil {
		t.Fatalf("Append new2: %v", err)
	}

	entries, err = log.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll after append: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("want 4 entries, got %d", len(entries))
	}
	// First new entry links to the last legacy entry's hash, which is "".
	if entries[2].Hash == "" {
		t.Fatal("first appended entry after legacy prefix must be hashed")
	}
	if entries[2].PrevHash != "" {
		t.Fatalf("first chained entry PrevHash = %q, want \"\" (legacy prefix)", entries[2].PrevHash)
	}
	if entries[3].PrevHash != entries[2].Hash {
		t.Fatalf("second chained entry PrevHash = %q, want %q", entries[3].PrevHash, entries[2].Hash)
	}

	// The mixed legacy+chained log verifies intact.
	if ok, idx, err := log.Verify(); err != nil || !ok || idx != -1 {
		t.Fatalf("mixed log Verify = (ok=%v, idx=%d, err=%v), want (true, -1, nil)", ok, idx, err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// rewriteAudit replaces the log at path with entries, one JSON line each,
// leaving its head record alone (as an edit by anything other than fleet would).
func rewriteAudit(t *testing.T, path string, entries []AuditEntry) {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rechain recomputes every hash of entries, as anyone can: the chain uses no
// key.
func rechain(entries []AuditEntry) []AuditEntry {
	out := append([]AuditEntry(nil), entries...)
	prev := ""
	for i := range out {
		out[i].PrevHash = prev
		out[i].Hash = entryDigest(out[i])
		prev = out[i].Hash
	}
	return out
}

// TestAuditVerifyDetectsLogShortenedOrRehashed: the chain alone could not show
// entries cut from the end, the first entry removed with the chain
// recomputed, every hash stripped, or an edit with the chain recomputed — all
// passed Verify (FND-0565, FND-0735). The head record kept next to the log
// shows each of them.
func TestAuditVerifyDetectsLogShortenedOrRehashed(t *testing.T) {
	seed := func(t *testing.T) (*AuditLog, string, []AuditEntry) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "_audit.log")
		log := NewAuditLog(path)
		for i := 0; i < 5; i++ {
			if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
				t.Fatal(err)
			}
		}
		good, err := log.ReadAll()
		if err != nil || len(good) != 5 {
			t.Fatalf("ReadAll = %d, %v", len(good), err)
		}
		if ok, idx, err := log.Verify(); err != nil || !ok || idx != -1 {
			t.Fatalf("seeded log: Verify = %v, %d, %v", ok, idx, err)
		}
		return log, path, good
	}
	stripped := func(entries []AuditEntry) []AuditEntry {
		out := append([]AuditEntry(nil), entries...)
		for i := range out {
			out[i].Hash, out[i].PrevHash = "", ""
		}
		return out
	}
	edited := func(entries []AuditEntry) []AuditEntry {
		out := append([]AuditEntry(nil), entries...)
		out[2].Details = "secretly-changed"
		return rechain(out)
	}
	cases := []struct {
		name    string
		tamper  func([]AuditEntry) []AuditEntry
		wantIdx int
	}{
		{"truncated-last-two", func(e []AuditEntry) []AuditEntry { return e[:3] }, 3},
		{"truncated-to-empty", func(e []AuditEntry) []AuditEntry { return nil }, 0},
		{"first-removed-rechained", func(e []AuditEntry) []AuditEntry { return rechain(e[1:]) }, 4},
		{"every-hash-stripped", stripped, 4},
		{"edited-rechained", edited, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log, path, good := seed(t)
			rewriteAudit(t, path, tc.tamper(good))
			ok, idx, err := log.Verify()
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if ok || idx != tc.wantIdx {
				t.Fatalf("Verify = (ok=%v, idx=%d), want (false, %d)", ok, idx, tc.wantIdx)
			}
		})
	}
	t.Run("log-deleted", func(t *testing.T) {
		log, path, _ := seed(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if ok, _, err := log.Verify(); err != nil || ok {
			t.Fatalf("a deleted log verified: ok=%v err=%v", ok, err)
		}
	})
}

// TestAuditAppendKeepsEvidenceOfTruncation: the next routine append must not
// re-anchor the head to a truncated log and so hide what happened.
func TestAuditAppendKeepsEvidenceOfTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	for i := 0; i < 4; i++ {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	good, err := log.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	rewriteAudit(t, path, good[:2])
	for i := 0; i < 3; i++ {
		if err := NewAuditLog(path).Append(AuditEntry{Action: fmt.Sprintf("after%d", i), Operator: "op"}); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _, err := log.Verify(); err != nil || ok {
		t.Fatalf("truncation followed by appends verified intact (ok=%v, err=%v)", ok, err)
	}
}
