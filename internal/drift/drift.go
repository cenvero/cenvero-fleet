// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package drift compares files of servers with how they were when they were
// captured. `fleet drift` and the apps use it.
package drift

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/textdiff"
	"github.com/cenvero/fleet/pkg/proto"
)

// States of a file.
const (
	Unchanged = "unchanged"
	Changed   = "changed"
	Missing   = "missing"
)

// File is a file as it is now, compared with its baseline.
type File struct {
	State string
	// Content and Sum are what the server has. Content is all of it only when
	// Exact says so.
	Content, Sum string
	// Partial: as far as the baseline can tell, which covers only part of a large
	// or non-UTF-8 file.
	Partial bool
	// Why is the server's reason for a missing file.
	Why string
}

// Look reads a file again and compares it. An error says that nothing is known
// about the file.
func Look(ctx context.Context, app *core.App, server, path string, entry core.BaselineEntry) (File, error) {
	content, sum, err := Read(ctx, app, server, path)
	var refused *ReadError
	switch {
	case errors.As(err, &refused):
		return File{State: Missing, Why: refused.Error()}, nil
	case err != nil:
		return File{}, err
	case sum == entry.SHA256:
		return File{State: Unchanged, Content: content, Sum: sum}, nil
	case content == entry.Content && !Exact(content) && core.HashContent(entry.Content) == entry.SHA256:
		// An older fleet hashed the text it received, not the file.
		return File{State: Unchanged, Content: content, Sum: sum, Partial: true}, nil
	}
	return File{State: Changed, Content: content, Sum: sum}, nil
}

// ReadError is the server's answer that it cannot read a file, as
// opposed to a server that could not be asked.
type ReadError struct{ msg string }

func (e *ReadError) Error() string { return e.msg }

// Read fetches the content of a path on a server via `cat`, and the
// sha256 of the file. The path is single-quote shell-escaped so spaces or
// metacharacters are safe, AND it is passed after a `--` end-of-options marker
// so a flag-shaped path (e.g. "--help", "-n") cannot be parsed by `cat` as an
// OPTION — shell-quoting prevents word splitting, not option parsing, so the
// `--` guard is what actually contains it. A file `cat` cannot read is a
// *ReadError.
func Read(ctx context.Context, app *core.App, server, path string) (content, sum string, err error) {
	res, err := execRead(ctx, app, server, "cat -- "+core.ShellQuote(path))
	if err != nil {
		return "", "", err
	}
	if Exact(res.Stdout) {
		return res.Stdout, core.HashContent(res.Stdout), nil
	}
	sum, err = remoteSum(ctx, app, server, path)
	return res.Stdout, sum, err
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

// remoteSum has the server hash the file at path. The path is a redirect,
// not an argument, so no tool can take it for an option or escape it.
func remoteSum(ctx context.Context, app *core.App, server, path string) (string, error) {
	res, err := execRead(ctx, app, server, "f="+core.ShellQuote(path)+"; "+
		`if command -v sha256sum >/dev/null 2>&1; then sha256sum < "$f"; `+
		`elif command -v shasum >/dev/null 2>&1; then shasum -a 256 < "$f"; `+
		`elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 -r < "$f"; `+
		`else exit 127; fi`)
	if err != nil {
		return "", err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(res.Stdout), " ")
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != sha256.Size {
		return "", fmt.Errorf("the server's sha256 tool gave an unexpected answer: %.80q", res.Stdout)
	}
	return strings.ToLower(sum), nil
}

// execRead runs a command that reads a file. A command that ran and
// failed is a *ReadError; every other error says nothing about the file.
func execRead(ctx context.Context, app *core.App, server, command string) (proto.ExecResult, error) {
	res, err := app.ExecCommandContext(ctx, server, command)
	switch {
	case err != nil:
		return res, err
	case res.TimedOut:
		return res, errors.New("the server took too long to read it")
	case res.ExitCode == 0:
		return res, nil
	}
	msg := strings.TrimSpace(res.Stderr)
	switch {
	case res.ExitCode == 126 || res.ExitCode == 127:
		// The shell found no tool to read the file with.
		if msg == "" {
			msg = "it needs sha256sum, shasum or openssl to hash a file that is large or not UTF-8 text"
		}
		return res, fmt.Errorf("the server cannot run the command: %s", msg)
	case res.ExitCode < 0 || res.ExitCode > 128:
		return res, fmt.Errorf("the command was stopped (exit code %d)", res.ExitCode)
	case msg == "":
		msg = fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return res, &ReadError{msg: msg}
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
