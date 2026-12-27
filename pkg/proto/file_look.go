// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

// --- looking at a file (CapabilityFileLook) ---
//
// file.look tells everything about one file at once, from one open handle: its
// content or the beginning of it, the SHA-256 of all of it, and who may do what
// with it. Unlike file.read it does not follow a link that somebody else than
// root and the agent's user can have made or can put another in the place of. It
// is for files that are looked after: what is found under their name goes into
// records that are written back one day.

// ActionFileLook is the RPC action.
const ActionFileLook = "file.look"

// CapabilityFileLook is advertised by agents that implement file.look.
const CapabilityFileLook = "file.look"

// Error codes of file.look, beside those of the other file calls.
const (
	// LookNotFound: there is nothing of this name.
	LookNotFound = "not_found"
	// LookUnsafePath: the way to it leads through a link that is not followed.
	LookUnsafePath = "unsafe_path"
	// LookOutside: the agent's --file-root or its blocked places keep it from
	// looking there. Commands are not bound by them.
	LookOutside = "outside"
)

// FileLookPayload asks about the file at Path.
type FileLookPayload struct {
	Path string `json:"path"`
	// MaxBytes is how much of the content to return, at most and by default
	// MaxRawChunkBytes.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// Binary asks for Content as a binary frame.
	Binary bool `json:"binary,omitempty"`
}

// WantsBinary implements BinaryRequester.
func (p FileLookPayload) WantsBinary() bool { return p.Binary }

// FileLookResult is a file as it is.
type FileLookResult struct {
	// Path is where the file really is. It is always set.
	Path string `json:"path"`
	// Link is where the entry leads, as it says, when it is a symbolic link. The
	// rest is about the file it leads to then, or, when that was not looked at,
	// empty, and NotFollowed says why, with NotFollowedCode, one of the codes of
	// an error.
	Link            string `json:"link,omitempty"`
	NotFollowed     string `json:"not_followed,omitempty"`
	NotFollowedCode string `json:"not_followed_code,omitempty"`

	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"` // of all of it
	// Content is all of the file, or its beginning when Cut is set.
	Content []byte `json:"content,omitempty"`
	Cut     bool   `json:"cut,omitempty"`
	// Mode has the permission bits with the special ones. Owner and Group are
	// names, or numbers without one.
	Mode  uint32 `json:"mode"`
	Owner string `json:"owner,omitempty"`
	Group string `json:"group,omitempty"`
}

// TakeBinary/PutBinary let Content ride as a binary frame attachment.
func (r *FileLookResult) TakeBinary() []byte {
	data := r.Content
	r.Content = nil
	return data
}

func (r *FileLookResult) PutBinary(b []byte) { r.Content = b }
