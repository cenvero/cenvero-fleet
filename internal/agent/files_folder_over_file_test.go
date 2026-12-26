// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestRenameOfAFolderOntoAFileIsRefused(t *testing.T) {
	t.Parallel()
	dir := testutil.CanonicalTempDir(t)
	folder, file := filepath.Join(dir, "folder"), filepath.Join(dir, "file")
	if err := errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(file, []byte("kept"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileManager().Rename(context.Background(), proto.FileRenamePayload{From: folder, To: file}); rpcCode(err) != "rename_failed" {
		t.Errorf("Rename error = %v, want rename_failed", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "kept" {
		t.Errorf("file = %q, %v", got, err)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Error(err)
	}
}
