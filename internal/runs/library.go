// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

const (
	maxLibraryDepth     = 5
	maxLibraryPlaybooks = 500
	maxLibraryEntries   = 50_000
)

// Folder is a folder of playbooks, which P describes.
type Folder[P any] struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// Own marks the folder Fleet itself made for playbooks.
	Own       bool   `json:"own,omitempty"`
	Playbooks []P    `json:"playbooks"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Library is the list of folders the user registered, kept in the file Path.
type Library struct{ Path string }

type libraryDocument struct {
	Folders []string `json:"folders"`
}

func (l Library) read() (libraryDocument, error) {
	var doc libraryDocument
	data, err := fsx.ReadFile(l.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("read the playbook library %s: %w", l.Path, err)
	}
	return doc, nil
}

// Folders returns the registered folders.
func (l Library) Folders() ([]string, error) {
	doc, err := l.read()
	return doc.Folders, err
}

func (l Library) modified() (time.Time, bool) {
	info, err := os.Stat(l.Path)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

func (l Library) update(change func(*libraryDocument) error) error {
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(l.Path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = fsx.Unlock(lock) }()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if ok, err := fsx.TryLock(lock); err != nil {
			return err
		} else if ok {
			break
		}
		if time.Since(start) > 5*time.Second {
			return errors.New("the playbook library is locked by another fleet process")
		}
	}
	doc, err := l.read()
	if err != nil {
		return err
	}
	if err := change(&doc); err != nil {
		return err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := l.Path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return fsx.Replace(tmp, l.Path)
}

// Add registers a folder and returns its absolute path.
func (l Library) Add(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, errors.Unwrap(err))
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", path)
	}
	return path, l.update(func(doc *libraryDocument) error {
		if !slices.Contains(doc.Folders, path) {
			doc.Folders = append(doc.Folders, path)
		}
		return nil
	})
}

// Remove forgets a folder and returns its absolute path.
func (l Library) Remove(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return path, l.update(func(doc *libraryDocument) error {
		i := slices.Index(doc.Folders, path)
		if i < 0 {
			return fmt.Errorf("%s is not in the playbook library", path)
		}
		doc.Folders = slices.Delete(doc.Folders, i, i+1)
		return nil
	})
}

// Contains reports whether path is in a registered folder, links resolved.
func (l Library) Contains(path string) (bool, error) {
	doc, err := l.read()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(doc.Folders, func(folder string) bool { return Within(folder, path) }), nil
}

// Within reports whether path is in folder, links resolved.
func Within(folder, path string) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	base, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(base, target)
	return err == nil && filepath.IsLocal(rel)
}

// Scan looks for the playbooks in a folder. skip names folders in it that hold
// none. read describes a YAML file, whose name relative to the folder it is
// given, and reports whether it is a playbook.
func Scan[P any](path string, skip func(name string) bool, read func(file, name string, modified time.Time) (P, bool)) Folder[P] {
	folder := Folder[P]{Path: path, Name: filepath.Base(path), Playbooks: []P{}}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		folder.Error = "the folder does not exist"
		return folder
	}
	err := walk(path, skip, func(file, name string, entry fs.DirEntry) bool {
		if len(folder.Playbooks) >= maxLibraryPlaybooks {
			return false
		}
		var modified time.Time
		if stat, err := entry.Info(); err == nil {
			modified = stat.ModTime().UTC().Truncate(time.Second)
		}
		if playbook, ok := read(file, name, modified); ok {
			folder.Playbooks = append(folder.Playbooks, playbook)
		}
		return true
	})
	if errors.Is(err, errTooMany) {
		folder.Truncated = true
	} else if err != nil {
		folder.Error = err.Error()
	}
	return folder
}

// Stamp says in a short text which playbooks there are in a folder, how large
// they are and when they were changed. It reads no file.
func Stamp(path string, skip func(name string) bool) string {
	sum := sha256.New()
	_ = walk(path, skip, func(_, name string, entry fs.DirEntry) bool {
		if stat, err := entry.Info(); err == nil {
			fmt.Fprintf(sum, "%s\x00%d\x00%d\x00", name, stat.Size(), stat.ModTime().UnixNano())
		}
		return true
	})
	return string(sum.Sum(nil))
}

var errTooMany = errors.New("there are too many files")

// walk calls each with the YAML files in a folder that may be playbooks, until
// it returns false. Too many are errTooMany.
func walk(path string, skip func(name string) bool, each func(file, name string, entry fs.DirEntry) bool) error {
	entries := 0
	return filepath.WalkDir(path, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() && file != path {
				return fs.SkipDir // one that cannot be read
			}
			return err
		}
		if entries++; entries > maxLibraryEntries {
			return errTooMany
		}
		rel, _ := filepath.Rel(path, file)
		if entry.IsDir() {
			if file != path && (skip(entry.Name()) || strings.Count(rel, string(filepath.Separator)) >= maxLibraryDepth-1) {
				return fs.SkipDir
			}
			return nil
		}
		if ext := strings.ToLower(filepath.Ext(file)); ext != ".yml" && ext != ".yaml" {
			return nil
		}
		if !each(file, filepath.ToSlash(rel), entry) {
			return errTooMany
		}
		return nil
	})
}
