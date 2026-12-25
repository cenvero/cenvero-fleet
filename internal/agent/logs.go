// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cenvero/fleet/internal/logtail"
	"github.com/cenvero/fleet/pkg/proto"
)

// maxLogTailLines caps how many log lines are returned for a single read.
// Lines can be up to logtail.MaxLineBytes long, so the reply (and what the
// agent holds to build it) is also bounded by maxLogReplyBytes of encoded
// text; a tail that does not fit returns its newest lines and Truncated.
const maxLogTailLines = 100_000

// maxLogReplyBytes bounds the encoded lines of one log.read reply, well inside
// proto.MaxEnvelopeSize. It is measured as JSON writes the text (control
// bytes, <, > and & take six bytes each), not as the raw bytes.
const maxLogReplyBytes = 8 << 20

// logLineOverhead is the JSON around one line's text: {"number":N,"text":""},
const logLineOverhead = 40

// logTailWindow is how much of a large log one logtail.Tail call reads. The
// tail is gathered window by window from the end, so the agent never holds
// more than one window's matches beyond the reply budget. A line longer than
// the window (so, at the default size, longer than logtail.MaxLineBytes) is a
// window of its own, which Tail reads as its placeholder without holding it;
// a variable for tests.
var logTailWindow int64 = 4 << 20

// A cursor read (follow polling) is paged so that a burst of appended lines can
// neither build an oversized response envelope nor hold the RPC channel for
// long; the controller reads the next page straight away when More is set.
const (
	maxLogFollowBytes = 4 << 20  // returned text per cursor read
	maxLogFollowScan  = 64 << 20 // bytes scanned per cursor read
)

// logCursorSumBytes is how many bytes before a cursor's offset are
// fingerprinted to notice a file that was truncated and then regrew past it.
const logCursorSumBytes = 64

type LogReader interface {
	Read(context.Context, proto.LogReadPayload) (proto.LogReadResult, error)
}

type fileLogReader struct{}

func defaultLogReader() LogReader {
	return fileLogReader{}
}

func (fileLogReader) Read(_ context.Context, payload proto.LogReadPayload) (proto.LogReadResult, error) {
	if payload.Path == "" {
		return proto.LogReadResult{}, &RPCError{
			Code:    "missing_log_path",
			Message: "log path is required",
		}
	}
	if !filepath.IsAbs(payload.Path) {
		return proto.LogReadResult{}, &RPCError{
			Code:    "invalid_log_path",
			Message: "log path must be absolute, but the agent received " + quotedPath(payload.Path),
		}
	}
	// Resolve symlinks so a symlink pointing to /proc/1/mem (or anywhere outside
	// --file-root) cannot bypass the checks below. Ignore resolution errors — the
	// open below will surface them. The checked path is then opened the way
	// file.read opens one (openLogFile), so a symlink put in place of it or of
	// one of its folders after the check is not followed out of what was
	// checked.
	realPath := filepath.Clean(payload.Path)
	resolved, resolveErr := filepath.EvalSymlinks(realPath)
	if resolveErr == nil {
		realPath = resolved
	}
	// log.read must honor the SAME sandbox as file.* operations: reject the OS
	// pseudo filesystems AND confine to the agent's allowed file roots
	// (--file-root). Without this an authenticated controller could read ANY
	// file the agent user can — /etc/shadow, ~/.ssh/id_*, the agent host key —
	// regardless of the configured roots. checkBlockedTransferPath covers both
	// the /proc,/sys,/dev block list and withinAllowedRoots, so it subsumes the
	// previous prefix-only check.
	if rerr := checkBlockedTransferPath(realPath); rerr != nil {
		// Surface under the log-path error code for callers that special-case it,
		// but keep the descriptive message from the shared validator.
		return proto.LogReadResult{}, &RPCError{Code: "invalid_log_path", Message: rerr.Message}
	}
	if payload.Follow {
		return proto.LogReadResult{}, &RPCError{
			Code:    "unsupported_capability",
			Message: "follow mode is not implemented yet",
		}
	}

	// A log that does not exist (yet, or between a rotation's rename and
	// its new file) is log_open_failed, which a following controller
	// retries. It is answered here because the unresolved path may still
	// hold a folder link (/tmp on macOS), which openLogFile refuses to follow.
	if errors.Is(resolveErr, fs.ErrNotExist) {
		return proto.LogReadResult{}, &RPCError{Code: "log_open_failed", Message: resolveErr.Error()}
	}
	if testHookBeforeLogOpen != nil {
		testHookBeforeLogOpen()
	}
	file, rerr := openLogFile(realPath, payload.Path)
	if rerr != nil {
		return proto.LogReadResult{}, rerr
	}
	defer file.Close()

	tailLines := payload.TailLines
	if tailLines <= 0 {
		tailLines = 200
	}
	tailLines = min(tailLines, maxLogTailLines)

	info, err := file.Stat()
	if err != nil {
		return proto.LogReadResult{}, logReadFailed(err)
	}
	if !info.Mode().IsRegular() {
		return proto.LogReadResult{}, logNotRegular(payload.Path)
	}

	matcher := logtail.NewMatcher(payload.Search)
	for attempt := 1; ; attempt++ {
		result, err := readLogFile(file, info, payload, tailLines, matcher)
		if err == nil {
			return result, nil
		}
		// A file truncated while it is being read ends early: read it again
		// at its new size (a cursor then no longer matches and resets).
		if !errors.Is(err, io.ErrUnexpectedEOF) || attempt == maxLogReadAttempts {
			return proto.LogReadResult{}, logReadFailed(err)
		}
		if info, err = file.Stat(); err != nil {
			return proto.LogReadResult{}, logReadFailed(err)
		}
	}
}

// testHookBeforeLogOpen, when set by a test, runs after a log path has been
// checked and before it is opened. Production code never sets it.
var testHookBeforeLogOpen func()

// openLogFile opens the checked, symlink-resolved log path real (asked for as
// path) for reading. Like file.read it opens through an os.Root
// (openTransferParent): with --file-root, the allowed root, beneath which no
// component can lead out; without it on Unix, the log's own folder, reached
// from the volume root one component at a time without following any link
// (on Windows, the volume root). A link at the log's own name is refused too,
// so a component swapped for a link after the checks is not followed out of
// the checked path.
//
// Only regular files are read. A FIFO would hold this RPC channel: a plain
// open waits until something opens it for writing, and a read waits for a
// writer that may never close it, taking away the data it sends. A device or
// directory has no log to tail either. openNonBlocking stats first (a stat
// never blocks), opens with O_NONBLOCK (which a regular file ignores), and
// checks the descriptor again in case the path changed in between.
func openLogFile(real, path string) (*os.File, *RPCError) {
	root, rel, rerr := openTransferParent(real)
	if rerr != nil {
		if rerr.Code == "invalid_path" {
			return nil, &RPCError{Code: "invalid_log_path", Message: rerr.Message}
		}
		return nil, &RPCError{Code: "log_open_failed", Message: rerr.Message}
	}
	defer root.Close()
	file, _, err := openNonBlocking(root, rel, nil, false)
	if err != nil {
		if errors.Is(err, errNotRegular) {
			return nil, logNotRegular(path)
		}
		return nil, &RPCError{Code: "log_open_failed", Message: err.Error()}
	}
	return file, nil
}

// maxLogReadAttempts bounds re-reads of a log that keeps shrinking under us.
const maxLogReadAttempts = 3

// readLogFile answers a log.read of the regular file open as file, whose
// size is info.Size().
func readLogFile(file *os.File, info os.FileInfo, payload proto.LogReadPayload, tailLines int, matcher *logtail.Matcher) (proto.LogReadResult, error) {
	size := info.Size()
	reset := false
	if payload.Cursor != nil {
		from, ok := resumeLogCursor(file, info, payload.Cursor)
		if !ok && size <= maxLogFollowBytes {
			// Truncated, replaced or rotated since the cursor was issued, and
			// the file is small, as it is right after a copytruncate or a
			// rotation: everything in it is new, so read it from the start.
			from, reset = logtail.Position{}, true
		}
		if ok || reset {
			limits := logtail.ForwardLimits{
				MaxLines: maxLogTailLines,
				MaxBytes: maxLogFollowBytes,
				MaxScan:  maxLogFollowScan,
			}
			next, err := logtail.Forward(file, from, size, matcher, limits)
			if err != nil {
				return proto.LogReadResult{}, err
			}
			// MaxBytes counts raw bytes; escaped, a page can grow sixfold.
			// Stop the page before the first line over the reply budget, so
			// the cursor resumes there.
			if fit := fitLogLines(next.Lines); fit < len(next.Lines) {
				limits.MaxLines = fit
				if next, err = logtail.Forward(file, from, size, matcher, limits); err != nil {
					return proto.LogReadResult{}, err
				}
			}
			return proto.LogReadResult{
				Path:   payload.Path,
				Lines:  toProtoLines(next.Lines),
				Cursor: newLogCursor(file, info, next.Next),
				Reset:  reset,
				More:   next.More,
			}, nil
		}
		// Replaced by a large file: start over with its tail.
		reset = true
	}

	tail, err := boundedTail(file, size, tailLines, matcher)
	if err != nil {
		return proto.LogReadResult{}, err
	}
	return proto.LogReadResult{
		Path:      payload.Path,
		Lines:     toProtoLines(tail.Lines),
		Truncated: tail.Truncated,
		Cursor:    newLogCursor(file, info, tail.End),
		Reset:     reset,
	}, nil
}

func logReadFailed(err error) *RPCError {
	return &RPCError{Code: "log_read_failed", Message: err.Error()}
}

// logNotRegular refuses a log path that is not a regular file. It is not
// log_open_failed, which a following controller retries.
func logNotRegular(path string) *RPCError {
	return &RPCError{Code: "not_regular", Message: path + " is not a regular file; only regular log files can be read"}
}

// fitLogLines returns how many of lines, from the first, fit in the reply
// budget; at least one (a single line, under logtail.MaxLineBytes, always
// does).
func fitLogLines(lines []logtail.Line) int {
	cost := 0
	for i, line := range lines {
		if cost += jsonStringCost(line.Text) + logLineOverhead; cost > maxLogReplyBytes {
			return max(i, 1)
		}
	}
	return len(lines)
}

// boundedTail is logtail.Tail (the same lines, numbers, Truncated and End)
// with bounded memory and reply: the last n matching lines are gathered window
// by window back from the end of the file, and once their encoded text would
// pass maxLogReplyBytes the older ones are left out and Truncated is set.
func boundedTail(r io.ReaderAt, size int64, n int, m *logtail.Matcher) (logtail.TailResult, error) {
	type window struct {
		start int64
		lines []logtail.Line // newest first, numbered within the window
		total int            // lines in the window
	}
	var (
		windows   []window
		newest    logtail.TailResult // the Tail of the window at the end of the file
		end       = size
		need      = max(n, 0)
		cost      int
		truncated bool
	)
	for end > 0 {
		start, err := logWindowStart(r, end)
		if err != nil {
			return logtail.TailResult{}, err
		}
		res, err := logtail.Tail(io.NewSectionReader(r, start, end-start), end-start, need, m)
		if err != nil {
			return logtail.TailResult{}, err
		}
		if len(windows) == 0 {
			newest = res
		}
		w := window{start: start, total: res.TotalLines}
		full := false
		for i := len(res.Lines) - 1; i >= 0; i-- {
			c := jsonStringCost(res.Lines[i].Text) + logLineOverhead
			if cost+c > maxLogReplyBytes {
				full = true
				break
			}
			cost += c
			w.lines = append(w.lines, res.Lines[i])
		}
		windows = append(windows, w)
		need -= len(w.lines)
		end = start
		// Once n lines are in, a window is read only to find one more match,
		// which settles Truncated (Tail with n = 0 keeps nothing).
		if full || res.Truncated {
			truncated = true
			break
		}
	}
	// The windows lie end to end back from the end of the file, each but the
	// newest ending just past a '\n', so the lines before a window are those
	// before the oldest one plus the newline counts of the windows between.
	base, err := logtail.CountLines(r, end)
	if err != nil {
		return logtail.TailResult{}, err
	}
	out := logtail.TailResult{Truncated: truncated, Lines: make([]logtail.Line, 0, max(n, 0)-need)}
	for k := len(windows) - 1; k >= 0; k-- {
		for i := len(windows[k].lines) - 1; i >= 0; i-- {
			line := windows[k].lines[i]
			line.Number += base
			out.Lines = append(out.Lines, line)
		}
		if k > 0 {
			base += windows[k].total
		}
	}
	if len(windows) > 0 {
		out.TotalLines = base + newest.TotalLines
		out.End = logtail.Position{Offset: windows[0].start + newest.End.Offset, Lines: base + newest.End.Lines}
	}
	return out, nil
}

// logWindowStart returns where the window of the log that ends at end (the
// file's size, or a line start) begins: at the first line that starts within
// logTailWindow bytes of end, or at 0. When no line starts there, the line
// that ends at end is longer than the window: the window is that one line,
// whose start is found by walking back one buffer at a time. logtail.Tail then
// reads it as a placeholder (a line of logtail.MaxLineBytes or more) without
// holding it, so memory stays bounded however long the line is.
func logWindowStart(r io.ReaderAt, end int64) (int64, error) {
	from := end - logTailWindow
	if from <= 0 {
		return 0, nil
	}
	buf := make([]byte, 64<<10)
	for off := from - 1; off < end; {
		k := min(int64(len(buf)), end-off)
		got, err := r.ReadAt(buf[:k], off)
		if i := bytes.IndexByte(buf[:got], '\n'); i >= 0 {
			if start := off + int64(i) + 1; start < end {
				return start, nil
			}
			break // only the '\n' that ends the long line
		}
		if int64(got) < k {
			return 0, logShrank(err)
		}
		off += k
	}
	// No '\n' in [from-1, end-1): walk back from from-1 to the line's start.
	for off := from - 1; off > 0; {
		k := min(int64(len(buf)), off)
		off -= k
		got, err := r.ReadAt(buf[:k], off)
		if int64(got) < k {
			return 0, logShrank(err)
		}
		if i := bytes.LastIndexByte(buf[:k], '\n'); i >= 0 {
			return off + int64(i) + 1, nil
		}
	}
	return 0, nil
}

// logShrank is the error for a read at an offset below the size the file had:
// it shrank under us, which the caller answers by reading it again.
func logShrank(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// toProtoLines converts to the wire type, always returning a non-nil slice so
// an empty result still encodes as "lines": [].
func toProtoLines(lines []logtail.Line) []proto.LogLine {
	out := make([]proto.LogLine, len(lines))
	for i, line := range lines {
		out[i] = proto.LogLine{Number: line.Number, Text: line.Text}
	}
	return out
}

// newLogCursor describes pos in the open file. It returns nil (the controller
// then falls back to re-reading the tail) if the fingerprint cannot be read.
func newLogCursor(file *os.File, info os.FileInfo, pos logtail.Position) *proto.LogCursor {
	sum, _, err := logCursorSum(file, pos.Offset)
	if err != nil {
		return nil
	}
	return &proto.LogCursor{Offset: pos.Offset, Line: pos.Lines, FileID: logFileID(info), Sum: sum}
}

// resumeLogCursor validates a cursor from the controller against the open
// file: same file identity, not shorter than the cursor, and the bytes just
// before the cursor unchanged (which also proves the offset still sits just
// past a '\n').
func resumeLogCursor(file *os.File, info os.FileInfo, c *proto.LogCursor) (logtail.Position, bool) {
	if c.Offset < 0 || c.Line < 0 || int64(c.Line) > c.Offset || c.Offset > info.Size() {
		return logtail.Position{}, false
	}
	if c.FileID != logFileID(info) {
		return logtail.Position{}, false
	}
	sum, atBoundary, err := logCursorSum(file, c.Offset)
	if err != nil || !atBoundary || sum != c.Sum {
		return logtail.Position{}, false
	}
	return logtail.Position{Offset: c.Offset, Lines: c.Line}, true
}

// logCursorSum fingerprints the logCursorSumBytes bytes before offset and
// reports whether offset is a line boundary (0, or just past a '\n').
func logCursorSum(file *os.File, offset int64) (string, bool, error) {
	start := max(offset-logCursorSumBytes, 0)
	buf := make([]byte, offset-start)
	if len(buf) > 0 {
		if n, err := file.ReadAt(buf, start); n != len(buf) {
			return "", false, err
		}
	}
	h := fnv.New64a()
	_, _ = h.Write(buf)
	atBoundary := len(buf) == 0 || buf[len(buf)-1] == '\n'
	return hex.EncodeToString(h.Sum(nil)), atBoundary, nil
}
