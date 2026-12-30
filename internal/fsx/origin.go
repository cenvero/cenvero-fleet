// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import "os"

// MarkForeign notes on an opened file that it comes from another computer, as a
// browser does for what it downloads: the system then asks before it runs it. It
// is a note for the system and not a protection of ours, so a disk that can't hold
// it is no reason to refuse the file. Linux has nothing that reads such a note.
func MarkForeign(f *os.File) {
	if !marks {
		return
	}
	info, err := f.Stat()
	if err != nil {
		return
	}
	// What nobody may write to can't be marked either, not even through a file
	// that is open for writing.
	if mode := info.Mode(); mode&0o200 == 0 && f.Chmod(mode|0o200) == nil {
		defer func() { _ = f.Chmod(mode) }()
	}
	markForeign(f)
}

// CarryMark marks to when from is marked. A copy, or what comes out of an archive,
// is not from here either.
func CarryMark(from, to *os.File) {
	if IsForeign(from) {
		MarkForeign(to)
	}
}

// IsForeign reports whether an opened file has the mark.
func IsForeign(f *os.File) bool { return isForeign(f) }
