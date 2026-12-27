// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

// --- in-place editing (CapabilityFileEdit) ---
//
// file.edit changes one file on the agent host in a single round trip. The
// agent reads the file, applies the edit, and installs the result the way a
// careful editor saves: into a private temp file beside the original, fsynced
// and read back to verify its SHA-256, given the original's owner, group,
// permission bits and extended attributes, then renamed over the original in
// one atomic step. The request is only acted on once it has arrived whole, so
// a connection that drops mid-request changes nothing, and the file is never
// left half-written: readers see either the old bytes or the new ones.

// ActionFileEdit is the RPC action for in-place file edits.
const ActionFileEdit = "file.edit"

// CapabilityFileEdit is advertised by agents that implement file.edit.
const CapabilityFileEdit = "file.edit"

// CapabilityFileEditAttributes is advertised by agents that honour Owner, Group
// and SetMode of FileEditPayload. An older agent would leave them out without a
// word, so they are only sent to agents that advertise it.
const CapabilityFileEditAttributes = "file.edit-attributes"

// CapabilityFileEditUndo is advertised by agents that honour UndoID of
// FileEditPayload.
const CapabilityFileEditUndo = "file.edit-undo"

// MaxEditFileBytes bounds the size of a file file.edit loads. The agent holds
// the original and the edited copy in memory, and the original can travel back
// in the reply for the controller's undo history.
const MaxEditFileBytes = MaxRawChunkBytes

// MaxEditOps bounds how many operations one file.edit request may carry.
const MaxEditOps = 1000

// File edit operation kinds.
const (
	// FileEditOpReplace replaces Old with New. Old must occur exactly once
	// unless All is set, in which case every occurrence is replaced.
	FileEditOpReplace = "replace"
	// FileEditOpInsert inserts Text after line Line (1-based; 0 inserts at
	// the top of the file).
	FileEditOpInsert = "insert"
)

// FileEditOp is one text change. Operations are applied in order to the result
// of the previous one, and a request succeeds or fails as a whole.
type FileEditOp struct {
	Kind string `json:"kind"`
	Old  string `json:"old,omitempty"`
	New  string `json:"new,omitempty"`
	All  bool   `json:"all,omitempty"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

// FileEditPayload asks the agent to edit Path. Exactly one of Ops or Replace
// describes the change.
type FileEditPayload struct {
	Path string `json:"path"`
	// EditID makes the request idempotent: an agent that already applied an
	// edit with this id answers a retry with the first result instead of
	// applying it twice (a controller retries after losing a reply).
	EditID string `json:"edit_id,omitempty"`
	// BaseSHA256, when set, is the SHA-256 the file must have right now. The
	// edit is refused with code "edit_conflict" if the file changed since the
	// caller read it.
	BaseSHA256 string       `json:"base_sha256,omitempty"`
	Ops        []FileEditOp `json:"ops,omitempty"`
	// Replace installs Content as the file's whole new content.
	// ContentSHA256 (required) is checked against the bytes received.
	Replace       bool   `json:"replace,omitempty"`
	Content       []byte `json:"content,omitempty"` // empty when carried as a binary frame
	ContentSHA256 string `json:"content_sha256,omitempty"`
	// Create (with Replace) creates a file that must not exist yet, with Mode
	// (default 0644) and the agent's own owner.
	Create bool   `json:"create,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
	// DryRun computes the result and diff without writing anything.
	DryRun bool `json:"dry_run,omitempty"`
	// MaxBytes lowers the size limit below MaxEditFileBytes (0 = the maximum).
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// ReturnOriginal asks for the file's previous content in the reply (for
	// the controller's undo history). With DryRun it returns the current
	// content, which the controller saves before an in-place write.
	ReturnOriginal bool `json:"return_original,omitempty"`
	// InPlace writes the new content into the existing file instead of
	// replacing it with a new file. It is for files that cannot be replaced
	// (code "cannot_replace"): one bind-mounted into a container, one in a
	// folder the agent may not write, or one whose owner the agent cannot
	// give a new file. It is not atomic: if the write fails, the agent writes
	// the original back, and only if that fails too does it answer
	// "write_incomplete".
	InPlace bool `json:"in_place,omitempty"`
	// Owner and Group give the file to a user and a group of the agent's host,
	// each a name or a number; "" leaves the one the file has. SetMode gives it
	// exactly the permissions Mode, with the set-uid, set-gid and sticky bits.
	// The new file has all of it before it gets its name. They need Replace, so
	// that nobody is given a file whose content the caller does not know, and
	// they are carried out when the content stays the same too. See
	// CapabilityFileEditAttributes.
	Owner   string `json:"owner,omitempty"`
	Group   string `json:"group,omitempty"`
	SetMode bool   `json:"set_mode,omitempty"`
	// UndoID has the agent keep, under this name on its host, the file as it is
	// when the edit replaces it, or that there was none. FileEditResult.Undo is
	// the command that brings it back, also when there is no controller by then.
	// A dry run keeps nothing, but says what the command will be; without an edit
	// after it, that command does nothing. It needs Replace. See
	// CapabilityFileEditUndo.
	UndoID string `json:"undo_id,omitempty"`
	// Binary asks for the reply's bulk bytes (Original) as a binary frame.
	Binary bool `json:"binary,omitempty"`
}

// TakeBinary/PutBinary let Content ride as a binary frame attachment.
func (p *FileEditPayload) TakeBinary() []byte {
	data := p.Content
	p.Content = nil
	return data
}

func (p *FileEditPayload) PutBinary(b []byte) { p.Content = b }

// WantsBinary reports whether the reply's Original may be a binary frame.
func (p FileEditPayload) WantsBinary() bool { return p.Binary }

// Attributes reports whether the edit asks for an owner, a group or permissions.
func (p FileEditPayload) Attributes() bool { return p.Owner != "" || p.Group != "" || p.SetMode }

// FileEditResult reports what file.edit did.
type FileEditResult struct {
	// Path is the file that was edited. When the requested path is a
	// symlink, the edit goes to its target (the link itself is kept), and
	// Path names that target.
	Path    string `json:"path"`
	Changed bool   `json:"changed"`
	Created bool   `json:"created,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
	// Edits counts the individual changes applied (every replaced
	// occurrence and every insert).
	Edits     int    `json:"edits,omitempty"`
	OldSHA256 string `json:"old_sha256,omitempty"`
	NewSHA256 string `json:"new_sha256"`
	OldSize   int64  `json:"old_size"`
	NewSize   int64  `json:"new_size"`
	// Mode, Owner and Group describe the file as installed ("root", or a
	// numeric id when the name cannot be resolved; empty on Windows).
	Mode  uint32 `json:"mode"`
	Owner string `json:"owner,omitempty"`
	Group string `json:"group,omitempty"`
	// OldMode, OldOwner and OldGroup describe the file that was replaced, as it was
	// when its content was read. Agents up to v2.7 leave them out.
	OldMode  uint32 `json:"old_mode,omitempty"`
	OldOwner string `json:"old_owner,omitempty"`
	OldGroup string `json:"old_group,omitempty"`
	// Attributes says that the agent has read Owner, Group and SetMode of the
	// request. OwnerChanged and ModeChanged: the file got another owner or group,
	// or other permissions, because the request asked for them (or would, for a
	// dry run). Changed is about the content only.
	Attributes   bool `json:"attributes,omitempty"`
	OwnerChanged bool `json:"owner_changed,omitempty"`
	ModeChanged  bool `json:"mode_changed,omitempty"`
	// Undo is the program on the agent's host, with its arguments, that takes an
	// edit with an UndoID back.
	Undo []string `json:"undo,omitempty"`
	// Preserved lists the metadata carried over from the original
	// ("owner", "mode", "xattrs", "acl", "symlink").
	Preserved []string `json:"preserved,omitempty"`
	// Verified reports that the bytes written were read back from disk and
	// matched NewSHA256 before they were installed.
	Verified bool `json:"verified,omitempty"`
	// InPlace reports that the content was written into the existing file
	// (see FileEditPayload.InPlace) rather than installed as a new file.
	InPlace       bool   `json:"in_place,omitempty"`
	Diff          string `json:"diff,omitempty"`
	DiffTruncated bool   `json:"diff_truncated,omitempty"`
	// Original is the previous content, returned only when ReturnOriginal
	// was set and the file changed (or would change, for a dry run).
	Original []byte `json:"original,omitempty"`
}

// Applied reports whether the edit changes anything about the file.
func (r FileEditResult) Applied() bool { return r.Changed || r.OwnerChanged || r.ModeChanged }

// TakeBinary/PutBinary let Original ride as a binary frame attachment.
func (r *FileEditResult) TakeBinary() []byte {
	data := r.Original
	r.Original = nil
	return data
}

func (r *FileEditResult) PutBinary(b []byte) { r.Original = b }
