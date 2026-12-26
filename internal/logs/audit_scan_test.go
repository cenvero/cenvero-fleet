// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// pages reads the log backwards in pages of limit entries.
func pages(t *testing.T, path string, limit int, maxBytes int64) (entries []AuditEntry, n int) {
	t.Helper()
	for end := int64(-1); ; {
		page := 0
		next, err := ScanAuditBack(path, end, maxBytes, func(at int64, e AuditEntry) bool {
			if end >= 0 && at >= end {
				t.Fatalf("an entry at %d, though only those before %d were asked for", at, end)
			}
			entries = append(entries, e)
			page++
			return page < limit
		})
		if err != nil {
			t.Fatal(err)
		}
		if n++; next == 0 {
			slices.Reverse(entries)
			return entries, n
		}
		end = next
	}
}

func TestTheAuditLogIsReadInPages(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "_audit.log")
	if got, _ := pages(t, path, 5, 1<<20); len(got) != 0 {
		t.Fatalf("a log that does not exist: %v", actions(got))
	}
	log := NewAuditLog(path)
	for i := range 40 {
		if err := log.Append(AuditEntry{Action: fmt.Sprintf("a%d", i), Details: strings.Repeat("x", (i*104729)%(3*auditScanChunk/2))}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := log.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 3, 7, 40, 100} {
		for _, maxBytes := range []int64{1, auditScanChunk, 1 << 30} { // a small one cuts the pages
			if got, n := pages(t, path, limit, maxBytes); !slices.Equal(got, all) {
				t.Errorf("pages of %d, %d bytes: %d pages with %v", limit, maxBytes, n, actions(got))
			}
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, end := range []int64{3, info.Size() + 1, info.Size() - 2} {
		if _, err := ScanAuditBack(path, end, 1<<20, func(int64, AuditEntry) bool { return true }); !errors.Is(err, ErrNoSuchEntry) {
			t.Errorf("before %d, where no line begins: %v", end, err)
		}
	}
}

func TestTheAuditLogIsFoundByTime(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "_audit.log")
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	log := NewAuditLog(path)
	const n = 60
	for i := range n {
		if err := log.Append(AuditEntry{Timestamp: start.Add(time.Duration(i) * time.Minute), Action: fmt.Sprintf("a%d", i), Details: strings.Repeat("x", auditScanChunk/5)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int{-5, 0, 1, 30, 59, 100} {
		at := start.Add(time.Duration(i) * time.Minute)
		end, err := AuditOffset(path, at, 2*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		found, read := 0, 0
		if _, err := ScanAuditBack(path, end, 1<<30, func(_ int64, e AuditEntry) bool {
			if read++; e.Timestamp.Before(at) {
				found++
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if want := min(max(i, 0), n); found != want {
			t.Errorf("before entry %d: %d entries, want %d", i, found, want)
		}
		if i == 30 && read > 45 {
			t.Errorf("before entry %d: %d entries were read", i, read)
		}
	}
	if end, err := AuditOffset(path+"-none", start, 0); err != nil || end != 0 {
		t.Errorf("a log that does not exist: %d, %v", end, err)
	}
}
