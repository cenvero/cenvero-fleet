// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// FND-0561: a command that replaces the controller says so when the helper
// it had to stop could not be stopped, instead of carrying on silently.
func TestEnsureHelperReportsAHelperItCouldNotStop(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	fakeHelperLaunches(t)
	orig := stopHelperProcess
	t.Cleanup(func() { stopHelperProcess = orig })

	stopHelperProcess = func(string, time.Duration) (bool, error) {
		return true, errors.New("the background helper (pid 4242) did not exit within 5s")
	}
	for _, path := range []string{"self-uninstall", "recover", "config restore", "update apply", "update rollback"} {
		cmd := leaf(path)
		var stderr bytes.Buffer
		cmd.SetErr(&stderr)
		ensureHelper(cmd, configDir, "")
		if got := stderr.String(); !strings.Contains(got, "could not stop the background helper") || !strings.Contains(got, "pid 4242") {
			t.Errorf("%s: stderr = %q, want a warning naming the stop failure", path, got)
		}
	}

	// A helper that stopped (or was not running) prints nothing.
	stopHelperProcess = func(string, time.Duration) (bool, error) { return true, nil }
	cmd := leaf("config restore")
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	ensureHelper(cmd, configDir, "")
	if stderr.Len() != 0 {
		t.Fatalf("successful stop printed %q", stderr.String())
	}
}
