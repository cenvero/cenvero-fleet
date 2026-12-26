// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// AuditScanner reads an audit log for a view that is shown again and again:
// first backwards from the end as far as it is needed, then only what was
// appended since. It keeps no entries itself and is not safe for concurrent
// use.
type AuditScanner struct {
	path string
	file os.FileInfo // the file next belongs to
	next int64       // where the entries that were not read yet begin
	// reached is the end of what back did not read because of its limit.
	reached int64
}

// NewAuditScanner returns a scanner for the log at path.
func NewAuditScanner(path string) *AuditScanner { return &AuditScanner{path: path} }

// ErrNoSuchEntry: no line of the log begins at an offset, or no longer.
var ErrNoSuchEntry = errors.New("this place in the audit log is gone")

// ScanAuditBack calls keep with the entries of the log at path that begin before
// the offset end (-1 for all), the newest first, and with the offset of each,
// until keep returns false, the log's start is reached or maxBytes were read.
// Entries have to be asked for before next to go on; it is 0 when there are no
// older ones.
func ScanAuditBack(path string, end, maxBytes int64, keep func(at int64, entry AuditEntry) bool) (next int64, err error) {
	s := NewAuditScanner(path)
	f, info, err := s.open()
	if err != nil || f == nil {
		return 0, err
	}
	defer f.Close()
	if end > info.Size() {
		return 0, ErrNoSuchEntry
	}
	whole := end >= 0
	if whole && end > 0 { // it has to be where a line begins
		before := make([]byte, 1)
		if _, err := f.ReadAt(before, end-1); err != nil || before[0] != '\n' {
			return 0, ErrNoSuchEntry
		}
		end-- // the line end belongs to the entry before
	}
	if !whole {
		end = info.Size()
	}
	oldest := int64(0)
	cut, err := s.back(f, info, end, whole, maxBytes, func(at int64, entry AuditEntry) bool {
		oldest = at
		return keep(at, entry)
	})
	switch {
	case err != nil:
		return 0, err
	case cut:
		return s.reached, nil
	}
	return oldest, nil
}

// AuditOffset returns the offset from which on no entry is older than t, except
// for those of several processes that are not quite in order. slack covers
// them.
func AuditOffset(path string, t time.Time, slack time.Duration) (int64, error) {
	f, info, err := NewAuditScanner(path).open()
	if err != nil || f == nil {
		return 0, err
	}
	defer f.Close()
	t = t.Add(slack)
	low, high := int64(0), info.Size() // entries before low are older than t
	for high-low > auditScanChunk {
		middle := low + (high-low)/2
		at, entry, ok, err := firstEntryFrom(f, middle, high)
		if err != nil {
			return 0, err
		}
		if ok && entry.Timestamp.Before(t) {
			low = at
		} else {
			high = middle
		}
	}
	// The rest is short: the first line that begins at high or after it.
	at, _, ok, err := firstEntryFrom(f, high, info.Size())
	if err != nil {
		return 0, err
	}
	if !ok {
		return -1, nil // up to the end
	}
	return at, nil
}

// firstEntryFrom finds the first whole entry that begins at from or after it and
// before to.
func firstEntryFrom(f *os.File, from, to int64) (at int64, entry AuditEntry, ok bool, err error) {
	at = from
	if from > 0 {
		at-- // it begins right here when a line ends before
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, at, 1<<62), 64<<10)
	if from > 0 {
		skipped, err := reader.ReadBytes('\n')
		if at += int64(len(skipped)); errors.Is(err, io.EOF) {
			return 0, entry, false, nil
		} else if err != nil {
			return 0, entry, false, fmt.Errorf("read audit log: %w", err)
		}
	}
	for at < to {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return 0, entry, false, nil // it is being written
		}
		if err != nil {
			return 0, entry, false, fmt.Errorf("read audit log: %w", err)
		}
		if json.Unmarshal(line, &entry) == nil {
			return at, entry, true, nil
		}
		at += int64(len(line))
	}
	return 0, entry, false, nil
}

// auditScanChunk is how much of the log is read at a time.
const auditScanChunk = 256 << 10

// Back calls keep with the newest entry, the one before it and so on, until
// keep returns false, the log's start is reached or maxBytes were read. It
// reports whether it stopped because of maxBytes. A line that is no entry is
// passed over. New continues where Back began.
func (s *AuditScanner) Back(maxBytes int64, keep func(AuditEntry) bool) (cut bool, err error) {
	s.file, s.next = nil, 0
	f, info, err := s.open()
	if err != nil || f == nil {
		return false, err
	}
	defer f.Close()
	return s.back(f, info, info.Size(), false, maxBytes, func(_ int64, entry AuditEntry) bool { return keep(entry) })
}

// back is Back for the part of the log before pos. ended says that a line ends
// there; otherwise what follows the last line end is being written.
func (s *AuditScanner) back(f *os.File, info os.FileInfo, pos int64, ended bool, maxBytes int64, keep func(at int64, entry AuditEntry) bool) (cut bool, err error) {
	var rest []byte // the end of a line whose start was not read yet
	if ended {
		s.next = pos
	}
	for pos > 0 {
		// Behind the end of the line that rest is of. At least one line is read,
		// however long it is: who asks for the rest has to get on.
		if reached := pos + int64(len(rest)) + 1; ended && s.next-pos >= maxBytes && reached < s.next {
			s.reached = reached
			return true, nil
		}
		n := min(int64(auditScanChunk), pos)
		buf := make([]byte, n, n+int64(len(rest)))
		if _, err := f.ReadAt(buf, pos-n); err != nil {
			return false, fmt.Errorf("read audit log: %w", err)
		}
		pos -= n
		buf = append(buf, rest...)
		if !ended {
			// What follows the last line end is being written right now.
			end := bytes.LastIndexByte(buf, '\n')
			if end < 0 {
				if rest = buf; len(rest) > maxAuditLineBytes {
					return false, fmt.Errorf("scan audit log: a line is longer than %d bytes", maxAuditLineBytes)
				}
				continue
			}
			buf, ended = buf[:end], true
			s.file, s.next = info, pos+int64(end)+1
		}
		for {
			start := bytes.LastIndexByte(buf, '\n')
			if start < 0 && pos > 0 {
				break
			}
			var entry AuditEntry
			if json.Unmarshal(buf[start+1:], &entry) == nil && !keep(pos+int64(start)+1, entry) {
				return false, nil
			}
			if start < 0 {
				return false, nil
			}
			buf = buf[:start]
		}
		if rest = buf; len(rest) > maxAuditLineBytes {
			return false, fmt.Errorf("scan audit log: a line is longer than %d bytes", maxAuditLineBytes)
		}
	}
	if !ended {
		s.file = info
	}
	return false, nil
}

// New calls add with every entry appended since the last Back or New, oldest
// first. It returns false, without calling add, when the log is another file
// now or was cut: only Back can start over.
func (s *AuditScanner) New(add func(AuditEntry)) (ok bool, err error) {
	f, info, err := s.open()
	if err != nil {
		return false, err
	}
	if f == nil {
		return s.file == nil && s.next == 0, nil
	}
	defer f.Close()
	if s.file == nil || !os.SameFile(s.file, info) || info.Size() < s.next {
		return false, nil
	}
	reader := io.NewSectionReader(f, s.next, info.Size()-s.next)
	var pending []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := reader.Read(buf)
		pending = append(pending, buf[:n]...)
		for {
			end := bytes.IndexByte(pending, '\n')
			if end < 0 {
				break
			}
			var entry AuditEntry
			if json.Unmarshal(pending[:end], &entry) == nil {
				add(entry)
			}
			pending = pending[end+1:]
			s.next += int64(end) + 1
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read audit log: %w", err)
		}
		if len(pending) > maxAuditLineBytes {
			return false, fmt.Errorf("scan audit log: a line is longer than %d bytes", maxAuditLineBytes)
		}
	}
}

// open opens the log; a missing one is no error and gives nil.
func (s *AuditScanner) open() (*os.File, os.FileInfo, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open audit log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("stat audit log: %w", err)
	}
	return f, info, nil
}
