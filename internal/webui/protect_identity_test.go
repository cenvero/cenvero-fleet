// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"errors"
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

// The same for the protected locations themselves, which the guard notes with the
// folders above them: known_hosts is replaced, and the folder a backup was made in
// is removed. What gets their number then is not refused. What has the place, also
// under another name, is.
func TestGuardIgnoresWhatIsNoLongerThere(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	file, folder := filepath.Join(top, "known_hosts"), filepath.Join(top, "staging")
	link := filepath.Join(top, "link")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := os.Link(file, link) == nil
	g := newLocalGuard(file, folder)
	opened := func(p string) error {
		t.Helper()
		dir, err := os.OpenRoot(p)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		return g.checkOpened(dir, "new", false)
	}
	if (linked && g.check(link) == nil) || g.check(filepath.Join(folder, "new")) == nil || opened(folder) == nil {
		t.Fatal("what is protected is let through")
	}
	// Windows never gives the number of one file to another, so there the guard goes on
	// refusing what it has noted.
	if info, err := os.Lstat(file); err != nil {
		t.Fatal(err)
	} else if _, ok := fileIdentity(info); !ok {
		t.Skip("no file identities on this platform")
	}
	// Moving them away stands for removing them and a new entry with their number.
	formerFile, formerFolder := filepath.Join(top, "former-file"), filepath.Join(top, "former-folder")
	if err := os.Rename(folder, formerFolder); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(g.check(filepath.Join(formerFolder, "new")), opened(formerFolder)); err != nil {
		t.Errorf("a folder with the number of one that is gone: %v", err)
	}
	if err := os.Rename(file, formerFile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.check(formerFile); err != nil {
		t.Errorf("a file with the number of one that was replaced: %v", err)
	}
	if g.check(file) == nil {
		t.Error("the file that is there now is let through")
	}
}

// And a new file that really gets the number of one that was replaced.
func TestGuardIgnoresReusedInode(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	place := filepath.Join(top, "known_hosts")
	if err := os.WriteFile(place, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newLocalGuard(place)
	for i := range 200 {
		tmp := filepath.Join(top, "tmp")
		if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, place); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(top, fmt.Sprintf("new-%d", i))
		if err := os.WriteFile(p, []byte("y"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := g.check(p); err != nil {
			t.Fatalf("new file %d: %v", i, err)
		}
	}
}
