// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package safetext

import (
	"fmt"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestTerminal(t *testing.T) {
	cases := []struct {
		in, want    string
		keepNewline bool
	}{
		{"plain text: é ü 日本", "plain text: é ü 日本", false},
		{"tab\tstays", "tab\tstays", false},
		{"\x1b]52;c;ZXZpbA==\x07", `\x1b]52;c;ZXZpbA==\x07`, false},
		{"hide\r\x1b[2Kshown", `hide\x0d\x1b[2Kshown`, false},
		{"two\nlines", `two\x0alines`, false},
		{"two\nlines", "two\nlines", true},
		{"c1 \u009b31m", `c1 \x9b31m`, false},
		{"del\x7f", `del\x7f`, false},
		{"bidi \u202eevil", "bidi \\u202eevil", false},
		{"zero\u200bwidth", "zero\\u200bwidth", false},
		{"bad \xff byte", `bad \xff byte`, false},
	}
	for _, c := range cases {
		if got := Terminal(c.in, c.keepNewline); got != c.want {
			t.Errorf("Terminal(%q, %v) = %q, want %q", c.in, c.keepNewline, got, c.want)
		}
	}
}

// TestTerminalNeutralisesWholeClasses pins every character of the classes
// Terminal names, so that narrowing it to a list of known-bad ones fails here.
func TestTerminalNeutralisesWholeClasses(t *testing.T) {
	check := func(r rune) {
		t.Helper()
		want := fmt.Sprintf(`\u%04x`, r)
		if r < 0x100 {
			want = fmt.Sprintf(`\x%02x`, r)
		}
		if got := Terminal("a"+string(r)+"b", false); got != "a"+want+"b" {
			t.Errorf("Terminal with U+%04X = %q, want %q", r, got, "a"+want+"b")
		}
	}
	for r := rune(0); r < 0x20; r++ {
		if r != '\t' {
			check(r)
		}
	}
	for r := rune(0x7f); r < 0xa0; r++ { // DEL, then C1 (NEL, CSI, ST, OSC, ...)
		check(r)
	}
	n := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.Is(unicode.Cf, r) {
			check(r)
			n++
		}
	}
	if n < 100 {
		t.Fatalf("only %d format characters in the Unicode table", n)
	}
	// Named here in case the table changes: ALM, LRM, RLM, the bidi embeddings,
	// overrides and isolates, the zero-width characters and the BOM.
	for _, r := range []rune{0x061c, 0x200b, 0x200c, 0x200d, 0x200e, 0x200f, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2060, 0x2066, 0x2067, 0x2068, 0x2069, 0xfeff} {
		check(r)
	}
	// The same C1 codes as single bytes, which are not valid UTF-8.
	for c := 0x80; c < 0x100; c++ {
		if got, want := Terminal("a"+string([]byte{byte(c)})+"b", true), fmt.Sprintf(`a\x%02xb`, c); got != want {
			t.Errorf("Terminal with byte 0x%02x = %q, want %q", c, got, want)
		}
	}
}

func TestBound(t *testing.T) {
	if got := Bound("日本語", 4); got != "日" || !utf8.ValidString(got) {
		t.Fatalf("Bound split a rune: %q", got)
	}
	if got := Bound("short", 10); got != "short" {
		t.Fatalf("Bound changed short text: %q", got)
	}
	if got := Bound("abc", -1); got != "" {
		t.Fatalf("Bound with negative max = %q", got)
	}
}
