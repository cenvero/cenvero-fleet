// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"os"
	"path/filepath"
	"testing"
)

// A restore puts another folder in the place of the config dir. What it has put aside
// has the same keys, so the guard looks at once and not when its snapshot is old.
func TestGuardLooksAgainAfterARestore(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	cfg := s.app.ConfigDir
	keys := filepath.Join(cfg, "keys")
	if s.pathGuard().check(filepath.Join(keys, "id_ed25519")) == nil {
		t.Fatal("the keys are let through")
	}
	aside := cfg + ".pre-restore-20260102T030405Z"
	if err := os.Rename(cfg, aside); err != nil {
		t.Skipf("the folder is in use: %v", err) // Windows
	}
	t.Cleanup(func() { _ = os.RemoveAll(cfg); _ = os.Rename(aside, cfg) })
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{filepath.Join(aside, "keys"), keys} {
		dir, err := os.OpenRoot(folder)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.pathGuard().checkOpened(dir, "id_ed25519", false); err == nil {
			t.Errorf("%s is let through", folder)
		}
		_ = dir.Close()
	}
}
