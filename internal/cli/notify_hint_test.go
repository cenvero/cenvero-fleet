// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// #99: with a server offline or an alert open and nobody to tell, the human
// output of `fleet errors` and `fleet status` ends with a hint.
func TestNotifyHint(t *testing.T) {
	t.Setenv("FLEET_TOKEN", "")
	prevOperator := actingOperator
	t.Cleanup(func() { actingOperator = prevOperator })
	dir := t.TempDir()
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyDisabled,
	}); err != nil {
		t.Fatal(err)
	}
	orig := writerIsTerminal
	terminal := true
	writerIsTerminal = func(io.Writer) bool { return terminal }
	t.Cleanup(func() { writerIsTerminal = orig })

	const hint = "fleet notify add"
	check := func(step string, want bool, args ...string) {
		t.Helper()
		stdout, stderr, _, err := runRoot(t, dir, "", args...)
		if err != nil {
			t.Fatalf("%s: %v: %v", step, args, err)
		}
		if strings.Contains(stdout, hint) {
			t.Errorf("%s: %v: the hint is on stdout:\n%s", step, args, stdout)
		}
		if got := strings.Contains(stderr, hint); got != want {
			t.Errorf("%s: %v: hint shown = %v, want %v (stderr %q)", step, args, got, want, stderr)
		}
		if n := len(strings.Split(strings.TrimSpace(stderr), "\n")); want && n != 1 {
			t.Errorf("%s: %v: the hint takes %d lines: %q", step, args, n, stderr)
		}
	}

	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "web", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	check("a server that was never reached", false, "errors")
	check("a server that was never reached", false, "status")

	setReachable := func(on bool) {
		t.Helper()
		if err := app.UpdateServer("web", func(s *core.ServerRecord) error {
			s.Observed.Reachable, s.Observed.LastSeen = on, time.Now()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setReachable(false)
	defer app.Close()
	check("offline", true, "errors")
	check("offline", true, "status")
	check("offline", false, "errors", "--json")
	terminal = false
	check("offline, stderr in a script", false, "status")
	terminal = true

	tok, err := core.NewTokenStore(dir).Create(core.Token{Name: "agent", Servers: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}
	check("offline, scoped token", false, "--token", tok.ID, "status")

	setReachable(true)
	check("online", false, "errors")
	store := alerts.NewStore(filepath.Join(dir, "alerts"))
	if err := store.Save(alerts.Alert{ID: "disk", Server: "web", Severity: alerts.SeverityCritical, Message: "disk full"}); err != nil {
		t.Fatal(err)
	}
	check("open alert", true, "errors")
	if err := store.Ack("disk"); err != nil {
		t.Fatal(err)
	}
	check("acknowledged alert", false, "errors")

	setReachable(false)
	if err := core.NewNotifyStore(dir).Add(core.NotifyTarget{Kind: core.NotifyKindWebhook, URL: "https://example.com/hook", Events: []string{core.NotifyEventOffline}}); err != nil {
		t.Fatal(err)
	}
	check("offline with a target", false, "errors")
	check("offline with a target", false, "status")
}
