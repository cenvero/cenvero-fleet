// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/fsx"
)

// AuditEntry is one appended audit record.
//
// Corruption-evidence (hash chain): each appended entry carries PrevHash (the
// Hash of the immediately preceding entry, "" for the first chained entry) and
// Hash (the SHA-256 of this entry's content together with PrevHash). Because
// each Hash commits to the previous Hash, deleting, reordering, or editing an
// entry breaks the chain at that point and is detectable by Verify. The chain
// uses no key: anyone who can write the log can recompute every later Hash. A
// separately stored head record (AuditHead, next to the log) remembers how many
// entries the log held and the Hash of the last one, so Verify also reports a
// truncated log, stripped hashes and a recomputed chain, unless whoever changed
// the log also rewrote the head. This makes accidental damage and careless
// edits evident; it is not tamper-proof against the account that owns the log.
//
// Backward-compat: both fields are omitempty, so a legacy log written before the
// chain existed (entries with neither field) still parses unchanged. The chain
// simply BEGINS at the next Append: that entry's PrevHash links to the last
// entry's Hash if one exists ("" otherwise), and every entry from there on is
// chained. Verify tolerates a leading run of legacy un-hashed entries.
type AuditEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Operator  string    `json:"operator"`
	Details   string    `json:"details,omitempty"`
	// PrevHash and Hash form the hash chain (see type doc). They are
	// excluded from the hashed content (Hash never hashes itself) but PrevHash IS
	// part of what Hash commits to, via entryDigest.
	PrevHash string `json:"prev_hash,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

// entryDigest returns the hex SHA-256 over an entry's content plus its PrevHash,
// deterministically and independently of JSON field ordering or the Hash field
// itself. Changing this serialization would invalidate every previously written
// Hash, so it is fixed: timestamp (RFC3339Nano, UTC) | action | target |
// operator | details | prev_hash, NUL-separated.
func entryDigest(e AuditEntry) string {
	h := sha256.New()
	sep := []byte{0}
	h.Write([]byte(e.Timestamp.UTC().Format(time.RFC3339Nano)))
	h.Write(sep)
	h.Write([]byte(e.Action))
	h.Write(sep)
	h.Write([]byte(e.Target))
	h.Write(sep)
	h.Write([]byte(e.Operator))
	h.Write(sep)
	h.Write([]byte(e.Details))
	h.Write(sep)
	h.Write([]byte(e.PrevHash))
	return hex.EncodeToString(h.Sum(nil))
}

type AuditLog struct {
	path string
	mu   sync.Mutex

	// tail caches the Hash of the last entry on disk together with the identity,
	// size and modification time of the file it belongs to. Append reuses it
	// only while the file is provably unchanged since this instance's own last
	// append; an append by another process (or another AuditLog instance for the
	// same path) changes the size, so the tail is then re-read from disk.
	tail auditTailCache
}

type auditTailCache struct {
	valid   bool
	info    os.FileInfo
	size    int64
	modTime time.Time
	hash    string
}

// maxAuditLineBytes bounds a single audit line. It matches the bufio.Scanner
// buffer ReadAll has always used, so the backwards tail reader accepts exactly
// the lines the full reader accepts.
const maxAuditLineBytes = 4 * 1024 * 1024

// auditTailChunk is how much the backwards tail reader reads per step.
const auditTailChunk = 64 * 1024

// Per-field bounds applied by Append. Entries embed text the controller does
// not choose — agent error messages, agent-reported versions, remote paths —
// and a single line over maxAuditLineBytes would leave the log unreadable and
// make every later Append fail. json.Marshal expands a byte to at most six
// (\u00XX), so these bounds keep any entry's line well under the limit.
const (
	maxAuditDetailsBytes = 512 << 10
	maxAuditLabelBytes   = 4 << 10 // Action, Target, Operator
)

// boundAuditField truncates s to at most max bytes on a UTF-8 boundary and
// says how much was dropped.
func boundAuditField(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("…[truncated %d bytes]", len(s)-cut)
}

// validAuditText returns s with every byte that is not valid UTF-8 (a local
// file name in another encoding, say) written as \xNN. json.Marshal would
// store such a byte as U+FFFD, so the entry read back would not be the one that
// was hashed and would never verify.
func validAuditText(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size <= 1 {
			fmt.Fprintf(&b, `\x%02x`, s[i])
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	return b.String()
}

func NewAuditLog(path string) *AuditLog {
	return &AuditLog{path: path}
}

// Append adds one entry to the end of the log, linking it into the hash chain.
//
// Its cost does not depend on the size of the log: the previous entry's Hash is
// found by reading the file backwards from the end (only the last line is
// decoded) and is cached in memory between appends. The read-last-hash + append
// sequence runs under a cross-process advisory lock on a "<log>.lock" sidecar,
// so concurrent fleet processes can never both link to the same predecessor and
// fork the chain.
//
// A last line left incomplete by a failed or interrupted write (or a blank last
// line) is moved to "<log>.torn" and cut off before the new entry is written,
// so one torn write no longer stops audit logging for good. After the write the
// head record ("<log>.head") is moved forward to the new entry.
func (a *AuditLog) Append(entry AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	entry.Action = boundAuditField(validAuditText(entry.Action), maxAuditLabelBytes)
	entry.Target = boundAuditField(validAuditText(entry.Target), maxAuditLabelBytes)
	entry.Operator = boundAuditField(validAuditText(entry.Operator), maxAuditLabelBytes)
	entry.Details = boundAuditField(validAuditText(entry.Details), maxAuditDetailsBytes)

	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return fmt.Errorf("create audit log directory: %w", err)
	}

	return withAuditFileLock(a.path+".lock", func() error {
		return a.appendLocked(entry)
	})
}

// appendLocked performs the append. The caller holds a.mu and the cross-process
// file lock.
func (a *AuditLog) appendLocked(entry AuditEntry) error {
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat audit log: %w", err)
	}

	// Link this entry to the previous one's hash. The previous hash is "" for
	// the very first entry, or when the last existing entry is a legacy
	// (un-hashed) one — in which case the chain begins here. A caller-supplied
	// Hash/PrevHash is always overwritten so the chain can be trusted.
	prevHash, missingNewline, info, err := a.lastEntryHashLocked(f, info)
	if err != nil {
		return err
	}
	entry.PrevHash = prevHash
	entry.Hash = entryDigest(entry)

	payload, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal audit entry: %w", err)
	}
	line := append(payload, '\n')
	if missingNewline {
		// The last existing entry decoded fine but is not newline-terminated
		// (e.g. the file was hand-edited). Terminate it so the new entry lands
		// on its own line instead of being glued onto that one.
		line = append([]byte{'\n'}, line...)
	}
	a.tail = auditTailCache{}
	if _, err := f.Write(line); err != nil {
		// Do not leave a partial line behind (a short write on a full disk):
		// cut the file back to where it was.
		_ = truncateLog(f, a.path, info.Size())
		return fmt.Errorf("append audit entry: %w", err)
	}
	after, statErr := f.Stat()
	if statErr == nil && after.Size() == info.Size()+int64(len(line)) {
		a.tail = auditTailCache{valid: true, info: after, size: after.Size(), modTime: after.ModTime(), hash: entry.Hash}
	}
	// The entry is written; a head record that could not be moved forward
	// only lags behind the log, which the next append and Verify accept.
	newSize := info.Size() + int64(len(line))
	_ = a.advanceHeadLocked(f, info.Size(), prevHash, newSize, entry.Hash)
	return nil
}

// maxAuditTailRepairs bounds how many incomplete or blank trailing lines one
// append cuts off before giving up.
const maxAuditTailRepairs = 16

// lastEntryHashLocked returns the Hash of the final entry currently on disk, or
// "" when the log is empty or its last entry predates the chain (a legacy
// un-hashed entry). missingNewline reports that the file does not end with a
// newline. The caller must hold a.mu and the file lock. Only the last line is
// read and decoded.
//
// A last line that is not newline-terminated and does not decode (a write that
// failed or was interrupted part way), or that is blank, is not an entry: it is
// saved to "<log>.torn" and cut off, and the line before it is examined
// instead. info is returned updated when that happened. A complete
// (newline-terminated) last line that does not decode is an error: it was not
// left by a torn write, and cutting it off could discard an entry.
func (a *AuditLog) lastEntryHashLocked(f *os.File, info os.FileInfo) (hash string, missingNewline bool, _ os.FileInfo, err error) {
	for repairs := 0; ; repairs++ {
		size := info.Size()
		if size == 0 {
			return "", false, info, nil
		}
		if c := a.tail; c.valid && c.size == size && c.modTime.Equal(info.ModTime()) && os.SameFile(c.info, info) {
			// The cache is only ever filled by this instance's own completed
			// append, which always ends with a newline.
			return c.hash, false, info, nil
		}
		lines, endsWithNewline, err := readTailLines(f, size, 1)
		if err != nil {
			return "", false, info, err
		}
		if len(lines) == 0 {
			return "", false, info, nil
		}
		var last AuditEntry
		decodeErr := json.Unmarshal(lines[0], &last)
		if decodeErr == nil {
			return last.Hash, !endsWithNewline, info, nil
		}
		blank := len(bytes.TrimSpace(lines[0])) == 0
		if (endsWithNewline && !blank) || repairs >= maxAuditTailRepairs {
			return "", false, info, fmt.Errorf("decode audit entry: %w", decodeErr)
		}
		if info, err = a.cutTornTailLocked(f, size, endsWithNewline); err != nil {
			return "", false, info, err
		}
	}
}

// cutTornTailLocked removes the last line of the first size bytes of f (an
// incomplete or blank line), saving its bytes to "<log>.torn" first. The
// caller holds a.mu and the file lock.
func (a *AuditLog) cutTornTailLocked(f *os.File, size int64, endsWithNewline bool) (os.FileInfo, error) {
	limit := size
	if endsWithNewline {
		limit--
	}
	start, err := lineStartBefore(f, limit)
	if err != nil {
		return nil, err
	}
	fragment := make([]byte, size-start)
	if _, err := f.ReadAt(fragment, start); err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}
	if len(bytes.TrimSpace(fragment)) > 0 {
		// Best effort: the fragment is an incomplete record, and failing to
		// keep a copy (the disk that tore the write may still be full) must
		// not keep the audit log stuck.
		_ = appendTornFragment(a.path+".torn", start, fragment)
	}
	if err := truncateLog(f, a.path, start); err != nil {
		return nil, fmt.Errorf("repair torn audit log tail: %w", err)
	}
	a.tail = auditTailCache{}
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat audit log: %w", err)
	}
	return info, nil
}

// truncateLog cuts the log open as f (in append mode) to size. Windows does not
// let an append-only handle change the file's length, so it falls back to a
// second handle by path.
func truncateLog(f *os.File, path string, size int64) error {
	if err := f.Truncate(size); err == nil {
		return nil
	}
	return os.Truncate(path, size)
}

// lineStartBefore returns the offset just past the last '\n' in [0, limit) of
// f, or 0 when there is none.
func lineStartBefore(f *os.File, limit int64) (int64, error) {
	buf := make([]byte, auditTailChunk)
	for end := limit; end > 0; {
		n := min(int64(len(buf)), end)
		if _, err := f.ReadAt(buf[:n], end-n); err != nil {
			return 0, fmt.Errorf("read audit log: %w", err)
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return end - n + int64(i) + 1, nil
		}
		end -= n
	}
	return 0, nil
}

// appendTornFragment keeps a copy of a line cut off the audit log.
func appendTornFragment(path string, offset int64, fragment []byte) error {
	tf, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- fixed sidecar next to the audit log
	if err != nil {
		return err
	}
	header := fmt.Sprintf("# %s: %d bytes cut from offset %d of the audit log (an incomplete last line)\n",
		time.Now().UTC().Format(time.RFC3339), len(fragment), offset)
	_, err = tf.Write(append(append([]byte(header), fragment...), '\n'))
	if closeErr := tf.Close(); err == nil {
		err = closeErr
	}
	return err
}

// countLogLines returns how many lines [from, to) of f holds: its '\n' count,
// plus one for a final line without a newline.
func countLogLines(f *os.File, from, to int64) (int, error) {
	if to <= from {
		return 0, nil
	}
	buf := make([]byte, auditTailChunk)
	n := 0
	var last byte
	for off := from; off < to; {
		k := min(int64(len(buf)), to-off)
		if _, err := f.ReadAt(buf[:k], off); err != nil {
			return 0, fmt.Errorf("read audit log: %w", err)
		}
		n += bytes.Count(buf[:k], []byte{'\n'})
		last = buf[k-1]
		off += k
	}
	if last != '\n' {
		n++
	}
	return n, nil
}

// Tail returns the last n entries of the log in file order (oldest first). It
// reads backwards from the end of the file, so its cost depends on n rather
// than on the size of the log. A missing log yields nil. Lines are decoded
// exactly as ReadAll decodes them: an undecodable final line without a
// newline (a write in progress, or one that tore) is not an entry and is left
// out; any other undecodable line among the last n is an error.
func (a *AuditLog) Tail(n int) ([]AuditEntry, error) {
	if n <= 0 {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	f, err := os.Open(a.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat audit log: %w", err)
	}
	// One line more than asked for, in case the last one is torn.
	lines, endsWithNewline, err := readTailLines(f, info.Size(), n+1)
	if err != nil {
		return nil, err
	}
	entries := make([]AuditEntry, 0, len(lines))
	for i, line := range lines {
		var entry AuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			if i == len(lines)-1 && !endsWithNewline {
				break
			}
			return nil, fmt.Errorf("decode audit entry: %w", err)
		}
		entries = append(entries, entry)
	}
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	if len(entries) == 0 {
		return nil, nil
	}
	return entries, nil
}

// readTailLines returns (up to) the last n lines among the first size bytes of
// f, oldest first. It follows bufio.ScanLines, so it agrees with ReadAll on what
// a line is: lines are separated by '\n', a trailing '\r' is dropped, a final
// line without a newline still counts, and a trailing newline does not start an
// extra empty line. endsWithNewline reports whether the data ends with '\n'. A
// line longer than maxAuditLineBytes fails the way the scanner does.
func readTailLines(f *os.File, size int64, n int) (lines [][]byte, endsWithNewline bool, err error) {
	if size <= 0 || n <= 0 {
		return nil, false, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil {
		return nil, false, fmt.Errorf("read audit log: %w", err)
	}
	endsWithNewline = last[0] == '\n'
	limit := size // the lines are the '\n'-separated segments of [0, limit)
	if endsWithNewline {
		limit--
	}

	// Walk backwards until [start, limit) holds the last n lines: either the
	// n-th newline counting back from limit has been seen, or the start of the
	// file has been reached. Chunks are collected newest-first and joined once.
	var chunks [][]byte
	start := limit
	found := 0
	sinceNewline := 0 // bytes of the (partial) line currently being walked
	for start > 0 {
		chunk := int64(auditTailChunk)
		if chunk > start {
			chunk = start
		}
		buf := make([]byte, chunk)
		if _, err := f.ReadAt(buf, start-chunk); err != nil {
			return nil, false, fmt.Errorf("read audit log: %w", err)
		}
		cut := -1
		for i := len(buf) - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				sinceNewline++
				continue
			}
			sinceNewline = 0
			found++
			if found == n {
				cut = i
				break
			}
		}
		if sinceNewline > maxAuditLineBytes {
			// Longer than any line the scanner accepts: fail early instead of
			// buffering an unbounded newline-free run of bytes.
			return nil, false, fmt.Errorf("scan audit log: %w", bufio.ErrTooLong)
		}
		if cut >= 0 {
			chunks = append(chunks, buf[cut+1:])
			break
		}
		chunks = append(chunks, buf)
		start -= chunk
	}
	for i, j := 0, len(chunks)-1; i < j; i, j = i+1, j-1 {
		chunks[i], chunks[j] = chunks[j], chunks[i]
	}
	region := bytes.Join(chunks, nil)

	parts := bytes.Split(region, []byte{'\n'})
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	lines = make([][]byte, 0, len(parts))
	for _, part := range parts {
		if len(part) > maxAuditLineBytes {
			return nil, false, fmt.Errorf("scan audit log: %w", bufio.ErrTooLong)
		}
		lines = append(lines, bytes.TrimSuffix(part, []byte{'\r'}))
	}
	return lines, endsWithNewline, nil
}

func (a *AuditLog) ReadAll() ([]AuditEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.readAllLocked()
}

// readAllLocked reads and decodes every entry from the log. The caller must hold
// a.mu. A missing file yields a nil slice with no error. An undecodable final
// line without a newline (a write in progress, or one that tore) is not an
// entry and is left out; any other undecodable line is an error.
func (a *AuditLog) readAllLocked() ([]AuditEntry, error) {
	f, err := os.Open(a.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	defer f.Close()
	endsWithNewline := true
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err == nil {
			endsWithNewline = last[0] == '\n'
		}
	}

	var entries []AuditEntry
	scanner := bufio.NewScanner(f)
	// Default 64 KiB limit is too small for audit lines that embed large payloads.
	// 4 MiB handles any realistic single-line entry without unbounded allocation.
	scanner.Buffer(make([]byte, 64*1024), maxAuditLineBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		var entry AuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			if !endsWithNewline && !scanner.Scan() && scanner.Err() == nil {
				break // the torn final line
			}
			return nil, fmt.Errorf("decode audit entry: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan audit log: %w", err)
	}
	return entries, nil
}

// AuditHead is the head record of an audit log, stored next to it as
// "<log>.head" and moved forward by every Append: how many entries (lines) the
// log held after the last append, the Hash of the last one, and the log's size
// then. The hash chain alone shows an edit only up to where the log still is;
// the head also shows entries removed from the end, hashes stripped from every
// entry and a chain recomputed after an edit, unless the head was rewritten as
// well.
type AuditHead struct {
	Entries   int       `json:"entries"`
	Hash      string    `json:"hash"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
	// Mismatch records the first time an append found the log disagreeing
	// with the head (shorter, or with a different entry where the head says
	// its last entry is). The head then follows the log again, so appends
	// stay cheap, but the record stays until Reseal clears it.
	Mismatch *AuditHeadMismatch `json:"mismatch,omitempty"`
}

// AuditHeadMismatch is what an append found when the log disagreed with the
// head record.
type AuditHeadMismatch struct {
	DetectedAt      time.Time `json:"detected_at"`
	ExpectedEntries int       `json:"expected_entries"`
	ExpectedHash    string    `json:"expected_hash"`
	ExpectedSize    int64     `json:"expected_size"`
	FoundEntries    int       `json:"found_entries"`
	FoundHash       string    `json:"found_hash"`
	FoundSize       int64     `json:"found_size"`
}

// HeadPath is where the log's head record is stored.
func (a *AuditLog) HeadPath() string {
	return a.path + ".head"
}

// readAuditHead returns the head record at path, or nil when there is none.
func readAuditHead(path string) (*AuditHead, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed sidecar next to the audit log
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read audit head record: %w", err)
	}
	var head AuditHead
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("decode audit head record: %w", err)
	}
	return &head, nil
}

// writeAuditHead replaces the head record at path in one step (temp file and
// rename), so a reader never sees a partial record.
func writeAuditHead(path string, head AuditHead) error {
	data, err := json.Marshal(head)
	if err != nil {
		return fmt.Errorf("encode audit head record: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write audit head record: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write audit head record: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write audit head record: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("write audit head record: %w", err)
	}
	return nil
}

// advanceHeadLocked moves the head record forward after an entry with hash
// was appended: the log was sizeBefore bytes, ending in an entry whose Hash
// is prevHash, and is now sizeAfter bytes. The caller holds a.mu and the file
// lock.
//
// The head is never silently rebuilt from a log that disagrees with it: that
// would let the next routine append hide a truncation. A head that is merely
// behind (the log still holds the entry it names, at the size it recorded,
// with entries after it — a crash between the two writes, or entries appended
// by an older fleet) is moved forward. Anything else is recorded in Mismatch.
func (a *AuditLog) advanceHeadLocked(f *os.File, sizeBefore int64, prevHash string, sizeAfter int64, hash string) error {
	head, headErr := readAuditHead(a.HeadPath())
	now := time.Now().UTC()
	var before int // entries before the new one
	var mismatch *AuditHeadMismatch
	switch {
	case headErr == nil && head == nil:
		// The first append since the head record was introduced (or into a
		// new log): anchor it to the log as it is.
		n, err := countLogLines(f, 0, sizeBefore)
		if err != nil {
			return err
		}
		before = n
	case headErr == nil && head.Hash == prevHash:
		before, mismatch = head.Entries, head.Mismatch
	case headErr == nil && headIsBehind(f, head, sizeBefore):
		n, err := countLogLines(f, head.Size, sizeBefore)
		if err != nil {
			return err
		}
		before, mismatch = head.Entries+n, head.Mismatch
	default:
		n, err := countLogLines(f, 0, sizeBefore)
		if err != nil {
			return err
		}
		before = n
		if head != nil {
			mismatch = head.Mismatch
		}
		if mismatch == nil {
			mismatch = &AuditHeadMismatch{DetectedAt: now, FoundEntries: n, FoundHash: prevHash, FoundSize: sizeBefore}
			if head != nil {
				mismatch.ExpectedEntries, mismatch.ExpectedHash, mismatch.ExpectedSize = head.Entries, head.Hash, head.Size
			}
		}
	}
	return writeAuditHead(a.HeadPath(), AuditHead{Entries: before + 1, Hash: hash, Size: sizeAfter, UpdatedAt: now, Mismatch: mismatch})
}

// headIsBehind reports whether the first head.Size bytes of f (whose size is
// size) still end, on a line boundary, with the entry the head names.
func headIsBehind(f *os.File, head *AuditHead, size int64) bool {
	if head.Size <= 0 || head.Size > size {
		return false
	}
	lines, endsWithNewline, err := readTailLines(f, head.Size, 1)
	if err != nil || !endsWithNewline || len(lines) != 1 {
		return false
	}
	var last AuditEntry
	return json.Unmarshal(lines[0], &last) == nil && last.Hash == head.Hash
}

// Reseal re-anchors the head record to the log as it is now and clears any
// recorded mismatch. It is for after an operator has reviewed what Verify
// reported (or deliberately changed the log); it returns the head it
// replaced (nil when there was none, or it was unreadable) and the new one.
func (a *AuditLog) Reseal() (previous *AuditHead, current AuditHead, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return nil, AuditHead{}, fmt.Errorf("create audit log directory: %w", err)
	}
	err = withAuditFileLock(a.path+".lock", func() error {
		previous, _ = readAuditHead(a.HeadPath())
		f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open audit log: %w", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return fmt.Errorf("stat audit log: %w", err)
		}
		hash, _, info, err := a.lastEntryHashLocked(f, info)
		if err != nil {
			return err
		}
		n, err := countLogLines(f, 0, info.Size())
		if err != nil {
			return err
		}
		current = AuditHead{Entries: n, Hash: hash, Size: info.Size(), UpdatedAt: time.Now().UTC()}
		return writeAuditHead(a.HeadPath(), current)
	})
	return previous, current, err
}

// AuditVerifyResult is what VerifyReport found.
type AuditVerifyResult struct {
	Entries int `json:"entries"`
	// Legacy counts the leading entries written before the hash chain
	// existed; they carry no hash and are not checked.
	Legacy int `json:"legacy"`
	// Intact is true when the chain verifies and the log agrees with its
	// head record.
	Intact bool `json:"intact"`
	// BrokenAt is the 0-based index of the first entry found wrong (the
	// number of entries when entries are missing from the end), or -1.
	BrokenAt int        `json:"broken_at"`
	Problems []string   `json:"problems,omitempty"`
	Head     *AuditHead `json:"head,omitempty"`
}

// maxReportedChainBreaks bounds how many chain breaks VerifyReport lists.
const maxReportedChainBreaks = 20

func (r *AuditVerifyResult) fail(idx int, format string, args ...any) {
	if r.BrokenAt < 0 || (idx >= 0 && idx < r.BrokenAt) {
		r.BrokenAt = idx
	}
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

// Verify checks the hash chain over the whole log and its head record, and
// reports the 0-based index of the first entry that fails, or -1 when the log
// is intact (ok is then true). See VerifyReport.
func (a *AuditLog) Verify() (ok bool, idx int, err error) {
	res, err := a.VerifyReport()
	if err != nil {
		return false, -1, err
	}
	return res.Intact, res.BrokenAt, nil
}

// VerifyReport checks the hash chain over the whole log and the log against
// its head record.
//
// It tolerates a leading run of LEGACY entries written before the chain
// existed (entries with an empty Hash): those are accepted without
// verification, and the chain is required to be contiguous from the first
// hashed entry onward. Once a hashed entry is seen, every subsequent entry
// MUST be hashed, its Hash must match entryDigest(entry), and its PrevHash
// must equal the previous entry's Hash. A break at index i means the entry at
// i (or an entry before it) was edited, reordered, or that an entry was
// deleted. Checking goes on after a break, from the entry that broke the chain,
// so that later breaks are reported too.
//
// The log must then still hold at least the entries the head record counts,
// with the head's Hash on the last of them; entries after it must chain on
// from it. That catches entries cut from the end, hashes stripped from every
// entry and a chain recomputed after an edit. A log whose entries are all
// legacy needs no head record; a hashed log without one (written before head
// records existed, until the next append creates one) is reported, because
// nothing then shows whether entries were cut from its end.
func (a *AuditLog) VerifyReport() (AuditVerifyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	res := AuditVerifyResult{BrokenAt: -1}
	// The head first: appends only add to the log, and the head moves after
	// the log does, so a log read after it holds at least what it counts.
	head, headErr := readAuditHead(a.HeadPath())
	entries, err := a.readAllLocked()
	if err != nil {
		return res, err
	}
	res.Entries = len(entries)

	prevHash := ""
	chainStarted := false
	afterUnhashed := false // the entry before carries no hash to link to
	breaks := 0
	chainBreak := func(i int, format string, args ...any) {
		if breaks++; breaks <= maxReportedChainBreaks {
			res.fail(i, format, args...)
		}
	}
	for i, e := range entries {
		if e.Hash == "" {
			if chainStarted {
				// A hashed entry was already seen; a later un-hashed entry means an
				// entry was removed or tampered to drop its hash.
				chainBreak(i, "entry %d carries no hash although earlier entries do: its hash was removed, or it was added by hand", i)
				afterUnhashed = true
				continue
			}
			// Still in the legacy prefix: accept and keep scanning. Do not advance
			// prevHash, so the first hashed entry's PrevHash links to the last
			// hashed entry ("" while in the legacy prefix).
			res.Legacy++
			continue
		}
		chainStarted = true
		switch {
		case e.PrevHash != prevHash && !afterUnhashed:
			chainBreak(i, "entry %d does not link to the entry before it: entries were removed, reordered or inserted", i)
		case entryDigest(e) == e.Hash:
		case strings.ContainsRune(e.Action+e.Target+e.Operator+e.Details, utf8.RuneError):
			chainBreak(i, "entry %d does not match its hash: it was edited, or an older fleet recorded a name in it that is not valid UTF-8 (it contains the replacement character U+FFFD)", i)
		default:
			chainBreak(i, "entry %d does not match its hash: it was edited", i)
		}
		afterUnhashed = false
		prevHash = e.Hash
	}
	if more := breaks - maxReportedChainBreaks; more > 0 {
		res.fail(res.BrokenAt, "and %d more entries after these break the chain", more)
	}

	switch {
	case headErr != nil:
		res.fail(-1, "the head record (%s) is unreadable: %v", a.HeadPath(), headErr)
	case head == nil:
		if chainStarted {
			res.fail(-1, "there is no head record (%s), so entries cut from the end of the log would not show; the next audited action creates one", a.HeadPath())
		}
	default:
		res.Head = head
		switch {
		case head.Entries > len(entries):
			res.fail(len(entries), "the log has %d entries but held %d at the last append: entries were removed from its end", len(entries), head.Entries)
		case head.Entries > 0 && entries[head.Entries-1].Hash != head.Hash:
			res.fail(head.Entries-1, "entry %d is not the entry the head record names: the log was rewritten up to there (entries removed, inserted or edited and the hashes recomputed or stripped)", head.Entries-1)
		}
		if m := head.Mismatch; m != nil {
			res.fail(-1, "on %s an append found the log disagreeing with its head record (it had %d entries ending in %s, the head expected %d ending in %s); review the log, then run `fleet audit reseal`",
				m.DetectedAt.Format(time.RFC3339), m.FoundEntries, shortHash(m.FoundHash), m.ExpectedEntries, shortHash(m.ExpectedHash))
		}
	}
	res.Intact = len(res.Problems) == 0
	return res, nil
}

func shortHash(h string) string {
	if h == "" {
		return "an unhashed entry"
	}
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
