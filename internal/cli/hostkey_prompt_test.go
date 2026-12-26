// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/spf13/cobra"
)

// emptyStdin gives the process a standard input that is no terminal and at
// its end, whatever the test binary inherited.
func emptyStdin(t *testing.T) {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdin
	os.Stdin = null
	t.Cleanup(func() {
		os.Stdin = orig
		_ = null.Close()
	})
}

// TestResolveHostKeyPrompt covers the bootstrap host-key-changed handler
// selection: without a terminal there is no question to ask (nil =
// fail-closed).
func TestResolveHostKeyPrompt(t *testing.T) {
	emptyStdin(t)
	cmd := &cobra.Command{}

	// --accept-new-host-key => a non-nil handler that always re-pins.
	fn := resolveHostKeyPrompt(cmd, true)
	if fn == nil {
		t.Fatal("autoAccept must return a non-nil handler")
	}
	if !fn("host", "OLD", "NEW") {
		t.Fatal("autoAccept handler must return true (re-pin)")
	}

	// No flag + non-interactive stdin => nil, preserving the fail-closed default
	// (a changed host key is refused, not silently re-pinned).
	if resolveHostKeyPrompt(cmd, false) != nil {
		t.Fatal("non-tty without --accept-new-host-key must return nil (fail-closed)")
	}
}

// Every yes/no question takes the end of its input, an empty line or anything
// but a yes as no: a closed stdin must never approve something.
func TestQuestionsDefaultToNo(t *testing.T) {
	for in, want := range map[string]bool{
		"": false, "\n": false, "n\n": false, "nope\n": false, "yes please\n": false,
		"y": true, "y\n": true, " YES \n": true,
	} {
		if got := askYesNo(io.Discard, bufio.NewReader(strings.NewReader(in)), "? "); got != want {
			t.Errorf("askYesNo(%q) = %v, want %v", in, got, want)
		}
	}
	// "Re-open the editor?" offers yes on Enter, but not on a closed stdin,
	// where it would loop.
	for in, want := range map[string]bool{"": false, "\n": true, "n\n": false} {
		if got := askReopenEditor(io.Discard, bufio.NewReader(strings.NewReader(in))); got != want {
			t.Errorf("askReopenEditor(%q) = %v, want %v", in, got, want)
		}
	}

	fakeTerminal(t, true)
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	for in, want := range map[string]bool{"": false, "\n": false, "n\n": false, "y\n": true} {
		cmd.SetIn(strings.NewReader(in))
		if got := confirmRisky(cmd, false, "x", "Go on?"); got != want {
			t.Errorf("confirmRisky(%q) = %v, want %v", in, got, want)
		}
	}
	cmd.SetIn(failingReader{})
	if confirmRisky(cmd, false, "x", "Go on?") {
		t.Error("confirmRisky took a read error as yes")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

// self-uninstall offers to run `brew uninstall`; a closed stdin must not.
func TestSelfUninstallPackageQuestionDefaultsToNo(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	uninstallSeams(t)
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerHomebrew }
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "brew"), []byte("#!/bin/sh\n: > '"+ran+"'\n"), 0o700); err != nil { // #nosec G306 -- test helper must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	testutil.SetHome(t, t.TempDir())
	fakeTerminal(t, true)
	emptyStdin(t)

	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--config-dir", configDir, "self-uninstall", "--yes"})
	if err := root.Execute(); err != nil {
		t.Fatalf("self-uninstall: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Run that now? [y/N]") {
		t.Fatalf("the question was not asked:\n%s", out.String())
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("brew ran without an answer")
	}
}
