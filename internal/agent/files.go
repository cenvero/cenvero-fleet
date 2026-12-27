// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"container/heap"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
)

// blockedTransferPrefixes lists OS virtual filesystems that must never be read
// from or written to through file transfer (or log.read), even by an
// authenticated controller. Reading /proc/N/mem leaks process memory; writing
// under /sys or /dev can damage the host. checkBlockedTransferPath enforces
// both this block list and the --file-root sandbox for every file.* op and for
// log.read.
var blockedTransferPrefixes = []string{"/proc/", "/sys/", "/dev/"}

// FileManager is the agent-side surface for browsing and transferring files.
// Each method validates and resolves its path before touching the filesystem.
type FileManager interface {
	List(context.Context, proto.FileListPayload) (proto.FileListResult, error)
	Stat(context.Context, proto.FileStatPayload) (proto.FileStatResult, error)
	Read(context.Context, proto.FileReadPayload) (proto.FileReadResult, error)
	OpenWrite(context.Context, proto.FileOpenWritePayload) (proto.FileOpenWriteResult, error)
	Write(context.Context, proto.FileWritePayload) (proto.FileWriteResult, error)
	Finalize(context.Context, proto.FileFinalizePayload) (proto.FileFinalizeResult, error)
	Probe(context.Context, proto.FileProbePayload) (proto.FileProbeResult, error)
	Mkdir(context.Context, proto.FileMkdirPayload) (proto.FileOpResult, error)
	Delete(context.Context, proto.FileDeletePayload) (proto.FileOpResult, error)
	Rename(context.Context, proto.FileRenamePayload) (proto.FileOpResult, error)
	Chmod(context.Context, proto.FileChmodPayload) (proto.FileOpResult, error)
	Put(context.Context, proto.FilePutPayload) (proto.FileFinalizeResult, error)
	Copy(context.Context, proto.FileCopyPayload) (proto.FileFinalizeResult, error)
	Tree(context.Context, proto.FileTreePayload) (proto.FileTreeResult, error)
}

// fileCapabilities lists the optional file-transfer protocol features this
// agent implements. They are advertised in the hello so controllers only use
// them where supported.
func fileCapabilities() []string {
	caps := []string{
		proto.CapabilityFileChunkDigests,
		proto.CapabilityFilePut,
		proto.CapabilityFileReadStat,
		proto.CapabilityFileCopy,
		proto.CapabilityFileTree,
		proto.CapabilityFileEdit,
		proto.CapabilityFileModeSet,
	}
	if editsSetOwner {
		caps = append(caps, proto.CapabilityFileEditAttributes, proto.CapabilityFileEditUndo, proto.CapabilityFileLook)
	}
	return caps
}

// chunkRecord is a byte range of an upload's temp file whose content this
// process verified against a SHA-256 — either because it checked the chunk's
// checksum before writing it, or because it hashed the range from disk for a
// resume probe.
type chunkRecord struct {
	length int64
	sum    [sha256.Size]byte
}

// activeUpload tracks one in-flight upload. Its temp file is opened once and
// shared across every parallel fleet-rpc channel. WriteAt with disjoint offsets
// is safe to call concurrently on one *os.File, so writers take mu.RLock (they
// run in parallel); Finalize takes mu.Lock so it cannot close the file while a
// write is mid-flight on another channel. `done` guards against a late write
// arriving after finalize.
type activeUpload struct {
	mu        sync.RWMutex
	f         *os.File
	root      *os.Root
	tempPath  string
	finalPath string
	rawPath   string // the destination exactly as open_write received it
	tempRel   string
	finalRel  string
	totalSize int64
	mode      uint32
	done      bool
	// finalizing is set (under fileManager.mu) once a finalize or abort has
	// claimed the upload; open_write and a second finalize then answer
	// transfer_busy until it has finished.
	finalizing bool
	// lastUsed is when the upload was last opened, written or probed (Unix
	// nanoseconds); an upload idle for uploadIdleTTL is evicted.
	lastUsed atomic.Int64

	// records remembers every verified chunk (offset -> length/checksum) so
	// finalize can check the assembled file against the controller's chunk
	// list, and a resume can skip re-reading the prefix. Records never
	// overlap: a write drops any record it overlaps before touching the bytes.
	recMu   sync.Mutex
	records map[int64]chunkRecord
	// grid is the length of the first record. While every record is aligned
	// to it (the normal case: one controller, one chunk size) an overlapping
	// record can only live at the same offset, so the overlap check is O(1).
	grid    int64
	aligned bool

	// Writes whose byte ranges overlap are serialised (lockRange), so the
	// forget → WriteAt → record sequence of one can never interleave with
	// another's over the same bytes: a record always describes what the last
	// write to its range left on disk. Disjoint writes — every write a
	// well-behaved controller sends — still run in parallel.
	wmu      sync.Mutex
	wcond    *sync.Cond
	inflight []byteRange
}

type byteRange struct{ off, end int64 }

// lockRange waits until no other write to an overlapping range is in flight,
// then claims [off, off+n).
func (au *activeUpload) lockRange(off, n int64) {
	end := off + n
	au.wmu.Lock()
	defer au.wmu.Unlock()
	if au.wcond == nil {
		au.wcond = sync.NewCond(&au.wmu)
	}
	for au.overlapsInflightLocked(off, end) {
		au.wcond.Wait()
	}
	au.inflight = append(au.inflight, byteRange{off: off, end: end})
}

func (au *activeUpload) overlapsInflightLocked(off, end int64) bool {
	for _, r := range au.inflight {
		if off < r.end && r.off < end {
			return true
		}
	}
	return false
}

func (au *activeUpload) unlockRange(off, n int64) {
	end := off + n
	au.wmu.Lock()
	for i, r := range au.inflight {
		if r.off == off && r.end == end {
			au.inflight = append(au.inflight[:i], au.inflight[i+1:]...)
			break
		}
	}
	au.wmu.Unlock()
	au.wcond.Broadcast()
}

// testHookAfterWriteAt, when set by a test, runs between a chunk's WriteAt and
// the recording of its checksum.
var testHookAfterWriteAt func(offset int64)

func (au *activeUpload) dropOverlapsLocked(offset, length int64) {
	if len(au.records) == 0 {
		return
	}
	if au.aligned && au.grid > 0 && offset%au.grid == 0 && length <= au.grid {
		delete(au.records, offset)
		return
	}
	end := offset + length
	for off, rec := range au.records {
		if off < end && offset < off+rec.length {
			delete(au.records, off)
		}
	}
}

// record replaces whatever is known about [offset, offset+length) with a
// verified checksum.
func (au *activeUpload) record(offset, length int64, sum [sha256.Size]byte) {
	au.recMu.Lock()
	defer au.recMu.Unlock()
	au.dropOverlapsLocked(offset, length)
	if au.records == nil {
		au.records = make(map[int64]chunkRecord)
	}
	if len(au.records) == 0 {
		// The fast overlap check is only sound while every record starts on
		// a multiple of the grid, the first one included.
		au.grid, au.aligned = length, offset%length == 0
	} else if au.aligned && (au.grid <= 0 || offset%au.grid != 0 || length > au.grid) {
		au.aligned = false
	}
	au.records[offset] = chunkRecord{length: length, sum: sum}
}

// forget drops everything known about [offset, offset+length); used before
// bytes whose checksum was not verified are written there.
func (au *activeUpload) forget(offset, length int64) {
	au.recMu.Lock()
	au.dropOverlapsLocked(offset, length)
	au.recMu.Unlock()
}

func (au *activeUpload) lookup(offset, length int64) (string, bool) {
	au.recMu.Lock()
	defer au.recMu.Unlock()
	rec, ok := au.records[offset]
	if !ok || rec.length != length {
		return "", false
	}
	return hex.EncodeToString(rec.sum[:]), true
}

// intact reports whether the upload's temp file is still exactly what the agent
// created or vetted: owned by it, with a single link, and still reachable under
// its name. Returns the descriptor's current metadata.
func (au *activeUpload) intact() (os.FileInfo, bool) {
	info, err := au.f.Stat()
	if err != nil || !exclusiveFile(au.f, info) {
		return nil, false
	}
	cur, err := au.root.Lstat(au.tempRel)
	if err != nil || !sameInode(au.root, cur, info) {
		return nil, false
	}
	return info, true
}

// maxReportedChunks bounds FileOpenWriteResult.Chunks so the reply always fits
// in one envelope. Ranges beyond it are simply verified with file.probe.
const maxReportedChunks = 65536

// sortedRecords returns the records ordered by offset.
func (au *activeUpload) sortedRecords(limit int) []proto.FileRangeChecksum {
	au.recMu.Lock()
	defer au.recMu.Unlock()
	out := make([]proto.FileRangeChecksum, 0, min(len(au.records), max(limit, 0)))
	for off, rec := range au.records {
		out = append(out, proto.FileRangeChecksum{Offset: off, Length: rec.length, SHA256: hex.EncodeToString(rec.sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	if limit >= 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

type fileManager struct {
	// mu guards the maps below and the finalizing flags. It is held only for
	// map operations, never across filesystem I/O, so one slow destination
	// cannot stall the writes, finalizes and probes of every other transfer.
	mu     sync.Mutex
	active map[string]*activeUpload
	// opening holds the transfer ids whose open_write is running its I/O
	// without mu. Meanwhile a finalize or a second open_write of the same id
	// answers transfer_busy and the idle sweep leaves the id alone.
	opening map[string]struct{}
	// now is the clock (time.Now when nil); tests move it.
	now func() time.Time
	// sweep, while uploads are open, runs evictIdleUploads.
	sweep *time.Timer
	// kept is the folder for the files that edits keep for an undo.
	kept string
}

func (m *fileManager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// uploadIdleTTL is how long an upload may go without an open_write, write or
// probe before the agent forgets it. A controller that is killed, loses its
// connection for good or gives up on a transfer sends no abort, and each
// upload it leaves behind holds its temp file and directory open. An evicted
// upload's temp file stays where it is, as after an agent restart: open_write
// for the same transfer resumes it (where its owner can be checked), and the
// stale-temp sweep removes it once it is a day old. A variable for tests.
var uploadIdleTTL = time.Hour

// touch records that the upload is in use.
func (au *activeUpload) touch(now time.Time) { au.lastUsed.Store(now.UnixNano()) }

// scheduleSweepLocked arms the idle sweep while any upload is open. Called
// with m.mu held.
func (m *fileManager) scheduleSweepLocked() {
	if m.sweep == nil && len(m.active) > 0 {
		m.sweep = time.AfterFunc(max(uploadIdleTTL/4, time.Millisecond), m.evictIdleUploads)
	}
}

// evictIdleUploads forgets every upload idle for longer than uploadIdleTTL
// and closes its descriptors. Uploads being finalized are left alone. The
// descriptors are closed after m.mu is released, each under its upload's own
// lock, so a write still running on one finishes first and a later one finds
// the upload done.
func (m *fileManager) evictIdleUploads() {
	now := m.clock()
	var idle []*activeUpload
	m.mu.Lock()
	m.sweep = nil
	for id, au := range m.active {
		if _, opening := m.opening[id]; opening {
			continue
		}
		if au.finalizing || now.Sub(time.Unix(0, au.lastUsed.Load())) < uploadIdleTTL {
			continue
		}
		delete(m.active, id)
		idle = append(idle, au)
	}
	m.scheduleSweepLocked()
	m.mu.Unlock()
	for _, au := range idle {
		au.mu.Lock()
		if !au.done {
			au.done = true
			_ = au.f.Close()
			_ = au.root.Close()
		}
		au.mu.Unlock()
	}
}

// The default file manager holds upload state (the `active` map) that must
// survive across separate RPC calls — open_write, the parallel writes, and
// finalize each arrive as independent envelopes, possibly on different
// channels. So the default is a process-wide singleton, unlike the stateless
// service/log/metrics managers.
var (
	defaultFileMgr     FileManager
	defaultFileMgrOnce sync.Once
)

func defaultFileManager() FileManager {
	defaultFileMgrOnce.Do(func() {
		defaultFileMgr = NewFileManager()
	})
	return defaultFileMgr
}

// NewFileManager returns a fresh, independent file manager. The agent uses a
// process-wide singleton (defaultFileManager); tests use this to get isolated
// upload state.
func NewFileManager() FileManager {
	return NewFileManagerKeeping(keptEditsFolder)
}

// NewFileManagerKeeping is NewFileManager with another folder for the files that
// its edits keep for an undo.
func NewFileManagerKeeping(folder string) FileManager {
	return &fileManager{active: make(map[string]*activeUpload), opening: make(map[string]struct{}), kept: folder}
}

// ---- buffers ----

// transferBufSize is the largest chunk the default controller moves in one
// frame. Read buffers up to this size are recycled; larger (legacy 8 MiB)
// requests fall back to a one-off allocation.
const transferBufSize = 2 * 1024 * 1024

var transferBufPool = sync.Pool{New: func() any {
	b := make([]byte, transferBufSize)
	return &b
}}

// ioBufSize is the buffer used for streaming hashes and copies. The 32 KiB
// io.Copy default costs a syscall per 32 KiB, which dominated re-hashing large
// files.
const ioBufSize = 1024 * 1024

var ioBufPool = sync.Pool{New: func() any {
	b := make([]byte, ioBufSize)
	return &b
}}

// hashRange streams length bytes at offset through SHA-256 with a pooled
// buffer. It never allocates a buffer the size of the range.
func hashRange(r io.ReaderAt, offset, length int64) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	bufp := ioBufPool.Get().(*[]byte)
	defer ioBufPool.Put(bufp)
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.NewSectionReader(r, offset, length), *bufp)
	if err != nil {
		return sum, err
	}
	if n != length {
		return sum, io.ErrUnexpectedEOF
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// hashWorkers bounds how many ranges one probe hashes concurrently. Re-hashing
// a resumed prefix used to run on a single core.
func hashWorkers(n int) int {
	return max(1, min(n, runtime.GOMAXPROCS(0), 8))
}

// ---- path validation ----

// hasDotComponent reports whether a raw path names a "." or ".." component.
// Such paths are refused for every mutating operation BEFORE the path is
// cleaned: `rm -r /srv/app/../..` must never quietly become `rm -r /`. GNU rm
// refuses these operands for the same reason.
func hasDotComponent(p string) bool {
	start := 0
	for i := 0; i <= len(p); i++ {
		if i < len(p) && !os.IsPathSeparator(p[i]) && p[i] != '/' {
			continue
		}
		if part := p[start:i]; part == "." || part == ".." {
			return true
		}
		start = i + 1
	}
	return false
}

func dotComponentError() *RPCError {
	return &RPCError{Code: "invalid_path", Message: `path must not contain "." or ".." components`}
}

// notAbsoluteError names the path the agent received, so an operator whose
// shell changed it on the way (Git Bash turns /etc/hosts into
// C:/Program Files/Git/etc/hosts) can see what happened.
func notAbsoluteError(path string) *RPCError {
	return &RPCError{Code: "invalid_path", Message: "path must be absolute, but the agent received " + quotedPath(path)}
}

// quotedPath is a path as an error message shows it: bounded, quoted, and with
// every character that could drive a terminal escaped.
func quotedPath(path string) string {
	return strconv.Quote(safetext.Bound(path, 512))
}

// validateTransferPath resolves an EXISTING path (read/stat/list/delete/rename
// source). It requires an absolute path, resolves symlinks so a symlink to
// /proc/1/mem cannot bypass the block list, and rejects the OS pseudo
// filesystems. The resolved real path is returned and should be the one opened
// to eliminate the TOCTOU window — identical to fileLogReader.Read.
func validateTransferPath(path string) (string, *RPCError) {
	if path == "" {
		return "", &RPCError{Code: "missing_path", Message: "path is required"}
	}
	if !filepath.IsAbs(path) {
		return "", notAbsoluteError(path)
	}
	real := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(real); err == nil {
		real = resolved
	}
	if err := checkBlockedTransferPath(real); err != nil {
		return "", err
	}
	return real, nil
}

// validateWriteTarget resolves a path that may NOT exist yet (upload
// destination, mkdir, rename target). The final component can't always be
// resolved, so we resolve the parent directory's symlinks (resolveParentDir)
// and rejoin — that prevents a symlinked parent (e.g. /tmp/x -> /proc) from
// escaping the block list.
//
// Crucially we also lstat the FINAL component: if an attacker has pre-planted a
// symlink AT the destination (e.g. /root/upload -> /etc/cron.d/evil), the join
// above would validate the symlink's own path (inside the sandbox) while the
// subsequent write/mkdir/rename follows the link to an arbitrary location. So
// when the final component is itself a symlink we fully resolve it and
// re-validate the real target. O_NOFOLLOW does not close the remaining window
// for opens through an os.Root (see oNoFollow); only an O_CREATE|O_EXCL open
// refuses a link swapped in at the final name.
func validateWriteTarget(path string) (string, *RPCError) {
	if path == "" {
		return "", &RPCError{Code: "missing_path", Message: "path is required"}
	}
	if !filepath.IsAbs(path) {
		return "", notAbsoluteError(path)
	}
	if hasDotComponent(path) {
		return "", dotComponentError()
	}
	clean := filepath.Clean(path)
	realDir, rerr := resolveParentDir(filepath.Dir(clean))
	if rerr != nil {
		return "", rerr
	}
	real := filepath.Join(realDir, filepath.Base(clean))
	if err := checkBlockedTransferPath(real); err != nil {
		return "", err
	}
	// If the final component already exists and is a symlink, resolve it and
	// re-validate the real target — a planted symlink must not let a write escape
	// the sandbox even though `real` itself sits inside it.
	if info, err := os.Lstat(real); err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(real)
		if err != nil {
			return "", &RPCError{Code: "invalid_path", Message: "target symlink could not be resolved"}
		}
		if err := checkBlockedTransferPath(resolved); err != nil {
			return "", err
		}
	}
	return real, nil
}

// recheckFinalComponent re-validates a path's final component immediately before
// a destructive/creating syscall that itself follows symlinks (os.MkdirAll,
// os.Rename, os.Remove*). validateWriteTarget/validateTransferPath already Lstat
// the final component, but a local attacker can swap a benign target for a
// symlink in the window between that check and the syscall (a TOCTOU). The
// upload write path closes this by creating its temp file with O_EXCL and
// renaming it over the name; MkdirAll has no such option (O_NOFOLLOW does not
// help through an os.Root, see oNoFollow), so we re-Lstat here and refuse if
// the final component is now a symlink that resolves outside the allowed roots
// (or into a blocked prefix).
//
// This shrinks the TOCTOU window to the few instructions between this Lstat and
// the syscall; it does not eliminate it, but it removes the practical, planted-
// symlink-at-rest escape that the one-time validate misses. A symlink that
// stays inside the sandbox is left alone (legitimate intra-sandbox links).
func recheckFinalComponent(real string) *RPCError {
	info, err := os.Lstat(real)
	if err != nil {
		// Doesn't exist (normal for a fresh mkdir/rename target) or not
		// stat-able — nothing planted to follow, let the syscall proceed/fail.
		return nil
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return nil // not a symlink — no escape via the final component
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		return &RPCError{Code: "invalid_path", Message: "target symlink could not be resolved"}
	}
	return checkBlockedTransferPath(resolved)
}

// validateTransferEntryPath validates an existing directory entry without
// dereferencing its final component. Delete and rename must act on a symlink
// itself, not on the file or directory it points to. It is used for every
// operation that creates, replaces or removes an entry, so it also refuses "."
// and ".." components before cleaning.
func validateTransferEntryPath(name string) (string, *RPCError) {
	if name == "" {
		return "", &RPCError{Code: "missing_path", Message: "path is required"}
	}
	if !filepath.IsAbs(name) {
		return "", notAbsoluteError(name)
	}
	if hasDotComponent(name) {
		return "", dotComponentError()
	}
	clean := filepath.Clean(name)
	parent, rerr := resolveParentDir(filepath.Dir(clean))
	if rerr != nil {
		return "", rerr
	}
	real := filepath.Join(parent, filepath.Base(clean))
	if err := checkBlockedTransferPath(real); err != nil {
		return "", err
	}
	return real, nil
}

// linkOwnerTrusted reports whether a symlink (described by its lstat) may be
// followed in the directory part of a path the agent creates, replaces or
// removes an entry in while no --file-root is set: only links owned by root or
// by the agent's own user are. Anyone else who owns a link above the target
// could otherwise point the agent's write or delete anywhere on the host. It
// is set on platforms that report file owners (nofollow_unix.go); nil means
// owners are unknown and parent links are followed as before.
var linkOwnerTrusted func(os.FileInfo) bool

// maxPathLinks bounds how many symlinks one path resolution follows.
const maxPathLinks = 255

// parentLinksOwnerChecked reports whether parent directories are resolved and
// opened with the symlink owner check: on platforms that know file owners and
// while no --file-root sandbox confines the operation.
func parentLinksOwnerChecked() bool {
	return linkOwnerTrusted != nil && len(allowedFileRoots) == 0
}

// splitPathComponents splits the part of a path after its volume name into
// its non-empty components.
func splitPathComponents(p string) []string {
	var out []string
	for _, c := range strings.Split(filepath.ToSlash(p), "/") {
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

// resolveParentDir resolves the symlinks in dir, the directory an entry will be
// created, replaced or removed in. Components that do not exist yet (a nested
// mkdir) are kept as typed after the deepest existing one is resolved, so the
// block list and the sandbox see the real location.
//
// Without --file-root a symlink is followed only when it is owned by root or
// the agent's user (linkOwnerTrusted); any other is refused.
func resolveParentDir(dir string) (string, *RPCError) {
	if linkOwnerTrusted == nil {
		return evalExistingPrefix(dir), nil
	}
	return resolveLinks(dir, func(link os.FileInfo, _ string) string {
		if len(allowedFileRoots) > 0 || linkOwnerTrusted(link) {
			return ""
		}
		return "is a symlink owned by another user"
	})
}

// resolveLinks resolves the symlinks in dir as resolveParentDir says. refuse is
// asked about every link and the folder it is in, and says what is wrong with
// following it.
func resolveLinks(dir string, refuse func(link os.FileInfo, folder string) string) (string, *RPCError) {
	vol := filepath.VolumeName(dir)
	resolved := vol + string(filepath.Separator)
	pending := splitPathComponents(dir[len(vol):])
	links := 0
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case ".":
			continue
		case "..":
			// resolved contains no symlinks, so its parent is exact.
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				// Nothing below a missing entry can be a link yet; the
				// operation itself fails if a file stands in the way.
				return filepath.Join(append([]string{next}, pending...)...), nil
			}
			return "", &RPCError{Code: "invalid_path", Message: err.Error()}
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if why := refuse(info, resolved); why != "" {
			return "", &RPCError{Code: "invalid_path", Message: fmt.Sprintf("%s %s; give the real path instead", next, why)}
		}
		if links++; links > maxPathLinks {
			return "", &RPCError{Code: "invalid_path", Message: "too many levels of symbolic links"}
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", &RPCError{Code: "invalid_path", Message: err.Error()}
		}
		// The link read must be the one whose owner was checked.
		if again, err := os.Lstat(next); err != nil || !os.SameFile(info, again) {
			return "", &RPCError{Code: "invalid_path", Message: fmt.Sprintf("%s changed while it was being resolved", next)}
		}
		// The target's components are walked like the rest, so a ".."
		// after a link in it goes to that link's real parent, as in the
		// kernel. A relative target starts in the link's own directory,
		// which is resolved.
		if filepath.IsAbs(target) {
			vol = filepath.VolumeName(target)
			resolved = vol + string(filepath.Separator)
			target = target[len(vol):]
		}
		pending = append(splitPathComponents(target), pending...)
	}
	return resolved, nil
}

// evalExistingPrefix is filepath.EvalSymlinks for a directory whose trailing
// components may not exist yet: the deepest existing ancestor is resolved and
// the missing rest is appended as typed.
func evalExistingPrefix(dir string) string {
	p, tail := dir, ""
	for {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(resolved, tail)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return dir
		}
		parent := filepath.Dir(p)
		if parent == p {
			return dir
		}
		tail = filepath.Join(filepath.Base(p), tail)
		p = parent
	}
}

// openDirNoFollow opens dir by descending one component at a time from the
// volume root, never following a symlink: each component is lstat'ed, opened
// as a root of its own and checked to still be the directory that was
// lstat'ed. A directory swapped for a symlink after validation is refused
// instead of followed. dir must already be resolved (resolveParentDir). It
// stops at the first component that does not exist and returns the rest, to be
// created beneath the returned root.
func openDirNoFollow(dir string) (*os.Root, string, *RPCError) {
	vol := filepath.VolumeName(dir)
	root, err := os.OpenRoot(vol + string(filepath.Separator))
	if err != nil {
		return nil, "", &RPCError{Code: "open_failed", Message: err.Error()}
	}
	parts := splitPathComponents(dir[len(vol):])
	for i, c := range parts {
		info, err := root.Lstat(c)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return root, filepath.Join(parts[i:]...), nil
			}
			_ = root.Close()
			return nil, "", &RPCError{Code: "open_failed", Message: err.Error()}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = root.Close()
			return nil, "", &RPCError{Code: "invalid_path", Message: fmt.Sprintf("%s became a symlink after it was checked", filepath.Join(root.Name(), c))}
		}
		if !info.IsDir() {
			// Let the operation report that a file stands in the way.
			return root, filepath.Join(parts[i:]...), nil
		}
		next, err := root.OpenRoot(c)
		if err != nil {
			_ = root.Close()
			return nil, "", &RPCError{Code: "open_failed", Message: err.Error()}
		}
		got, err := next.Stat(".")
		_ = root.Close()
		if err != nil || !os.SameFile(info, got) {
			_ = next.Close()
			return nil, "", &RPCError{Code: "invalid_path", Message: fmt.Sprintf("%s changed after it was checked", filepath.Join(vol+string(filepath.Separator), filepath.Join(parts[:i+1]...)))}
		}
		root = next
	}
	return root, "", nil
}

// openTransferParent is openTransferRoot for an operation that creates,
// replaces or removes the entry real (whose final component is never
// followed). Without --file-root the root is the entry's own directory, opened
// without following symlinks, so no directory above the entry can be swapped
// for a link between validation and the operation.
func openTransferParent(real string) (*os.Root, string, *RPCError) {
	dir := filepath.Dir(real)
	if !parentLinksOwnerChecked() || dir == real {
		return openTransferRoot(real)
	}
	root, missing, rerr := openDirNoFollow(dir)
	if rerr != nil {
		return nil, "", rerr
	}
	return root, filepath.Join(missing, filepath.Base(real)), nil
}

// commonDir returns the deepest directory that contains both a and b.
func commonDir(a, b string) string {
	vol := filepath.VolumeName(a)
	if !strings.EqualFold(vol, filepath.VolumeName(b)) {
		return ""
	}
	pa := splitPathComponents(a[len(vol):])
	pb := splitPathComponents(b[len(filepath.VolumeName(b)):])
	n := 0
	for n < len(pa) && n < len(pb) && pa[n] == pb[n] {
		n++
	}
	return filepath.Join(append([]string{vol + string(filepath.Separator)}, pa[:n]...)...)
}

// openRenameRoot opens one root holding both entries of a rename and returns
// their paths beneath it. Within one directory (the usual case) the rename
// runs on that directory's descriptor; across directories it runs beneath
// their deepest common directory, so only the components below it are
// resolved by path again.
func openRenameRoot(from, to string) (*os.Root, string, string, *RPCError) {
	if !parentLinksOwnerChecked() {
		fromRoot, fromRel, rerr := openTransferRoot(from)
		if rerr != nil {
			return nil, "", "", rerr
		}
		toRoot, toRel, rerr := openTransferRoot(to)
		if rerr != nil {
			_ = fromRoot.Close()
			return nil, "", "", rerr
		}
		defer toRoot.Close()
		if fromRoot.Name() != toRoot.Name() {
			_ = fromRoot.Close()
			return nil, "", "", &RPCError{Code: "rename_failed", Message: "cross-root rename is not permitted"}
		}
		return fromRoot, fromRel, toRel, nil
	}
	common := commonDir(filepath.Dir(from), filepath.Dir(to))
	if common == "" {
		return nil, "", "", &RPCError{Code: "rename_failed", Message: "cross-volume rename is not permitted"}
	}
	fromRel, err1 := filepath.Rel(common, from)
	toRel, err2 := filepath.Rel(common, to)
	if err1 != nil || err2 != nil {
		return nil, "", "", &RPCError{Code: "invalid_path", Message: "rename paths could not be related"}
	}
	root, missing, rerr := openDirNoFollow(common)
	if rerr != nil {
		return nil, "", "", rerr
	}
	return root, filepath.Join(missing, fromRel), filepath.Join(missing, toRel), nil
}

// openTransferRoot returns a descriptor-backed root and a relative path beneath
// it. With --file-root configured, opening from the allowed root closes the
// validate/open TOCTOU for every intermediate component.
func pathWithinFileRoot(root, real string) bool {
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func openTransferRoot(real string) (*os.Root, string, *RPCError) {
	var rootPath string
	for _, candidate := range allowedFileRoots {
		if pathWithinFileRoot(candidate, real) {
			if len(candidate) > len(rootPath) {
				rootPath = candidate
			}
		}
	}
	if rootPath == "" {
		rootPath = filepath.VolumeName(real) + string(filepath.Separator)
	}
	rel, err := filepath.Rel(rootPath, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "", &RPCError{Code: "invalid_path", Message: "path is outside the selected file root"}
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, "", &RPCError{Code: "open_failed", Message: err.Error()}
	}
	return root, rel, nil
}

func validTransferID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// transferBusy reports a transfer whose finalize is still running; the caller
// should retry shortly.
func transferBusy() *RPCError {
	return &RPCError{Code: "transfer_busy", Message: "a finalize for this transfer is in progress; retry shortly"}
}

func invalidTransferID() *RPCError {
	return &RPCError{Code: "invalid_transfer_id", Message: "transfer_id must be a bounded safe path component"}
}

// randomTempID names a one-shot temp file (file.put, file.copy) so concurrent
// writers to the same destination can never share one.
func randomTempID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// maxTempNameBytes is the longest file name the common file systems take
// (NAME_MAX). On Windows the limit is 255 UTF-16 units, which a name of at
// most 255 bytes never exceeds.
const maxTempNameBytes = 255

// uploadTempRel names the temp file an upload, put or copy to finalRel is
// assembled in, beside it: <name>.fleet-<id>.part. When that would be longer
// than a file name may be (a destination name over about 210 bytes) it is
// .fleet-<hash>.part instead, the hash taken over the name and the id, so
// the name stays the same for every attempt of one transfer (resume, abort,
// probe) and differs between transfers. Both shapes contain ".fleet-" and end
// in ".part", which is what the stale-temp sweep looks for.
func uploadTempRel(finalRel, id string) string {
	dir, base := filepath.Dir(finalRel), filepath.Base(finalRel)
	name := base + ".fleet-" + id + ".part"
	if len(name) > maxTempNameBytes {
		sum := sha256.Sum256([]byte(base + "\x00" + id))
		name = ".fleet-" + hex.EncodeToString(sum[:16]) + ".part"
	}
	return filepath.Join(dir, name)
}

// testHookOpenWriteIO, when set by a test, runs once open_write has reserved
// its transfer id and before it touches the filesystem.
var testHookOpenWriteIO func(transferID string)

// blockedRootInfo caches the lstat of each blocked top-level directory (nil
// when it does not exist) for the identity comparison in blockedAlias.
var blockedRootInfo = sync.OnceValue(func() map[string]os.FileInfo {
	infos := make(map[string]os.FileInfo, len(blockedTransferPrefixes))
	for _, blocked := range blockedTransferPrefixes {
		dir := strings.TrimSuffix(blocked, "/")
		if info, err := os.Lstat(dir); err == nil {
			infos[blocked] = info
		}
	}
	return infos
})

// blockedAlias reports whether real's first component names the blocked
// top-level directory blocked under another spelling. On a case-insensitive
// volume (the macOS default) /DEV/rdisk0 opens the real /dev node although
// its bytes do not start with /dev/. A first component that matches a blocked
// name ignoring case is refused when it is that same directory on disk (or
// cannot be told apart from it); on a case-sensitive volume a distinct /DEV is
// left alone. Exact spellings are matched by the prefix test, with no syscall.
func blockedAlias(real, blocked string) bool {
	if !strings.HasPrefix(real, "/") {
		return false
	}
	first, _, _ := strings.Cut(real[1:], "/")
	name := strings.Trim(blocked, "/")
	if first == name || !strings.EqualFold(first, name) {
		return false
	}
	want, ok := blockedRootInfo()[blocked]
	if !ok {
		return false // the blocked directory does not exist on this host
	}
	got, err := os.Lstat("/" + first)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return err != nil || os.SameFile(want, got)
}

func checkBlockedTransferPath(real string) *RPCError {
	for _, blocked := range blockedTransferPrefixes {
		if real == strings.TrimSuffix(blocked, "/") || strings.HasPrefix(real, blocked) || blockedAlias(real, blocked) {
			return &RPCError{
				Code:    "invalid_path",
				Message: fmt.Sprintf("access to %s is not permitted", blocked),
			}
		}
	}
	if !withinAllowedRoots(real) {
		return &RPCError{
			Code:    "invalid_path",
			Message: "path is outside the agent's allowed file roots",
		}
	}
	return nil
}

// allowedFileRoots, when non-empty, confines every file operation to paths
// within one of these resolved roots — a defense-in-depth sandbox so a
// controller (or a stolen controller key) cannot read or write arbitrary paths
// on the agent host. Set once at startup via SetAllowedFileRoots before serving;
// read-only afterwards.
var allowedFileRoots []string

// SetAllowedFileRoots configures the file-operation sandbox. Each root is made
// absolute and symlink-resolved. An empty list (the default) imposes no limit.
// A blank or whitespace-only root (typically an unset variable in
// `--file-root "$ROOT"`) is an error and leaves the configuration unchanged:
// dropping it would silently turn the sandbox off. Call before the agent
// begins serving and refuse to start if it fails.
func SetAllowedFileRoots(roots []string) error {
	resolved := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			return errors.New("--file-root must not be empty; omit the flag to allow the whole filesystem")
		}
		abs := filepath.Clean(r)
		if !filepath.IsAbs(abs) {
			if a, err := filepath.Abs(abs); err == nil {
				abs = a
			}
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		resolved = append(resolved, abs)
	}
	allowedFileRoots = resolved
	return nil
}

// firstAllowedFileRoot returns the first normalized sandbox root for
// advertisement in the agent hello payload. An empty result means file access
// is unrestricted and callers should advertise the native system root.
func firstAllowedFileRoot() string {
	if len(allowedFileRoots) == 0 {
		return ""
	}
	return allowedFileRoots[0]
}

// withinAllowedRoots reports whether real is inside the configured sandbox (or
// no sandbox is configured).
func withinAllowedRoots(real string) bool {
	if len(allowedFileRoots) == 0 {
		return true
	}
	for _, root := range allowedFileRoots {
		if pathWithinFileRoot(root, real) {
			return true
		}
	}
	return false
}

// stalePartMaxAge is how old a leftover upload temp must be before a new upload
// to the same directory reaps it.
const stalePartMaxAge = 24 * time.Hour

// reapStaleParts removes abandoned upload temp files (<name>.fleet-<id>.part) in
// dir older than stalePartMaxAge, except keepName (the current transfer). It is
// best-effort and runs lazily when a new upload to dir begins, so orphaned temps
// from interrupted transfers don't accumulate.
func reapStaleParts(dir, keepName string, now time.Time) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	reapStalePartsRoot(root, ".", keepName, now)
}

// reapInterval spaces out stale-temp sweeps of one directory. Every upload
// used to list its whole destination directory first, which made uploading
// many small files into one directory quadratic.
const reapInterval = 5 * time.Minute

var (
	reapMu   sync.Mutex
	reapLast = map[string]time.Time{}
)

// maxReapDirs bounds reapLast.
const maxReapDirs = 4096

// maybeReapStalePartsRoot runs reapStalePartsRoot at most once per
// reapInterval for a directory.
func maybeReapStalePartsRoot(root *os.Root, dirRel, keepName string, now time.Time) {
	key := filepath.Join(root.Name(), dirRel)
	reapMu.Lock()
	if last, ok := reapLast[key]; ok && now.Sub(last) < reapInterval {
		reapMu.Unlock()
		return
	}
	if len(reapLast) >= maxReapDirs {
		for k, t := range reapLast {
			if now.Sub(t) >= reapInterval {
				delete(reapLast, k)
			}
		}
		// Still mostly fresh: forget them all rather than scan the whole
		// map again on every later call. The cost is at most an early
		// sweep of a directory, and a scan now happens at most once per
		// maxReapDirs/2 new directories.
		if len(reapLast) > maxReapDirs/2 {
			clear(reapLast)
		}
	}
	reapLast[key] = now
	reapMu.Unlock()
	reapStalePartsRoot(root, dirRel, keepName, now)
}

func reapStalePartsRoot(root *os.Root, dirRel, keepName string, now time.Time) {
	dir, _, err := openNonBlocking(root, dirRel, nil, true)
	if err != nil {
		return
	}
	type staleTemp struct {
		name string
		info os.FileInfo
	}
	var stale []staleTemp
	err = readDirBatches(dir, func(entry fs.DirEntry) error {
		name := entry.Name()
		if !entry.Type().IsRegular() || name == keepName || !strings.Contains(name, ".fleet-") || !strings.HasSuffix(name, ".part") {
			return nil
		}
		// Only a temp the agent itself could have left: a regular file it
		// owns, with no second name. Anyone can create a file with such a
		// name (and set its mtime) in a shared directory; the agent must not
		// delete it for them.
		if info, err := entry.Info(); err == nil && exclusivelyOwned(info) && now.Sub(info.ModTime()) > stalePartMaxAge {
			stale = append(stale, staleTemp{name: name, info: info})
		}
		return nil
	})
	_ = dir.Close()
	if err != nil {
		return
	}
	for _, s := range stale {
		if rel := filepath.Join(dirRel, s.name); staleTempOurs(root, rel) {
			removeIfSame(root, rel, s.info)
		}
	}
}

func fileEntryType(mode os.FileMode) string {
	switch {
	case mode&os.ModeSymlink != 0:
		return proto.FileEntryTypeSymlink
	case mode.IsDir():
		return proto.FileEntryTypeDirectory
	case mode.IsRegular():
		return proto.FileEntryTypeRegular
	default:
		return proto.FileEntryTypeOther
	}
}

func fileEntryFromInfo(name, path string, info os.FileInfo) proto.FileEntry {
	return withRawNames(proto.FileEntry{
		Name:      name,
		Path:      path,
		Size:      info.Size(),
		Mode:      uint32(info.Mode()),
		Type:      fileEntryType(info.Mode()),
		IsDir:     info.IsDir(),
		IsSymlink: info.Mode()&os.ModeSymlink != 0,
		ModTime:   info.ModTime().UTC(),
	})
}

// withRawNames sets NameB64/PathB64 for a name or path that is not valid
// UTF-8, which its JSON string cannot carry.
func withRawNames(fe proto.FileEntry) proto.FileEntry {
	if !utf8.ValidString(fe.Name) {
		fe.NameB64 = []byte(fe.Name)
	}
	if !utf8.ValidString(fe.Path) {
		fe.PathB64 = []byte(fe.Path)
	}
	return fe
}

var (
	errNotRegular   = errors.New("not a regular file")
	errNotDirectory = errors.New("not a directory")
)

// openNonBlocking opens rel beneath root for reading. A plain open of a FIFO
// waits in open(2) until something opens it for writing, which would hold the
// RPC channel serving the request; one that gets through reads (and takes
// away) what the FIFO's writer sends. So the path is classified with a stat
// first, which never blocks, and anything other than a regular file (or a
// directory, with dir) is refused without being opened. The open itself then
// uses O_NONBLOCK, which a regular file or directory ignores, and the
// descriptor must still be of that kind and the very file the stat described,
// so a FIFO, device or link swapped in between is refused too.
//
// named is that stat when the caller already has it: an lstat, or a stat
// where a final symlink inside root is meant to be followed. When nil, rel is
// lstat'ed here, and a symlink at it (which validateTransferPath leaves only
// when it does not resolve) yields the error the open would have given.
func openNonBlocking(root *os.Root, rel string, named os.FileInfo, dir bool) (*os.File, os.FileInfo, error) {
	if named == nil {
		var err error
		if named, err = root.Lstat(rel); err != nil {
			return nil, nil, err
		}
		if named.Mode()&os.ModeSymlink != 0 {
			if _, err := root.Stat(rel); err != nil {
				return nil, nil, err
			}
			return nil, nil, fmt.Errorf("%s became a symlink after it was checked", filepath.Join(root.Name(), rel))
		}
	}
	if err := checkOpenKind(named, dir); err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|oNonBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = checkOpenKind(info, dir)
	}
	if err == nil && !sameInode(root, named, info) {
		err = fmt.Errorf("%s changed while it was being opened", filepath.Join(root.Name(), rel))
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func checkOpenKind(info os.FileInfo, dir bool) error {
	switch {
	case dir && !info.IsDir():
		return errNotDirectory
	case !dir && !info.Mode().IsRegular():
		return errNotRegular
	}
	return nil
}

// openRPCError reports a failed openNonBlocking: not_regular for a path that
// is not a regular file, code for anything else.
func openRPCError(err error, code string) *RPCError {
	if errors.Is(err, errNotRegular) {
		return &RPCError{Code: "not_regular", Message: "not a regular file"}
	}
	return &RPCError{Code: code, Message: err.Error()}
}

// file.list bounds. The directory is read in batches and the reply budgeted
// by its encoded size, so neither the agent's memory nor the reply grows with
// the directory. Without FileListPayload.Limit the whole directory is listed,
// or the list fails as soon as it certainly cannot fit in one envelope
// (maxListWholeBytes): a controller that does not page takes a listing as
// complete (sync deletes what it lacks), so it must never get part of one.
const (
	maxListPageEntries = 10_000
	listEntryOverhead  = 192 // JSON field names, size, mode, type and timestamp
	listReadBatch      = 1024
)

// maxListReplyBytes bounds the encoded entries of one file.list page, well
// inside proto.MaxEnvelopeSize. A variable for tests.
var maxListReplyBytes = 12 << 20

// maxListWholeBytes is where an unpaged listing gives up: its entries'
// smallest possible encoding (listEntryMinCost) passes the envelope limit, so
// the reply could never be sent. Anything that might fit is still listed, as
// before paging existed. A variable for tests.
var maxListWholeBytes = proto.MaxEnvelopeSize

// listEntryMinBytes is the smallest encoding of an entry apart from its name
// and path: {"name":"","path":"","size":0,"mode":0,"is_dir":false,
// "mod_time":"0001-01-01T00:00:00Z"} and a comma. A test pins it to the
// encoder.
const listEntryMinBytes = 89

// listEntryMinCost is a lower bound of what one entry adds to an encoded
// listing.
func listEntryMinCost(name, path string) int {
	cost := jsonStringCost(name) + jsonStringCost(path) + listEntryMinBytes
	for _, s := range []string{name, path} {
		if !utf8.ValidString(s) {
			cost += base64.StdEncoding.EncodedLen(len(s)) + len(`,"name_b64":""`)
		}
	}
	return cost
}

// listEntryCost is roughly what one entry adds to an encoded listing: its
// name and path as JSON strings (escapes included), the raw copies of either
// that is not UTF-8, and the fixed fields.
func listEntryCost(name, path string) int {
	cost := jsonStringCost(name) + jsonStringCost(path) + listEntryOverhead
	for _, s := range []string{name, path} {
		if !utf8.ValidString(s) {
			cost += base64.StdEncoding.EncodedLen(len(s)) + 16
		}
	}
	return cost
}

func listTooLarge() *RPCError {
	return &RPCError{Code: "list_too_large", Message: "the directory has too many entries to list in one reply; list it in pages (needs a controller that pages file.list)"}
}

// listEntry describes one entry of the directory real. Its metadata comes
// from an lstat, so a symlink is reported as a link.
func listEntry(real string, entry fs.DirEntry) proto.FileEntry {
	name := entry.Name()
	fe := proto.FileEntry{
		Name:  name,
		Path:  filepath.Join(real, name),
		IsDir: entry.IsDir(),
	}
	if info, err := entry.Info(); err == nil {
		fe.Size = info.Size()
		fe.Mode = uint32(info.Mode())
		fe.ModTime = info.ModTime().UTC()
		fe.IsSymlink = info.Mode()&os.ModeSymlink != 0
		fe.Type = fileEntryType(info.Mode())
	}
	return withRawNames(fe)
}

// readDirBatches calls fn with each entry of dir, read listReadBatch at a
// time. fn returning an error stops the read with that error.
func readDirBatches(dir *os.File, fn func(fs.DirEntry) error) error {
	for {
		batch, err := dir.ReadDir(listReadBatch)
		for _, entry := range batch {
			if ferr := fn(entry); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (m *fileManager) List(_ context.Context, p proto.FileListPayload) (proto.FileListResult, error) {
	real, rerr := validateTransferPath(p.Path)
	if rerr != nil {
		return proto.FileListResult{}, rerr
	}
	root, rel, rerr := openTransferRoot(real)
	if rerr != nil {
		return proto.FileListResult{}, rerr
	}
	defer root.Close()
	dir, _, err := openNonBlocking(root, rel, nil, true)
	if err != nil {
		return proto.FileListResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
	}
	defer dir.Close()
	if p.Limit > 0 {
		return listPage(dir, real, p)
	}
	var entries []fs.DirEntry
	cost := 0
	err = readDirBatches(dir, func(entry fs.DirEntry) error {
		name := entry.Name()
		if !p.ShowHidden && strings.HasPrefix(name, ".") {
			return nil
		}
		if cost += listEntryMinCost(name, filepath.Join(real, name)); cost > maxListWholeBytes {
			return listTooLarge()
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		var re *RPCError
		if errors.As(err, &re) {
			return proto.FileListResult{}, re
		}
		return proto.FileListResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
	}
	result := proto.FileListResult{Path: real, Entries: make([]proto.FileEntry, 0, len(entries))}
	for _, entry := range entries {
		result.Entries = append(result.Entries, listEntry(real, entry))
	}
	sort.Slice(result.Entries, func(i, j int) bool {
		a, b := result.Entries[i], result.Entries[j]
		if a.IsDir != b.IsDir {
			return a.IsDir // directories first
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return result, nil
}

// listPage answers a paged file.list: the entries whose names follow the
// cursor in byte order (a total order, unlike the case-folded order of a
// whole listing), at most p.Limit of them and no more than fit in the reply
// budget. Only that many entries are held while the directory is read. The
// cursor is the last name returned, base64-encoded because a name need not
// be UTF-8.
func listPage(dir *os.File, real string, p proto.FileListPayload) (proto.FileListResult, error) {
	limit := min(p.Limit, maxListPageEntries)
	var after string
	if p.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		if err != nil || len(b) == 0 {
			return proto.FileListResult{}, &RPCError{Code: "invalid_cursor", Message: "the list cursor is not one this agent issued"}
		}
		after = string(b)
	}
	// A max-heap of the smallest names seen so far.
	var page dirEntryHeap
	more := false
	err := readDirBatches(dir, func(entry fs.DirEntry) error {
		name := entry.Name()
		if (!p.ShowHidden && strings.HasPrefix(name, ".")) || (p.Cursor != "" && name <= after) {
			return nil
		}
		if page.Len() < limit {
			heap.Push(&page, entry)
			return nil
		}
		more = true
		if name < page[0].Name() {
			page[0] = entry
			heap.Fix(&page, 0)
		}
		return nil
	})
	if err != nil {
		return proto.FileListResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
	}
	sort.Slice(page, func(i, j int) bool { return page[i].Name() < page[j].Name() })
	result := proto.FileListResult{Path: real, Entries: make([]proto.FileEntry, 0, len(page))}
	cost := 0
	for i, entry := range page {
		if cost += listEntryCost(entry.Name(), filepath.Join(real, entry.Name())); cost > maxListReplyBytes && i > 0 {
			more = true
			break
		}
		result.Entries = append(result.Entries, listEntry(real, entry))
	}
	if more {
		last := page[len(result.Entries)-1].Name()
		result.More, result.Cursor = true, base64.RawURLEncoding.EncodeToString([]byte(last))
	}
	return result, nil
}

// dirEntryHeap is a container/heap of directory entries, largest name first.
type dirEntryHeap []fs.DirEntry

func (h dirEntryHeap) Len() int           { return len(h) }
func (h dirEntryHeap) Less(i, j int) bool { return h[i].Name() > h[j].Name() }
func (h dirEntryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *dirEntryHeap) Push(x any)        { *h = append(*h, x.(fs.DirEntry)) }
func (h *dirEntryHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// testHookBeforeTreeOpen, when set by a test, runs before file.tree opens each
// directory it walks (to swap one after it was listed).
var testHookBeforeTreeOpen func(abs string)

// Tree bounds for file.tree. The byte budget keeps the reply well inside
// proto.MaxEnvelopeSize however long the paths are; a tree that does not fit
// is reported as truncated and the controller lists it directory by directory.
const (
	maxTreeEntries    = 50_000
	maxTreeDepth      = 64
	maxTreeReplyBytes = 10 * 1024 * 1024
)

func (m *fileManager) Tree(ctx context.Context, p proto.FileTreePayload) (proto.FileTreeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	real, rerr := validateTransferPath(p.Path)
	if rerr != nil {
		return proto.FileTreeResult{}, rerr
	}
	root, rel, rerr := openTransferRoot(real)
	if rerr != nil {
		return proto.FileTreeResult{}, rerr
	}
	defer root.Close()
	maxEntries := maxTreeEntries
	if p.MaxEntries > 0 && p.MaxEntries < maxEntries {
		maxEntries = p.MaxEntries
	}
	maxDepth := maxTreeDepth
	if p.MaxDepth > 0 && p.MaxDepth < maxDepth {
		maxDepth = p.MaxDepth
	}

	type dirItem struct {
		rel, abs string
		depth    int
		info     os.FileInfo // its lstat when it was listed; nil for the top
	}
	result := proto.FileTreeResult{Path: real}
	truncated := func() (proto.FileTreeResult, error) {
		return proto.FileTreeResult{Path: real, Truncated: true}, nil
	}
	errTreeFull := errors.New("tree is over its entry limit")
	budget := maxTreeReplyBytes
	stack := []dirItem{{rel: rel, abs: real}}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return proto.FileTreeResult{}, canceledError(err)
		}
		item := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if testHookBeforeTreeOpen != nil {
			testHookBeforeTreeOpen(item.abs)
		}
		// Opened without blocking and checked to be the directory that was
		// listed: a subdirectory swapped for a FIFO, or for a link to
		// another directory, after it was listed is refused, not opened or
		// walked.
		dir, _, err := openNonBlocking(root, item.rel, item.info, true)
		if err != nil && item.info != nil {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// Removed since its parent was listed: nothing below it
				// to report.
				continue
			case errors.Is(err, fs.ErrPermission):
				// One unreadable subdirectory must not fail the whole
				// walk, nor be reported as empty (sync would take that
				// as "delete everything in it"). Truncated sends the
				// controller to per-directory listing, which reports it.
				return truncated()
			}
		}
		if err != nil {
			return proto.FileTreeResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
		}
		var entries []fs.DirEntry
		err = readDirBatches(dir, func(entry fs.DirEntry) error {
			if !p.ShowHidden && strings.HasPrefix(entry.Name(), ".") {
				return nil
			}
			if len(result.Entries)+len(entries) >= maxEntries {
				return errTreeFull
			}
			entries = append(entries, entry)
			return nil
		})
		_ = dir.Close()
		if errors.Is(err, errTreeFull) {
			return truncated()
		}
		if err != nil {
			return proto.FileTreeResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		var subdirs []dirItem
		for _, entry := range entries {
			name := entry.Name()
			abs := filepath.Join(item.abs, name)
			info, err := entry.Info() // lstat semantics: never follows a symlink
			if errors.Is(err, fs.ErrNotExist) {
				continue // removed since the directory was read
			}
			if err != nil {
				return proto.FileTreeResult{}, &RPCError{Code: "list_failed", Message: err.Error()}
			}
			budget -= listEntryCost(name, abs)
			if len(result.Entries) >= maxEntries || budget < 0 {
				return truncated()
			}
			result.Entries = append(result.Entries, fileEntryFromInfo(name, abs, info))
			if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				if item.depth+1 > maxDepth {
					return truncated()
				}
				// Descending must honour exactly what a file.list of this
				// directory would: pseudo filesystems stay off limits. The
				// walk is not failed for it (a tree of / meets /dev), and
				// the directory is not reported as empty either: Truncated
				// sends the controller to per-directory listing, where
				// file.list gives its usual answer for it.
				if checkBlockedTransferPath(abs) != nil {
					return truncated()
				}
				subdirs = append(subdirs, dirItem{rel: filepath.Join(item.rel, name), abs: abs, depth: item.depth + 1, info: info})
			}
		}
		// Push in reverse so directories are visited in name order.
		for i := len(subdirs) - 1; i >= 0; i-- {
			stack = append(stack, subdirs[i])
		}
	}
	if result.Entries == nil {
		result.Entries = []proto.FileEntry{}
	}
	return result, nil
}

func (m *fileManager) Stat(_ context.Context, p proto.FileStatPayload) (proto.FileStatResult, error) {
	real, rerr := validateTransferPath(p.Path)
	if rerr != nil {
		return proto.FileStatResult{}, rerr
	}
	root, rel, rerr := openTransferRoot(real)
	if rerr != nil {
		return proto.FileStatResult{}, rerr
	}
	defer root.Close()
	info, err := root.Lstat(rel)
	if err != nil {
		return proto.FileStatResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	entry := fileEntryFromInfo(info.Name(), real, info)
	entry.Version = fileVersion(info)
	return proto.FileStatResult{Entry: entry}, nil
}

func (m *fileManager) Read(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, error) {
	res, _, err := m.read(ctx, p, false)
	return res, err
}

// readPooled is Read with a recycled buffer: the caller must invoke release
// once the result's Data has been encoded (and never touch Data afterwards).
func (m *fileManager) readPooled(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, func(), error) {
	return m.read(ctx, p, true)
}

func noRelease() {}

// pooledFileReader is implemented by the default file manager: its reads reuse
// chunk buffers, which must be handed back once the reply has been encoded.
type pooledFileReader interface {
	readPooled(context.Context, proto.FileReadPayload) (proto.FileReadResult, func(), error)
}

// handleFileReadContext serves file.read, recycling the chunk buffer after the
// reply is on the wire. Other FileManager implementations are served unchanged.
func handleFileReadContext(ctx context.Context, encode func(proto.Envelope) error, request proto.Envelope, fm FileManager) {
	pr, ok := fm.(pooledFileReader)
	if !ok {
		handleFileRPCContext(ctx, encode, request, fm.Read)
		return
	}
	release := noRelease
	handleFileRPCContext(ctx, encode, request, func(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, error) {
		res, rel, err := pr.readPooled(ctx, p)
		release = rel
		return res, err
	})
	// handleFileRPC encodes synchronously, so nothing references the buffer now.
	release()
}

func (m *fileManager) read(_ context.Context, p proto.FileReadPayload, pooled bool) (proto.FileReadResult, func(), error) {
	real, rerr := validateTransferPath(p.Path)
	if rerr != nil {
		return proto.FileReadResult{}, noRelease, rerr
	}
	if p.Offset < 0 {
		return proto.FileReadResult{}, noRelease, &RPCError{Code: "invalid_offset", Message: "offset must be non-negative"}
	}
	length := p.Length
	if length <= 0 || length > proto.MaxRawChunkBytes {
		length = proto.MaxRawChunkBytes
	}
	root, rel, rerr := openTransferRoot(real)
	if rerr != nil {
		return proto.FileReadResult{}, noRelease, rerr
	}
	defer root.Close()
	var entry *proto.FileEntry
	var statInfo os.FileInfo
	if p.Stat {
		info, err := root.Lstat(rel)
		if err != nil {
			return proto.FileReadResult{}, noRelease, &RPCError{Code: "stat_failed", Message: err.Error()}
		}
		statInfo = info
		fe := fileEntryFromInfo(info.Name(), real, info)
		fe.Version = fileVersion(info)
		entry = &fe
		if !info.Mode().IsRegular() {
			// Report what the path is and let the controller refuse it; there
			// are no bytes to return for a directory or special file.
			return proto.FileReadResult{Offset: p.Offset, EOF: true, Entry: entry}, noRelease, nil
		}
	}
	var named os.FileInfo
	if entry != nil {
		named = statInfo
	}
	file, info, err := openNonBlocking(root, rel, named, false)
	if err != nil {
		return proto.FileReadResult{}, noRelease, openRPCError(err, "open_failed")
	}
	defer file.Close()
	if p.Offset >= info.Size() {
		return proto.FileReadResult{Offset: p.Offset, Length: 0, EOF: true, Entry: entry}, noRelease, nil
	}
	// Overflow-safe clamp (p.Offset < info.Size() here, so the subtraction is
	// non-negative and p.Offset+length can't be relied upon — it may overflow).
	if length > info.Size()-p.Offset {
		length = info.Size() - p.Offset
	}
	var buf []byte
	release := noRelease
	if pooled && length <= transferBufSize {
		bufp := transferBufPool.Get().(*[]byte)
		buf = (*bufp)[:length]
		release = func() { transferBufPool.Put(bufp) }
	} else {
		buf = make([]byte, length)
	}
	n, err := file.ReadAt(buf, p.Offset)
	if err != nil && err != io.EOF {
		release()
		return proto.FileReadResult{}, noRelease, &RPCError{Code: "read_failed", Message: err.Error()}
	}
	buf = buf[:n]
	sum := sha256.Sum256(buf)
	return proto.FileReadResult{
		Offset: p.Offset,
		Length: int64(n),
		Data:   buf,
		SHA256: hex.EncodeToString(sum[:]),
		EOF:    p.Offset+int64(n) >= info.Size(),
		Entry:  entry,
	}, release, nil
}

// targetIsDirectory refuses to write a file over an existing directory. It runs
// before any temp file is created, so a mistaken destination costs one round
// trip and leaves nothing behind (the controller then retries inside the
// directory, like cp/scp).
func targetIsDirectory(root *os.Root, rel string) *RPCError {
	if info, err := root.Lstat(rel); err == nil && info.IsDir() {
		return &RPCError{Code: "target_is_directory", Message: "destination is an existing directory"}
	}
	return nil
}

// openUploadSidecar opens the temp file an upload is assembled in.
//
// Its name, <dest>.fleet-<transfer id>.part, is predictable — the id is derived
// from the destination and the source's size and mtime — so that an upload can
// resume after an agent restart. In a directory other local users can write to
// (/tmp, shared upload directories) anyone could pre-create a file of that
// name, or a hard link to one, and then own the installed file or change its
// bytes after a resume probe checked them. So an existing file is resumed only
// when the open descriptor proves it is ours alone (privateFile). Anything
// else is left untouched and the upload starts in a new temp file created
// exclusively under an unpredictable name.
func openUploadSidecar(root *os.Root, finalRel, tempRel string) (*os.File, string, os.FileInfo, *RPCError) {
	f, err := root.OpenFile(tempRel, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
	if err == nil {
		return statSidecar(f, tempRel)
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, "", nil, &RPCError{Code: "open_failed", Message: err.Error()}
	}
	if f, info, ok := openPrivate(root, tempRel, os.O_RDWR); ok {
		return f, tempRel, info, nil
	}
	id, err := randomTempID()
	if err != nil {
		return nil, "", nil, &RPCError{Code: "internal_error", Message: err.Error()}
	}
	fresh := uploadTempRel(finalRel, id)
	if filepath.Dir(fresh) != filepath.Dir(finalRel) {
		return nil, "", nil, invalidTransferID()
	}
	f, err = root.OpenFile(fresh, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
	if err != nil {
		return nil, "", nil, &RPCError{Code: "open_failed", Message: err.Error()}
	}
	return statSidecar(f, fresh)
}

// openPrivate opens the temp file rel when it is provably the agent's alone
// (privateFile).
func openPrivate(root *os.Root, rel string, flag int) (*os.File, os.FileInfo, bool) {
	named, err := root.Lstat(rel)
	if err != nil || !privateToAgent(named) {
		return nil, nil, false
	}
	f, err := root.OpenFile(rel, flag|oNoFollow|oNonBlock, 0)
	if err != nil {
		return nil, nil, false
	}
	// Decide on what was opened, not on the name looked up before.
	if info, err := f.Stat(); err == nil && privateFile(f, info) && sameInode(root, named, info) {
		return f, info, true
	}
	_ = f.Close()
	return nil, nil, false
}

func statSidecar(f *os.File, rel string) (*os.File, string, os.FileInfo, *RPCError) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		if err == nil {
			err = fmt.Errorf("upload sidecar is not a regular file")
		}
		return nil, "", nil, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	return f, rel, info, nil
}

// removeIfSame removes rel only while it still names the file described by
// info, so cleaning up after a failure can never delete a file another local
// user put in its place.
func removeIfSame(root *os.Root, rel string, info os.FileInfo) {
	if cur, err := root.Lstat(rel); err == nil && sameInode(root, cur, info) {
		_ = root.Remove(rel)
	}
}

// installTemp renames a finished temp file over the destination. info is the
// fstat of the temp file taken while it was still open. The name must still
// refer to that very file — in a directory other users can write to, the name
// could have been swapped for theirs — and after the rename the destination
// must be it; otherwise nothing of theirs is left installed and the upload
// fails.
func installTemp(root *os.Root, tempRel, finalRel string, info os.FileInfo) *RPCError {
	cur, err := root.Lstat(tempRel)
	if err != nil || !sameInode(root, cur, info) {
		return &RPCError{Code: "temp_replaced", Message: "upload temp file was replaced before it could be installed"}
	}
	if err := root.Rename(tempRel, finalRel); err != nil {
		removeIfSame(root, tempRel, info)
		return &RPCError{Code: "rename_failed", Message: err.Error(), cause: err}
	}
	if got, err := root.Lstat(finalRel); err != nil || !sameInode(root, got, info) {
		if err == nil {
			_ = root.Remove(finalRel)
		}
		return &RPCError{Code: "temp_replaced", Message: "upload temp file was replaced while it was being installed"}
	}
	// The data was synced before the rename; sync the directory too, so a
	// crash right after a reported success cannot bring the old file (or no
	// file) back, as file.edit already guarantees.
	syncInstalledDir(root, finalRel)
	return nil
}

// syncInstalledDir flushes the directory entry an install renamed. A variable
// so a test can see it run.
var syncInstalledDir = syncParentDir

// uploadMode is the mode an upload or put installs its file with. Mode 0 is
// "not given" (0644) unless the controller says it was given (ModeSet): a
// source file with permissions 0000 must not arrive readable by everyone.
func uploadMode(mode uint32, set bool) uint32 {
	if mode == 0 && !set {
		return 0o644
	}
	return mode
}

func (m *fileManager) OpenWrite(_ context.Context, p proto.FileOpenWritePayload) (proto.FileOpenWriteResult, error) {
	if !validTransferID(p.TransferID) {
		return proto.FileOpenWriteResult{}, invalidTransferID()
	}
	if p.TotalSize < 0 {
		return proto.FileOpenWriteResult{}, &RPCError{Code: "invalid_size", Message: "total size must be non-negative"}
	}
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileOpenWriteResult{}, rerr
	}

	// Reserve the transfer id under mu, then do every filesystem step without
	// it: holding mu across the I/O (and across the wait for an upload's own
	// lock below) stalled every other transfer on the agent.
	m.mu.Lock()
	if _, busy := m.opening[p.TransferID]; busy {
		m.mu.Unlock()
		return proto.FileOpenWriteResult{}, transferBusy()
	}
	existing := m.active[p.TransferID]
	if existing != nil {
		if existing.finalizing {
			m.mu.Unlock()
			return proto.FileOpenWriteResult{}, transferBusy()
		}
		if existing.finalPath != real || existing.totalSize != p.TotalSize {
			m.mu.Unlock()
			return proto.FileOpenWriteResult{}, &RPCError{Code: "transfer_conflict", Message: "transfer_id is already bound to a different destination or size"}
		}
	}
	if m.opening == nil {
		m.opening = make(map[string]struct{})
	}
	m.opening[p.TransferID] = struct{}{}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.opening, p.TransferID)
		m.mu.Unlock()
	}()
	if testHookOpenWriteIO != nil {
		testHookOpenWriteIO(p.TransferID)
	}

	if existing != nil {
		if info, ok := existing.intact(); ok {
			existing.touch(m.clock())
			return proto.FileOpenWriteResult{TempPath: existing.tempPath, ResumeOffset: info.Size(), Chunks: existing.sortedRecords(maxReportedChunks)}, nil
		}
		// The temp file was unlinked, replaced or linked elsewhere since the
		// last attempt; it could never be installed. Forget it (without
		// touching whatever now has its name) and start afresh.
		existing.mu.Lock()
		if !existing.done {
			existing.done = true
			_ = existing.f.Close()
			_ = existing.root.Close()
		}
		existing.mu.Unlock()
		m.mu.Lock()
		if m.active[p.TransferID] == existing {
			delete(m.active, p.TransferID)
		}
		m.mu.Unlock()
	}

	root, finalRel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileOpenWriteResult{}, rerr
	}
	tempRel := uploadTempRel(finalRel, p.TransferID)
	if filepath.Dir(tempRel) != filepath.Dir(finalRel) || !validTransferID(p.TransferID) {
		_ = root.Close()
		return proto.FileOpenWriteResult{}, invalidTransferID()
	}
	if rerr := targetIsDirectory(root, finalRel); rerr != nil {
		_ = root.Close()
		return proto.FileOpenWriteResult{}, rerr
	}
	if err := checkBlockedTransferPath(filepath.Join(root.Name(), tempRel)); err != nil {
		_ = root.Close()
		return proto.FileOpenWriteResult{}, err
	}
	maybeReapStalePartsRoot(root, filepath.Dir(finalRel), filepath.Base(tempRel), time.Now())
	f, tempRel, info, rerr := openUploadSidecar(root, finalRel, tempRel)
	if rerr != nil {
		_ = root.Close()
		return proto.FileOpenWriteResult{}, rerr
	}
	temp := filepath.Join(root.Name(), tempRel)
	au := &activeUpload{
		f: f, root: root, tempPath: temp, finalPath: real, rawPath: p.Path,
		tempRel: tempRel, finalRel: finalRel,
		totalSize: p.TotalSize, mode: uploadMode(p.Mode, p.ModeSet),
	}
	au.touch(m.clock())
	// No other open_write of this id can have registered one meanwhile (it
	// answered transfer_busy), and finalize, abort and the sweep only ever
	// remove entries.
	m.mu.Lock()
	m.active[p.TransferID] = au
	m.scheduleSweepLocked()
	m.mu.Unlock()
	return proto.FileOpenWriteResult{TempPath: temp, ResumeOffset: info.Size()}, nil
}

func (m *fileManager) Write(_ context.Context, p proto.FileWritePayload) (proto.FileWriteResult, error) {
	if !validTransferID(p.TransferID) {
		return proto.FileWriteResult{}, invalidTransferID()
	}
	if len(p.Data) > proto.MaxRawChunkBytes {
		return proto.FileWriteResult{}, &RPCError{
			Code:    "chunk_too_large",
			Message: fmt.Sprintf("chunk of %d bytes exceeds max %d", len(p.Data), proto.MaxRawChunkBytes),
		}
	}
	if p.Offset < 0 {
		return proto.FileWriteResult{}, &RPCError{Code: "invalid_offset", Message: "offset must be non-negative"}
	}
	m.mu.Lock()
	au, ok := m.active[p.TransferID]
	m.mu.Unlock()
	if !ok {
		return proto.FileWriteResult{}, &RPCError{Code: "unknown_transfer", Message: "no open upload for transfer id; call file.open_write first"}
	}
	// The path only binds this write to the upload the transfer id was opened
	// for; the bytes go to the already-open temp descriptor. The same string
	// open_write validated needs no second symlink walk per chunk.
	if p.Path != au.rawPath {
		real, rerr := validateTransferEntryPath(p.Path)
		if rerr != nil {
			return proto.FileWriteResult{}, rerr
		}
		if real != au.finalPath {
			return proto.FileWriteResult{}, &RPCError{Code: "transfer_conflict", Message: "transfer path does not match open upload"}
		}
	}
	// Bound the write to the size declared at open_write. Without this a client
	// could write at an arbitrary offset (e.g. 1 PiB) and allocate an enormous
	// sparse file; with TotalSize=0 it also blocks any non-empty write.
	//
	// Overflow-safe: a hostile Offset near MaxInt64 makes Offset+len wrap negative,
	// which would slip past a naive `Offset+len > totalSize` check. len(p.Data) is
	// already bounded by MaxRawChunkBytes above and Offset>=0 was checked, so
	// totalSize-len can't underflow; compare Offset against (totalSize - len)
	// instead of forming the sum. Equivalent to Offset+len > totalSize when no
	// overflow.
	dataLen := int64(len(p.Data))
	if dataLen < 0 || p.Offset > au.totalSize-dataLen {
		return proto.FileWriteResult{}, &RPCError{Code: "offset_out_of_range", Message: "write extends beyond the declared file size"}
	}
	var sum [sha256.Size]byte
	verified := false
	if p.SHA256 != "" {
		sum = sha256.Sum256(p.Data)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			return proto.FileWriteResult{}, &RPCError{Code: "checksum_mismatch", Message: "chunk checksum mismatch"}
		}
		verified = true
	}
	// RLock lets parallel writers run concurrently (their ranges are disjoint)
	// while excluding Finalize, which closes the file under a full Lock.
	au.mu.RLock()
	defer au.mu.RUnlock()
	if au.done {
		return proto.FileWriteResult{}, &RPCError{Code: "upload_finalized", Message: "upload has already been finalized"}
	}
	au.touch(m.clock())
	au.lockRange(p.Offset, dataLen)
	defer au.unlockRange(p.Offset, dataLen)
	// Forget the old checksum of these bytes before changing them, so a
	// concurrent reader of the records can never see a stale claim.
	au.forget(p.Offset, dataLen)
	n, err := au.f.WriteAt(p.Data, p.Offset)
	if err != nil {
		return proto.FileWriteResult{}, &RPCError{Code: "write_failed", Message: err.Error()}
	}
	if testHookAfterWriteAt != nil {
		testHookAfterWriteAt(p.Offset)
	}
	if verified && dataLen > 0 {
		au.record(p.Offset, dataLen, sum)
	}
	return proto.FileWriteResult{Offset: p.Offset, BytesWritten: int64(n)}, nil
}

// discardUpload closes and removes an upload's temp file. Called with au.mu
// held for writing and the upload already removed from the active map.
func discardUpload(au *activeUpload) {
	au.done = true
	if info, err := au.f.Stat(); err == nil {
		removeIfSame(au.root, au.tempRel, info)
	}
	_ = au.f.Close()
}

func (m *fileManager) Finalize(_ context.Context, p proto.FileFinalizePayload) (proto.FileFinalizeResult, error) {
	if !validTransferID(p.TransferID) {
		return proto.FileFinalizeResult{}, invalidTransferID()
	}
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	if !p.Abort && p.ChunkDigest == "" && p.WholeSHA256 == "" {
		// Chunks may be written without a checksum, so without one of these
		// nothing would vouch for a single byte of the file. Refused before
		// the upload is claimed: a retry with a digest can still install it.
		return proto.FileFinalizeResult{}, &RPCError{Code: "checksum_required", Message: "finalize needs whole_sha256 or chunk_digest"}
	}
	m.mu.Lock()
	if _, busy := m.opening[p.TransferID]; busy {
		m.mu.Unlock()
		return proto.FileFinalizeResult{}, transferBusy()
	}
	au, ok := m.active[p.TransferID]
	if !ok {
		m.mu.Unlock()
		if p.Abort {
			return m.abortInactive(real, p.TransferID)
		}
		return proto.FileFinalizeResult{}, &RPCError{Code: "unknown_transfer", Message: "no open upload for transfer id"}
	}
	if real != au.finalPath || (!p.Abort && p.TotalSize != au.totalSize) {
		m.mu.Unlock()
		return proto.FileFinalizeResult{}, &RPCError{Code: "transfer_conflict", Message: "finalize path or size does not match open upload"}
	}
	if au.finalizing {
		m.mu.Unlock()
		return proto.FileFinalizeResult{}, transferBusy()
	}
	// Stay registered (as finalizing) until the temp file has been renamed or
	// removed. Dropping the entry first let an open_write for the same
	// transfer — a controller retrying after losing the finalize reply —
	// reopen the temp file just before this finalize renamed it away, and
	// that second upload then failed to install.
	au.finalizing = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.active[p.TransferID] == au {
			delete(m.active, p.TransferID)
		}
		m.mu.Unlock()
	}()
	defer au.root.Close()

	au.mu.Lock()
	defer au.mu.Unlock()
	if p.Abort {
		discardUpload(au)
		return proto.FileFinalizeResult{Path: au.finalPath}, nil
	}
	// Block any straggler write that already grabbed this au before we deleted
	// it from the map: once finalize owns the lock, the file is being closed.
	// Every failure below is terminal for this transfer, so the temp file is
	// removed rather than left beside the destination.
	fail := func(code, message string) (proto.FileFinalizeResult, error) {
		discardUpload(au)
		return proto.FileFinalizeResult{}, &RPCError{Code: code, Message: message}
	}
	au.done = true

	if err := au.f.Sync(); err != nil {
		return fail("sync_failed", err.Error())
	}
	info, err := au.f.Stat()
	if err != nil {
		return fail("stat_failed", err.Error())
	}
	if info.Size() != p.TotalSize {
		return fail("size_mismatch", fmt.Sprintf("expected %d bytes, assembled %d", p.TotalSize, info.Size()))
	}

	sum := p.WholeSHA256
	var chunkDigest string
	switch {
	case p.ChunkDigest != "":
		// Every byte was checked against its chunk checksum when it was
		// written (or hashed from disk for a resume probe), and records never
		// overlap. If the ordered records tile the file and their digest is
		// the controller's, the assembled file is exactly the bytes the
		// controller hashed — without reading it back.
		got, err := proto.ChunkListDigest(p.TotalSize, au.sortedRecords(-1))
		if err != nil {
			return fail("chunk_digest_mismatch", "assembled file is not fully covered by verified chunks: "+err.Error())
		}
		if got != p.ChunkDigest {
			return fail("chunk_digest_mismatch", "assembled chunk checksums do not match source")
		}
		chunkDigest = got
	case p.WholeSHA256 != "":
		h := sha256.New()
		bufp := ioBufPool.Get().(*[]byte)
		_, err := io.CopyBuffer(h, io.NewSectionReader(au.f, 0, info.Size()), *bufp)
		ioBufPool.Put(bufp)
		if err != nil {
			return fail("read_failed", err.Error())
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != p.WholeSHA256 {
			return fail("whole_checksum_mismatch", "assembled file checksum does not match source")
		}
	}

	// Whatever vouched for the bytes above, the file must still be ours
	// alone when it is installed: owned by the agent and with no second name
	// through which another local user could reach it (a hard link made while
	// the upload was in progress).
	if !exclusiveFile(au.f, info) {
		return fail("temp_not_private", "upload temp file is no longer private to the agent (owner or link count changed)")
	}

	mode := au.mode
	if p.Mode != 0 || p.ModeSet {
		mode = p.Mode
	}
	_ = au.f.Chmod(os.FileMode(mode)) // best effort; some filesystems disallow
	if err := au.f.Close(); err != nil {
		removeIfSame(au.root, au.tempRel, info)
		return proto.FileFinalizeResult{}, &RPCError{Code: "close_failed", Message: err.Error()}
	}
	if rerr := installTemp(au.root, au.tempRel, au.finalRel, info); rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	return proto.FileFinalizeResult{Path: au.finalPath, Size: info.Size(), SHA256: sum, ChunkDigest: chunkDigest}, nil
}

// abortInactive removes the temp file of an upload this process has no open
// state for (for example after an agent restart).
func (m *fileManager) abortInactive(real, transferID string) (proto.FileFinalizeResult, error) {
	root, finalRel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	defer root.Close()
	tempRel := uploadTempRel(finalRel, transferID)
	if filepath.Dir(tempRel) != filepath.Dir(finalRel) {
		return proto.FileFinalizeResult{}, invalidTransferID()
	}
	// Only ever remove a file that is provably the agent's own: the name is
	// predictable, and a controller must not be able to delete another local
	// user's file through it.
	if f, info, ok := openPrivate(root, tempRel, os.O_RDONLY); ok {
		_ = f.Close()
		removeIfSame(root, tempRel, info)
	}
	return proto.FileFinalizeResult{Path: real}, nil
}

func (m *fileManager) Probe(_ context.Context, p proto.FileProbePayload) (proto.FileProbeResult, error) {
	if p.TransferID != "" && !validTransferID(p.TransferID) {
		return proto.FileProbeResult{}, invalidTransferID()
	}
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileProbeResult{}, rerr
	}
	root, rel, rerr := openTransferRoot(real)
	if rerr != nil {
		return proto.FileProbeResult{}, rerr
	}
	defer root.Close()
	var au *activeUpload
	if p.TransferID != "" {
		tempRel := uploadTempRel(rel, p.TransferID)
		if filepath.Dir(tempRel) != filepath.Dir(rel) {
			return proto.FileProbeResult{}, invalidTransferID()
		}
		m.mu.Lock()
		if candidate, ok := m.active[p.TransferID]; ok && candidate.finalPath == real {
			au = candidate
		}
		m.mu.Unlock()
		if au == nil {
			// Without an open upload there is nothing to resume into; only
			// report whether a temp file exists.
			if info, err := root.Lstat(tempRel); err == nil && info.Mode().IsRegular() {
				return proto.FileProbeResult{Exists: true, CurrentSize: info.Size()}, nil
			} else if err != nil && !os.IsNotExist(err) {
				return proto.FileProbeResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
			}
			return proto.FileProbeResult{Exists: false}, nil
		}
	}

	var file io.ReaderAt
	var info os.FileInfo
	if au != nil {
		// Hash the upload's own descriptor — never whatever its name refers
		// to now, which another local user may have swapped — and hold off
		// writers so each digest recorded describes bytes no concurrent write
		// is changing. Probes run for a resume, before those ranges are
		// rewritten.
		au.mu.Lock()
		defer au.mu.Unlock()
		if au.done {
			return proto.FileProbeResult{}, &RPCError{Code: "upload_finalized", Message: "upload has already been finalized"}
		}
		au.touch(m.clock())
		st, err := au.f.Stat()
		if err != nil {
			return proto.FileProbeResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
		}
		file, info = au.f, st
	} else {
		// A stat, which follows a final link inside the root as the open
		// always did; the open below must find the very file it describes.
		st, err := root.Stat(rel)
		if err != nil {
			if os.IsNotExist(err) {
				return proto.FileProbeResult{Exists: false}, nil
			}
			return proto.FileProbeResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
		}
		info = st
	}
	result := proto.FileProbeResult{Exists: true, CurrentSize: info.Size()}
	if len(p.Ranges) == 0 {
		return result, nil
	}
	const maxProbeRanges = 65536
	ranges := p.Ranges
	if len(ranges) > maxProbeRanges {
		ranges = ranges[:maxProbeRanges]
	}
	if file == nil {
		opened, st, err := openNonBlocking(root, rel, info, false)
		if err != nil {
			return proto.FileProbeResult{}, openRPCError(err, "open_failed")
		}
		defer opened.Close()
		file, info = opened, st
	}

	sums := make([]string, len(ranges))
	var todo []int
	for i, r := range ranges {
		if r.Length <= 0 || r.Length > proto.MaxRawChunkBytes || r.Offset < 0 || r.Length > info.Size() || r.Offset > info.Size()-r.Length {
			continue
		}
		if au != nil {
			// A range this process verified needs no second read: the
			// record is dropped before any write to those bytes.
			if sum, ok := au.lookup(r.Offset, r.Length); ok {
				sums[i] = sum
				continue
			}
		}
		todo = append(todo, i)
	}
	// Hash the rest from disk, spread across cores.
	var wg sync.WaitGroup
	next := make(chan int)
	for range hashWorkers(len(todo)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				r := ranges[i]
				sum, err := hashRange(file, r.Offset, r.Length)
				if err != nil {
					continue
				}
				sums[i] = hex.EncodeToString(sum[:])
				if au != nil {
					au.record(r.Offset, r.Length, sum)
				}
			}
		}()
	}
	for _, i := range todo {
		next <- i
	}
	close(next)
	wg.Wait()
	for i, r := range ranges {
		if sums[i] == "" {
			continue
		}
		result.RangeChecksums = append(result.RangeChecksums, proto.FileRangeChecksum{
			Offset: r.Offset, Length: r.Length, SHA256: sums[i],
		})
	}
	return result, nil
}

// Put writes a whole small file in one round trip: private temp file beside the
// destination, checksum verified, fsync, atomic rename — exactly what
// open_write/write/finalize guarantee for larger files.
func (m *fileManager) Put(_ context.Context, p proto.FilePutPayload) (proto.FileFinalizeResult, error) {
	if len(p.Data) > proto.MaxRawChunkBytes {
		return proto.FileFinalizeResult{}, &RPCError{
			Code:    "chunk_too_large",
			Message: fmt.Sprintf("file of %d bytes exceeds max %d for file.put", len(p.Data), proto.MaxRawChunkBytes),
		}
	}
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	sum := sha256.Sum256(p.Data)
	digest := hex.EncodeToString(sum[:])
	if p.SHA256 == "" || p.SHA256 != digest {
		return proto.FileFinalizeResult{}, &RPCError{Code: "checksum_mismatch", Message: "file checksum mismatch"}
	}
	root, finalRel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	defer root.Close()
	size, err := writeAtomically(root, finalRel, os.FileMode(uploadMode(p.Mode, p.ModeSet)), func(f *os.File) (int64, error) {
		n, err := f.Write(p.Data)
		return int64(n), err
	})
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	return proto.FileFinalizeResult{Path: real, Size: size, SHA256: digest}, nil
}

// writeAtomically creates a fresh, private temp file next to finalRel, fills it
// with fill, syncs it, applies mode and renames it over finalRel. A planted
// symlink at the destination is replaced, never followed. On any failure the
// temp file is removed.
func writeAtomically(root *os.Root, finalRel string, mode os.FileMode, fill func(*os.File) (int64, error)) (int64, *RPCError) {
	if rerr := targetIsDirectory(root, finalRel); rerr != nil {
		return 0, rerr
	}
	id, err := randomTempID()
	if err != nil {
		return 0, &RPCError{Code: "internal_error", Message: err.Error()}
	}
	tempRel := uploadTempRel(finalRel, id)
	if filepath.Dir(tempRel) != filepath.Dir(finalRel) {
		return 0, invalidTransferID()
	}
	if rerr := checkBlockedTransferPath(filepath.Join(root.Name(), tempRel)); rerr != nil {
		return 0, rerr
	}
	maybeReapStalePartsRoot(root, filepath.Dir(finalRel), filepath.Base(tempRel), time.Now())
	f, err := root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
	if err != nil {
		return 0, &RPCError{Code: "open_failed", Message: err.Error()}
	}
	created, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	cleanup := func(rerr *RPCError) (int64, *RPCError) {
		_ = f.Close()
		removeIfSame(root, tempRel, created)
		return 0, rerr
	}
	n, err := fill(f)
	if err != nil {
		if e, ok := err.(*RPCError); ok {
			return cleanup(e)
		}
		return cleanup(&RPCError{Code: "write_failed", Message: err.Error()})
	}
	if err := f.Sync(); err != nil {
		return cleanup(&RPCError{Code: "sync_failed", Message: err.Error()})
	}
	_ = f.Chmod(mode) // best effort; some filesystems disallow
	info, err := f.Stat()
	if err != nil {
		return cleanup(&RPCError{Code: "stat_failed", Message: err.Error()})
	}
	if !exclusiveFile(f, info) {
		return cleanup(&RPCError{Code: "temp_not_private", Message: "temp file is no longer private to the agent (owner or link count changed)"})
	}
	if err := f.Close(); err != nil {
		removeIfSame(root, tempRel, info)
		return 0, &RPCError{Code: "close_failed", Message: err.Error()}
	}
	if rerr := installTemp(root, tempRel, finalRel, info); rerr != nil {
		return 0, rerr
	}
	return n, nil
}

// Copy duplicates a regular file on this host without the bytes leaving it.
// The source is resolved like a read (symlinks followed, sandbox enforced); the
// destination is written like an upload.
func (m *fileManager) Copy(ctx context.Context, p proto.FileCopyPayload) (proto.FileFinalizeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	src, rerr := validateTransferPath(p.From)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	dst, rerr := validateTransferEntryPath(p.To)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	srcRoot, srcRel, rerr := openTransferRoot(src)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	defer srcRoot.Close()
	in, srcInfo, err := openNonBlocking(srcRoot, srcRel, nil, false)
	if err != nil {
		if errors.Is(err, errNotRegular) {
			return proto.FileFinalizeResult{}, &RPCError{Code: "not_regular", Message: "copy source is not a regular file"}
		}
		return proto.FileFinalizeResult{}, &RPCError{Code: "open_failed", Message: err.Error()}
	}
	defer in.Close()
	dstRoot, dstRel, rerr := openTransferParent(dst)
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	defer dstRoot.Close()
	if info, err := dstRoot.Stat(dstRel); err == nil && os.SameFile(info, srcInfo) {
		return proto.FileFinalizeResult{}, &RPCError{Code: "same_file", Message: "source and destination are the same file"}
	}
	mode := os.FileMode(p.Mode)
	if mode == 0 {
		mode = srcInfo.Mode().Perm()
	}
	want := srcInfo.Size()
	h := sha256.New()
	size, rerr := writeAtomically(dstRoot, dstRel, mode, func(f *os.File) (int64, error) {
		// Copy exactly the size seen at open: a file that shrinks underneath
		// us is an error, one that grows is copied as it was.
		n, err := copySparse(ctx, f, in, want, h)
		if err == nil && n != want {
			err = sourceShrank(n, want)
		}
		if err == nil {
			// A hole read back as zeros once the file shrank: the size
			// tells.
			if st, serr := in.Stat(); serr == nil && st.Size() < want {
				err = sourceShrank(st.Size(), want)
			}
		}
		return n, err
	})
	if rerr != nil {
		return proto.FileFinalizeResult{}, rerr
	}
	return proto.FileFinalizeResult{Path: dst, Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func sourceShrank(n, want int64) *RPCError {
	return &RPCError{Code: "source_changed", Message: fmt.Sprintf("source shrank during copy: copied %d of %d bytes", n, want)}
}

func canceledError(err error) *RPCError {
	return &RPCError{Code: "canceled", Message: err.Error()}
}

// seekData and seekHole are the lseek whence values (SEEK_DATA, SEEK_HOLE)
// that find a file's data and holes, on the platforms that have them; 0
// elsewhere. The numbers differ between Linux/FreeBSD and Darwin.
var seekData, seekHole = func() (int, int) {
	switch runtime.GOOS {
	case "linux", "android", "freebsd":
		return 3, 4
	case "darwin", "ios":
		return 4, 3
	}
	return 0, 0
}()

// zeroBlock is what a hole reads as, hashed in its place.
var zeroBlock [64 << 10]byte

// copySparse copies the first size bytes of src to the same offsets of dst
// and hashes them into h. Where the platform can find holes, a hole of src is
// skipped instead of written, so a sparse file stays sparse (and does not
// fill the disk); it is still hashed as the zeros it reads as. Without hole
// support, or once a seek fails, the rest is copied byte for byte. It
// returns how many bytes it covered, fewer than size when src turned out
// shorter, and stops with a canceled error once ctx is done.
func copySparse(ctx context.Context, dst, src *os.File, size int64, h io.Writer) (int64, error) {
	bufp := ioBufPool.Get().(*[]byte)
	defer ioBufPool.Put(bufp)
	sparse := seekData != 0
	var off int64
	for off < size {
		end := size
		if sparse {
			data, err := src.Seek(off, seekData)
			if errors.Is(err, syscall.ENXIO) {
				data = size // nothing but a hole is left
			} else if err != nil || data < off {
				sparse, data = false, off
			}
			data = min(data, size)
			if err := hashZeros(ctx, h, data-off); err != nil {
				return off, err
			}
			off = data
			if off >= size {
				break
			}
			if sparse {
				if hole, err := src.Seek(off, seekHole); err == nil && hole > off {
					end = min(hole, size)
				} else {
					sparse = false
				}
			}
		}
		n, err := copyRange(ctx, dst, src, off, end-off, h, *bufp)
		off += n
		if err != nil || off < end {
			return off, err // off < end: the source is shorter than it was
		}
	}
	// A trailing hole was never written; the size still has to be right.
	if err := dst.Truncate(size); err != nil {
		return off, err
	}
	return off, nil
}

// copyRange copies n bytes at off from src to the same offset of dst, hashing
// them into h. It returns fewer than n bytes, and no error, at the end of src.
func copyRange(ctx context.Context, dst *os.File, src io.ReaderAt, off, n int64, h io.Writer, buf []byte) (int64, error) {
	r := io.NewSectionReader(src, off, n)
	w := io.MultiWriter(io.NewOffsetWriter(dst, off), h)
	var done int64
	for done < n {
		if err := ctx.Err(); err != nil {
			return done, canceledError(err)
		}
		k, err := io.ReadFull(r, buf[:min(int64(len(buf)), n-done)])
		if k > 0 {
			if _, werr := w.Write(buf[:k]); werr != nil {
				return done, werr
			}
			done += int64(k)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return done, nil
		}
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// hashZeros writes n zero bytes to h.
func hashZeros(ctx context.Context, h io.Writer, n int64) error {
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return canceledError(err)
		}
		k := min(n, int64(len(zeroBlock)))
		_, _ = h.Write(zeroBlock[:k])
		n -= k
	}
	return nil
}

func (m *fileManager) Mkdir(_ context.Context, p proto.FileMkdirPayload) (proto.FileOpResult, error) {
	real, rerr := validateWriteTarget(p.Path)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	mode := p.Mode
	if mode == 0 {
		mode = 0o755
	}
	// Re-validate the final component right before MkdirAll. validateWriteTarget
	// resolved the parent's symlinks, but MkdirAll follows a symlink planted AT
	// `real` (or swapped in after that check) and would create/return a directory
	// outside the sandbox. recheckFinalComponent refuses a final symlink that
	// escapes the allowed roots, shrinking the TOCTOU window MkdirAll can't close
	// itself (it has no O_NOFOLLOW equivalent).
	if rerr := recheckFinalComponent(real); rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	root, rel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	defer root.Close()
	if err := root.MkdirAll(rel, os.FileMode(mode)); err != nil {
		// An existing symlink to a directory elsewhere (already vetted by
		// recheckFinalComponent) means there is nothing to create; the root
		// opened at the parent just cannot follow it there.
		if info, lerr := root.Lstat(rel); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			if st, serr := os.Stat(real); serr == nil && st.IsDir() {
				return proto.FileOpResult{Path: real}, nil
			}
		}
		return proto.FileOpResult{}, &RPCError{Code: "mkdir_failed", Message: err.Error()}
	}
	return proto.FileOpResult{Path: real}, nil
}

func (m *fileManager) Delete(_ context.Context, p proto.FileDeletePayload) (proto.FileOpResult, error) {
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	root, rel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	defer root.Close()
	if rel == "." {
		// Never remove a whole file root (or the filesystem root) as one
		// operand; delete its contents individually instead.
		return proto.FileOpResult{}, &RPCError{Code: "invalid_path", Message: "refusing to delete a file root"}
	}
	var err error
	if p.Recursive {
		err = root.RemoveAll(rel)
	} else {
		err = root.Remove(rel)
	}
	if err != nil {
		return proto.FileOpResult{}, &RPCError{Code: "delete_failed", Message: err.Error()}
	}
	return proto.FileOpResult{Path: real}, nil
}

// Chmod changes a file or directory it has open, so what it changes is what it
// checked: a name that another user swaps for a link meanwhile leads nowhere.
func (m *fileManager) Chmod(_ context.Context, p proto.FileChmodPayload) (proto.FileOpResult, error) {
	if runtime.GOOS == "windows" {
		return proto.FileOpResult{}, &RPCError{Code: "unsupported_action", Message: "chmod is not supported on Windows"}
	}
	if p.Mode > 0o7777 {
		return proto.FileOpResult{}, &RPCError{Code: "invalid_mode", Message: fmt.Sprintf("invalid mode %#o", p.Mode)}
	}
	real, rerr := validateTransferEntryPath(p.Path)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	if real != p.Path {
		return proto.FileOpResult{}, chmodSymlinkError(p.Path)
	}
	root, rel, rerr := openTransferParent(real)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	defer root.Close()
	info, err := root.Lstat(rel)
	if err != nil {
		return proto.FileOpResult{}, &RPCError{Code: "chmod_failed", Message: err.Error()}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return proto.FileOpResult{}, chmodSymlinkError(p.Path)
	}
	if err := chmodChecked(root, rel, info, fileModeFromUnix(p.Mode)); err != nil {
		return proto.FileOpResult{}, &RPCError{Code: "chmod_failed", Message: err.Error()}
	}
	return proto.FileOpResult{Path: real}, nil
}

func chmodSymlinkError(path string) *RPCError {
	return &RPCError{Code: "is_symlink", Message: path + " is, or leads through, a symlink"}
}

// chmodChecked sets the mode of rel beneath root, which info describes.
func chmodChecked(root *os.Root, rel string, info os.FileInfo, mode os.FileMode) error {
	if info.IsDir() || info.Mode().IsRegular() {
		f, _, err := openNonBlocking(root, rel, info, info.IsDir())
		if err == nil {
			return errors.Join(f.Chmod(mode), f.Close())
		}
		if !errors.Is(err, os.ErrPermission) {
			return err
		}
	}
	// A device, socket or FIFO, which opening could disturb, or a file that an
	// agent not running as root owns but may not read. The change is made by
	// name, which cannot leave the directory; whether the name still means the
	// same is checked afterwards.
	if err := root.Chmod(rel, mode); err != nil {
		return err
	}
	if now, err := root.Lstat(rel); err != nil || !sameInode(root, info, now) {
		return fmt.Errorf("%s changed while its mode was being set", filepath.Join(root.Name(), rel))
	}
	return nil
}

func (m *fileManager) Rename(_ context.Context, p proto.FileRenamePayload) (proto.FileOpResult, error) {
	from, rerr := validateTransferEntryPath(p.From)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	to, rerr := validateTransferEntryPath(p.To)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	fromRoot, fromRel, toRel, rerr := openRenameRoot(from, to)
	if rerr != nil {
		return proto.FileOpResult{}, rerr
	}
	defer fromRoot.Close()
	if fromRel == "." || toRel == "." {
		return proto.FileOpResult{}, &RPCError{Code: "invalid_path", Message: "refusing to rename a file root"}
	}
	if fsx.FolderOverFile(fromRoot.Lstat, fromRel, toRel) {
		return proto.FileOpResult{}, &RPCError{Code: "rename_failed", Message: fmt.Sprintf("cannot replace the file %s with the folder %s", quotedPath(to), quotedPath(from))}
	}
	if err := fromRoot.Rename(fromRel, toRel); err != nil {
		return proto.FileOpResult{}, &RPCError{Code: "rename_failed", Message: err.Error()}
	}
	return proto.FileOpResult{Path: to}, nil
}
