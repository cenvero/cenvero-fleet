// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package drift compares files of servers with how they were when they were
// captured. `fleet drift` and the apps use it.
package drift

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/textdiff"
)

// States of a file.
const (
	Unchanged = "unchanged"
	Changed   = "changed"
	Missing   = "missing"
	// Unknown: Fleet does not look, as somebody could have led the name to another
	// file, and nothing says that this was otherwise when it was captured.
	Unknown = "unknown"
)

// File is a file as it is now, compared with its baseline.
type File struct {
	Seen
	State string
	// Why is why it is missing or not known, or why a link was not followed.
	Why string
	// Changes says in words what is different besides the content.
	Changes []string
	// SameContent: that is as it was. Partial: as far as the baseline can tell,
	// which covers only part of a large or non-UTF-8 file.
	SameContent, Partial bool
}

// Look looks at a file again and compares it. An error says that nothing is
// known about the file.
func Look(ctx context.Context, app *core.App, server, path string, entry core.BaselineEntry) (File, error) {
	seen, err := See(ctx, app, server, path)
	var refused *ReadError
	if errors.As(err, &refused) {
		return File{State: absent(refused, entry), Why: refused.Error()}, nil
	} else if err != nil {
		return File{}, err
	}
	return compare(seen, entry), nil
}

// absent is the state of a file the server cannot read, for the reason why. A
// name that was safe when it was captured, and leads through somebody's link now,
// does not lead to that file any more.
func absent(why *ReadError, entry core.BaselineEntry) string {
	if why.unsafe && (why.old || !entry.Whole()) {
		return Unknown
	}
	return Missing
}

func compare(seen Seen, entry core.BaselineEntry) File {
	file := File{Seen: seen, State: Changed, Changes: changes(entry, seen)}
	if why := seen.notFollowed; why != nil {
		file.Why = "it is a link to " + seen.Link + ", but " + why.Error()
		if len(file.Changes) == 0 { // the link is as it was, or it is not known whether it is
			file.State = absent(why, entry)
		}
		return file
	}
	file.SameContent = seen.Sum == entry.SHA256
	if !file.SameContent && samePart(seen.Content, entry) {
		file.SameContent, file.Partial = true, true
	}
	if file.SameContent && len(file.Changes) == 0 {
		file.State = Unchanged
	}
	return file
}

// samePart reports whether content is what an older fleet recorded of a large or
// non-UTF-8 file: it hashed the text it received, not the file.
func samePart(content string, entry core.BaselineEntry) bool {
	if Exact(entry.Content) || core.HashContent(entry.Content) != entry.SHA256 {
		return false
	}
	if content == entry.Content {
		return true
	}
	// How much of a large file arrives differs between agents.
	now, cut := strings.CutSuffix(content, "\n"+CutText)
	was, wasCut := strings.CutSuffix(entry.Content, "\n"+CutText)
	return cut && wasCut && (strings.HasPrefix(now, was) || strings.HasPrefix(was, now))
}

// NotFollowedError: a file cannot be looked after under a name that leads
// elsewhere at somebody's will.
type NotFollowedError struct{ Link, Why string }

func (e *NotFollowedError) Error() string {
	return "it is a link to " + e.Link + ", but " + e.Why + "; name the file itself"
}

// Followed is false for a link when what it leads to was not looked at.
func (s Seen) Followed() bool { return s.notFollowed == nil }

// Entry is what is recorded of a file that is as it should be now.
func (s Seen) Entry() (core.BaselineEntry, error) {
	if s.notFollowed != nil {
		return core.BaselineEntry{}, &NotFollowedError{Link: s.Link, Why: s.notFollowed.Error()}
	}
	return core.BaselineEntry{SHA256: s.Sum, Content: s.Content, Mode: s.Mode, Owner: s.Owner, Group: s.Group, Link: s.Link}, nil
}

// Stamp changes with anything that is there of the file. As Entry.Stamp of the
// baseline, it is the hash of the content when only that is known.
func (s Seen) Stamp() string {
	if entry, err := s.Entry(); err == nil {
		return entry.Stamp()
	}
	return core.HashContent("link " + s.Link)
}

// Capture looks at a file and returns what is recorded of it.
func Capture(ctx context.Context, app *core.App, server, path string) (core.BaselineEntry, error) {
	seen, err := See(ctx, app, server, path)
	if err != nil {
		return core.BaselineEntry{}, err
	}
	return seen.Entry()
}

// An agent returns at most MaxText of a command's output, and at most
// that much for the whole encoded reply. It marks the cut with CutText.
const (
	MaxText = 16 << 20
	CutText = "[output truncated: exceeded 16 MiB limit]"
)

// Exact reports whether text, received as a command's output, is
// certain to be what the server's file holds: not cut, and without the U+FFFD
// that stands for each byte that is not UTF-8.
func Exact(text string) bool {
	return len(text) < MaxText && !strings.HasSuffix(text, CutText) && !strings.ContainsRune(text, utf8.RuneError)
}

// Lines returns a simple unified-style line diff between old and new.
// Common leading/trailing lines are elided; the differing region is shown with
// '-' (baseline) and '+' (current) prefixes. It is intentionally small (an LCS
// is overkill for config-file drift); equal files produce no lines.
func Lines(oldText, newText string) []string {
	oldLines := textdiff.SplitLines(oldText)
	newLines := textdiff.SplitLines(newText)

	// Trim the common prefix.
	start := 0
	for start < len(oldLines) && start < len(newLines) && oldLines[start] == newLines[start] {
		start++
	}
	// Trim the common suffix (not past the prefix).
	endOld, endNew := len(oldLines), len(newLines)
	for endOld > start && endNew > start && oldLines[endOld-1] == newLines[endNew-1] {
		endOld--
		endNew--
	}

	var diff []string
	for i := start; i < endOld; i++ {
		diff = append(diff, "- "+oldLines[i])
	}
	for i := start; i < endNew; i++ {
		diff = append(diff, "+ "+newLines[i])
	}
	return diff
}
