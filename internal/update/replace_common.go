// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// replacedNotDurableError reports that a replacement HAS happened (the new
// file is at the target path) but the directory holding it could not be
// flushed afterwards. Callers treat it as a success with a warning: undoing a
// completed swap because of a durability report would turn a working update
// into a misreported failure.
type replacedNotDurableError struct{ err error }

func (e *replacedNotDurableError) Error() string {
	return fmt.Sprintf("the file was replaced, but flushing its directory failed: %v", e.err)
}

func (e *replacedNotDurableError) Unwrap() error { return e.err }

// splitReplaceError separates a replace error into a warning (the target was
// replaced, durability unconfirmed) and a real failure (the target was not
// replaced).
func splitReplaceError(path string, err error) (string, error) {
	if err == nil {
		return "", nil
	}
	var notDurable *replacedNotDurableError
	if errors.As(err, &notDurable) {
		return fmt.Sprintf("warning: %s was replaced, but its directory could not be flushed to disk (%v); a power loss right now could undo the change", path, notDurable.err), nil
	}
	return "", err
}

// fileMoveFunc renames source to target; replace allows replacing an
// existing target.
type fileMoveFunc func(source, target string, replace bool) error

// replaceAside installs staged at target for a platform where a target that
// is in use (a running executable on Windows) can be renamed but not
// replaced. It first tries to replace target directly, which works whenever
// nothing runs from it. Otherwise it renames target to a fresh
// <target>.old-<n> name, moves staged into place, and on failure moves the
// original back. The renamed original is removed when possible; while a
// process still runs from it, it stays until a later cleanupReplacedFiles.
func replaceAside(staged, target string, move fileMoveFunc, remove func(string) error) error {
	directErr := move(staged, target, true)
	if directErr == nil {
		return nil
	}
	oldPath, err := reserveReplacedName(target)
	if err != nil {
		return errors.Join(directErr, err)
	}
	targetExisted := true
	if err := move(target, oldPath, false); err != nil {
		if !os.IsNotExist(err) {
			return errors.Join(directErr, fmt.Errorf("move %s aside: %w", target, err))
		}
		targetExisted = false
	}
	if err := move(staged, target, true); err != nil {
		if targetExisted {
			if restoreErr := move(oldPath, target, true); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("restore original executable after replacement failure (it is at %s): %w", oldPath, restoreErr))
			}
		}
		return err
	}
	if targetExisted {
		_ = remove(oldPath)
	}
	return nil
}

// maxReplacedNames bounds the search for a free <target>.old-<n> name.
const maxReplacedNames = 1000

// reserveReplacedName returns the first <target>.old-<n> that does not exist.
// A unique name means an old executable another process still runs from never
// blocks the next replacement.
func reserveReplacedName(target string) (string, error) {
	for n := 1; n <= maxReplacedNames; n++ {
		name := target + ".old-" + strconv.Itoa(n)
		if _, err := os.Lstat(name); os.IsNotExist(err) {
			return name, nil
		}
	}
	return "", fmt.Errorf("no free name to move %s aside (remove old %s.old-* files)", target, filepath.Base(target))
}

// isReplacedName reports whether name is a file replaceAside leaves next to
// the executable called base: <base>.old (older releases) or <base>.old-<n>.
func isReplacedName(base, name string) bool {
	if name == base+".old" {
		return true
	}
	rest, ok := strings.CutPrefix(name, base+".old-")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// cleanupReplacedFiles removes the old executables earlier replacements moved
// aside next to target. Ones still in use cannot be removed yet and are left
// for a later run.
func cleanupReplacedFiles(target string, remove func(string) error) {
	dir, base := filepath.Split(target)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && isReplacedName(base, entry.Name()) {
			_ = remove(filepath.Join(dir, entry.Name()))
		}
	}
}
