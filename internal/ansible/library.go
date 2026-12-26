// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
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

// Folder is a folder of playbooks that the user registered.
type Folder struct {
	Path      string         `json:"path"`
	Name      string         `json:"name"`
	Playbooks []PlaybookInfo `json:"playbooks"`
	Error     string         `json:"error,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
}

// PlaybookInfo describes a playbook in the library.
type PlaybookInfo struct {
	Path       string     `json:"path"`
	Name       string     `json:"name"` // relative to the folder
	Plays      []playInfo `json:"plays"`
	Prompts    bool       `json:"prompts"`
	ModifiedAt time.Time  `json:"modified_at"`
	LastRun    *LastRun   `json:"last_run,omitempty"`
}

// LastRun is a playbook's most recent run.
type LastRun struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Check     bool      `json:"check"`
	CreatedAt time.Time `json:"created_at"`
}

// library is the list of registered folders, <config dir>/data/ansible/library.json.
type library struct{ path string }

type libraryDocument struct {
	Folders []string `json:"folders"`
}

func (l library) read() (libraryDocument, error) {
	var doc libraryDocument
	data, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("read the playbook library %s: %w", l.path, err)
	}
	return doc, nil
}

func (l library) update(change func(*libraryDocument) error) error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(l.path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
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
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return fsx.Replace(tmp, l.path)
}

// add registers a folder and returns its absolute path.
func (l library) add(path string) (string, error) {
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

func (l library) remove(path string) (string, error) {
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

// contains reports whether path is in a registered folder, links resolved.
func (l library) contains(path string) (bool, error) {
	doc, err := l.read()
	if err != nil {
		return false, err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, nil
	}
	for _, folder := range doc.Folders {
		if base, err := filepath.EvalSymlinks(folder); err == nil {
			if rel, err := filepath.Rel(base, target); err == nil && filepath.IsLocal(rel) {
				return true, nil
			}
		}
	}
	return false, nil
}

// scan looks for the playbooks in a folder.
func scan(path string) Folder {
	folder := Folder{Path: path, Name: filepath.Base(path), Playbooks: []PlaybookInfo{}}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		folder.Error = "the folder does not exist"
		return folder
	}
	entries := 0
	err := filepath.WalkDir(path, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() && file != path {
				return fs.SkipDir // one that cannot be read
			}
			return err
		}
		if entries++; entries > maxLibraryEntries || len(folder.Playbooks) >= maxLibraryPlaybooks {
			folder.Truncated = true
			return fs.SkipAll
		}
		rel, _ := filepath.Rel(path, file)
		if entry.IsDir() {
			if file != path && (holdsNoPlaybooks(entry.Name()) || strings.Count(rel, string(filepath.Separator)) >= maxLibraryDepth-1) {
				return fs.SkipDir
			}
			return nil
		}
		if ext := strings.ToLower(filepath.Ext(file)); ext != ".yml" && ext != ".yaml" {
			return nil
		}
		plays, prompts, ok := readPlays(file)
		if !ok {
			return nil
		}
		info := PlaybookInfo{Path: file, Name: filepath.ToSlash(rel), Plays: plays, Prompts: prompts}
		if stat, err := entry.Info(); err == nil {
			info.ModifiedAt = stat.ModTime().UTC().Truncate(time.Second)
		}
		folder.Playbooks = append(folder.Playbooks, info)
		return nil
	})
	if err != nil {
		folder.Error = err.Error()
	}
	return folder
}

// holdsNoPlaybooks names the folders of an Ansible project that contain YAML
// files of other kinds, and folders that are not worth reading.
func holdsNoPlaybooks(name string) bool {
	switch name {
	case "roles", "group_vars", "host_vars", "vars", "tasks", "handlers", "templates", "files",
		"collections", "ansible_collections", "molecule", "node_modules", "venv":
		return true
	}
	return strings.HasPrefix(name, ".")
}
