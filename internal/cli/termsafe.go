// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/safetext"
)

// hasHiddenRunes reports whether s would not display as itself on a terminal:
// invalid UTF-8, control characters (C0 — including tab, newline and carriage
// return — DEL and C1) or Unicode format characters such as bidi overrides and
// zero-width spaces. Any of these can move the cursor, erase, recolour or
// reorder what an operator sees, so text built from them can pose as other text.
func hasHiddenRunes(s string) bool {
	for i, r := range s {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(s[i:]); size <= 1 {
				return true
			}
		}
		if r == ' ' {
			continue
		}
		if !strconv.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// escapeHiddenJSON writes the characters of encoded JSON that a terminal would
// not show as themselves (DEL, C1 controls, bidi overrides, zero-width
// characters) as \uXXXX. encoding/json leaves them in place; the escaped form
// decodes to the same strings. They occur only inside JSON strings.
func escapeHiddenJSON(data []byte) []byte {
	hidden := func(r rune) bool { return r >= 0x7f && r < 0xa0 || unicode.Is(unicode.Cf, r) }
	if bytes.IndexFunc(data, hidden) < 0 {
		return data
	}
	out := make([]byte, 0, len(data)+64)
	for _, r := range string(data) {
		if !hidden(r) {
			out = utf8.AppendRune(out, r)
			continue
		}
		for _, unit := range utf16.AppendRune(nil, r) {
			out = fmt.Appendf(out, `\u%04x`, unit)
		}
	}
	return out
}

// displayExact renders s for an operator who must see exactly what it is (an
// approval review, say): unchanged when it displays as itself, otherwise
// Go-quoted so every hidden character shows as a visible escape.
func displayExact(s string) string {
	if !hasHiddenRunes(s) {
		return s
	}
	return strconv.Quote(s)
}

// plainWriter passes text on without anything that drives a terminal. A command
// that prints what a server or a file from elsewhere says writes through it, so that
// no single value can be forgotten. Such text shows escaped.
type plainWriter struct{ w io.Writer }

func plainText(w io.Writer) io.Writer { return plainWriter{w} }

func (p plainWriter) Write(data []byte) (int, error) {
	if _, err := io.WriteString(p.w, safetext.Terminal(string(data), true)); err != nil {
		return 0, err
	}
	return len(data), nil
}

// displayArgs is shellJoin for review output: an argument with hidden
// characters is Go-quoted instead of shell-quoted, so nothing in it reaches the
// terminal verbatim.
func displayArgs(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if hasHiddenRunes(a) {
			parts[i] = strconv.Quote(a)
		} else {
			parts[i] = shellJoin([]string{a})
		}
	}
	return strings.Join(parts, " ")
}
