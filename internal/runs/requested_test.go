// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

func TestCopiesThatWaitHaveLimits(t *testing.T) {
	k := NewKeeper(&core.App{ConfigDir: t.TempDir()}, SourceCLI, "playbooks", "playbook", true)
	count, size := maxWaiting, maxWaitingBytes
	t.Cleanup(func() { maxWaiting, maxWaitingBytes = count, size })
	maxWaiting, maxWaitingBytes = 2, 10
	ids := []string{"20261226-101500-3fa9c1d2", "20261226-101501-3fa9c1d2"}
	add := func(id, text string) {
		t.Helper()
		if err := k.Runs.Create(id); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(k.Runs.Path(id, requestedName), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(k.Runs.Path(id, requestedName), "p.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add(ids[0], "12345")
	if err := k.roomForOne(); err != nil {
		t.Errorf("one waits: %v", err)
	}
	add(ids[1], "1")
	if err := k.roomForOne(); !errors.Is(err, ErrTooManyWaiting) {
		t.Errorf("as many as may: %v", err)
	}
	k.Forget(ids[0])
	if err := k.roomForOne(); err != nil {
		t.Errorf("one was decided about: %v", err)
	}
	maxWaitingBytes = 1
	if err := k.roomForOne(); !errors.Is(err, ErrTooManyWaiting) {
		t.Errorf("as large as may be: %v", err)
	}
	for _, id := range []string{"", "..", "x/../y"} {
		k.Forget(id)
		if _, err := k.Copy(id); !errors.Is(err, ErrNoRun) {
			t.Errorf("%q: %v", id, err)
		}
	}
}
