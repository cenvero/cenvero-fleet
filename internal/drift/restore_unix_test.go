// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package drift

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

func TestOnlyAWholeFileIsWrittenBack(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]core.BaselineEntry{
		"not UTF-8":     {Content: "caf\uFFFD", SHA256: core.HashContent("caf\xe9")},
		"cut":           {Content: "x" + CutText, SHA256: core.HashContent("something longer")},
		"another's sum": {Content: "x", SHA256: core.HashContent("y")},
	} {
		if item, err := Restore(t.Context(), nil, nil, "web-01", "/etc/x", entry, 0); err != ErrPartial || item != nil {
			t.Errorf("%s: %v, %v", name, item, err)
		}
	}
}

// The undo runs on the server alone. It takes nothing away for good, not even
// what somebody wrote meanwhile.
func TestTheUndoKeepsWhatIsThere(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, kept := filepath.Join(dir, "it's here.conf"), filepath.Join(dir, "kept")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(command string) {
		t.Helper()
		if out, err := exec.Command("/bin/sh", "-c", command).CombinedOutput(); err != nil { // #nosec G204 -- fleet's own command
			t.Fatalf("%s: %v %s", command, err, out)
		}
	}
	read := func(path string) string { data, _ := os.ReadFile(path); return string(data) }
	write(file, "somebody's change")
	write(kept, "before")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	run(undoChange(file, kept))
	info, err := os.Stat(file)
	if err != nil || read(file) != "before" || read(kept+".later") != "somebody's change" || info.Mode().Perm() != 0o640 {
		t.Errorf("%q, %q, %v", read(file), read(kept+".later"), info.Mode())
	}
	run(undoCreation(file, kept+"2"))
	if _, err := os.Stat(file); !os.IsNotExist(err) || read(kept+"2") != "before" {
		t.Errorf("%v, %q", err, read(kept+"2"))
	}
	if strings.Contains(undoChange(file, kept), "rm ") {
		t.Error("the undo deletes something")
	}
}
