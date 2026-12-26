// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Another process that has the file open for a moment does not make a save
// fail. (Elsewhere than on Windows it never did.)
func TestReplaceWaitsForAReader(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, tmp := filepath.Join(dir, "state.json"), filepath.Join(dir, "state.tmp")
	for name, text := range map[string]string{path: "old", tmp: "new"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(150*time.Millisecond, func() { _ = reader.Close() })
	if err := Replace(tmp, path); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("file = %q, %v", got, err)
	}
}

func TestReplaceReportsOtherErrorsAtOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	began := time.Now()
	if err := Replace(filepath.Join(dir, "none"), filepath.Join(dir, "x")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(began) >= replacePatience {
		t.Fatal("a missing file was waited for")
	}
}

func TestStatPinnedTellsAReplacedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, next := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, name := range []string{path, next} {
		if err := errors.Join(os.WriteFile(name, []byte("same"), 0o600), os.Chtimes(name, when, when)); err != nil {
			t.Fatal(err)
		}
	}
	before, err := StatPinned(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replace(next, path); err != nil {
		t.Fatal(err)
	}
	after, err := StatPinned(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("the new file is taken for the old one")
	}
}
