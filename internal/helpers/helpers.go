// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package helpers teaches coding agents on this computer how to use Fleet: it
// writes the files in which they look for instructions, and takes them away
// again. `fleet skill` and the apps use it.
package helpers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/userfile"
)

// File is one that a program reads.
type File struct {
	Path string
	Text string
}

// own reports whether the file is in a folder of Fleet's own. The others are
// beside those of the user, who may have made a link of one.
func (f File) own() bool { return filepath.Base(filepath.Dir(f.Path)) == "cenvero-fleet" }

// write puts the text into the file, which held content before. A copy of that is
// kept with keep.
func (f File) write(content []byte, exists, keep bool) (kept string, err error) {
	if exists && !f.own() {
		if kept, err = userfile.Rewrite(f.Path, content, []byte(f.Text)); err != nil || keep {
			return kept, err
		}
		return "", os.Remove(kept)
	}
	if keep {
		if kept, err = userfile.Keep(f.Path, content); err != nil {
			return "", err
		}
	}
	return kept, userfile.Write(f.Path, []byte(f.Text))
}

// Program is a coding agent.
type Program struct {
	ID, Name string
	// folder is where it keeps its own files, in the user's home, and binary what
	// it is started with.
	folder, binary string
	files          func(base string) []File
}

var programs = []Program{
	{ID: "claude", Name: "Claude Code", folder: ".claude", binary: "claude", files: func(base string) []File {
		return []File{{filepath.Join(base, "commands", "fleet.md"), claudeCommand()}, {filepath.Join(base, "skills", "cenvero-fleet", "SKILL.md"), claudeSkill()}}
	}},
	{ID: "codex", Name: "Codex", folder: ".codex", binary: "codex", files: func(base string) []File {
		return []File{{filepath.Join(base, "prompts", "fleet.md"), codexPrompt()}}
	}},
}

// Programs lists the ones Fleet knows.
func Programs() []Program { return slices.Clone(programs) }

// Find returns the program with that ID.
func Find(id string) (Program, bool) {
	i := slices.IndexFunc(programs, func(p Program) bool { return p.ID == id })
	if i < 0 {
		return Program{}, false
	}
	return programs[i], true
}

// Files are those it reads, below base or, when that is "", in the user's home.
func (p Program) Files(base string) ([]File, error) {
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		base = filepath.Join(home, p.folder)
	}
	return p.files(base), nil
}

// Found reports whether the program is on this computer: it can be started, or
// has kept something in the user's home.
func (p Program) Found() bool {
	if _, err := exec.LookPath(p.binary); err == nil {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	// A folder that has nothing but what Fleet put there says nothing.
	entries, _ := os.ReadDir(filepath.Join(home, p.folder))
	for _, e := range entries {
		if !slices.Contains([]string{"commands", "skills", "prompts"}, e.Name()) {
			return true
		}
	}
	return false
}

// States of the files of a program.
const (
	StateNone    = "none"
	StateCurrent = "current"
	StateOld     = "old"     // as an earlier Fleet has written them
	StateChanged = "changed" // somebody has changed one, or it is not Fleet's
)

// Path is the file in which Fleet remembers what it has written, by its sum.
func Path(configDir string) string { return filepath.Join(configDir, "data", "helpers.json") }

func written(configDir string) map[string]string {
	out := map[string]string{}
	if data, err := os.ReadFile(Path(configDir)); err == nil { // #nosec G304 -- fixed file beneath the controller data directory
		_ = json.Unmarshal(data, &out) // one that is broken only means a question more
	}
	return out
}

func sum(text string) string {
	s := sha256.Sum256([]byte(text))
	return hex.EncodeToString(s[:])
}

// remember notes what a file holds now, "" for one that is gone. Best effort: it
// saves a question.
func remember(configDir string, file File) {
	if configDir == "" {
		return
	}
	known := written(configDir)
	if known[file.Path] = sum(file.Text); file.Text == "" {
		delete(known, file.Path)
	}
	if data, err := json.MarshalIndent(known, "", "  "); err == nil {
		_ = fsx.WritePrivate(Path(configDir), data)
	}
}

// stateOf looks at one file.
func stateOf(file File, known map[string]string) (state string, content []byte, err error) {
	content, exists, err := userfile.Read(file.Path)
	switch {
	case err != nil:
		return StateChanged, nil, err
	case !exists:
		return StateNone, nil, nil
	case string(content) == file.Text:
		return StateCurrent, content, nil
	case known[file.Path] == sum(string(content)):
		return StateOld, content, nil
	}
	return StateChanged, content, nil
}

// Look says how the files of a program are, and which somebody has changed.
func (p Program) Look(configDir string) (state string, changed []string, err error) {
	files, err := p.Files("")
	if err != nil {
		return "", nil, err
	}
	known := written(configDir)
	states := map[string]bool{}
	for _, file := range files {
		one, _, _ := stateOf(file, known)
		if states[one] = true; one == StateChanged {
			changed = append(changed, file.Path)
		}
	}
	switch {
	case states[StateChanged]:
		return StateChanged, changed, nil
	case states[StateOld] || states[StateNone] && states[StateCurrent]:
		return StateOld, nil, nil
	case states[StateNone]:
		return StateNone, nil, nil
	}
	return StateCurrent, nil, nil
}

// ChangedError refuses to touch files that are not as Fleet has written them.
type ChangedError struct{ Files []string }

func (e *ChangedError) Error() string {
	return "these are not as Fleet has written them: " + strings.Join(e.Files, ", ")
}

// Install writes the files of a program. Unless force is set, it writes none when
// one of them is there and not Fleet's. Of such a file a copy is kept beside it.
func (p Program) Install(configDir, base string, force bool) (paths, copies []string, err error) {
	files, err := p.Files(base)
	if err != nil {
		return nil, nil, err
	}
	known := written(configDir)
	contents, states := make([][]byte, len(files)), make([]string, len(files))
	var changed []string
	for i, file := range files {
		if states[i], contents[i], err = stateOf(file, known); err != nil {
			return nil, nil, fmt.Errorf("%s was left unchanged: %w", file.Path, err)
		}
		if states[i] == StateChanged {
			changed = append(changed, file.Path)
		}
	}
	if len(changed) > 0 && !force {
		return nil, nil, &ChangedError{Files: changed}
	}
	for i, file := range files {
		if states[i] != StateCurrent {
			kept, err := file.write(contents[i], states[i] != StateNone, states[i] == StateChanged)
			if err != nil {
				return paths, copies, err
			}
			if kept != "" {
				copies = append(copies, kept)
			}
		}
		remember(configDir, file)
		paths = append(paths, file.Path)
	}
	return paths, copies, nil
}

// Remove deletes the files of a program, and the folder Fleet made for one.
// Unless force is set, it deletes none when one is not Fleet's. Of such a file a
// copy is kept beside it.
func (p Program) Remove(configDir string, force bool) (copies []string, err error) {
	files, err := p.Files("")
	if err != nil {
		return nil, err
	}
	known := written(configDir)
	contents, states := make([][]byte, len(files)), make([]string, len(files))
	var changed []string
	for i, file := range files {
		if states[i], contents[i], err = stateOf(file, known); err != nil {
			return nil, fmt.Errorf("%s was left unchanged: %w", file.Path, err)
		}
		if states[i] == StateChanged {
			changed = append(changed, file.Path)
		}
	}
	if len(changed) > 0 && !force {
		return nil, &ChangedError{Files: changed}
	}
	for i, file := range files {
		if states[i] == StateNone {
			continue
		}
		kept, err := userfile.Remove(file.Path, contents[i], states[i] == StateChanged)
		if err != nil {
			return copies, err
		}
		if kept != "" {
			copies = append(copies, kept)
		}
		remember(configDir, File{Path: file.Path})
		if file.own() {
			_ = os.Remove(filepath.Dir(file.Path)) // only when nothing is in it
		}
	}
	return copies, nil
}
