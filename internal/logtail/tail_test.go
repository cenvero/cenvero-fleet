// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logtail

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode"
)

// refLines / refTail are the historical implementation (a full forward pass
// with bufio.ScanLines semantics and a ring of the last n matches) that Tail
// must reproduce exactly. A line of MaxLineBytes or more (counting a trailing
// '\r') used to fail the whole read; it now reads as longLineText(length).
type refResult struct {
	lines     []Line
	truncated bool
	total     int
}

// refLines splits data the way bufio.ScanLines does: on '\n', dropping one
// trailing '\r', with a final unterminated line still a line and no empty
// line after a final '\n'. An over-long line becomes its placeholder.
func refLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	parts := strings.Split(string(data), "\n")
	if data[len(data)-1] == '\n' {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		if len(p) >= MaxLineBytes {
			parts[i] = longLineText(int64(len(p)))
			continue
		}
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func refTail(data []byte, n int, search string) refResult {
	m := NewMatcher(search)
	var all []Line
	lines := refLines(data)
	for i, line := range lines {
		if !m.Match([]byte(line)) {
			continue
		}
		all = append(all, Line{Number: i + 1, Text: line})
	}
	res := refResult{total: len(lines)}
	if len(all) > n {
		res.truncated = true
		all = all[len(all)-n:]
	}
	res.lines = all
	return res
}

// TestRefMatchesScanner keeps the reference honest: below the length limit
// it is exactly a bufio.Scanner pass with a strings.ToLower search.
func TestRefMatchesScanner(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	for iter := 0; iter < 200; iter++ {
		data := randomLog(rng, rng.IntN(200))
		search := searches[rng.IntN(len(searches))]
		want := strings.ToLower(strings.TrimSpace(search))
		scanner := bufio.NewScanner(bytes.NewReader(data))
		var lines []Line
		number := 0
		for scanner.Scan() {
			number++
			if want == "" || strings.Contains(strings.ToLower(scanner.Text()), want) {
				lines = append(lines, Line{Number: number, Text: scanner.Text()})
			}
		}
		got := refTail(data, 1<<30, search)
		if scanner.Err() != nil || got.total != number || !equalLines(got.lines, lines) {
			t.Fatalf("reference disagrees with bufio.Scanner on %q (search %q)", data, search)
		}
	}
}

// withChunkSize runs fn with a tiny IO chunk so chunk boundaries fall inside
// lines, inside "\r\n" pairs and inside multi-byte runes.
func withChunkSize(t *testing.T, size int, fn func()) {
	t.Helper()
	saved := chunkSize
	chunkSize = size
	defer func() { chunkSize = saved }()
	fn()
}

var fragments = []string{
	"INFO request ok", "ERROR disk full", "error: retry", "Warn slow", "", " ", "\r",
	"x", "GET /api/v1/items?id=42 200", "İstanbul", "Kelvin", "kelvin", "ǅungla",
	"\xff\xfe broken utf8", "� replacement", "tab\there", "Straße", "ΣΊΣΥΦΟΣ",
	"mixed ErRoR case", "trailing space ", "cr\rinside", "中文日志 错误",
}

func randomLog(rng *rand.Rand, lines int) []byte {
	var b bytes.Buffer
	for i := 0; i < lines; i++ {
		switch rng.IntN(10) {
		case 0:
			b.WriteString(strings.Repeat("a", rng.IntN(300)))
		case 1:
			b.WriteString(fragments[rng.IntN(len(fragments))] + fragments[rng.IntN(len(fragments))])
		default:
			b.WriteString(fragments[rng.IntN(len(fragments))])
		}
		switch rng.IntN(8) {
		case 0:
			b.WriteString("\r\n")
		default:
			b.WriteByte('\n')
		}
	}
	data := b.Bytes()
	switch rng.IntN(4) {
	case 0: // unterminated last line
		data = append(data, []byte(fragments[rng.IntN(len(fragments))]+"tail")...)
	case 1: // last line is a lone "\r"
		data = append(data, '\r')
	}
	return data
}

var searches = []string{"", "error", "ERROR", "  error  ", "e", "kelvin", "istanbul", "i̇stanbul",
	"straße", "σίσυφος", "200", "/api", " ", "�", "tab\th", "cr\ri", "x\ny", "错误", "zzz"}

func compareTail(t *testing.T, data []byte, n int, search string) {
	t.Helper()
	want := refTail(data, n, search)
	got, err := Tail(bytes.NewReader(data), int64(len(data)), n, NewMatcher(search))
	if err != nil {
		t.Fatalf("n=%d search=%q: unexpected error %v", n, search, err)
	}
	if got.Truncated != want.truncated || got.TotalLines != want.total || !equalLines(got.Lines, want.lines) {
		t.Fatalf("n=%d search=%q mismatch\n got: trunc=%v total=%d %.200v\nwant: trunc=%v total=%d %.200v\ndata=%.200q",
			n, search, got.Truncated, got.TotalLines, got.Lines, want.truncated, want.total, want.lines, data)
	}
	// End is just past the last '\n' and counts the newlines before it.
	end := int64(bytes.LastIndexByte(data, '\n') + 1)
	if got.End.Offset != end || got.End.Lines != bytes.Count(data, []byte{'\n'}) {
		t.Fatalf("End = %+v, want offset %d lines %d", got.End, end, bytes.Count(data, []byte{'\n'}))
	}
	// With the line count supplied, the prefix is not counted but every
	// result is the same.
	known, err := TailKnown(bytes.NewReader(data), int64(len(data)), n, NewMatcher(search), want.total)
	if err != nil || !reflect.DeepEqual(known, got) {
		t.Fatalf("TailKnown = %+v, %v; want %+v", known, err, got)
	}
}

func equalLines(a, b []Line) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTailMatchesScannerOnFixedCases(t *testing.T) {
	cases := []string{
		"", "\n", "\n\n", "a", "a\n", "a\r", "a\r\n", "\r\n", "\r", "a\nb", "a\nb\n", "a\r\r\n", "\n\na\n\n",
		"one\ntwo\r\nthree", "ERROR\nerror\nErRoR\n", "İ\nK\n\xff\n",
	}
	for _, size := range []int{1, 2, 3, 5, 256 << 10} {
		withChunkSize(t, size, func() {
			for _, data := range cases {
				for _, n := range []int{0, 1, 2, 3, 200} {
					for _, search := range searches {
						compareTail(t, []byte(data), n, search)
					}
				}
			}
		})
	}
}

func TestTailMatchesScannerOnRandomLogs(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for iter := 0; iter < 300; iter++ {
		data := randomLog(rng, rng.IntN(400))
		size := []int{1, 3, 7, 64, 1000, 256 << 10}[rng.IntN(6)]
		withChunkSize(t, size, func() {
			for _, n := range []int{0, 1, 5, 50, 1000} {
				compareTail(t, data, n, searches[rng.IntN(len(searches))])
			}
		})
	}
}

// TestTailLongLines: a line of MaxLineBytes or more used to fail the whole
// read (FND-0574). It now reads as a placeholder that gives its length, keeps
// every line number exact, and is matched by a search like any other line.
func TestTailLongLines(t *testing.T) {
	long := func(n int) string { return strings.Repeat("L", n) }
	okLine := long(MaxLineBytes - 1)
	badLine := long(MaxLineBytes)

	cases := []struct {
		name string
		data string
		n    int
	}{
		{"max-1 terminated", "a\n" + okLine + "\nb\n", 5},
		{"max-1 unterminated", "a\n" + okLine, 5},
		{"max-1 with cr", "a\n" + long(MaxLineBytes-2) + "\r\n", 5},
		{"max terminated in window", "a\n" + badLine + "\nb\n", 5},
		{"max unterminated", "a\n" + badLine, 5},
		{"max alone", badLine, 5},
		{"max first line", badLine + "\nb\n", 5},
		{"max with cr counts the cr", "a\n" + okLine + "\r\nb\n", 5},
		{"huge in window", "a\n" + long(3*MaxLineBytes) + "\nb\n", 5},
		{"huge unterminated", "a\n" + long(3*MaxLineBytes+7), 5},
		{"two long lines", long(MaxLineBytes+3) + "\n" + long(2*MaxLineBytes) + "\r\nend", 5},
		{"long line, small n", "a\n" + badLine + "\nb\nc\n", 1},
	}
	for _, tc := range cases {
		for _, size := range []int{4096, 256 << 10} {
			withChunkSize(t, size, func() {
				for _, search := range []string{"", "l", "line of", "b", "zzz"} {
					compareTail(t, []byte(tc.data), tc.n, search)
				}
			})
		}
	}

	data := "a\n" + badLine + "\nb\n"
	got, err := Tail(strings.NewReader(data), int64(len(data)), 5, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !equalLines(got.Lines, []Line{{1, "a"}, {2, longLineText(MaxLineBytes)}, {3, "b"}}) {
		t.Fatalf("long line not replaced by its placeholder: %.200v", got.Lines)
	}

	// An over-long line far before the requested tail is skipped, not fatal,
	// and the tail still carries exact absolute numbers.
	data = "first\n" + badLine + "\n" + "x\ny\nz\n"
	got, err = Tail(strings.NewReader(data), int64(len(data)), 2, nil)
	if err != nil {
		t.Fatalf("long line outside the window must not fail the tail: %v", err)
	}
	if !equalLines(got.Lines, []Line{{4, "y"}, {5, "z"}}) || !got.Truncated {
		t.Fatalf("unexpected tail %+v", got)
	}

	// A search that rarely matches walks back through the long line.
	data = "needle\n" + long(2*MaxLineBytes) + "\nx\n"
	got, err = Tail(strings.NewReader(data), int64(len(data)), 5, NewMatcher("needle"))
	if err != nil || !equalLines(got.Lines, []Line{{1, "needle"}}) {
		t.Fatalf("search across a long line = %+v, %v", got.Lines, err)
	}
}

// TestTailSkipsLongLineWithoutBufferingIt: skipping a long line must not
// hold it in memory.
func TestTailSkipsLongLineWithoutBufferingIt(t *testing.T) {
	data := "a\n" + strings.Repeat("L", 64*MaxLineBytes) + "\nb\n"
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := Tail(strings.NewReader(data), int64(len(data)), 5, nil)
	runtime.ReadMemStats(&after)
	if err != nil || len(res.Lines) != 3 || res.TotalLines != 3 {
		t.Fatalf("Tail = %+v, %v", res, err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 16*MaxLineBytes {
		t.Fatalf("Tail allocated %d bytes to skip a %d-byte line", grew, 64*MaxLineBytes)
	}
	before = after
	fwd, err := Forward(strings.NewReader(data), Position{}, int64(len(data)), nil, ForwardLimits{})
	runtime.ReadMemStats(&after)
	if err != nil || len(fwd.Lines) != 3 {
		t.Fatalf("Forward = %+v, %v", fwd, err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 16*MaxLineBytes {
		t.Fatalf("Forward allocated %d bytes to skip a %d-byte line", grew, 64*MaxLineBytes)
	}
}

// forwardAll pages through data with Forward from `from` until it stops
// making progress, the way a follow loop would.
func forwardAll(t *testing.T, data []byte, from Position, m *Matcher, lim ForwardLimits) ([]Line, Position) {
	t.Helper()
	var out []Line
	for i := 0; ; i++ {
		if i > 100000 {
			t.Fatal("Forward did not converge")
		}
		res, err := Forward(bytes.NewReader(data), from, int64(len(data)), m, lim)
		if err != nil {
			t.Fatalf("Forward: %v", err)
		}
		if !res.More {
			out = append(out, res.Lines...)
			return out, res.Next
		}
		if res.Next.Offset <= from.Offset && len(res.Lines) == 0 {
			t.Fatalf("Forward made no progress at %+v", from)
		}
		out = append(out, res.Lines...)
		from = res.Next
	}
}

func TestForwardMatchesScanner(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for iter := 0; iter < 300; iter++ {
		data := randomLog(rng, rng.IntN(300))
		search := searches[rng.IntN(len(searches))]
		size := []int{1, 3, 7, 64, 1000, 256 << 10}[rng.IntN(6)]
		lim := []ForwardLimits{{}, {MaxLines: 1}, {MaxLines: 7}, {MaxBytes: 10}, {MaxScan: 5}, {MaxLines: 3, MaxBytes: 40, MaxScan: 100}}[rng.IntN(6)]
		withChunkSize(t, size, func() {
			want := refTail(data, 1<<30, search)
			// Start at a random line boundary.
			starts := []int{0}
			for i, c := range data {
				if c == '\n' {
					starts = append(starts, i+1)
				}
			}
			start := starts[rng.IntN(len(starts))]
			from := Position{Offset: int64(start), Lines: bytes.Count(data[:start], []byte{'\n'})}
			got, next := forwardAll(t, data, from, NewMatcher(search), lim)
			var expect []Line
			for _, l := range want.lines {
				if l.Number > from.Lines {
					expect = append(expect, l)
				}
			}
			if !equalLines(got, expect) {
				t.Fatalf("search=%q from=%+v lim=%+v chunk=%d\n got %v\nwant %v\ndata=%q", search, from, lim, size, got, expect, data)
			}
			end := int64(bytes.LastIndexByte(data, '\n') + 1)
			if end < from.Offset {
				end = from.Offset
			}
			if next.Offset != end || next.Lines != bytes.Count(data[:end], []byte{'\n'}) {
				t.Fatalf("next = %+v, want offset %d", next, end)
			}
		})
	}
}

func TestForwardHoldsBackUnterminatedLine(t *testing.T) {
	data := []byte("a\nb\npart")
	res, err := Forward(bytes.NewReader(data), Position{}, int64(len(data)), nil, ForwardLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if !equalLines(res.Lines, []Line{{1, "a"}, {2, "b"}, {3, "part"}}) {
		t.Fatalf("lines = %v", res.Lines)
	}
	if res.Next != (Position{Offset: 4, Lines: 2}) || res.More {
		t.Fatalf("next = %+v more=%v; the unterminated line must not be consumed", res.Next, res.More)
	}
	data = append(data, []byte("ial\nc\n")...)
	res, err = Forward(bytes.NewReader(data), res.Next, int64(len(data)), nil, ForwardLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if !equalLines(res.Lines, []Line{{3, "partial"}, {4, "c"}}) || res.Next.Offset != int64(len(data)) || res.Next.Lines != 4 {
		t.Fatalf("second read = %+v", res)
	}
}

// TestForwardLongLine: Forward used to fail on a line of MaxLineBytes or
// more, and its Next stayed before the line, so a follow could never get past
// it (FND-0574). It now returns the placeholder and moves past the line.
func TestForwardLongLine(t *testing.T) {
	long := strings.Repeat("x", MaxLineBytes)
	for _, size := range []int{4096, 256 << 10} {
		withChunkSize(t, size, func() {
			data := []byte("ok\n" + long + "\nnext\n")
			res, err := Forward(bytes.NewReader(data), Position{}, int64(len(data)), nil, ForwardLimits{})
			if err != nil {
				t.Fatalf("Forward over a long line: %v", err)
			}
			want := []Line{{1, "ok"}, {2, longLineText(MaxLineBytes)}, {3, "next"}}
			if !equalLines(res.Lines, want) || res.Next != (Position{Offset: int64(len(data)), Lines: 3}) || res.More {
				t.Fatalf("Forward = %.200v next=%+v more=%v", res.Lines, res.Next, res.More)
			}

			// A follow that stops at the line's start resumes past it.
			res, err = Forward(bytes.NewReader(data), Position{Offset: 3, Lines: 1}, int64(len(data)), nil, ForwardLimits{MaxLines: 1})
			if err != nil || !equalLines(res.Lines, want[1:2]) || res.Next != (Position{Offset: int64(3 + len(long) + 1), Lines: 2}) || !res.More {
				t.Fatalf("paged Forward = %.200v next=%+v more=%v err=%v", res.Lines, res.Next, res.More, err)
			}

			// A search that does not match the placeholder still moves past it.
			res, err = Forward(bytes.NewReader(data), Position{}, int64(len(data)), NewMatcher("next"), ForwardLimits{})
			if err != nil || !equalLines(res.Lines, want[2:]) || res.Next.Offset != int64(len(data)) {
				t.Fatalf("filtered Forward = %.200v next=%+v err=%v", res.Lines, res.Next, err)
			}

			// An unterminated long last line is reported but not consumed; once
			// it is terminated it is consumed.
			data = []byte("ok\n" + long + "more")
			res, err = Forward(bytes.NewReader(data), Position{}, int64(len(data)), nil, ForwardLimits{})
			if err != nil || !equalLines(res.Lines, []Line{{1, "ok"}, {2, longLineText(int64(len(long) + 4))}}) || res.Next != (Position{Offset: 3, Lines: 1}) {
				t.Fatalf("unterminated long line: %.200v next=%+v err=%v", res.Lines, res.Next, err)
			}
			data = append(data, "\r\nz\n"...)
			res, err = Forward(bytes.NewReader(data), res.Next, int64(len(data)), nil, ForwardLimits{})
			if err != nil || !equalLines(res.Lines, []Line{{2, longLineText(int64(len(long) + 5))}, {3, "z"}}) || res.Next.Offset != int64(len(data)) {
				t.Fatalf("completed long line: %.200v next=%+v err=%v", res.Lines, res.Next, err)
			}
		})
	}
	data := []byte("ok\n" + strings.Repeat("x", MaxLineBytes-1) + "\n")
	res, err := Forward(bytes.NewReader(data), Position{}, int64(len(data)), NewMatcher("xx"), ForwardLimits{})
	if err != nil || len(res.Lines) != 1 || res.Lines[0].Number != 2 {
		t.Fatalf("max-1 line: res=%d lines err=%v", len(res.Lines), err)
	}
}

// TestForwardMatchesReferenceWithLongLines pages through logs with long lines
// at random places, as a follow does.
func TestForwardMatchesReferenceWithLongLines(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	for iter := 0; iter < 12; iter++ {
		var b bytes.Buffer
		for i := 0; i < 6; i++ {
			b.Write(randomLog(rng, rng.IntN(5)))
			if b.Len() > 0 && b.Bytes()[b.Len()-1] != '\n' {
				b.WriteByte('\n')
			}
			if rng.IntN(2) == 0 {
				b.WriteString(strings.Repeat("y", MaxLineBytes-2+rng.IntN(5)))
				b.WriteString([]string{"\n", "\r\n", ""}[rng.IntN(3)])
				if rng.IntN(3) == 0 {
					b.WriteByte('\n')
				}
			}
		}
		data := b.Bytes()
		search := []string{"", "y", "line of", "error"}[rng.IntN(4)]
		lim := []ForwardLimits{{}, {MaxLines: 1}, {MaxBytes: 10}, {MaxScan: 5}}[rng.IntN(4)]
		withChunkSize(t, []int{4096, 64 << 10}[rng.IntN(2)], func() {
			want := refTail(data, 1<<30, search)
			got, next := forwardAll(t, data, Position{}, NewMatcher(search), lim)
			if !equalLines(got, want.lines) {
				t.Fatalf("search=%q lim=%+v\n got %.300v\nwant %.300v", search, lim, got, want.lines)
			}
			end := int64(bytes.LastIndexByte(data, '\n') + 1)
			if next.Offset != end || next.Lines != bytes.Count(data[:end], []byte{'\n'}) {
				t.Fatalf("next = %+v, want offset %d", next, end)
			}
			for _, n := range []int{1, 3, 1000} {
				compareTail(t, data, n, search)
			}
		})
	}
}

// TestShrunkFileReportsUnexpectedEOF: a file that is shorter than the size it
// was stat'ed at (truncated mid-read) surfaces io.ErrUnexpectedEOF, which the
// agent retries at the new size.
func TestShrunkFileReportsUnexpectedEOF(t *testing.T) {
	r := strings.NewReader("abc\ndef\n")
	if _, err := Tail(r, 1<<20, 5, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Tail err = %v", err)
	}
	if _, err := Forward(r, Position{}, 1<<20, nil, ForwardLimits{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Forward err = %v", err)
	}
	if _, err := CountLines(r, 1<<20); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("CountLines err = %v", err)
	}
}

func TestCountLines(t *testing.T) {
	for _, data := range []string{"", "a", "a\n", "\n", "a\nb", "a\nb\n", "\r"} {
		want := refTail([]byte(data), 0, "").total
		got, err := CountLines(strings.NewReader(data), int64(len(data)))
		if err != nil || got != want {
			t.Fatalf("CountLines(%q) = %d, %v; want %d", data, got, err, want)
		}
	}
}

func TestMatcherEqualsToLowerContains(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	alphabet := []string{"a", "A", "z", "Z", "@", "[", "`", "{", "0", " ", "\r", "\t", "İ", "i", "K", "k", "K",
		"ß", "ẞ", "Σ", "σ", "ς", "\xff", "\xc3", "�", "Ⱥ", "ⱥ", "ǅ", "ǆ", "é", "É", "-", "\x7f"}
	gen := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		return b.String()
	}
	for i := 0; i < 20000; i++ {
		line := gen(rng.IntN(24))
		search := gen(1 + rng.IntN(3))
		if rng.IntN(4) == 0 && len(line) > 2 {
			search = line[1 : 1+rng.IntN(len(line)-1)] // a real substring, maybe mid-rune
		}
		want := strings.Contains(strings.ToLower(line), strings.ToLower(strings.TrimSpace(search)))
		if strings.TrimSpace(search) == "" {
			want = true
		}
		if got := NewMatcher(search).Match([]byte(line)); got != want {
			t.Fatalf("Match(%q, %q) = %v, want %v", line, search, got, want)
		}
		// appendLower must be byte-identical to strings.ToLower.
		if got := string(appendLower(nil, []byte(line))); got != strings.ToLower(line) {
			t.Fatalf("appendLower(%q) = %q, want %q", line, got, strings.ToLower(line))
		}
	}
}

// TestLiteralNeedleInvariant guards the Matcher.literal shortcut: lowering
// must never turn a non-ASCII rune into an ASCII non-letter.
func TestLiteralNeedleInvariant(t *testing.T) {
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		l := unicode.ToLower(r)
		if l < 0x80 && !(('a' <= l && l <= 'z') || ('A' <= l && l <= 'Z')) {
			t.Fatalf("unicode.ToLower(%U) = %q is an ASCII non-letter", r, l)
		}
	}
}

func TestLowerASCII8(t *testing.T) {
	for c := 0; c < 0x80; c++ {
		x := uint64(c) * loBits
		want := byte(c)
		if 'A' <= c && c <= 'Z' {
			want += 'a' - 'A'
		}
		if got := lowerASCII8(x); got != uint64(want)*loBits {
			t.Fatalf("lowerASCII8(%#x) = %#x", c, got)
		}
	}
}

func ExampleTail() {
	data := "one\ntwo\nthree\nfour\n"
	res, _ := Tail(strings.NewReader(data), int64(len(data)), 2, nil)
	for _, l := range res.Lines {
		fmt.Println(l.Number, l.Text)
	}
	fmt.Println(res.Truncated, res.End.Offset, res.End.Lines)
	// Output:
	// 3 three
	// 4 four
	// true 19 4
}
