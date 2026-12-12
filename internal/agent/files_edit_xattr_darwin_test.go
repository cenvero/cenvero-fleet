// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build darwin

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func runOrSkip(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Skipf("%s %v: %v: %s", name, args, err, out)
	}
}

// FND-0186: a macOS edit by replacement keeps the original's extended
// attributes and harmless flags, and reports them.
func TestDarwinEditKeepsXattrsAndFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	writeTestFile(t, path, "a\n", 0o644)
	if err := unix.Setxattr(path, "user.fleet-test", []byte("keep-me"), 0); err != nil {
		t.Skipf("user xattrs unsupported here: %v", err)
	}
	if err := unix.Setxattr(path, "com.apple.quarantine", []byte("0081;00000000;Fleet;"), 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chflags(path, unix.UF_HIDDEN); err != nil {
		t.Fatal(err)
	}
	res, err := NewFileManager().(fileEditor).Edit(context.Background(), editReplace(path, "a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, path); got != "b\n" {
		t.Fatalf("content = %q", got)
	}
	buf := make([]byte, 64)
	for name, want := range map[string]string{"user.fleet-test": "keep-me", "com.apple.quarantine": "0081;00000000;Fleet;"} {
		n, err := unix.Getxattr(path, name, buf)
		if err != nil || string(buf[:n]) != want {
			t.Fatalf("%s after edit = %q, %v", name, buf[:max(n, 0)], err)
		}
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil || st.Flags&unix.UF_HIDDEN == 0 {
		t.Fatalf("flags after edit = %#x, %v; want hidden kept", st.Flags, err)
	}
	if !slices.Contains(res.Preserved, "xattrs") || !slices.Contains(res.Preserved, "flags") {
		t.Fatalf("preserved = %v, want xattrs and flags", res.Preserved)
	}
	assertNoTempFiles(t, dir)
}

// FND-0186: an ACL cannot be given to a new file here, so an edit of a file
// with one is refused (with the in-place hint) instead of dropping it; so is
// one whose replacement would inherit an ACL the original does not have. In
// place, which keeps the file and so all of its metadata, the edit still
// works. (Immutable and append-only files are refused before this point: the
// agent cannot open them for writing.)
func TestDarwinEditRefusesWhatItCannotKeep(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir, path string)
	}{
		{"acl", func(t *testing.T, _, path string) {
			runOrSkip(t, "/bin/chmod", "+a", "user:nobody deny read", path)
		}},
		{"inherited acl", func(t *testing.T, dir, _ string) {
			runOrSkip(t, "/bin/chmod", "+a", "everyone allow read,file_inherit", dir)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "f")
			writeTestFile(t, path, "a\n", 0o644)
			tc.setup(t, dir, path)
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			m := NewFileManager().(fileEditor)
			_, err = m.Edit(context.Background(), editReplace(path, "a", "b"))
			if code := editErrCode(t, err); code != "cannot_replace" && code != "cannot_preserve_xattrs" {
				t.Fatalf("edit err = %v, want cannot_replace", err)
			}
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || readTestFile(t, path) != "a\n" {
				t.Fatalf("the file was changed or replaced: %v", err)
			}
			assertNoTempFiles(t, dir)
			p := editReplace(path, "a", "b")
			p.InPlace = true
			if _, err := m.Edit(context.Background(), p); err != nil {
				t.Fatalf("in-place edit: %v", err)
			}
			if got := readTestFile(t, path); got != "b\n" {
				t.Fatalf("content after in-place edit = %q", got)
			}
		})
	}
}
