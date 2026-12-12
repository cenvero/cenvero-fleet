// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// An identity recorded inside a protected root protects a file only while
// the protected entry still has it. A hard link to a live protected file is
// refused; the same inode after the protected entry moved away is not.
func TestIdentitySetIgnoresStaleEntries(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	prot := filepath.Join(root, "key")
	if err := os.WriteFile(prot, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(outside, "hardlink")
	if err := os.Link(prot, link); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fileIdentity(info); !ok {
		t.Skip("no file identities on this platform")
	}
	set := &identitySet{roots: []string{root}}
	set.build()
	if !set.has(info) {
		t.Fatal("a hard link to a protected file was not recognised")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(outside, "moved")
	if err := os.Rename(prot, moved); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(moved)
	if err != nil {
		t.Fatal(err)
	}
	if set.has(info) {
		t.Fatal("an identity the protected entry no longer has still counts as protected")
	}
}

// On Linux (ext4, tmpfs) a freed inode number is usually handed to the next
// new file at once. A new file that gets the number of a protected file
// removed since the identities were collected must not be refused: the web
// UI's own saves replaced files under the controller's audit head, and the
// next save then got a spurious 403.
func TestIdentitySetIgnoresReusedInode(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	prot := filepath.Join(root, "audit.head")
	if err := os.WriteFile(prot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(prot)
	if err != nil {
		t.Fatal(err)
	}
	want, ok := fileIdentity(before)
	if !ok {
		t.Skip("no file identities on this platform")
	}
	set := &identitySet{roots: []string{root}}
	set.build()
	if err := os.Remove(prot); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 64; i++ {
		p := filepath.Join(outside, fmt.Sprintf("new-%d", i))
		if err := os.WriteFile(p, []byte("y"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if id, _ := fileIdentity(info); id == want {
			if set.has(info) {
				t.Fatal("a new file that reused a removed protected file's inode is refused")
			}
			return
		}
	}
	t.Skip("the filesystem did not reuse the inode")
}
