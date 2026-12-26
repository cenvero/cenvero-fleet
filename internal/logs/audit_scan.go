// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// AuditScanner reads an audit log for a view that is shown again and again:
// first backwards from the end as far as it is needed, then only what was
// appended since. It keeps no entries itself and is not safe for concurrent
// use.
type AuditScanner struct {
	path string
	file os.FileInfo // the file next belongs to
	next int64       // where the entries that were not read yet begin
}

// NewAuditScanner returns a scanner for the log at path.
func NewAuditScanner(path string) *AuditScanner { return &AuditScanner{path: path} }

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

	pos := info.Size()
	var rest []byte // the end of a line whose start was not read yet
	ended := false  // the end of the last complete line was found
	for pos > 0 {
		if ended && s.next-pos >= maxBytes {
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
			if json.Unmarshal(buf[start+1:], &entry) == nil && !keep(entry) {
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
