// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package userfile changes files that belong to the user and that Fleet writes
// something into: a shell rc file, AGENTS.md, an agent command.
package userfile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// Rewrite replaces the content of a file, which held before when the caller
// read it. A copy of before is kept beside path first and its name
// returned. The new content is written to a temp file and renamed into
// place, so a crash or a full disk never leaves the file cut short. A symlink
// is followed, not replaced, and the file keeps its mode and owner.
func Rewrite(path string, before, after []byte) (backup string, err error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	backup, err = keepCopy(path, before, info)
	if err != nil {
		return "", fmt.Errorf("keep a copy of %s: %w", path, err)
	}
	fail := func(err error) (string, error) {
		_ = os.Remove(backup) // the file itself is unchanged
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".fleet-*")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name()) // gone already after a successful rename
	if err := fill(tmp, after, info); err != nil {
		return fail(err)
	}
	if now, err := os.ReadFile(target); err != nil || !bytes.Equal(now, before) { // #nosec G304 -- the user's own file, resolved above
		return fail(fmt.Errorf("%s changed while it was being updated, so it was left alone; try again", path))
	}
	if err := fsx.Replace(tmp.Name(), target); err != nil {
		return fail(err)
	}
	return backup, nil
}

// Remove deletes a file that held content when the caller read it. With keep, a
// copy is kept beside it and its name returned.
func Remove(path string, content []byte, keep bool) (backup string, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, content) { // #nosec G304 -- the user's own file
		return "", fmt.Errorf("%s changed meanwhile, so it was left alone; try again", path)
	}
	if keep {
		if backup, err = keepCopy(path, content, info); err != nil {
			return "", fmt.Errorf("keep a copy of %s: %w", path, err)
		}
	}
	return backup, os.Remove(path)
}

// Keep writes what a file holds to a new one beside it, and returns its name.
func Keep(path string, content []byte) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return keepCopy(path, content, info)
}

// keepCopy writes content to a new file beside path, never over an
// existing one. The name does not end like the original, so no program that
// loads *.md or *.zsh picks it up.
func keepCopy(path string, content []byte, like os.FileInfo) (string, error) {
	base := path + ".fleet-backup-" + time.Now().Format("20060102-150405")
	for n := 1; ; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- beside the user's own file
		if errors.Is(err, fs.ErrExist) && n < 1000 {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := fill(f, content, like); err != nil {
			_ = os.Remove(name)
			return "", err
		}
		return name, nil
	}
}

// fill writes content to f, gives it the mode and owner of like, and
// closes it.
func fill(f *os.File, content []byte, like os.FileInfo) error {
	_, err := f.Write(content)
	if err == nil {
		err = matchOwner(f, like)
	}
	if err == nil {
		err = f.Chmod(like.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Write makes a file that holds content, with its folder, or replaces one that is
// Fleet's own.
func Write(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return fsx.WritePrivate(path, content)
}

// Read reads a file that may not exist yet. Only a path with nothing
// there counts as missing: a file that cannot be read, or a symlink to
// nowhere, is an error, never a reason to write a new file over it.
func Read(path string) (content []byte, exists bool, err error) {
	content, err = os.ReadFile(path) // #nosec G304 -- operator-selected file
	if err == nil {
		return content, true, nil
	}
	if _, lerr := os.Lstat(path); errors.Is(lerr, fs.ErrNotExist) {
		return nil, false, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, fmt.Errorf("%s is a symlink to a file that does not exist", path)
	}
	return nil, false, err
}

// hasMarkerLine reports whether text has marker on a line of its own, in one
// of the forms Fleet writes. Names may be prefixes of each other ("web" and
// "web2"), so the whole line has to match.
func hasMarkerLine(text, marker string) bool {
	for _, line := range strings.Split(text, "\n") {
		if l := strings.TrimSpace(line); l == "# "+marker || l == "# >>> "+marker+" >>>" {
			return true
		}
	}
	return false
}

// AppendOnce appends content to a file of the user, such as a shell rc file, if
// marker isn't already present. Returns whether it added anything.
func AppendOnce(path, marker, content string) (bool, error) {
	existing, err := os.ReadFile(path) // #nosec G304 -- the operator's own shell rc file
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if hasMarkerLine(string(existing), marker) {
		return false, nil
	}
	// Create any missing parent directory owner-only (0700): it may sit under the
	// controller's config tree and hold automation data. The rc file itself is
	// only appended to, never created with broadened perms.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- the operator's own shell rc file
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.WriteString("\n" + content)
	return err == nil, err
}
