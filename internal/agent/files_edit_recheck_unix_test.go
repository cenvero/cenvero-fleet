// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

func runEdit(p proto.FileEditPayload) (proto.FileEditResult, error) {
	return NewFileManager().(fileEditor).Edit(context.Background(), p)
}

// FND-0155: a chmod made while an edit runs changes neither size nor mtime;
// the edit must refuse rather than put the old mode back (replace) or write
// over it (in place).
func TestEditRefusesChmodDuringEdit(t *testing.T) {
	for _, inPlaceMode := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "f")
		writeTestFile(t, path, "a\n", 0o644)
		testHookBeforeEditInstall = func() {
			if err := os.Chmod(path, 0o600); err != nil {
				t.Error(err)
			}
		}
		p := editReplace(path, "a", "b")
		p.InPlace = inPlaceMode
		_, err := runEdit(p)
		testHookBeforeEditInstall = nil
		if editErrCode(t, err) != "edit_conflict" {
			t.Fatalf("in place %v: err = %v, want edit_conflict", inPlaceMode, err)
		}
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 || readTestFile(t, path) != "a\n" {
			t.Fatalf("in place %v: the concurrent chmod was undone or the file written: mode %v, %q", inPlaceMode, fi.Mode(), readTestFile(t, path))
		}
		assertNoTempFiles(t, dir)
	}
}

// FND-0155: a same-size rewrite that keeps (or restores) the modification
// time is still a change, and must not be overwritten.
func TestEditRefusesSameSizeWriteWithRestoredMtime(t *testing.T) {
	for _, inPlaceMode := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "f")
		writeTestFile(t, path, "a\n", 0o644)
		orig, _ := os.Stat(path)
		testHookBeforeEditInstall = func() {
			if err := os.WriteFile(path, []byte("z\n"), 0o644); err != nil {
				t.Error(err)
			}
			if err := os.Chtimes(path, time.Now(), orig.ModTime()); err != nil {
				t.Error(err)
			}
		}
		p := editReplace(path, "a", "b")
		p.InPlace = inPlaceMode
		_, err := runEdit(p)
		testHookBeforeEditInstall = nil
		if editErrCode(t, err) != "edit_conflict" {
			t.Fatalf("in place %v: err = %v, want edit_conflict", inPlaceMode, err)
		}
		if got := readTestFile(t, path); got != "z\n" {
			t.Fatalf("in place %v: the concurrent write was clobbered: %q", inPlaceMode, got)
		}
	}
}

// FND-0156: a file renamed onto the temp name before it is linked into place
// must not be published as the created file.
func TestEditCreateRefusesSwappedTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new.conf")
	evil := filepath.Join(dir, "evil")
	testHookBeforeCreateLink = func(tempPath string) {
		writeTestFile(t, evil, "planted\n", 0o644)
		if err := os.Rename(evil, tempPath); err != nil {
			t.Error(err)
		}
	}
	defer func() { testHookBeforeCreateLink = nil }()
	content := []byte("mine\n")
	res, err := runEdit(proto.FileEditPayload{Path: path, Create: true, Replace: true, Content: content, ContentSHA256: sha256Hex(content)})
	if err == nil {
		t.Fatalf("a swapped temp file was published: %+v", res)
	}
	if code := editErrCode(t, err); code != "temp_replaced" {
		t.Fatalf("err = %v, want temp_replaced", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the file was created anyway (%v), holding %q", err, readTestFile(t, path))
	}
}

// FND-0157: writing into a file clears its set-uid bit when the writer may
// not keep it (any non-root writer). An in-place edit puts it back, and the
// reply reports only what it read back.
func TestEditInPlaceKeepsSetUIDBit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool")
	writeTestFile(t, path, "#!/bin/sh\necho a\n", 0o755)
	if err := os.Chmod(path, 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode()&os.ModeSetuid == 0 {
		t.Skip("this filesystem does not keep the set-uid bit")
	}
	res, err := runEdit(inPlace(editReplace(path, "echo a", "echo b")))
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode()&os.ModeSetuid == 0 || fi.Mode().Perm() != 0o755 || res.Mode != 0o4755 {
		t.Fatalf("mode = %v (reported %o), want set-uid 0755", fi.Mode(), res.Mode)
	}
	if !slices.Equal(res.Preserved, []string{"all metadata (same file)"}) {
		t.Fatalf("preserved = %v", res.Preserved)
	}
}

// FND-0157: what restoreAfterWrite cannot put back is reported, not assumed.
func TestInPlacePreservedReportsLostSetIDBits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool")
	writeTestFile(t, path, "x\n", 0o755)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cur, _ := f.Stat()
	// The original had set-uid; the file now does not.
	orig := modeInfo{FileInfo: cur, mode: cur.Mode() | os.ModeSetuid}
	got := inPlacePreserved(f, orig, nil)
	if slices.Contains(got, "all metadata (same file)") || slices.Contains(got, "mode") {
		t.Fatalf("preserved = %v, but the set-uid bit is gone", got)
	}
}

type modeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (m modeInfo) Mode() os.FileMode { return m.mode }

// FND-0158: a dry run or a no-op edit must not open the file for writing; a
// read-only file can still be previewed.
func TestEditDryRunAndNoOpDoNotProbeForWriting(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open any file for writing")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ro")
	writeTestFile(t, path, "a\n", 0o444)
	p := editReplace(path, "a", "b")
	p.DryRun = true
	res, err := runEdit(p)
	if err != nil || !res.Changed || !res.DryRun {
		t.Fatalf("dry run of a read-only file: res %+v, err %v", res, err)
	}
	same := []byte("a\n")
	res, err = runEdit(proto.FileEditPayload{Path: path, Replace: true, Content: same, ContentSHA256: sha256Hex(same)})
	if err != nil || res.Changed {
		t.Fatalf("no-op edit of a read-only file: res %+v, err %v", res, err)
	}
	// The real edit is still refused.
	if _, err := runEdit(editReplace(path, "a", "b")); editErrCode(t, err) != "permission_denied" {
		t.Fatalf("err = %v, want permission_denied", err)
	}
}

// FND-0180: an in-place write reserves room for the whole new content, also
// when it shrinks the file (a sparse original, or a copy-on-write filesystem,
// needs new blocks for every byte rewritten).
func TestEditInPlaceReservesTheWholeContent(t *testing.T) {
	type call struct{ off, n int64 }
	var calls []call
	reserveInPlaceSpace = func(_ *os.File, off, n int64) error {
		calls = append(calls, call{off, n})
		return nil
	}
	defer func() { reserveInPlaceSpace = reserveFileSpace }()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	writeTestFile(t, path, strings.Repeat("x", 100)+"\n", 0o644)
	repl := []byte("short\n")
	if _, err := runEdit(proto.FileEditPayload{Path: path, Replace: true, Content: repl, ContentSHA256: sha256Hex(repl), InPlace: true}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []call{{0, int64(len(repl))}}) {
		t.Fatalf("reserved %v, want [{0 %d}]", calls, len(repl))
	}
}

// FND-0181: when the folder gives new files another group (always on darwin
// and the BSDs, in a set-gid folder on Linux), the new file must still get the
// original's group, even when that is the agent's own.
func TestEditKeepsGroupWhenFolderGivesAnother(t *testing.T) {
	egid := os.Getegid()
	groups, _ := os.Getgroups()
	other := -1
	for _, g := range groups {
		if g != egid {
			other = g
			break
		}
	}
	if other < 0 {
		t.Skip("needs membership of a second group")
	}
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, -1, other); err != nil {
		t.Skipf("chgrp: %v", err)
	}
	if err := os.Chmod(dir, 0o755|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "f")
	writeTestFile(t, path, "a\n", 0o644)
	if err := os.Chown(path, -1, egid); err != nil {
		t.Fatal(err)
	}
	if _, err := runEdit(editReplace(path, "a", "b")); err != nil {
		t.Fatalf("edit: %v", err)
	}
	fi, _ := os.Stat(path)
	if gid := int(fi.Sys().(*syscall.Stat_t).Gid); gid != egid || readTestFile(t, path) != "b\n" {
		t.Fatalf("group = %d, want %d; content %q", gid, egid, readTestFile(t, path))
	}
}

// Follow-up: a file whose own name is close to the longest a file name may be
// can still be edited and created (the temp file name stays within it).
func TestEditAndCreateFileWithLongName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, strings.Repeat("n", 240))
	writeTestFile(t, path, "a\n", 0o644)
	if _, err := runEdit(editReplace(path, "a", "b")); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got := readTestFile(t, path); got != "b\n" {
		t.Fatalf("content = %q", got)
	}
	created := filepath.Join(dir, strings.Repeat("c", 240))
	content := []byte("new\n")
	if _, err := runEdit(proto.FileEditPayload{Path: created, Create: true, Replace: true, Content: content, ContentSHA256: sha256Hex(content)}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := readTestFile(t, created); got != "new\n" {
		t.Fatalf("created content = %q", got)
	}
	assertNoTempFiles(t, dir)
}
