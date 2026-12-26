// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appsock

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyTheDaemonsUserIsAPeer(t *testing.T) {
	t.Parallel()
	if err := requireUID(501, 501); err != nil {
		t.Errorf("the same user: %v", err)
	}
	for _, peer := range []int{0, 502, -1} { // root as well
		if requireUID(peer, 501) == nil {
			t.Errorf("user id %d was let in", peer)
		}
	}
}

// Another user can make a folder in a shared /tmp first, or a link in its
// place.
func TestAPrivateFolderMustBeOnesOwn(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := prepareFolder(folder{dir: link, name: "x.sock", ours: true}); err == nil {
		t.Error("a link was taken for a private folder")
	}
	if err := prepareFolder(folder{dir: target, name: "x.sock", ours: true}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder is open to others: %v, %v", info.Mode(), err)
	}
	if os.Getuid() != 0 {
		if err := prepareFolder(folder{dir: "/", name: "x.sock", ours: true}); err == nil {
			t.Error("a folder of root was taken for a private one")
		}
	}
}
