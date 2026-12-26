// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func actions(entries []AuditEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Action
	}
	return out
}

// scanAll returns what Back finds, oldest first.
func scanAll(t *testing.T, s *AuditScanner, maxBytes int64) (entries []AuditEntry, cut bool) {
	t.Helper()
	cut, err := s.Back(maxBytes, func(e AuditEntry) bool { entries = append(entries, e); return true })
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(entries)
	return entries, cut
}

func scanNew(t *testing.T, s *AuditScanner) (entries []AuditEntry, ok bool) {
	t.Helper()
	ok, err := s.New(func(e AuditEntry) { entries = append(entries, e) })
	if err != nil {
		t.Fatal(err)
	}
	return entries, ok
}

func TestAuditScannerReadsBackAndThenOnlyWhatIsNew(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "_audit.log")
	log := NewAuditLog(path)
	add := func(from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			// Some lines are longer than the scanner's chunks.
			details := strings.Repeat("x", (i*104729)%(3*auditScanChunk/2))
			if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Details: details}); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := NewAuditScanner(path)
	if got, cut := scanAll(t, s, 1<<30); len(got) != 0 || cut {
		t.Fatalf("a log that does not exist: %v, cut %v", actions(got), cut)
	}
	if _, ok := scanNew(t, s); !ok {
		t.Fatal("nothing new in a log that does not exist counts as a changed log")
	}

	add(0, 25)
	all, err := log.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if got, cut := scanAll(t, s, 1<<30); !slices.Equal(got, all) || cut {
		t.Fatalf("Back found %v, cut %v", actions(got), cut)
	}
	if got, ok := scanNew(t, s); !ok || len(got) != 0 {
		t.Fatalf("New without a change: %v, %v", actions(got), ok)
	}
	add(25, 40)
	all, _ = log.ReadAll()
	if got, ok := scanNew(t, s); !ok || !slices.Equal(got, all[25:]) {
		t.Fatalf("New found %v, %v; want a25 to a39", actions(got), ok)
	}

	// Stopping early, by the caller or by the limit, still leaves New working.
	n := 0
	if cut, err := s.Back(1<<30, func(AuditEntry) bool { n++; return n < 3 }); err != nil || cut || n != 3 {
		t.Fatalf("stopped by the caller: %d entries, cut %v, %v", n, cut, err)
	}
	if got, cut := scanAll(t, s, auditScanChunk); !cut || len(got) == 0 || len(got) == len(all) || !slices.Equal(got, all[len(all)-len(got):]) {
		t.Fatalf("stopped by the limit: %v, cut %v", actions(got), cut)
	}
	add(40, 41)
	if got, ok := scanNew(t, s); !ok || len(got) != 1 || got[0].Action != "a40" {
		t.Fatalf("New after an early stop: %v, %v", actions(got), ok)
	}
}

func TestAuditScannerWaitsForTheEndOfALine(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "_audit.log")
	half := legacyLine(t, "second")
	writeRawAudit(t, path, legacyLine(t, "first")+"\nnot an entry\n"+half[:10])
	s := NewAuditScanner(path)
	if got, _ := scanAll(t, s, 1<<30); !slices.Equal(actions(got), []string{"first"}) {
		t.Fatalf("Back found %v", actions(got))
	}
	if got, ok := scanNew(t, s); !ok || len(got) != 0 {
		t.Fatalf("half a line was read: %v, %v", actions(got), ok)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(half[10:] + "\n")
	if cerr := f.Close(); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	if got, ok := scanNew(t, s); !ok || !slices.Equal(actions(got), []string{"second"}) {
		t.Fatalf("the finished line: %v, %v", actions(got), ok)
	}
}

func TestAuditScannerNoticesAnotherFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "_audit.log")
	line := legacyLine(t, "x") + "\n"
	writeRawAudit(t, path, line+line)
	s := NewAuditScanner(path)
	scanAll(t, s, 1<<30)
	writeRawAudit(t, path, line)
	if _, ok := scanNew(t, s); ok {
		t.Error("a log that was cut was read on")
	}
	scanAll(t, s, 1<<30)
	other := path + ".new"
	writeRawAudit(t, other, line+line+line)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if _, ok := scanNew(t, s); ok {
		t.Error("another file was read on")
	}
}
