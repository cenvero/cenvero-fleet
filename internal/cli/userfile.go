// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// rewriteUserFile replaces the content of a file that belongs to the user (a
// shell rc file, AGENTS.md, an agent command), which held before when the
// caller read it. A copy of before is kept beside path first and its name
// returned. The new content is written to a temp file and renamed into
// place, so a crash or a full disk never leaves the file cut short. A symlink
// is followed, not replaced, and the file keeps its mode and owner.
func rewriteUserFile(path string, before, after []byte) (backup string, err error) {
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
	backup, err = backupUserFile(path, before, info)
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
	if err := fillUserFile(tmp, after, info); err != nil {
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

// backupUserFile writes content to a new file beside path, never over an
// existing one. The name does not end like the original, so no program that
// loads *.md or *.zsh picks it up.
func backupUserFile(path string, content []byte, like os.FileInfo) (string, error) {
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
		if err := fillUserFile(f, content, like); err != nil {
			_ = os.Remove(name)
			return "", err
		}
		return name, nil
	}
}

// fillUserFile writes content to f, gives it the mode and owner of like, and
// closes it.
func fillUserFile(f *os.File, content []byte, like os.FileInfo) error {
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

// readUserFile reads a file that may not exist yet. Only a path with nothing
// there counts as missing: a file that cannot be read, or a symlink to
// nowhere, is an error, never a reason to write a new file over it.
func readUserFile(path string) (content []byte, exists bool, err error) {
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
