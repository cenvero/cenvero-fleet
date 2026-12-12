// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// beforeEditOpen runs fn once, after the next edit's path has been resolved
// and checked and before the edit opens anything.
func beforeEditOpen(t *testing.T, fn func()) {
	t.Helper()
	done := false
	testHookBeforeEditOpen = func() {
		if !done {
			done = true
			fn()
		}
	}
	t.Cleanup(func() { testHookBeforeEditOpen = nil })
}

func editCreatePayload(path, body string) proto.FileEditPayload {
	return proto.FileEditPayload{Path: path, Replace: true, Create: true, Content: []byte(body), ContentSHA256: sha256Hex([]byte(body))}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// FND-0143: without --file-root, an edit must not follow a symlink another
// local user owns, above the file or at its name.
func TestEditThroughForeignLinkIsRefused(t *testing.T) {
	noFileRoots(t)
	victim, site := parentLinkLayout(t)
	notes := filepath.Join(filepath.Dir(site), "notes")
	mustSymlink(t, filepath.Join(victim, "passwd"), notes)
	linksOwnedByAnotherUser(t)
	fm := NewFileManager().(fileEditor)
	ctx := context.Background()
	target := filepath.Join(site, "passwd")

	for _, tc := range []struct {
		name string
		p    proto.FileEditPayload
	}{
		{"edit", editReplace(target, "orig", "evil")},
		{"in-place edit", func() proto.FileEditPayload { p := editReplace(target, "orig", "evil"); p.InPlace = true; return p }()},
		{"dry run", func() proto.FileEditPayload { p := editReplace(target, "orig", "evil"); p.DryRun = true; return p }()},
		{"replace", proto.FileEditPayload{Path: target, Replace: true, Content: []byte("evil"), ContentSHA256: sha256Hex([]byte("evil"))}},
		{"edit through a foreign final link", editReplace(notes, "orig", "evil")},
		{"create", editCreatePayload(filepath.Join(site, "new"), "evil")},
	} {
		res, err := fm.Edit(ctx, tc.p)
		if rpcCode(err) != "invalid_path" || !strings.Contains(err.Error(), "owned by another user") {
			t.Errorf("%s: err = %v (went to %q), want the foreign-link refusal", tc.name, err, res.Path)
		}
		if got := readTestFile(t, filepath.Join(victim, "passwd")); got != "orig" {
			t.Errorf("%s: victim file = %q, want it untouched", tc.name, got)
			// Put it back so the next case starts the same way.
			writeTestFile(t, filepath.Join(victim, "passwd"), "orig", 0o644)
		}
	}
	if _, err := os.Lstat(filepath.Join(victim, "new")); !os.IsNotExist(err) {
		t.Fatalf("a file was created in the victim directory (err %v)", err)
	}
	assertNoTempFiles(t, victim)
}

// Links owned by root or the agent's own user are still followed.
func TestEditThroughTrustedLinkStillWorks(t *testing.T) {
	noFileRoots(t)
	victim, site := parentLinkLayout(t)
	notes := filepath.Join(filepath.Dir(site), "notes")
	mustSymlink(t, filepath.Join(site, "passwd"), notes)
	fm := NewFileManager().(fileEditor)
	ctx := context.Background()
	real := filepath.Join(victim, "passwd")

	res, err := fm.Edit(ctx, editReplace(filepath.Join(site, "passwd"), "orig", "one"))
	if err != nil {
		t.Fatalf("edit through a trusted parent link: %v", err)
	}
	if res.Path != real || readTestFile(t, real) != "one" {
		t.Fatalf("edit went to %q (content %q), want %q", res.Path, readTestFile(t, real), real)
	}
	p := editReplace(notes, "one", "two")
	p.InPlace = true
	if res, err = fm.Edit(ctx, p); err != nil {
		t.Fatalf("in-place edit through trusted links: %v", err)
	}
	if res.Path != real || readTestFile(t, real) != "two" {
		t.Fatalf("in-place edit went to %q (content %q), want %q", res.Path, readTestFile(t, real), real)
	}
	if _, err := fm.Edit(ctx, editCreatePayload(filepath.Join(site, "new"), "x\n")); err != nil {
		t.Fatalf("create through a trusted parent link: %v", err)
	}
	if got := readTestFile(t, filepath.Join(victim, "new")); got != "x\n" {
		t.Fatalf("created file = %q", got)
	}
	if fi, err := os.Lstat(notes); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the final link was replaced: %v", err)
	}
	assertNoTempFiles(t, victim)
}

// FND-0206: a symlink put at the file's name after the edit resolved it must
// be refused, not read or written through (os.Root follows a final link
// whatever O_NOFOLLOW says). Checked with and without --file-root.
func TestEditDoesNotFollowFinalLinkSwappedIn(t *testing.T) {
	for _, sandboxed := range []bool{false, true} {
		for _, mode := range []string{"replace", "in-place", "dry-run"} {
			t.Run(fmt.Sprintf("file-root=%v/%s", sandboxed, mode), func(t *testing.T) {
				dir := realTempDir(t)
				if sandboxed {
					if err := SetAllowedFileRoots([]string{dir}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = SetAllowedFileRoots(nil) })
				} else {
					noFileRoots(t)
				}
				path := filepath.Join(dir, "app.conf")
				secret := filepath.Join(dir, "secret")
				writeTestFile(t, path, "key=a\n", 0o644)
				writeTestFile(t, secret, "key=a\nsecret=s3cr3t\n", 0o600)
				beforeEditOpen(t, func() {
					if err := os.Rename(path, path+".old"); err != nil {
						t.Error(err)
					}
					mustSymlink(t, "secret", path)
				})
				p := editReplace(path, "key=a", "key=b")
				p.InPlace = mode == "in-place"
				p.DryRun = mode == "dry-run"
				res, err := NewFileManager().(fileEditor).Edit(context.Background(), p)
				if rpcCode(err) != "invalid_path" || !strings.Contains(err.Error(), "became a symlink") {
					t.Errorf("err = %v (diff %q), want the swapped-link refusal", err, res.Diff)
				}
				if got := readTestFile(t, secret); got != "key=a\nsecret=s3cr3t\n" {
					t.Errorf("the link's target was written: %q", got)
				}
				if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("the planted link was replaced (%v)", err)
				}
				assertNoTempFiles(t, dir)
			})
		}
	}
}

// A dangling link at the name is still a missing file (not_found), with and
// without --file-root; and a create whose name gets a link planted after the
// checks neither follows it nor leaves a temp file (the temp file is created
// exclusively and linked into place).
func TestEditDanglingAndPlantedLinksAtTheName(t *testing.T) {
	for _, sandboxed := range []bool{false, true} {
		dir := realTempDir(t)
		if sandboxed {
			if err := SetAllowedFileRoots([]string{dir}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = SetAllowedFileRoots(nil) })
		} else {
			noFileRoots(t)
		}
		fm := NewFileManager().(fileEditor)
		dangling := filepath.Join(dir, "dangling.conf")
		mustSymlink(t, "missing", dangling)
		if _, err := fm.Edit(context.Background(), editReplace(dangling, "a", "b")); rpcCode(err) != "not_found" {
			t.Errorf("file-root=%v: edit of a dangling link: err = %v, want not_found", sandboxed, err)
		}

		path := filepath.Join(dir, "new.conf")
		beforeEditOpen(t, func() { mustSymlink(t, "planted", path) })
		if _, err := fm.Edit(context.Background(), editCreatePayload(path, "x\n")); rpcCode(err) != "exists" {
			t.Errorf("file-root=%v: create over a planted link: err = %v, want exists", sandboxed, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "planted")); !os.IsNotExist(err) {
			t.Errorf("file-root=%v: the create followed the planted link (err %v)", sandboxed, err)
		}
		assertNoTempFiles(t, dir)
	}
}

// FND-0206: the write probe and the in-place open, each on its own, refuse a
// symlink at the name instead of opening its target for writing.
func TestEditWriteOpensDoNotFollowFinalLink(t *testing.T) {
	dir := realTempDir(t)
	secret := filepath.Join(dir, "secret")
	writeTestFile(t, secret, "s\n", 0o600)
	mustSymlink(t, "secret", filepath.Join(dir, "app.conf"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if rerr := checkEditWritable(root, "app.conf"); rerr == nil || rerr.Code != "invalid_path" {
		t.Errorf("write probe through a final link: %v, want invalid_path", rerr)
	}
	info, err := os.Stat(secret)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("evil\n")
	if rerr := installInPlace(root, "app.conf", info, []byte("s\n"), data, sha256Hex(data)); rerr == nil || rerr.Code != "invalid_path" {
		t.Errorf("in-place write through a final link: %v, want invalid_path", rerr)
	}
	if got := readTestFile(t, secret); got != "s\n" {
		t.Fatalf("the link's target was written: %q", got)
	}
}

// FND-0143: a directory above the file swapped for a symlink after the edit
// checked its path must not redirect the edit (the root is opened without
// following links), for an existing file and for a new one.
func TestEditRefusesParentSwappedForLink(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	sub := filepath.Join(base, "sub")
	elsewhere := filepath.Join(base, "elsewhere")
	for _, d := range []string{sub, elsewhere} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(sub, "app.conf"), "key=a\n", 0o644)
	writeTestFile(t, filepath.Join(elsewhere, "app.conf"), "key=a\n", 0o644)
	swap := func() {
		if err := os.Rename(sub, sub+".old"); err != nil {
			t.Error(err)
		}
		mustSymlink(t, "elsewhere", sub)
	}
	fm := NewFileManager().(fileEditor)

	beforeEditOpen(t, swap)
	p := editReplace(filepath.Join(sub, "app.conf"), "key=a", "key=b")
	p.InPlace = true
	if _, err := fm.Edit(context.Background(), p); rpcCode(err) != "invalid_path" {
		t.Errorf("edit after its parent was swapped for a link: err = %v, want invalid_path", err)
	}
	if got := readTestFile(t, filepath.Join(elsewhere, "app.conf")); got != "key=a\n" {
		t.Errorf("the edit followed the swapped-in link: %q", got)
	}

	// Put the real directory back, then swap it again during a create.
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(sub+".old", sub); err != nil {
		t.Fatal(err)
	}
	beforeEditOpen(t, swap)
	if _, err := fm.Edit(context.Background(), editCreatePayload(filepath.Join(sub, "new.conf"), "x\n")); rpcCode(err) != "invalid_path" {
		t.Errorf("create after its parent was swapped for a link: err = %v, want invalid_path", err)
	}
	if _, err := os.Lstat(filepath.Join(elsewhere, "new.conf")); !os.IsNotExist(err) {
		t.Errorf("the create followed the swapped-in link (err %v)", err)
	}
	assertNoTempFiles(t, elsewhere)
}
