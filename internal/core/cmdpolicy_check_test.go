// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func denyCommands(t *testing.T, app *App, patterns ...string) {
	t.Helper()
	store, err := NewCmdPolicyStore(app.ConfigDir)
	if err == nil {
		err = store.SetDenyPatterns(patterns)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Services, ports, firewalls and templates are held to the command policy whoever
// changes them, and a yes that was given counts all the way.
func TestChangesAreHeldToTheCommandPolicy(t *testing.T) {
	app := newBootstrapTestApp(t)
	var asked []string
	app.ReverseRPC = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		asked = append(asked, env.Action)
		if env.Action == "service.control" {
			return proto.Envelope{Payload: proto.ServiceInfo{Name: "nginx.service", ActiveState: "active"}}, nil
		}
		return proto.Envelope{Payload: proto.FirewallInfo{Enabled: true}}, nil
	}
	if err := app.AddServer(ServerRecord{Name: "web", Address: "192.0.2.1", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	const template = "[[services]]\nname = \"nginx.service\"\naction = \"restart\"\n\n[firewall]\nopen_ports = [443]\nrules = [\"allow 8443/tcp\"]\n"
	if err := os.MkdirAll(filepath.Join(app.ConfigDir, "templates"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.ConfigDir, "templates", "web.toml"), []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := func(confirmed bool) FirewallGuardOptions { return FirewallGuardOptions{Confirmed: confirmed} }
	changes := map[string]struct {
		pattern string
		do      func(confirmed bool) error
	}{
		"service":  {"systemctl stop", func(yes bool) error { return app.ControlService("web", "nginx.service", "stop", yes) }},
		"port":     {"ufw allow 443", func(yes bool) error { return app.SetPortGuarded("web", 443, true, guard(yes)) }},
		"closing":  {"delete allow 443", func(yes bool) error { return app.SetPortGuarded("web", 443, false, guard(yes)) }},
		"rule":     {"ufw allow 8443", func(yes bool) error { return app.AddFirewallRuleGuarded("web", "allow 8443/tcp", guard(yes)) }},
		"off":      {"ufw disable", func(yes bool) error { return app.SetFirewallGuarded("web", false, guard(yes)) }},
		"template": {"systemctl restart", func(yes bool) error { return app.ApplyTemplate("web", "web.toml", yes) }},
	}
	store, err := NewCmdPolicyStore(app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range changes {
		var refused *PolicyError
		if err := store.SetConfirmPatterns([]string{c.pattern}); err != nil {
			t.Fatal(err)
		}
		asked = nil
		if err := c.do(false); !errors.As(err, &refused) || !refused.Confirm || !strings.Contains(refused.Command, strings.TrimPrefix(c.pattern, "* ")) || len(asked) != 0 {
			t.Errorf("%s: %v after %v; want a question before anything is done", name, err, asked)
		}
		if err := c.do(true); err != nil || len(asked) == 0 {
			t.Errorf("%s with a yes: %v after %v", name, err, asked)
		}
		if err := errors.Join(store.SetConfirmPatterns(nil), store.SetDenyPatterns([]string{c.pattern})); err != nil {
			t.Fatal(err)
		}
		asked = nil
		if err := c.do(true); !errors.As(err, &refused) || refused.Confirm || len(asked) != 0 {
			t.Errorf("%s that is denied: %v after %v", name, err, asked)
		}
		if err := store.SetDenyPatterns(nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(CmdPolicyPath(app.ConfigDir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked = nil
	if err := app.ControlService("web", "nginx.service", "start", true); err == nil || len(asked) != 0 {
		t.Errorf("with a policy that cannot be read: %v after %v", err, asked)
	}
}
