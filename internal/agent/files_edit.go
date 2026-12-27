// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/textdiff"
	"github.com/cenvero/fleet/internal/textedit"
	"github.com/cenvero/fleet/pkg/proto"
)

// fileEditor is implemented by file managers that support file.edit. It is a
// separate interface so FileManager implementations without it keep working
// (they answer file.edit with unsupported_action).
type fileEditor interface {
	Edit(context.Context, proto.FileEditPayload) (proto.FileEditResult, error)
}

// testHookBeforeEditInstall, when set by a test, runs just before installEdit
// checks that the original is unchanged. Production code never sets it.
var testHookBeforeEditInstall func()

// testHookBeforeInPlaceVerify, when set by a test, runs after an in-place
// write and before it is read back (to simulate a write that went wrong).
var testHookBeforeInPlaceVerify func(*os.File)

// testHookBeforeEditOpen, when set by a test, runs after an edit's path has
// been resolved and checked and before anything is opened (to swap a link in
// after the checks). Production code never sets it.
var testHookBeforeEditOpen func()

// testHookBeforeCreateLink, when set by a test, runs with the temp file's path
// just before editCreate links it into place. Production code never sets it.
var testHookBeforeCreateLink func(tempPath string)

// reserveInPlaceSpace is reserveFileSpace; a variable so a test can see what
// an in-place write reserves.
var reserveInPlaceSpace = reserveFileSpace

// fileCapability and setFileCapability read and write a file's capability
// set (the security.capability extended attribute) where the platform has
// one (Linux); nil elsewhere. fileCapability returns nil when the file has
// none. Writing into a file makes the kernel drop it, so an in-place edit
// puts it back.
var (
	fileCapability    func(*os.File) ([]byte, error)
	setFileCapability func(*os.File, []byte) error
)

// maxEditDiffBytes caps the diff returned with an edit.
const maxEditDiffBytes = 64 * 1024

// editLocks serialises file.edit calls for the same file on this agent, so two
// edits racing on one file cannot both read the old content and have the
// second silently undo the first. (Writers outside Fleet are caught by the
// before/after checks in installEdit and installInPlace instead: the file's
// identity, size, times, owner, mode and content are compared just before it
// is replaced or written. A change made in the moment between that check and
// the rename or write is still lost; only a lock every writer honours could
// close that.)
var editLocks = struct {
	mu sync.Mutex
	m  map[string]*editLock
}{m: map[string]*editLock{}}

type editLock struct {
	mu   sync.Mutex
	refs int
}

func lockEditPath(path string) func() {
	editLocks.mu.Lock()
	l := editLocks.m[path]
	if l == nil {
		l = &editLock{}
		editLocks.m[path] = l
	}
	l.refs++
	editLocks.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		editLocks.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(editLocks.m, path)
		}
		editLocks.mu.Unlock()
	}
}

// editResults remembers the results of recent edits by EditID, so a controller
// that lost a reply and sends the same request again gets the first result
// instead of the edit being applied twice. The previous content returned for
// the controller's undo history is kept too, within a memory budget.
var editResults = newEditResultCache(256, 32<<20, 15*time.Minute)

type editResultEntry struct {
	path   string
	result proto.FileEditResult
	at     time.Time
}

type editResultCache struct {
	mu        sync.Mutex
	max       int
	origMax   int
	origBytes int
	ttl       time.Duration
	entries   map[string]*editResultEntry
	order     []string
}

func newEditResultCache(maxEntries, maxOriginalBytes int, ttl time.Duration) *editResultCache {
	return &editResultCache{max: maxEntries, origMax: maxOriginalBytes, ttl: ttl, entries: map[string]*editResultEntry{}}
}

func (c *editResultCache) get(id, path string, now time.Time) (proto.FileEditResult, bool) {
	if id == "" {
		return proto.FileEditResult{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || e.path != path || now.Sub(e.at) > c.ttl {
		return proto.FileEditResult{}, false
	}
	return e.result, true
}

func (c *editResultCache) put(id, path string, res proto.FileEditResult, now time.Time) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[id]; ok {
		c.origBytes -= len(old.result.Original)
	} else {
		c.order = append(c.order, id)
	}
	if len(res.Original) > c.origMax {
		res.Original = nil
	}
	c.entries[id] = &editResultEntry{path: path, result: res, at: now}
	c.origBytes += len(res.Original)
	for len(c.order) > c.max {
		c.origBytes -= len(c.entries[c.order[0]].result.Original)
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	// Over the memory budget: drop the oldest kept originals first. Their
	// results stay, so a retry still never applies an edit twice.
	for _, oid := range c.order {
		if c.origBytes <= c.origMax {
			break
		}
		if e := c.entries[oid]; len(e.result.Original) > 0 {
			c.origBytes -= len(e.result.Original)
			e.result.Original = nil
		}
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// editRPCError converts an edit-engine error to the RPC error the controller
// sees, keeping its code.
func editRPCError(err error) *RPCError {
	var te *textedit.Error
	if errors.As(err, &te) {
		return &RPCError{Code: te.Code, Message: te.Message}
	}
	var re *RPCError
	if errors.As(err, &re) {
		return re
	}
	return &RPCError{Code: "edit_failed", Message: err.Error()}
}

// Edit implements file.edit: read the file, apply the change, and install the
// result atomically with the original's metadata. See proto.FileEditPayload.
func (m *fileManager) Edit(_ context.Context, p proto.FileEditPayload) (proto.FileEditResult, error) {
	if p.EditID != "" && !validTransferID(p.EditID) {
		return proto.FileEditResult{}, &RPCError{Code: "invalid_edit", Message: "edit_id must be a bounded safe token"}
	}
	if cached, ok := editResults.get(p.EditID, p.Path, time.Now()); ok {
		return cached, nil
	}
	if p.Replace == (len(p.Ops) > 0) {
		return proto.FileEditResult{}, &RPCError{Code: "invalid_edit", Message: "give either edit operations or replacement content"}
	}
	if p.Create && !p.Replace {
		return proto.FileEditResult{}, &RPCError{Code: "invalid_edit", Message: "creating a file needs its content"}
	}
	if p.Attributes() {
		switch {
		case !editsSetOwner:
			return proto.FileEditResult{}, &RPCError{Code: "unsupported_platform", Message: "an edit cannot set the owner, group or permissions of a file on this system"}
		case !p.Replace || p.InPlace:
			return proto.FileEditResult{}, &RPCError{Code: "invalid_edit", Message: "setting the owner, group or permissions needs the whole content and a new file"}
		case p.SetMode && p.Mode > 0o7777:
			return proto.FileEditResult{}, &RPCError{Code: "invalid_mode", Message: fmt.Sprintf("invalid mode %#o", p.Mode)}
		}
	}
	if p.UndoID != "" {
		switch {
		case !editsSetOwner:
			return proto.FileEditResult{}, &RPCError{Code: "unsupported_platform", Message: "an edit cannot be kept for an undo on this system"}
		case !p.Replace || p.InPlace || !validTransferID(p.UndoID):
			return proto.FileEditResult{}, &RPCError{Code: "invalid_edit", Message: "an edit that is kept for an undo needs the whole content, a new file and a bounded safe undo_id"}
		}
	}
	if hasDotComponent(p.Path) {
		return proto.FileEditResult{}, dotComponentError()
	}
	limit := int64(proto.MaxEditFileBytes)
	if p.MaxBytes > 0 && p.MaxBytes < limit {
		limit = p.MaxBytes
	}
	if p.Replace {
		if int64(len(p.Content)) > limit {
			return proto.FileEditResult{}, &RPCError{Code: textedit.CodeFileTooLarge, Message: fmt.Sprintf("new content is %d bytes, over the %d-byte edit limit", len(p.Content), limit)}
		}
		if p.ContentSHA256 == "" || !strings.EqualFold(p.ContentSHA256, sha256Hex(p.Content)) {
			return proto.FileEditResult{}, &RPCError{Code: "checksum_mismatch", Message: "the content received does not match its SHA-256; nothing was changed"}
		}
	}
	var res proto.FileEditResult
	var rerr *RPCError
	if p.Create {
		res, rerr = m.editCreate(p)
	} else {
		res, rerr = m.editExisting(p, limit)
	}
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	return res, nil
}

// The edit's result is remembered under its EditID while the file's edit lock
// is still held, and the cache is checked again once the lock is taken. A
// retry that arrives while the first attempt is still running (the controller
// resends after a lost connection, and the first attempt carries on) waits on
// the lock and then gets the first result, instead of applying the edit a
// second time to the file the first attempt already changed.
//
// cachedEdit returns the remembered result of an edit with p's EditID; call it
// with the file's edit lock held.
func cachedEdit(p proto.FileEditPayload) (proto.FileEditResult, bool) {
	return editResults.get(p.EditID, p.Path, time.Now())
}

// rememberEdit records an applied edit's result; call it before the file's
// edit lock is released.
func rememberEdit(p proto.FileEditPayload, res proto.FileEditResult) {
	if res.Applied() && !res.DryRun {
		editResults.put(p.EditID, p.Path, res, time.Now())
	}
}

// fileLinkCount, when set, reads how many names an open file has where its
// os.FileInfo does not say (Windows); linkCount is used otherwise.
var fileLinkCount func(*os.File) (uint64, error)

// resolveEditTarget resolves the existing file an edit changes. Like a text
// editor, an edit through a symlink changes the file it points to and leaves
// the link in place; the resolved target is what the block list and the
// --file-root sandbox are checked against.
//
// Without --file-root (on platforms that know file owners) every link on the
// way, the final one included, is followed only when root or the agent's user
// owns it (resolveParentDir): anyone else's link could point the agent's write
// at any file on the host.
func resolveEditTarget(path string) (string, *RPCError) {
	if !parentLinksOwnerChecked() {
		return validateTransferPath(path)
	}
	if path == "" {
		return "", &RPCError{Code: "missing_path", Message: "path is required"}
	}
	if !filepath.IsAbs(path) {
		return "", notAbsoluteError(path)
	}
	real, rerr := resolveParentDir(filepath.Clean(path))
	if rerr != nil {
		return "", rerr
	}
	if rerr := checkBlockedTransferPath(real); rerr != nil {
		return "", rerr
	}
	return real, nil
}

// openEditFile opens the existing file rel beneath root without following a
// symlink at its final name. O_NOFOLLOW cannot do that through an os.Root,
// which follows a final link inside the root whatever the flags say (see
// oNoFollow), so the name is lstat'ed first and must not be a link, and the
// opened descriptor must be the file that was lstat'ed. A link (or another
// file) put at the name after the edit's path was resolved is refused instead
// of read or written. One swapped in between the lstat and the open is still
// opened (inside root only, which without --file-root is the file's own
// directory), but that descriptor is closed before anything is read or
// written. Errors from Lstat and OpenFile are returned as they are.
func openEditFile(root *os.Root, rel string, flag int) (*os.File, os.FileInfo, error) {
	named, err := root.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if named.Mode()&os.ModeSymlink != 0 {
		// A dangling link (which validateTransferPath leaves unresolved) is
		// a missing file, as it was when the open followed it.
		if _, err := root.Stat(rel); errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, &RPCError{Code: "invalid_path", Message: fmt.Sprintf("%s became a symlink after it was checked; nothing was changed", filepath.Join(root.Name(), rel))}
	}
	f, err := root.OpenFile(rel, flag|oNoFollow|oNonBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	// os.SameFile, not sameInode (which is not checked on Windows): both
	// infos come from an open handle, which always carries the file's ID.
	if !os.SameFile(named, info) {
		_ = f.Close()
		return nil, nil, &RPCError{Code: "edit_conflict", Message: "the file was replaced while it was being opened; nothing was changed — read it again and redo the edit"}
	}
	return f, info, nil
}

// newAttributes are the owner, the group and the permissions an edit asks for.
type newAttributes struct {
	uid, gid int64 // -1 leaves the one there is
	mode     os.FileMode
	setMode  bool
}

// wantedAttributes looks up whom p gives the file to. With an error the owner or
// the group is not known.
func wantedAttributes(p proto.FileEditPayload) (want newAttributes, rerr *RPCError) {
	want = newAttributes{uid: -1, gid: -1, mode: fileModeFromUnix(p.Mode), setMode: p.SetMode}
	if p.Owner != "" {
		if want.uid, rerr = lookupUser(p.Owner); rerr != nil {
			return want, rerr
		}
	}
	if p.Group != "" {
		want.gid, rerr = lookupGroup(p.Group)
	}
	return want, rerr
}

// An edit that sets who may do what with a file, or that can be taken back
// later, needs the way to the file to be beyond doubt: whoever could lead it
// elsewhere would be given a file there. So for such an edit a link counts only
// when nobody but root and the agent can have made it or can put another in its
// place, with --file-root too, and the file's folder is opened without following
// any.

// resolveStrictly is resolveParentDir for such an edit.
func resolveStrictly(path string) (string, *RPCError) {
	return resolveLinks(path, func(link os.FileInfo, folder string) string {
		in, err := os.Lstat(folder)
		if err != nil {
			in = nil
		}
		return unsafeLink(link, in)
	})
}

// unsafeLink says why such an edit does not follow a link of the folder in, or
// "" when it does.
func unsafeLink(link, in os.FileInfo) string {
	switch {
	case linkOwnerTrusted == nil || !linkOwnerTrusted(link) || linkCount(link) > 1:
		return "is a symlink owned by another user"
	case in == nil || !onlyAgentChanges(in):
		return "is a symlink in a folder that another user can change"
	}
	return ""
}

// onlyAgentChanges reports whether nobody but root and the agent's user can
// take an entry of a folder away or put another in its place.
func onlyAgentChanges(folder os.FileInfo) bool {
	return linkOwnerTrusted != nil && linkOwnerTrusted(folder) && (folder.Mode()&0o022 == 0 || folder.Mode()&os.ModeSticky != 0)
}

// editPlace returns where the file of an edit is and its opened folder.
func editPlace(p proto.FileEditPayload) (real string, open func() (*os.Root, string, *RPCError), rerr *RPCError) {
	if p.Attributes() || p.UndoID != "" {
		if path := filepath.Clean(p.Path); p.Path == "" {
			rerr = &RPCError{Code: "missing_path", Message: "path is required"}
		} else if !filepath.IsAbs(p.Path) {
			rerr = notAbsoluteError(p.Path)
		} else if !p.Create {
			real, rerr = resolveStrictly(path)
		} else if real, rerr = resolveStrictly(filepath.Dir(path)); rerr == nil {
			real = filepath.Join(real, filepath.Base(path))
		}
		if rerr == nil {
			rerr = checkBlockedTransferPath(real)
		}
		return real, func() (*os.Root, string, *RPCError) {
			root, missing, rerr := openDirNoFollow(filepath.Dir(real))
			return root, filepath.Join(missing, filepath.Base(real)), rerr
		}, rerr
	}
	if p.Create {
		real, rerr = validateWriteTarget(p.Path)
	} else {
		real, rerr = resolveEditTarget(p.Path)
	}
	return real, func() (*os.Root, string, *RPCError) { return openTransferParent(real) }, rerr
}

func (m *fileManager) editExisting(p proto.FileEditPayload, limit int64) (proto.FileEditResult, *RPCError) {
	real, openFolder, rerr := editPlace(p)
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	unlock := lockEditPath(real)
	defer unlock()
	if cached, ok := cachedEdit(p); ok {
		return cached, nil
	}
	if testHookBeforeEditOpen != nil {
		testHookBeforeEditOpen()
	}
	// Without --file-root the root is the file's own directory, opened
	// without following links, so no directory above it can be swapped for
	// a link after the checks above.
	root, rel, rerr := openFolder()
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	defer root.Close()

	f, info, err := openEditFile(root, rel, os.O_RDONLY)
	if err != nil {
		var re *RPCError
		if errors.As(err, &re) {
			return proto.FileEditResult{}, re
		}
		if errors.Is(err, fs.ErrNotExist) {
			return proto.FileEditResult{}, &RPCError{Code: "not_found", Message: "the file does not exist (create it by giving its full content with create)"}
		}
		return proto.FileEditResult{}, &RPCError{Code: "open_failed", Message: err.Error()}
	}
	defer f.Close()
	if !info.Mode().IsRegular() {
		return proto.FileEditResult{}, &RPCError{Code: "not_regular", Message: "only regular files can be edited"}
	}
	if info.Size() > limit {
		return proto.FileEditResult{}, &RPCError{Code: textedit.CodeFileTooLarge, Message: fmt.Sprintf("the file is %d bytes, over the %d-byte edit limit; transfer it with file upload/download instead", info.Size(), limit)}
	}
	n := linkCount(info)
	if fileLinkCount != nil {
		if n, err = fileLinkCount(f); err != nil {
			return proto.FileEditResult{}, &RPCError{Code: "stat_failed", Message: fmt.Sprintf("cannot read the file's link count: %v", err)}
		}
	}
	if n > 1 {
		why := "replacing it would split them apart"
		if p.InPlace {
			// Also refused in place: the other names may lie outside the
			// block list and --file-root this edit was checked against.
			why = "writing it would change the file under its other names too, which were not checked"
		}
		return proto.FileEditResult{}, &RPCError{Code: "hard_linked", Message: fmt.Sprintf("the file has %d hard links; %s, so it is left unchanged", n, why)}
	}
	content, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return proto.FileEditResult{}, &RPCError{Code: "read_failed", Message: err.Error()}
	}
	if int64(len(content)) > limit {
		return proto.FileEditResult{}, &RPCError{Code: textedit.CodeFileTooLarge, Message: fmt.Sprintf("the file grew past the %d-byte edit limit while it was read", limit)}
	}
	oldSum := sha256Hex(content)
	if p.BaseSHA256 != "" && !strings.EqualFold(p.BaseSHA256, oldSum) {
		return proto.FileEditResult{}, &RPCError{Code: "edit_conflict", Message: fmt.Sprintf("the file changed since it was read (expected sha256 %s, it is now %s); read it again and redo the edit", p.BaseSHA256, oldSum)}
	}

	var next []byte
	edits := 1
	if p.Replace {
		next = p.Content
	} else {
		next, edits, err = textedit.Apply(content, p.Ops, limit)
		if err != nil {
			return proto.FileEditResult{}, editRPCError(err)
		}
	}
	newSum := sha256Hex(next)
	res := proto.FileEditResult{
		Path:      real,
		Changed:   newSum != oldSum,
		DryRun:    p.DryRun,
		OldSHA256: oldSum,
		NewSHA256: newSum,
		OldSize:   int64(len(content)),
		NewSize:   int64(len(next)),
	}
	if res.Changed {
		res.Edits = edits
		res.Diff, res.DiffTruncated = editDiff(real, content, next)
	}
	describeFile(&res, info)
	res.OldMode, res.OldOwner, res.OldGroup = res.Mode, res.Owner, res.Group
	want, unknown := wantedAttributes(p)
	if unknown != nil && !p.DryRun {
		return proto.FileEditResult{}, unknown
	}
	if res.Attributes = p.Attributes(); res.Attributes {
		// Nobody unknown has the file. That is no error in a dry run, as
		// whoever asks may be about to make the user first.
		res.OwnerChanged = unknown != nil || !ownedAs(info, want)
		res.ModeChanged = p.SetMode && info.Mode()&editModeBits != fileModeFromUnix(p.Mode)
	}
	if p.UndoID != "" {
		if res.Undo, rerr = m.undoCommand(p.UndoID); rerr != nil {
			return proto.FileEditResult{}, rerr
		}
	}
	if !res.Applied() || p.DryRun {
		if res.Changed && p.ReturnOriginal {
			// The controller saves this before an in-place write.
			res.Original = content
		}
		return res, nil
	}
	// Only now, with something to write: the probe opens the file for
	// writing, which a dry run or a no-op must not do (it raises write-open
	// and close-after-write events for anything watching the file).
	if rerr := checkEditWritable(root, rel); rerr != nil {
		return proto.FileEditResult{}, rerr
	}

	var preserved []string
	if p.InPlace {
		var capsBefore []byte
		if fileCapability != nil {
			capsBefore, _ = fileCapability(f)
		}
		if rerr := installInPlace(root, rel, info, content, next, newSum); rerr != nil {
			return proto.FileEditResult{}, rerr
		}
		res.InPlace = true
		preserved = inPlacePreserved(f, info, capsBefore)
	} else {
		next := replacement{data: next, sum: newSum, like: f, likeInfo: info, want: want}
		kept := false
		if p.UndoID != "" {
			next.ready = func() *RPCError {
				rerr := m.keepEdit(p, real, f, info, content)
				kept = rerr == nil
				return rerr
			}
		}
		if preserved, rerr = installEdit(root, rel, f, info, oldSum, next); rerr != nil {
			if kept {
				m.forgetEdit(p.UndoID)
			}
			return proto.FileEditResult{}, rerr
		}
	}
	res.Verified = true
	if lst, err := os.Lstat(filepath.Clean(p.Path)); err == nil && lst.Mode()&os.ModeSymlink != 0 {
		preserved = append(preserved, "symlink")
	}
	res.Preserved = preserved
	if installed, err := root.Lstat(rel); err == nil {
		describeFile(&res, installed)
	}
	if p.ReturnOriginal {
		res.Original = content
	}
	rememberEdit(p, res)
	return res, nil
}

// editCreate creates a new file with the given content. It never replaces an
// existing file: the finished temp file is hard-linked into place, which fails
// if anything appeared at the name in the meantime.
func (m *fileManager) editCreate(p proto.FileEditPayload) (proto.FileEditResult, *RPCError) {
	real, openFolder, rerr := editPlace(p)
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	unlock := lockEditPath(real)
	defer unlock()
	if cached, ok := cachedEdit(p); ok {
		return cached, nil
	}
	if testHookBeforeEditOpen != nil {
		testHookBeforeEditOpen()
	}
	// As in editExisting: the new file's own directory, opened without
	// following links. The temp file is created there exclusively and
	// hard-linked into place, and neither follows a link at its name.
	root, rel, rerr := openFolder()
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	defer root.Close()
	if _, err := root.Lstat(rel); err == nil {
		return proto.FileEditResult{}, &RPCError{Code: "exists", Message: "the file already exists; edit it, or replace its content given its current sha256"}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return proto.FileEditResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	want, unknown := wantedAttributes(p)
	if !want.setMode {
		if want.mode = fileModeFromUnix(p.Mode) & os.ModePerm; p.Mode == 0 {
			want.mode = 0o644
		}
	}
	sum := sha256Hex(p.Content)
	res := proto.FileEditResult{Path: real, Changed: true, Created: true, DryRun: p.DryRun, Edits: 1, NewSHA256: sum, NewSize: int64(len(p.Content)), Mode: unixModeBits(want.mode), Attributes: p.Attributes()}
	res.Diff, res.DiffTruncated = editDiff(real, nil, p.Content)
	if p.UndoID != "" {
		if res.Undo, rerr = m.undoCommand(p.UndoID); rerr != nil {
			return proto.FileEditResult{}, rerr
		}
	}
	if p.DryRun {
		return res, nil
	}
	if unknown != nil {
		return proto.FileEditResult{}, unknown
	}
	tf, tempRel, created, rerr := writeVerifiedTemp(root, rel, p.Content, sum)
	if rerr != nil {
		return proto.FileEditResult{}, rerr
	}
	if res.Attributes {
		rerr = giveNewFile(root, rel, tf, want)
	} else if err := tf.Chmod(want.mode); err != nil {
		rerr = &RPCError{Code: "chmod_failed", Message: err.Error()}
	}
	if rerr != nil {
		_ = tf.Close()
		removeIfSame(root, tempRel, created)
		return proto.FileEditResult{}, rerr
	}
	if err := tf.Close(); err != nil {
		removeIfSame(root, tempRel, created)
		return proto.FileEditResult{}, &RPCError{Code: "close_failed", Message: err.Error()}
	}
	if p.UndoID != "" {
		if rerr := m.keepEdit(p, real, nil, nil, nil); rerr != nil {
			removeIfSame(root, tempRel, created)
			return proto.FileEditResult{}, rerr
		}
	}
	if rerr := linkNewFile(root, tempRel, rel, created); rerr != nil {
		if p.UndoID != "" {
			m.forgetEdit(p.UndoID)
		}
		return proto.FileEditResult{}, rerr
	}
	res.Verified = true
	if installed, err := root.Lstat(rel); err == nil {
		describeFile(&res, installed)
	}
	rememberEdit(p, res)
	return res, nil
}

// linkNewFile gives the finished temp file of a new file, which created
// describes, its name. It fails when something has that name already.
func linkNewFile(root *os.Root, tempRel, rel string, created os.FileInfo) *RPCError {
	if testHookBeforeCreateLink != nil {
		testHookBeforeCreateLink(filepath.Join(root.Name(), tempRel))
	}
	// Link looks the temp file up by name again. In a folder other users can
	// write to, one of them could have renamed their own file onto that name
	// meanwhile: link only while the name is still the file written above,
	// and check that the new name is that file afterwards (as installTemp
	// does for a replacement). Whatever has the temp name after a swap is
	// not this edit's to remove.
	if cur, err := root.Lstat(tempRel); err != nil || !os.SameFile(cur, created) {
		return &RPCError{Code: "temp_replaced", Message: "the edit's temp file was replaced before it could be linked into place; nothing was changed"}
	}
	if err := root.Link(tempRel, rel); err != nil {
		removeIfSame(root, tempRel, created)
		if errors.Is(err, fs.ErrExist) {
			return &RPCError{Code: "exists", Message: "the file was created by something else while this edit ran; nothing was changed"}
		}
		return &RPCError{Code: "create_failed", Message: err.Error()}
	}
	if got, err := root.Lstat(rel); err != nil || !os.SameFile(got, created) {
		// The link published whatever had the temp name. The name rel did
		// not exist before the link, so take it away again while it is
		// still that file.
		if linked, lerr := root.Lstat(tempRel); err == nil && lerr == nil && os.SameFile(got, linked) {
			_ = root.Remove(rel)
		}
		return &RPCError{Code: "temp_replaced", Message: "the edit's temp file was replaced while it was being linked into place; nothing was created"}
	}
	removeIfSame(root, tempRel, created)
	syncParentDir(root, rel)
	return nil
}

// writeVerifiedTemp writes data to a new private temp file beside rel, fsyncs
// it and reads it back to check its SHA-256 against sum. The open temp file is
// returned for the caller to finish (metadata, close, install); on error it has
// already been removed.
func writeVerifiedTemp(root *os.Root, rel string, data []byte, sum string) (*os.File, string, os.FileInfo, *RPCError) {
	id, err := randomTempID()
	if err != nil {
		return nil, "", nil, &RPCError{Code: "internal_error", Message: err.Error()}
	}
	// Named like an upload's temp file, so an agent that dies mid-edit leaves
	// nothing a later transfer's stale-part sweep does not clean up, and kept
	// within the longest file name for a file whose own name is long.
	tempRel := uploadTempRel(rel, id)
	if filepath.Dir(tempRel) != filepath.Dir(rel) {
		return nil, "", nil, invalidTransferID()
	}
	if rerr := checkBlockedTransferPath(filepath.Join(root.Name(), tempRel)); rerr != nil {
		return nil, "", nil, rerr
	}
	maybeReapStalePartsRoot(root, filepath.Dir(rel), filepath.Base(tempRel), time.Now())
	tf, err := root.OpenFile(tempRel, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
	if err != nil {
		return nil, "", nil, &RPCError{Code: "open_failed", Message: err.Error(), cause: err}
	}
	created, err := tf.Stat()
	if err != nil {
		_ = tf.Close()
		return nil, "", nil, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	fail := func(code string, err error) (*os.File, string, os.FileInfo, *RPCError) {
		_ = tf.Close()
		removeIfSame(root, tempRel, created)
		return nil, "", nil, &RPCError{Code: code, Message: err.Error()}
	}
	if _, err := tf.Write(data); err != nil {
		return fail("write_failed", err)
	}
	if err := tf.Sync(); err != nil {
		return fail("sync_failed", err)
	}
	// Read the bytes back from the file — not from memory — and check them.
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(tf, 0, int64(len(data)))); err != nil {
		return fail("read_failed", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fail("verify_failed", fmt.Errorf("the temp file read back with sha256 %s, expected %s; nothing was changed", got, sum))
	}
	if st, err := tf.Stat(); err != nil || st.Size() != int64(len(data)) {
		return fail("verify_failed", fmt.Errorf("the temp file has the wrong size after writing; nothing was changed"))
	}
	return tf, tempRel, created, nil
}

// replacement is the new file that takes the place of one.
type replacement struct {
	data []byte
	sum  string // its SHA-256
	// like is the open file, described by likeInfo, whose owner, group, mode and
	// extended attributes it gets, where want does not ask for others.
	like     *os.File
	likeInfo os.FileInfo
	want     newAttributes
	// ready, when set, runs once the new file is complete, right before the last
	// look at the one it replaces.
	ready func() *RPCError
}

// installEdit puts next in the place of the file rel, which is open as orig and
// was described by origInfo when it was read. The new file has its owner and all
// else before it is renamed into place, and it is installed only if the original
// is still the file that was read, with the content whose SHA-256 is oldSum. It
// returns the metadata it preserved.
func installEdit(root *os.Root, rel string, orig *os.File, origInfo os.FileInfo, oldSum string, next replacement) ([]string, *RPCError) {
	tf, tempRel, created, rerr := writeVerifiedTemp(root, rel, next.data, next.sum)
	if rerr != nil {
		if rerr.Code == "open_failed" && errors.Is(rerr, fs.ErrPermission) {
			return nil, cannotReplace(fmt.Sprintf("the agent may not create files in the file's folder (%v), which replacing the file needs", rerr.cause))
		}
		return nil, rerr
	}
	fail := func(rerr *RPCError) ([]string, *RPCError) {
		_ = tf.Close()
		removeIfSame(root, tempRel, created)
		return nil, rerr
	}
	preserved, rerr := preserveMetadata(tf, next.like, next.likeInfo, next.want)
	if rerr != nil {
		switch rerr.Code {
		case "cannot_preserve_owner", "cannot_preserve_xattrs", "cannot_preserve_mode":
			// Written in place, the file keeps all of these by itself.
			rerr = cannotReplace(strings.TrimSuffix(rerr.Message, "; nothing was changed"))
		}
		return fail(rerr)
	}
	if err := tf.Sync(); err != nil {
		return fail(&RPCError{Code: "sync_failed", Message: err.Error()})
	}
	tempInfo, err := tf.Stat()
	if err != nil {
		return fail(&RPCError{Code: "stat_failed", Message: err.Error()})
	}
	if next.ready != nil {
		if rerr := next.ready(); rerr != nil {
			return fail(rerr)
		}
	}
	if testHookBeforeEditInstall != nil {
		testHookBeforeEditInstall()
	}
	// Something outside Fleet may have written, chmod'ed or chown'ed the file
	// since it was read; installing now would throw that change away, or put
	// back the owner and mode copied from origInfo above.
	if cur, err := root.Lstat(rel); err != nil || !originalUnchanged(cur, origInfo) || !contentUnchanged(orig, origInfo.Size(), oldSum) {
		return fail(&RPCError{Code: "edit_conflict", Message: "the file changed while the edit was being applied; nothing was changed — read it again and redo the edit"})
	}
	if err := tf.Close(); err != nil {
		removeIfSame(root, tempRel, created)
		return nil, &RPCError{Code: "close_failed", Message: err.Error()}
	}
	more, rerr := installEditedTemp(root, tempRel, rel, tempInfo)
	if rerr != nil {
		if reason := replaceBlockedReason(rerr.cause); rerr.Code == "rename_failed" && reason != "" {
			return nil, cannotReplace(reason)
		}
		return nil, rerr
	}
	syncParentDir(root, rel)
	return append(preserved, more...), nil
}

// cannotReplace reports an edit that installing a new file cannot make but
// writing the file in place (InPlace) could.
func cannotReplace(reason string) *RPCError {
	return &RPCError{Code: "cannot_replace", Message: reason + "; nothing was changed. It can be written in place instead (fleet file edit --in-place), which keeps the same file but is not atomic"}
}

// installInPlace writes data (whose SHA-256 is sum) into the file rel itself
// instead of replacing it with a new file: the InPlace mode, for files a
// replacement cannot work on (see cannotReplace). The file stays the same
// file, so its owner, group, mode, ACLs and labels are kept without copying
// anything. origInfo describes the file as it was read, with content before.
//
// Writing in place is not atomic, so it is made as safe as it can be: the
// file must still be the one that was read; the space the new content needs
// is reserved before the first byte changes (where the filesystem can); the
// result is fsynced and read back; and if any step fails, the original
// content is written back. The controller saves the original before it asks
// for an in-place write, so an agent that dies mid-write still leaves a
// version to restore.
func installInPlace(root *os.Root, rel string, origInfo os.FileInfo, before, data []byte, sum string) *RPCError {
	w, _, err := openEditFile(root, rel, os.O_RDWR)
	if err != nil {
		var re *RPCError
		if errors.As(err, &re) {
			return re
		}
		if errors.Is(err, fs.ErrPermission) {
			return &RPCError{Code: "permission_denied", Message: fmt.Sprintf("the agent may not write this file (%v); nothing was changed", err)}
		}
		return &RPCError{Code: "open_failed", Message: err.Error()}
	}
	defer w.Close()
	if testHookBeforeEditInstall != nil {
		testHookBeforeEditInstall()
	}
	// Something outside Fleet may have written, chmod'ed or chown'ed the file
	// since it was read; writing now would throw that change away.
	if cur, err := w.Stat(); err != nil || !originalUnchanged(cur, origInfo) || !contentUnchanged(w, origInfo.Size(), sha256Hex(before)) {
		return &RPCError{Code: "edit_conflict", Message: "the file changed while the edit was being applied; nothing was changed — read it again and redo the edit"}
	}
	// Reserving space and writing make the kernel drop set-id bits and file
	// capabilities; note them first so they can be put back.
	var caps []byte
	if fileCapability != nil {
		caps, _ = fileCapability(w)
	}
	// The whole new content is reserved, not only what it adds: a sparse
	// original has holes the write fills, and on a copy-on-write filesystem
	// rewriting a block takes a new one (reserveFileSpace checks the free
	// space there, which is the best such a filesystem allows).
	if n := int64(len(data)); n > 0 {
		if err := reserveInPlaceSpace(w, 0, n); err != nil {
			// fallocate can drop set-id bits and capabilities even when it
			// then fails.
			msg := fmt.Sprintf("cannot reserve room for the %d bytes the new content needs (%v); nothing was changed", n, err)
			if lost := restoreAfterWrite(w, origInfo, caps); len(lost) > 0 {
				msg = fmt.Sprintf("cannot reserve room for the %d bytes the new content needs (%v); the content was not changed, but the file's %s could not be put back", n, err, strings.Join(lost, " and "))
			}
			return &RPCError{Code: "no_space", Message: msg}
		}
	}
	if err := overwriteFile(w, data, sum); err != nil {
		if rerr := overwriteFile(w, before, sha256Hex(before)); rerr != nil {
			return &RPCError{Code: "write_incomplete", Message: fmt.Sprintf("writing the file in place failed (%v), and its original content could not be written back (%v), so the file may be part-written; the controller saved the original before the write — restore it with `fleet file edit --undo --force`", err, rerr)}
		}
		msg := fmt.Sprintf("writing the file in place failed (%v); its original content was written back, so nothing was changed", err)
		if lost := restoreAfterWrite(w, origInfo, caps); len(lost) > 0 {
			msg = fmt.Sprintf("writing the file in place failed (%v); its original content was written back, but its %s could not be put back", err, strings.Join(lost, " and "))
		}
		return &RPCError{Code: "write_failed", Message: msg}
	}
	restoreAfterWrite(w, origInfo, caps)
	return nil
}

// editSetIDBits are the mode bits writing into a file can clear.
const editSetIDBits = os.ModeSetuid | os.ModeSetgid

// editModeBits are the mode bits an edit keeps.
const editModeBits = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// restoreAfterWrite puts back what writing into the open file w can make the
// kernel drop: the file capability caps (Linux drops it on every write) and
// the set-uid and set-gid bits of origInfo (cleared when the writer may not
// keep them, for example an agent not running as root). The mode is changed
// only when the set-id bits are all that differ. It returns what could not be
// put back ("set-id bits", "file capability"); nothing is assumed, each is
// read back.
func restoreAfterWrite(w *os.File, origInfo os.FileInfo, caps []byte) []string {
	var lost []string
	if len(caps) > 0 && fileCapability != nil && setFileCapability != nil {
		if cur, err := fileCapability(w); err != nil || !bytes.Equal(cur, caps) {
			_ = setFileCapability(w, caps)
			if cur, err := fileCapability(w); err != nil || !bytes.Equal(cur, caps) {
				lost = append(lost, "file capability")
			}
		}
	}
	want := origInfo.Mode() & editModeBits
	if want&editSetIDBits != 0 {
		cur, err := w.Stat()
		if err == nil && cur.Mode()&editModeBits != want && cur.Mode()&editModeBits&^editSetIDBits == want&^editSetIDBits {
			_ = w.Chmod(want)
			cur, err = w.Stat()
		}
		if err != nil || cur.Mode()&editSetIDBits != want&editSetIDBits {
			lost = append(lost, "set-id bits")
		}
	}
	return lost
}

// inPlacePreserved reports the metadata an in-place edit kept, read back from
// the open file f (the edited file) rather than assumed: "all metadata (same
// file)" when its mode and file capability (capsBefore, if it had one) are
// what they were before, and otherwise what still holds, leaving out the mode
// or capability the write took away.
func inPlacePreserved(f *os.File, origInfo os.FileInfo, capsBefore []byte) []string {
	modeKept := false
	if cur, err := f.Stat(); err == nil {
		modeKept = cur.Mode()&editModeBits == origInfo.Mode()&editModeBits
	}
	capsKept := true
	if len(capsBefore) > 0 {
		cur, err := fileCapability(f)
		capsKept = err == nil && bytes.Equal(cur, capsBefore)
	}
	if modeKept && capsKept {
		return []string{"all metadata (same file)"}
	}
	kept := []string{"owner, ACLs and labels (same file)"}
	if modeKept {
		kept = append(kept, "mode")
	}
	if len(capsBefore) > 0 && capsKept {
		kept = append(kept, "capabilities")
	}
	return kept
}

// originalUnchanged reports whether cur, a fresh stat of the file being
// edited, still describes the file origInfo described when it was read: the
// same file, size, modification time, mode, and (where the platform has them)
// owner, group and status-change time, which every write, chmod, chown and
// ACL or label change moves. A write within the timestamps' granularity that
// keeps the size is left to contentUnchanged.
func originalUnchanged(cur, origInfo os.FileInfo) bool {
	return os.SameFile(cur, origInfo) && cur.Size() == origInfo.Size() && cur.ModTime().Equal(origInfo.ModTime()) &&
		cur.Mode() == origInfo.Mode() && sameOwnerAndChangeTime(cur, origInfo)
}

// contentUnchanged reports whether the open file f still holds exactly size
// bytes whose SHA-256 is sum.
func contentUnchanged(f *os.File, size int64, sum string) bool {
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, size+1))
	return err == nil && n == size && hex.EncodeToString(h.Sum(nil)) == sum
}

// overwriteFile makes the open file w hold exactly data: written from the
// start, cut to its length, fsynced, then read back from disk and checked
// against sum (a longer file fails the check too).
func overwriteFile(w *os.File, data []byte, sum string) error {
	if _, err := w.WriteAt(data, 0); err != nil {
		return err
	}
	if err := w.Truncate(int64(len(data))); err != nil {
		return err
	}
	if err := w.Sync(); err != nil {
		return err
	}
	if testHookBeforeInPlaceVerify != nil {
		testHookBeforeInPlaceVerify(w)
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(w, 0, int64(len(data))+1)); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("the file read back with sha256 %s, expected %s", got, sum)
	}
	return nil
}

// syncParentDir flushes the directory entry change of a rename to disk. It is
// best effort: some platforms and filesystems cannot fsync a directory.
func syncParentDir(root *os.Root, rel string) {
	if d, _, err := openNonBlocking(root, filepath.Dir(rel), nil, true); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// unixModeBits returns a file mode as the familiar octal permission bits,
// including set-uid (04000), set-gid (02000) and sticky (01000).
func unixModeBits(m os.FileMode) uint32 {
	bits := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// fileModeFromUnix is the reverse of unixModeBits: os.FileMode keeps the
// special bits elsewhere.
func fileModeFromUnix(bits uint32) os.FileMode {
	mode := os.FileMode(bits & 0o777)
	if bits&0o4000 != 0 {
		mode |= os.ModeSetuid
	}
	if bits&0o2000 != 0 {
		mode |= os.ModeSetgid
	}
	if bits&0o1000 != 0 {
		mode |= os.ModeSticky
	}
	return mode
}

// editDiff renders the diff reported with an edit, or "" for binary content.
func editDiff(path string, before, after []byte) (string, bool) {
	if textedit.IsBinary(before) || textedit.IsBinary(after) {
		return "", false
	}
	label := strings.TrimPrefix(filepath.ToSlash(path), "/")
	a, b := "a/"+label, "b/"+label
	if before == nil {
		a = "/dev/null"
	}
	return textdiff.UnifiedLimit(a, b, string(before), string(after), maxEditDiffBytes)
}
