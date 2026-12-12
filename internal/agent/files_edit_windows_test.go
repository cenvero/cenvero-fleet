// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/cenvero/fleet/pkg/proto"
)

func windowsEdit(path, old, repl string, inPlace bool) proto.FileEditPayload {
	return proto.FileEditPayload{Path: path, InPlace: inPlace, Ops: []proto.FileEditOp{{Kind: proto.FileEditOpReplace, Old: old, New: repl}}}
}

func noFleetTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".fleet-") {
			t.Fatalf("temp or backup file left behind: %s", e.Name())
		}
	}
}

// FND-0183: an NTFS hard link is refused like a Unix one, in place too (where
// the write would change the file under its other, unchecked names).
func TestWindowsEditRefusesHardLinkedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(dir, "other-name.txt")); err != nil {
		t.Skipf("hard link: %v", err)
	}
	for _, inPlace := range []bool{false, true} {
		_, err := NewFileManager().(fileEditor).Edit(context.Background(), windowsEdit(path, "a", "b", inPlace))
		var re *RPCError
		if !errors.As(err, &re) || re.Code != "hard_linked" {
			t.Fatalf("in place %v: err = %v, want hard_linked", inPlace, err)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != "a\n" {
		t.Fatalf("content = %q", got)
	}
}

// FND-0182/0184: an edit installed with ReplaceFileW leaves neither its temp
// file nor the backup of the original behind.
func TestWindowsEditLeavesNoBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileManager().(fileEditor).Edit(context.Background(), windowsEdit(path, "a", "b", false)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "b\n" {
		t.Fatalf("content = %q", got)
	}
	noFleetTemps(t, dir)
}

// FND-0182: after ReplaceFileW failed with the original moved to the backup
// name (ERROR_UNABLE_TO_MOVE_REPLACEMENT_2), the original is moved back and
// only then is the temp file removed. If the original cannot be put back, the
// temp file (the new content) is kept and named in the error.
func TestWindowsFailedReplaceRestoresTheOriginal(t *testing.T) {
	dir := t.TempDir()
	replaced := filepath.Join(dir, "f.txt")
	temp := filepath.Join(dir, "f.txt.fleet-1.part")
	backup := filepath.Join(dir, "f.txt.fleet-2.part")
	for p, content := range map[string]string{backup: "original", temp: "new"} {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removed := false
	rerr := recoverFailedReplace(replaced, temp, backup, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2, func() { removed = true; _ = os.Remove(temp) })
	if rerr == nil || rerr.Code != "rename_failed" || !removed {
		t.Fatalf("rerr = %v, temp removed %v", rerr, removed)
	}
	if got, err := os.ReadFile(replaced); err != nil || string(got) != "original" {
		t.Fatalf("original after recovery = %q, %v", got, err)
	}

	// Nothing to move back: the new content must survive.
	if err := os.Remove(replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(temp, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed = false
	rerr = recoverFailedReplace(replaced, temp, backup, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT, func() { removed = true; _ = os.Remove(temp) })
	if rerr == nil || removed || !strings.Contains(rerr.Message, temp) {
		t.Fatalf("rerr = %v, temp removed %v", rerr, removed)
	}
	if got, err := os.ReadFile(temp); err != nil || string(got) != "new" {
		t.Fatalf("new content = %q, %v", got, err)
	}
}
