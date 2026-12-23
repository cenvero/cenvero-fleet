// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"strings"
	"testing"
)

// FND-0193: a name that systemctl would read as an option is refused before
// systemctl runs.
func TestServiceControlRefusesOptionLikeNames(t *testing.T) {
	runner := &recordingRunner{}
	manager := systemdServiceManager{Runner: runner}
	for _, name := range []string{"--version", "-Hhost", "-", "", "a b", strings.Repeat("a", 257)} {
		_, err := manager.Control(context.Background(), name, "start")
		wantRPCCode(t, err, "invalid_service_name")
	}
	if len(runner.calls) != 0 {
		t.Fatalf("systemctl was run: %v", runner.calls)
	}
	for _, name := range []string{"nginx", "a-b.service", "getty@tty1.service", strings.Repeat("a", 256)} {
		if _, err := manager.Control(context.Background(), name, "start"); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
	}
}
