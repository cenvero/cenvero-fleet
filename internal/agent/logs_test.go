// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/logtail"
	"github.com/cenvero/fleet/pkg/proto"
)

// legacyRead is the historical log.read (a full forward scan) that the
// offset-based reader must reproduce for every plain read.
func legacyRead(t *testing.T, path, search string, tail int) ([]proto.LogLine, bool) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if tail <= 0 {
		tail = 200
	}
	lines, truncated, err := scanLogStream(f, search, min(tail, maxLogTailLines))
	if err != nil {
		t.Fatal(err)
	}
	return lines, truncated
}

// scanLogStream is the original forward scan of log.read, kept as the oracle
// for the offset-based reader. It returns the last tailLines lines matching
// search.
func scanLogStream(file *os.File, search string, tailLines int) ([]proto.LogLine, bool, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), logtail.MaxLineBytes)

	ring := make([]proto.LogLine, tailLines)
	matched := 0
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := scanner.Text()
		if search != "" && !strings.Contains(strings.ToLower(line), search) {
			continue
		}
		ring[matched%tailLines] = proto.LogLine{Number: lineNumber, Text: line}
		matched++
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}

	n := min(matched, tailLines)
	out := make([]proto.LogLine, n)
	start := 0
	if matched > tailLines {
		start = matched % tailLines
	}
	for i := range n {
		out[i] = ring[(start+i)%tailLines]
	}
	return out, matched > tailLines, nil
}

func readLog(t *testing.T, payload proto.LogReadPayload) proto.LogReadResult {
	t.Helper()
	res, err := defaultLogReader().Read(context.Background(), payload)
	if err != nil {
		t.Fatalf("Read(%+v) error = %v", payload, err)
	}
	return res
}

func writeLog(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendLog(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func texts(lines []proto.LogLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = fmt.Sprintf("%d:%s", l.Number, l.Text)
	}
	return out
}

func TestLogReadMatchesLegacyScan(t *testing.T) {
	dir := t.TempDir()
	rng := rand.New(rand.NewPCG(7, 8))
	words := []string{"INFO ok", "ERROR boom", "error again", "", "\r", "İ", "\u212A", "x\xff", "GET /a 200", "warn"}
	for iter := 0; iter < 60; iter++ {
		var b strings.Builder
		for n := rng.IntN(3000); n > 0; n-- {
			b.WriteString(words[rng.IntN(len(words))])
			b.WriteString(strings.Repeat("y", rng.IntN(120)))
			if rng.IntN(6) == 0 {
				b.WriteString("\r")
			}
			b.WriteString("\n")
		}
		if rng.IntN(3) == 0 {
			b.WriteString("unterminated")
		}
		path := filepath.Join(dir, fmt.Sprintf("app-%d.log", iter))
		writeLog(t, path, b.String())
		for _, tail := range []int{0, 1, 7, 200, 5000} {
			for _, search := range []string{"", "error", " ERROR ", "i", "k", "200", "zzz"} {
				want, wantTrunc := legacyRead(t, path, search, tail)
				got := readLog(t, proto.LogReadPayload{Path: path, TailLines: tail, Search: search})
				if !reflect.DeepEqual(got.Lines, want) || got.Truncated != wantTrunc {
					t.Fatalf("iter %d tail %d search %q:\n got %v (trunc %v)\nwant %v (trunc %v)",
						iter, tail, search, texts(got.Lines), got.Truncated, texts(want), wantTrunc)
				}
				if got.Path != path || got.Cursor == nil || got.Reset || got.More {
					t.Fatalf("unexpected result metadata %+v", got)
				}
			}
		}
	}
}

func TestLogReadEmptyResultEncodesEmptyLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.log")
	writeLog(t, path, "")
	res := readLog(t, proto.LogReadPayload{Path: path})
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"lines":[]`) {
		t.Fatalf("empty result must encode lines as [], got %s", data)
	}
	// An old controller's view of the result: unknown fields are ignored and
	// the known ones are exactly what it always got.
	var old struct {
		Path      string          `json:"path"`
		Lines     []proto.LogLine `json:"lines"`
		Truncated bool            `json:"truncated,omitempty"`
	}
	if err := json.Unmarshal(data, &old); err != nil || old.Path != path || old.Lines == nil {
		t.Fatalf("old controller decode: %+v err=%v", old, err)
	}
}

func TestLogReadCursorFollowsAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	writeLog(t, path, "one\ntwo\nthree\n")

	first := readLog(t, proto.LogReadPayload{Path: path, TailLines: 2})
	if got := texts(first.Lines); !reflect.DeepEqual(got, []string{"2:two", "3:three"}) || !first.Truncated {
		t.Fatalf("tail = %v truncated=%v", got, first.Truncated)
	}
	if first.Cursor == nil || first.Cursor.Offset != 14 || first.Cursor.Line != 3 {
		t.Fatalf("cursor = %+v", first.Cursor)
	}

	// Nothing new: no lines, same position.
	idle := readLog(t, proto.LogReadPayload{Path: path, TailLines: 2, Cursor: first.Cursor})
	if len(idle.Lines) != 0 || idle.Reset || idle.More || *idle.Cursor != *first.Cursor {
		t.Fatalf("idle poll = %+v", idle)
	}

	// More lines than TailLines arrive between polls: all are returned.
	appendLog(t, path, "four\nfive\r\nsix\nsev")
	next := readLog(t, proto.LogReadPayload{Path: path, TailLines: 2, Cursor: idle.Cursor})
	if got := texts(next.Lines); !reflect.DeepEqual(got, []string{"4:four", "5:five", "6:six", "7:sev"}) {
		t.Fatalf("poll = %v", got)
	}
	// The unterminated "sev" is reported but not consumed.
	if next.Cursor.Line != 6 || next.Reset {
		t.Fatalf("cursor after partial line = %+v", next.Cursor)
	}
	appendLog(t, path, "en\n")
	next = readLog(t, proto.LogReadPayload{Path: path, TailLines: 2, Cursor: next.Cursor})
	if got := texts(next.Lines); !reflect.DeepEqual(got, []string{"7:seven"}) || next.Cursor.Line != 7 {
		t.Fatalf("completed line poll = %v cursor %+v", got, next.Cursor)
	}

	// A search applies to cursor reads too, with absolute numbers.
	appendLog(t, path, "ERROR a\nfine\nerror b\n")
	next = readLog(t, proto.LogReadPayload{Path: path, Search: "error", Cursor: next.Cursor})
	if got := texts(next.Lines); !reflect.DeepEqual(got, []string{"8:ERROR a", "10:error b"}) || next.Cursor.Line != 10 {
		t.Fatalf("search poll = %v cursor %+v", got, next.Cursor)
	}
}

func TestLogReadCursorResetsOnTruncationAndRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	writeLog(t, path, "a1\na2\na3\na4\n")
	cur := readLog(t, proto.LogReadPayload{Path: path}).Cursor

	// copytruncate: same inode, shorter file.
	writeLog(t, path, "b1\n")
	res := readLog(t, proto.LogReadPayload{Path: path, Cursor: cur})
	if !res.Reset || !reflect.DeepEqual(texts(res.Lines), []string{"1:b1"}) {
		t.Fatalf("truncation: %+v", res)
	}

	// Truncated and regrown past the old offset between polls.
	cur = res.Cursor
	writeLog(t, path, "c1 longer than before\nc2\n")
	res = readLog(t, proto.LogReadPayload{Path: path, Cursor: cur})
	if !res.Reset || !reflect.DeepEqual(texts(res.Lines), []string{"1:c1 longer than before", "2:c2"}) {
		t.Fatalf("truncate+regrow: %+v", res)
	}

	// Rotation by rename: the path now names a new file (same size even).
	cur = res.Cursor
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	writeLog(t, path, "d1 longer than before\nd2\n")
	res = readLog(t, proto.LogReadPayload{Path: path, Cursor: cur})
	if logFileID(mustStat(t, path)) != "" && !res.Reset {
		t.Fatalf("rotation must reset: %+v", res)
	}
	if !reflect.DeepEqual(texts(res.Lines), []string{"1:d1 longer than before", "2:d2"}) {
		t.Fatalf("rotation lines: %v", texts(res.Lines))
	}

	// Garbage cursors never read out of place; they reset.
	for _, bad := range []proto.LogCursor{
		{Offset: -1}, {Offset: 3, Line: 4}, {Offset: 1 << 40}, {Offset: 5, Line: 1, FileID: res.Cursor.FileID, Sum: res.Cursor.Sum},
		{Offset: res.Cursor.Offset, Line: res.Cursor.Line, FileID: "0:0", Sum: res.Cursor.Sum},
		{Offset: res.Cursor.Offset, Line: res.Cursor.Line, FileID: res.Cursor.FileID, Sum: "bogus"},
	} {
		got := readLog(t, proto.LogReadPayload{Path: path, Cursor: &bad})
		if !got.Reset || len(got.Lines) != 2 {
			t.Fatalf("cursor %+v: %+v", bad, got)
		}
	}
}

// TestLogReadCursorResetLargeFileUsesTail: when the path was replaced by a big
// file (not a fresh rotation), a reset shows its tail rather than all of it.
func TestLogReadCursorResetLargeFileUsesTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	writeLog(t, path, "old\n")
	cur := readLog(t, proto.LogReadPayload{Path: path}).Cursor

	var b strings.Builder
	for i := 1; b.Len() <= maxLogFollowBytes; i++ {
		fmt.Fprintf(&b, "big %07d %s\n", i, strings.Repeat("q", 100))
	}
	writeLog(t, path+".new", b.String())
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	total := strings.Count(b.String(), "\n")
	res := readLog(t, proto.LogReadPayload{Path: path, TailLines: 2, Cursor: cur})
	if !res.Reset || !res.Truncated || len(res.Lines) != 2 || res.Lines[1].Number != total || res.More {
		t.Fatalf("large reset = reset %v truncated %v lines %v", res.Reset, res.Truncated, texts(res.Lines)[:min(2, len(res.Lines))])
	}
}

// TestLogReadCursorResetReadsSmallFileFromStart: after a rotation the new
// file is read from its first line, even beyond TailLines, so a follower
// loses nothing written between the rotation and the next poll.
func TestLogReadCursorResetReadsSmallFileFromStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	writeLog(t, path, "old 1\nold 2\n")
	cur := readLog(t, proto.LogReadPayload{Path: path}).Cursor
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	writeLog(t, path, "new 1\nnew 2\nnew 3\nnew 4\n")
	res := readLog(t, proto.LogReadPayload{Path: path, TailLines: 2, Cursor: cur})
	if !res.Reset || res.Truncated || !reflect.DeepEqual(texts(res.Lines), []string{"1:new 1", "2:new 2", "3:new 3", "4:new 4"}) {
		t.Fatalf("small reset = %+v", res)
	}
	if res.Cursor == nil || res.Cursor.Line != 4 {
		t.Fatalf("cursor after reset = %+v", res.Cursor)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestLogReadCursorPagesLargeAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	writeLog(t, path, "start\n")
	cur := readLog(t, proto.LogReadPayload{Path: path}).Cursor

	// ~6MiB appended at once: more than one page of returned text.
	var b strings.Builder
	const n = 60000
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %06d %s\n", i, strings.Repeat("z", 90))
	}
	appendLog(t, path, b.String())

	seen := 0
	pages := 0
	for {
		res := readLog(t, proto.LogReadPayload{Path: path, Cursor: cur})
		pages++
		for _, l := range res.Lines {
			seen++
			if want := fmt.Sprintf("line %06d ", seen); l.Number != seen+1 || !strings.HasPrefix(l.Text, want) {
				t.Fatalf("line %d = %d:%q", seen, l.Number, l.Text[:min(20, len(l.Text))])
			}
		}
		cur = res.Cursor
		if !res.More {
			break
		}
	}
	if seen != n || pages < 2 {
		t.Fatalf("read %d lines in %d pages, want %d lines over several pages", seen, pages, n)
	}
}

func TestLogReadCursorKeepsSandbox(t *testing.T) {
	root := t.TempDir()
	SetAllowedFileRoots([]string{root})
	defer SetAllowedFileRoots(nil)
	outside := filepath.Join(t.TempDir(), "secret.log")
	writeLog(t, outside, "secret\n")
	_, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: outside, Cursor: &proto.LogCursor{}})
	if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != "invalid_log_path" {
		t.Fatalf("cursor read outside --file-root: err = %v", err)
	}
}

// FND-0574: a line of logtail.MaxLineBytes or more no longer fails log.read.
// It reads as a placeholder giving its length, the numbering stays exact, and
// the same holds when the line is longer than the tail window, which is then
// found by walking back to the line's start.
func TestLogReadLongLineReadsAsPlaceholder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.log")
	content := "ok\n" + strings.Repeat("x", 1024*1024) + "\n"
	writeLog(t, path, content)
	saved := logTailWindow
	t.Cleanup(func() { logTailWindow = saved })
	for _, window := range []int64{saved, 64 << 10} {
		logTailWindow = window
		res, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: path})
		if err != nil {
			t.Fatalf("window %d: err = %v", window, err)
		}
		if len(res.Lines) != 2 || res.Truncated || res.Lines[0] != (proto.LogLine{Number: 1, Text: "ok"}) {
			t.Fatalf("window %d: lines = %.200v truncated %v", window, res.Lines, res.Truncated)
		}
		if long := res.Lines[1]; long.Number != 2 || !strings.HasPrefix(long.Text, "[fleet: line of 1048576 bytes not shown") {
			t.Fatalf("window %d: long line = %d:%.200q", window, long.Number, long.Text)
		}
		if res.Cursor == nil || res.Cursor.Line != 2 || res.Cursor.Offset != int64(len(content)) {
			t.Fatalf("window %d: cursor = %+v", window, res.Cursor)
		}
	}
}

func TestLogReadRefusesNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	// A directory has no log to read; it is refused before it is opened.
	_, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: dir})
	if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != "not_regular" {
		t.Fatalf("directory read err = %v, want not_regular", err)
	}
}

// FND-0190: boundedTail, which reads a large log window by window, gives
// exactly what logtail.Tail gives (lines, numbers, Truncated, end position)
// whenever the reply fits, for windows far smaller than the file.
func TestBoundedTailMatchesTail(t *testing.T) {
	saved := logTailWindow
	t.Cleanup(func() { logTailWindow = saved })
	dir := t.TempDir()
	rng := rand.New(rand.NewPCG(3, 4))
	words := []string{"INFO ok", "ERROR boom", "error again", "", "\r", "x\xff", "GET /a 200", "warn"}
	for iter := 0; iter < 40; iter++ {
		var b strings.Builder
		for n := rng.IntN(800); n > 0; n-- {
			b.WriteString(words[rng.IntN(len(words))])
			b.WriteString(strings.Repeat("y", rng.IntN(60)))
			if rng.IntN(30) == 0 {
				// Longer than the small windows: such a line is a window
				// of its own.
				b.WriteString(strings.Repeat("w", rng.IntN(6000)))
			}
			b.WriteString("\n")
		}
		if rng.IntN(3) == 0 {
			b.WriteString("unterminated")
		}
		path := filepath.Join(dir, fmt.Sprintf("app-%d.log", iter))
		writeLog(t, path, b.String())
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		size := mustStat(t, path).Size()
		for _, window := range []int64{100, 333, 4096, 1 << 20} {
			logTailWindow = window
			for _, n := range []int{0, 1, 7, 200, 5000} {
				for _, search := range []string{"", "error", "200", "zzz"} {
					m := logtail.NewMatcher(search)
					want, werr := logtail.Tail(f, size, n, m)
					got, gerr := boundedTail(f, size, n, m)
					if werr != nil || gerr != nil {
						t.Fatalf("errors: tail %v, bounded %v", werr, gerr)
					}
					if len(want.Lines) == 0 {
						want.Lines = []logtail.Line{}
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("iter %d window %d n %d search %q:\n got %+v\nwant %+v", iter, window, n, search, got, want)
					}
				}
			}
		}
		_ = f.Close()
	}
}

// boundedTail gives what logtail.Tail gives for logs with lines of
// logtail.MaxLineBytes or more, which read as placeholders, including lines
// longer than the window (so no line starts inside it).
func TestBoundedTailMatchesTailWithLongLines(t *testing.T) {
	saved := logTailWindow
	t.Cleanup(func() { logTailWindow = saved })
	long := func(n int) string { return strings.Repeat("L", n) }
	bad := long(logtail.MaxLineBytes)
	cases := []struct{ name, data string }{
		{"middle", "a\n" + bad + "\nb\n"},
		{"first", bad + "\nb\nc\n"},
		{"alone", bad},
		{"last terminated", "a\nb\n" + bad + "\n"},
		{"last unterminated", "a\nb\n" + long(logtail.MaxLineBytes+5)},
		{"last with cr", "a\n" + bad + "\r\n"},
		{"two in a row", "a\n" + long(logtail.MaxLineBytes+3) + "\n" + long(2*logtail.MaxLineBytes) + "\r\nend"},
		{"huge", "x\ny\n" + long(3*logtail.MaxLineBytes) + "\nz\n"},
		{"short lines around", strings.Repeat("ERROR line of text\n", 3000) + bad + "\n" + strings.Repeat("b ok\n", 3000)},
	}
	for _, tc := range cases {
		r := strings.NewReader(tc.data)
		size := int64(len(tc.data))
		for _, window := range []int64{100, 4096, 2 << 20, saved} {
			logTailWindow = window
			for _, n := range []int{0, 1, 5, 200} {
				for _, search := range []string{"", "line of", "b", "zzz"} {
					m := logtail.NewMatcher(search)
					want, werr := logtail.Tail(r, size, n, m)
					got, gerr := boundedTail(r, size, n, m)
					if werr != nil || gerr != nil {
						t.Fatalf("%s: errors: tail %v, bounded %v", tc.name, werr, gerr)
					}
					if len(want.Lines) == 0 {
						want.Lines = []logtail.Line{}
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("%s window %d n %d search %q:\n got %.300v\nwant %.300v", tc.name, window, n, search, got, want)
					}
				}
			}
		}
	}
}

// longLineLog is a log of head, then long 'L' bytes, then tail, generated on
// read so that a line far longer than the real window costs neither memory
// nor disk. It records the largest single read.
type longLineLog struct {
	head, tail string
	long       int64
	maxRead    int
}

var longLineFill = []byte(strings.Repeat("L", 64<<10))

func (l *longLineLog) size() int64 { return int64(len(l.head)) + l.long + int64(len(l.tail)) }

func (l *longLineLog) ReadAt(p []byte, off int64) (int, error) {
	l.maxRead = max(l.maxRead, len(p))
	head, longEnd := int64(len(l.head)), int64(len(l.head))+l.long
	n := 0
	for n < len(p) {
		pos := off + int64(n)
		switch {
		case pos < head:
			n += copy(p[n:], l.head[pos:])
		case pos < longEnd:
			n += copy(p[n:min(len(p), n+int(longEnd-pos))], longLineFill)
		case pos < l.size():
			n += copy(p[n:], l.tail[pos-longEnd:])
		default:
			return n, io.EOF
		}
	}
	return n, nil
}

// A line longer than the real 4 MiB window gives the same tail as
// logtail.Tail, with small reads and without being held in memory.
func TestBoundedTailLineLongerThanWindow(t *testing.T) {
	for _, l := range []*longLineLog{
		{head: "a\n", long: 3*logTailWindow + 7, tail: "\nb\n"},
		{head: "x\ny\n", long: 2*logTailWindow + 1, tail: ""},
		{head: "", long: logTailWindow + 1, tail: "\r\nend"},
	} {
		size := l.size()
		for _, n := range []int{0, 1, 5} {
			for _, search := range []string{"", "line of", "a", "zzz"} {
				m := logtail.NewMatcher(search)
				want, werr := logtail.Tail(l, size, n, m)
				got, gerr := boundedTail(l, size, n, m)
				if werr != nil || gerr != nil {
					t.Fatalf("errors: tail %v, bounded %v", werr, gerr)
				}
				if len(want.Lines) == 0 {
					want.Lines = []logtail.Line{}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("long %d n %d search %q:\n got %+v\nwant %+v", l.long, n, search, got, want)
				}
			}
		}
		if l.maxRead > logtail.MaxLineBytes {
			t.Fatalf("largest read was %d bytes", l.maxRead)
		}
	}

	l := &longLineLog{head: "a\n", long: 64 * logtail.MaxLineBytes, tail: "\nb\n"}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := boundedTail(l, l.size(), 5, nil)
	runtime.ReadMemStats(&after)
	if err != nil || len(res.Lines) != 3 || res.TotalLines != 3 || res.Lines[1].Number != 2 ||
		!strings.HasPrefix(res.Lines[1].Text, fmt.Sprintf("[fleet: line of %d bytes not shown", l.long)) {
		t.Fatalf("boundedTail = %.300v, %v", res, err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 16*logtail.MaxLineBytes {
		t.Fatalf("boundedTail allocated %d bytes to skip a %d-byte line", grew, l.long)
	}
}

// FND-0190: a tail whose lines would encode past the reply budget returns its
// newest lines that fit, marked Truncated, instead of an envelope the codec
// refuses (response_too_large). Lines of '<' escape to six bytes each.
func TestLogTailStaysInsideTheReplyBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	var b strings.Builder
	const n = 400
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%06d %s\n", i, strings.Repeat("<", 4000))
	}
	writeLog(t, path, b.String())
	saved := logTailWindow
	logTailWindow = 256 << 10 // several windows over this 1.6 MB log
	t.Cleanup(func() { logTailWindow = saved })
	res := readLog(t, proto.LogReadPayload{Path: path, TailLines: maxLogTailLines})
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > maxLogReplyBytes+4096 {
		t.Fatalf("reply encodes to %d bytes, over the %d budget", len(encoded), maxLogReplyBytes)
	}
	if !res.Truncated || len(res.Lines) == 0 || len(res.Lines) == n {
		t.Fatalf("got %d of %d lines, truncated %v", len(res.Lines), n, res.Truncated)
	}
	last := res.Lines[len(res.Lines)-1]
	if last.Number != n || !strings.HasPrefix(last.Text, fmt.Sprintf("%06d ", n)) {
		t.Fatalf("newest line = %d:%.10q, want line %d", last.Number, last.Text, n)
	}
	for i, l := range res.Lines {
		if want := n - len(res.Lines) + 1 + i; l.Number != want || !strings.HasPrefix(l.Text, fmt.Sprintf("%06d ", want)) {
			t.Fatalf("line %d = %d:%.10q, want line %d", i, l.Number, l.Text, want)
		}
	}
	if res.Cursor == nil || res.Cursor.Line != n || res.Cursor.Offset != int64(b.Len()) {
		t.Fatalf("cursor = %+v", res.Cursor)
	}
}

// FND-0190: a follow page is bounded by its encoded size too, and the next
// page carries on from the first line left out.
func TestLogCursorPageStaysInsideTheReplyBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	writeLog(t, path, "start\n")
	cur := readLog(t, proto.LogReadPayload{Path: path}).Cursor
	var b strings.Builder
	const n = 1000
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%06d %s\n", i, strings.Repeat("&", 4000))
	}
	appendLog(t, path, b.String())
	seen, pages := 0, 0
	for {
		res := readLog(t, proto.LogReadPayload{Path: path, Cursor: cur})
		pages++
		encoded, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) > maxLogReplyBytes+4096 {
			t.Fatalf("page %d encodes to %d bytes, over the %d budget", pages, len(encoded), maxLogReplyBytes)
		}
		for _, l := range res.Lines {
			seen++
			if l.Number != seen+1 || !strings.HasPrefix(l.Text, fmt.Sprintf("%06d ", seen)) {
				t.Fatalf("line %d = %d:%.10q", seen, l.Number, l.Text)
			}
		}
		cur = res.Cursor
		if !res.More {
			break
		}
	}
	if seen != n || pages < 2 {
		t.Fatalf("read %d lines in %d pages, want %d over several", seen, pages, n)
	}
}
