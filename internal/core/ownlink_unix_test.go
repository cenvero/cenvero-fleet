// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A link that another user put into a shared folder could lead a file
// anywhere, so it is not followed; one of root or of this user is.
func TestLinkedFolderOfAnotherUserIsRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to give a link to another user")
	}
	base := t.TempDir()
	target, link := filepath.Join(base, "target"), filepath.Join(base, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(link, "x.txt")
	write := func() error {
		out, err := CreateAtomicLocalFile(file, 0o600)
		if err != nil {
			return err
		}
		return out.Abort()
	}
	if err := write(); err != nil {
		t.Fatalf("through the user's own link: %v", err)
	}
	if err := os.Lchown(link, 65534, 65534); err != nil {
		t.Skipf("lchown: %v", err)
	}
	if err := write(); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatalf("through another user's link: err = %v", err)
	}
	if left, err := os.ReadDir(target); err != nil || len(left) != 0 {
		t.Fatalf("something was written there: %v, %v", left, err)
	}
}
