// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build linux || darwin

package tui

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// specialFiles makes a FIFO and a symlink to a character device in a new
// folder and returns the folder.
func specialFiles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := os.Symlink(os.DevNull, filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// FND-0616: the preview opened whatever the cursor rested on. A FIFO blocked
// the open forever and a device was read as a file.
func TestPreviewRefusesSpecialFiles(t *testing.T) {
	t.Parallel()
	dir := specialFiles(t)
	pane := paneState{pathStyle: core.NativePathStyle(), cwd: dir}
	for _, name := range []string{"pipe", "notes.txt"} {
		var d *previewData
		within(t, 3*time.Second, "previewing "+name, func() {
			d = buildPreview(nil, pane, fileItem{name: name}, "k")
		})
		if len(d.lines) != 0 || !strings.Contains(d.note, "not a regular file") {
			t.Fatalf("%s preview: lines=%d note=%q err=%q", name, len(d.lines), d.note, d.errText)
		}
	}
}

// FND-0639: the editor rejected only folders and trusted Stat's size, so a
// device (or a link to one) was read until EOF and a FIFO blocked the load.
func TestEditorRefusesSpecialFiles(t *testing.T) {
	t.Parallel()
	dir := specialFiles(t)
	for _, name := range []string{"notes.txt", "pipe"} {
		var err error
		within(t, 3*time.Second, "opening "+name+" in the editor", func() {
			_, err = loadFileForEdit(nil, "", filepath.Join(dir, name))
		})
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("%s editor load: err=%v", name, err)
		}
	}
}

// The editor's size cap is enforced on what is read, not on what Stat says.
func TestEditorLoadCapsTheRead(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", maxEditBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFileForEdit(nil, "", p); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v", err)
	}
	ok := filepath.Join(t.TempDir(), "ok.txt")
	if err := os.WriteFile(ok, []byte("fine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadFileForEdit(nil, "", ok); err != nil || got != "fine\n" {
		t.Fatalf("load = %q, %v", got, err)
	}
}
