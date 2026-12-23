// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package textdiff

import (
	"fmt"
	"strings"
	"testing"
)

func TestUnifiedSmallEditInLargeFile(t *testing.T) {
	t.Parallel()
	var a strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&a, "line %d\n", i)
	}
	b := strings.Replace(a.String(), "line 12345\n", "changed\n", 1)
	out := Unified("a", "b", a.String(), b)
	want := "--- a\n+++ b\n@@ -12343,7 +12343,7 @@\n line 12342\n line 12343\n line 12344\n-line 12345\n+changed\n line 12346\n line 12347\n line 12348\n"
	if out != want {
		t.Fatalf("diff =\n%s\nwant\n%s", out, want)
	}
}

func TestUnifiedFinalNewline(t *testing.T) {
	t.Parallel()
	const marker = "\\ No newline at end of file\n"
	for name, tc := range map[string]struct{ a, b, want string }{
		"only the newline added":     {"x\ny", "x\ny\n", "@@ -1,2 +1,2 @@\n x\n-y\n" + marker + "+y\n"},
		"only the newline removed":   {"x\ny\n", "x\ny", "@@ -1,2 +1,2 @@\n x\n-y\n+y\n" + marker},
		"removed with a change":      {"x\ny\n", "x\nz", "@@ -1,2 +1,2 @@\n x\n-y\n+z\n" + marker},
		"missing on both sides":      {"x\ny", "z\ny", "@@ -1,2 +1,2 @@\n-x\n+z\n y\n" + marker},
		"missing on both, changed":   {"x", "y", "@@ -1 +1 @@\n-x\n" + marker + "+y\n" + marker},
		"new file without a newline": {"", "x", "@@ -0,0 +1 @@\n+x\n" + marker},
		"new file with one newline":  {"", "\n", "@@ -0,0 +1 @@\n+\n"},
	} {
		if out := Unified("a", "b", tc.a, tc.b); out != "--- a\n+++ b\n"+tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, out, tc.want)
		}
	}
	// Far from the change, the end of the file is not part of the diff.
	a := strings.Repeat("same\n", 20) + "end"
	if out := Unified("a", "b", a, "new\n"+a); strings.Contains(out, "No newline") {
		t.Errorf("marker without its line:\n%s", out)
	}
}

func TestUnifiedLimitTruncates(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("old\n", 500)
	b := strings.Repeat("new\n", 500)
	out, truncated := UnifiedLimit("a", "b", a, b, 200)
	if !truncated || len(out) > 260 || !strings.Contains(out, "diff truncated") {
		t.Fatalf("truncated=%v len=%d:\n%s", truncated, len(out), out)
	}
}

func TestUnifiedHugeChangeFallsBackToBlocks(t *testing.T) {
	t.Parallel()
	var a, b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&a, "a%d\n", i)
		fmt.Fprintf(&b, "b%d\n", i)
	}
	out := Unified("a", "b", a.String(), b.String())
	if !strings.HasPrefix(out, "--- a\n+++ b\n@@ -1,3000 +1,3000 @@\n-a0\n") {
		t.Fatalf("unexpected header:\n%.200s", out)
	}
}
