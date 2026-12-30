// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

// The mark stays when the file gets its name, also on one that nobody may write
// to, and a copy gets it, too. Where a system has none nothing happens.
func TestForeignMark(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400} {
		dir := t.TempDir()
		file, err := os.OpenFile(filepath.Join(dir, "part"), os.O_RDWR|os.O_CREATE, mode)
		if err != nil {
			t.Fatal(err)
		}
		if IsForeign(file) {
			t.Error("a new file is marked")
		}
		MarkForeign(file)
		before, err := file.Stat()
		if err != nil || before.Mode().Perm()&0o200 != mode&0o200 {
			t.Errorf("the mode became %v, %v", before.Mode(), err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "part"), filepath.Join(dir, "done")); err != nil {
			t.Fatal(err)
		}
		done, err := os.Open(filepath.Join(dir, "done"))
		if err != nil {
			t.Fatal(err)
		}
		if IsForeign(done) != marks {
			t.Errorf("mode %o: marked is %v, want %v", mode, !marks, marks)
		}
		other, err := os.Create(filepath.Join(dir, "copy"))
		if err != nil {
			t.Fatal(err)
		}
		if CarryMark(done, other); IsForeign(other) != marks {
			t.Error("a copy does not have the mark of the original")
		}
		_, _ = done.Close(), other.Close()
	}
}
