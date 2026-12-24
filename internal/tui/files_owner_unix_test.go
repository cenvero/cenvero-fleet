// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package tui

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ownedInfo is a file's information with another owner.
type ownedInfo struct {
	fs.FileInfo
	st syscall.Stat_t
}

func (i ownedInfo) Sys() any { return &i.st }

// FND-0641: the replacement gets its owner and group before it gets the text,
// and nobody else may open it until then. FND-0770: a file whose owner cannot
// be kept is left alone; that needs no root to test.
func TestLocalEditSetsTheOwnerFirst(t *testing.T) {
	// Not parallel: it swaps the package-level setLocalOwner.
	prev := setLocalOwner
	t.Cleanup(func() { setLocalOwner = prev })

	dir := t.TempDir()
	p := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(p, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o664); err != nil { // #nosec G302 -- the mode under test
		t.Fatal(err)
	}
	calls := 0
	setLocalOwner = func(f *os.File, orig os.FileInfo) error {
		calls++
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
			t.Errorf("before it has its owner the new file holds %d bytes with mode %v", fi.Size(), fi.Mode())
		}
		return prev(f, orig)
	}
	if err := saveFileFromEdit(nil, "", p, []byte("v2\n"), []byte("v1\n"), false); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("the owner was set %d times", calls)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "v2\n" || fi.Mode().Perm() != 0o664 {
		t.Fatalf("saved %q with mode %v", got, fi.Mode())
	}

	if os.Geteuid() == 0 {
		return // root may give a file to anyone
	}
	setLocalOwner = func(f *os.File, orig os.FileInfo) error {
		st := *orig.Sys().(*syscall.Stat_t)
		st.Uid++ // someone else's file
		return prev(f, ownedInfo{FileInfo: orig, st: st})
	}
	err = saveFileFromEdit(nil, "", p, []byte("v3\n"), []byte("v2\n"), false)
	if err == nil || !strings.Contains(err.Error(), "owner and group") {
		t.Fatalf("a save that loses the owner gave %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "v2\n" {
		t.Fatalf("the refused save wrote %q", got)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Fatalf("the refused save left %v behind", left)
	}
}
