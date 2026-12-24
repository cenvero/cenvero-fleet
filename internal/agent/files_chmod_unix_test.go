// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// FND-0378: file.chmod changes the file or directory at the path and never what
// a symlink at its end, or on the way, leads to.
func TestFileChmod(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file, sub := filepath.Join(dir, "file"), filepath.Join(dir, "sub")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	inSub := filepath.Join(sub, "inner")
	if err := os.WriteFile(inSub, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"link": "file", "linkdir": "sub"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	fm := NewFileManager()
	chmod := func(path string, mode uint32) error {
		_, err := fm.Chmod(context.Background(), proto.FileChmodPayload{Path: path, Mode: mode})
		return err
	}
	modeOf := func(path string) uint32 {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return unixModeBits(info.Mode())
	}
	for _, tc := range []struct {
		path string
		mode uint32
	}{{file, 0o640}, {file, 0o4755}, {file, 0}, {file, 0o600}, {sub, 0o1777}, {sub, 0o700}} {
		// (After mode 0, an agent that is not root cannot open the file.)
		if err := chmod(tc.path, tc.mode); err != nil {
			t.Fatalf("chmod %04o %s: %v", tc.mode, tc.path, err)
		}
		if got := modeOf(tc.path); got != tc.mode {
			t.Fatalf("mode of %s = %04o, want %04o", tc.path, got, tc.mode)
		}
	}
	for path, code := range map[string]string{
		filepath.Join(dir, "link"):             "is_symlink",
		filepath.Join(dir, "linkdir"):          "is_symlink",
		filepath.Join(dir, "linkdir", "inner"): "is_symlink",
		filepath.Join(dir, "missing"):          "chmod_failed",
		"relative":                             "invalid_path",
		"/dev/null":                            "",
	} {
		var rerr *RPCError
		if err := chmod(path, 0o777); !errors.As(err, &rerr) || (code != "" && rerr.Code != code) {
			t.Errorf("chmod %s = %v, want code %q", path, err, code)
		}
	}
	if err := chmod(file, 0o10000); err == nil {
		t.Error("a mode above 07777 was accepted")
	}
	if f, i := modeOf(file), modeOf(inSub); f != 0o600 || i != 0o600 {
		t.Fatalf("refused calls changed modes: %04o, %04o", f, i)
	}
}

// Other kinds of files are changed without being opened.
func TestFileChmodDoesNotOpenAFIFO(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fifo")
	mkfifo(t, path)
	if _, err := NewFileManager().Chmod(context.Background(), proto.FileChmodPayload{Path: path, Mode: 0o620}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o620 {
		t.Fatalf("mode = %v, %v", info, err)
	}
}
