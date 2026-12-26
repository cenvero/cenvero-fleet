// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/runs"
)

// Folder is a folder of playbooks that the user registered.
type Folder = runs.Folder[PlaybookInfo]

// PlaybookInfo describes a playbook in the library.
type PlaybookInfo struct {
	Path       string     `json:"path"`
	Name       string     `json:"name"` // relative to the folder
	Plays      []playInfo `json:"plays"`
	Prompts    bool       `json:"prompts"`
	ModifiedAt time.Time  `json:"modified_at"`
	LastRun    *LastRun   `json:"last_run,omitempty"`
}

// scan looks for the playbooks in a folder.
func scan(path string) Folder {
	return runs.Scan(path, holdsNoPlaybooks, func(file, name string, modified time.Time) (PlaybookInfo, bool) {
		plays, prompts, ok := readPlays(file)
		return PlaybookInfo{Path: file, Name: name, Plays: plays, Prompts: prompts, ModifiedAt: modified}, ok
	})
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
