// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// FND-0628: what the terminal file manager does under a token is recorded
// under that token, as for every other command: it has to use the App openApp
// opens. An unknown server stops it before it takes over the terminal.
func TestFileManagerActsAsTheTokenOperator(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	prevOperator := actingOperator
	t.Cleanup(func() { actingOperator = prevOperator })
	tok, err := core.NewTokenStore(configDir).Create(core.Token{Name: "ci-admin"})
	if err != nil {
		t.Fatal(err)
	}
	var opened []string
	prevHook := openAppHook
	openAppHook = func(a *core.App) { opened = append(opened, a.Operator()) }
	t.Cleanup(func() { openAppHook = prevHook })
	for _, command := range []string{"files", "filemanager"} {
		opened = nil
		_, err := runFleetIn(t, configDir, "--token", tok.ID, command, "no-such-server")
		if err == nil || !strings.Contains(err.Error(), "unknown server") {
			t.Fatalf("%s: err = %v", command, err)
		}
		if len(opened) == 0 || opened[len(opened)-1] != "token:ci-admin" {
			t.Errorf("%s acts as %q, want token:ci-admin", command, opened)
		}
	}
}
