// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/cenvero/fleet/internal/safetext"
)

// requestedName is the folder of a run that holds the copy of what it was
// requested with. Whoever decides looks at that copy, and it is what runs: what
// is in the playbook's own folder may have become something else meanwhile.
const requestedName = "requested"

// Bounds on the copies that wait for a decision at one time. Whoever may only ask
// must not be able to fill the disk with requests. Variables so that tests need not.
var (
	maxWaiting            = 200
	maxWaitingBytes int64 = 4 << 30
)

// ErrTooManyWaiting refuses one more request.
var ErrTooManyWaiting = errors.New("too much waits for approval already; approve or reject some of it first")

// roomForOne reports whether one more copy may be made.
func (k *Keeper) roomForOne() error {
	ids, err := k.Runs.IDs()
	if err != nil {
		return err
	}
	count, size := 0, int64(0)
	for _, id := range ids {
		dir, err := k.Copy(id)
		if err != nil {
			continue
		}
		count++
		_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() {
				if info, err := entry.Info(); err == nil {
					size += info.Size()
				}
			}
			return nil // one that is just being removed counts for what is left of it
		})
	}
	if count >= maxWaiting || size >= maxWaitingBytes {
		return ErrTooManyWaiting
	}
	return nil
}

// maxRequestedFiles bounds the files a Requested names.
const maxRequestedFiles = 2000

// ErrNoCopy: the request is from a fleet that did not keep what was asked for.
var ErrNoCopy = errors.New("nothing was kept of what was requested, because the request was made with an older Fleet or has come with a backup; reject it and request the run again")

// Requested is what a run that waits for approval will run.
type Requested struct {
	// Folder is where the copy can be read.
	Folder string `json:"folder"`
	// Playbook is the text of the playbook.
	Playbook string `json:"playbook"`
	// Unusual says that it holds characters that do not show, or make it look
	// different from what will run.
	Unusual bool `json:"unusual_characters,omitempty"`
	// Files are all others that belong to the run, by their path in Folder, and
	// More is how many of them are not named.
	Files []RequestedFile `json:"files"`
	More  int             `json:"more,omitempty"`
	// Changed says that there is something else in the playbook's own folder now,
	// or that this is not known, and ChangedNote why. The copy runs all the same.
	Changed     bool   `json:"changed"`
	ChangedNote string `json:"changed_note,omitempty"`
}

// RequestedFile is one file of it.
type RequestedFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	// Link is where it leads if it is a link, which is always in the folder.
	Link string `json:"link,omitempty"`
}

// Copy returns the folder with the copy of a run that waits for approval.
func (k *Keeper) Copy(id string) (string, error) {
	if !runIDPattern.MatchString(id) {
		return "", ErrNoRun
	}
	dir := k.Runs.Path(id, requestedName)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", ErrNoCopy
	}
	return dir, nil
}

// Forget removes the copy. Nobody needs it once the request is decided about.
func (k *Keeper) Forget(id string) {
	if runIDPattern.MatchString(id) {
		_ = os.RemoveAll(k.Runs.Path(id, requestedName))
	}
}

// Requested describes the copy of a run: the folder it is in, and in that the
// playbook of the given name.
func (k *Keeper) Requested(folder, playbook string) (*Requested, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	text, err := root.ReadFile(filepath.FromSlash(playbook))
	if err != nil {
		return nil, fmt.Errorf("read the copy of the playbook: %w", err)
	}
	r := &Requested{Folder: folder, Playbook: string(text), Unusual: safetext.Terminal(string(text), true) != string(text), Files: []RequestedFile{}}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || name == path.Clean(playbook) {
			return err
		}
		if len(r.Files) >= maxRequestedFiles {
			r.More++
			return nil
		}
		file := RequestedFile{Path: name}
		if entry.Type()&fs.ModeSymlink != 0 {
			file.Link, _ = root.Readlink(filepath.FromSlash(name))
		} else if info, err := entry.Info(); err == nil {
			file.Bytes = info.Size()
		}
		r.Files = append(r.Files, file)
		return nil
	})
	return r, err
}
