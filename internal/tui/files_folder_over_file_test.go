// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Moving a local folder to the name of a file fails, and both stay: neither the
// rename (which Windows would carry out) nor the copy after it touches the file.
func TestMovingAFolderOntoAFileLosesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	folder, file := filepath.Join(dir, "folder"), filepath.Join(dir, "file")
	if err := errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(filepath.Join(folder, "inside"), []byte("in"), 0o600), os.WriteFile(file, []byte("kept"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := localDirCopyMove(folder, file, dtMove, nil); err == nil {
		t.Error("the folder was moved onto the file")
	}
	for path, want := range map[string]string{file: "kept", filepath.Join(folder, "inside"): "in"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", filepath.Base(path), got, err, want)
		}
	}
}
