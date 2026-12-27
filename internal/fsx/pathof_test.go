// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

func TestPathOf(t *testing.T) {
	base := testutil.CanonicalTempDir(t)
	folder := filepath.Join(base, "a folder", strings.Repeat("é", 60))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	expect := func(path, want string) {
		t.Helper()
		dir, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		got, err := PathOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		// The system may write a name or the drive in its own way.
		here, err1 := os.Lstat(got)
		there, err2 := os.Lstat(want)
		if err1 != nil || err2 != nil || !os.SameFile(here, there) || !filepath.IsAbs(got) {
			t.Errorf("%q, want %q", got, want)
		}
	}
	expect(folder, folder)
	expect(filepath.VolumeName(base)+string(filepath.Separator), filepath.VolumeName(base)+string(filepath.Separator))
	t.Chdir(folder)
	expect("..", filepath.Dir(folder))
	if err := os.Symlink(folder, filepath.Join(base, "link")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	expect(filepath.Join(base, "link"), folder)

	if runtime.GOOS == "windows" {
		return // an open folder is not moved there
	}
	dir, err := os.OpenRoot(filepath.Join(base, "link"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	moved := filepath.Join(base, "moved")
	if err := os.Rename(folder, moved); err != nil {
		t.Fatal(err)
	}
	if got, err := PathOf(dir); err != nil || got != moved {
		t.Errorf("after a move: %q, %v", got, err)
	}
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if got, err := PathOf(dir); err == nil {
		t.Errorf("a folder that is gone is at %q", got)
	}
}
