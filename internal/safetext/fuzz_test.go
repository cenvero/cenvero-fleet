// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package safetext

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// Whatever a server sends, nothing of it can drive a terminal.
func FuzzTerminal(f *testing.F) {
	for _, s := range []string{"", "web-01", "\x1b[2J", "\x9b31m", "\u202egnp.exe", "a\r\nb\tc", "\xff\xfe", "\U000e0041", "é\u0301"} {
		f.Add(s, false, 7)
		f.Add(s, true, 1)
	}
	f.Fuzz(func(t *testing.T, s string, keepNewline bool, limit int) {
		out := Terminal(s, keepNewline)
		if !utf8.ValidString(out) {
			t.Fatalf("%q became %q, which is not UTF-8", s, out)
		}
		for _, r := range out {
			if r != '\t' && (!keepNewline || r != '\n') && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				t.Fatalf("%q kept %U in %q", s, r, out)
			}
		}
		if again := Terminal(out, keepNewline); again != out {
			t.Fatalf("%q became %q, and then %q", s, out, again)
		}
		cut := Bound(out, limit)
		if len(cut) > max(limit, 0) || !strings.HasPrefix(out, cut) || !utf8.ValidString(cut) {
			t.Fatalf("Bound(%q, %d) = %q", out, limit, cut)
		}
	})
}
