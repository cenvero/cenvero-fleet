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
	{
		cmd := leaf("config restore")
		var stderr bytes.Buffer
		cmd.SetErr(&stderr)
		ensureHelper(cmd, configDir, "")
		if got := stderr.String(); !strings.Contains(got, "could not stop the background helper") || !strings.Contains(got, "pid 4242") {
			t.Errorf("config restore: stderr = %q, want a warning naming the stop failure", got)
		}
	}
	// The others do not run at all.
	for path := range helperMustStopFor {
		if err := withoutHelper(leaf(path), configDir); err == nil || !strings.Contains(err.Error(), "pid 4242") {
			t.Errorf("%s with a helper that does not stop = %v, want a refusal", path, err)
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
