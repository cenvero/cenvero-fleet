// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package helpers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/internal/userfile"
)

// What an earlier Fleet wrote is replaced without a question, also through a link
// the user has made of the file.
func TestAnEarlierTextIsReplaced(t *testing.T) {
	home, config := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p, _ := Find("codex")
	files, err := p.Files("")
	if err != nil {
		t.Fatal(err)
	}
	dotfile := filepath.Join(home, "dotfiles", "fleet.md")
	if err := userfile.Write(dotfile, []byte("earlier")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(files[0].Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfile, files[0].Path); err != nil {
		t.Skip(err)
	}
	remember(config, File{Path: files[0].Path, Text: "earlier"})
	if state, _, err := p.Look(config); state != StateOld || err != nil {
		t.Errorf("%s, %v", state, err)
	}
	if _, copies, err := p.Install(config, "", false); err != nil || len(copies) != 0 {
		t.Fatalf("%v, %v", copies, err)
	}
	if data, _ := os.ReadFile(dotfile); string(data) != files[0].Text {
		t.Errorf("the linked file holds %q", data)
	}
	if left, _ := filepath.Glob(files[0].Path + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if state, _, _ := p.Look(config); state != StateCurrent {
		t.Error(state)
	}
}
