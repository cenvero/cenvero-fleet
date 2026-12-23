// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A local file name need not be UTF-8. The entry recording it must verify, and
// must not hide what comes after it.
func TestAuditEntryWithInvalidUTF8Verifies(t *testing.T) {
	log := NewAuditLog(filepath.Join(t.TempDir(), "audit.log"))
	name := "/srv/caf\xe9/\xff\ufffd.txt"
	if err := log.Append(AuditEntry{Action: "file.upload", Target: name, Operator: "op\xc3", Details: name}); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(AuditEntry{Action: "next", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	if res, err := log.VerifyReport(); err != nil || !res.Intact {
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
	entries, err := log.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := `/srv/caf\xe9/\xff` + "\ufffd.txt"
	if entries[0].Target != want || entries[0].Details != want || entries[0].Operator != `op\xc3` {
		t.Fatalf("entry = %+v, want %q", entries[0], want)
	}
}

// One entry an older release hashed before U+FFFD replaced its bytes never
// verifies; edits after it must be reported all the same.
func TestVerifyReportGoesOnAfterABreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	log := NewAuditLog(path)
	for _, details := range []string{"one", "caf\ufffd", "three", "four", "five"} {
		if err := log.Append(AuditEntry{Action: "a", Operator: "op", Details: details}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), "caf\ufffd", "caf\ufffd!", 1)
	edited = strings.Replace(edited, `"four"`, `"FOUR"`, 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := log.VerifyReport()
	if err != nil || res.Intact || res.BrokenAt != 1 || len(res.Problems) != 2 {
		t.Fatalf("VerifyReport = %+v, %v; want entries 1 and 3 reported", res, err)
	}
	if !strings.Contains(res.Problems[0], "U+FFFD") || !strings.HasPrefix(res.Problems[1], "entry 3 ") || strings.Contains(res.Problems[1], "U+FFFD") {
		t.Fatalf("problems = %q", res.Problems)
	}
}

func TestVerifyReportBoundsItsProblems(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	log := NewAuditLog(path)
	for range maxReportedChainBreaks + 5 {
		if err := log.Append(AuditEntry{Action: "a", Operator: "op", Details: "before"}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), "before", "after")), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := log.VerifyReport()
	if err != nil || res.BrokenAt != 0 || len(res.Problems) != maxReportedChainBreaks+1 || !strings.Contains(res.Problems[maxReportedChainBreaks], "5 more entries") {
		t.Fatalf("VerifyReport = %+v, %v", res, err)
	}
}
