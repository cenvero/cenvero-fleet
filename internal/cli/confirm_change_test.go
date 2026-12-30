// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// Both commands for services, and those for ports and firewalls, stop at the command
// policy, and --confirm is the yes to what it asks about.
func TestChangesOnTheCommandLineAreHeldToThePolicy(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	store, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(store.SetDenyPatterns([]string{"systemctl stop", "ufw disable"}), store.SetConfirmPatterns([]string{"systemctl restart", "ufw allow"})); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string // "" lets it through
	}{
		{[]string{"svc", "stop", "srv-01", "nginx", "--confirm"}, "deny"},
		{[]string{"service", "stop", "srv-01", "nginx", "--confirm"}, "deny"},
		{[]string{"firewall", "disable", "srv-01", "--confirm"}, "deny"},
		{[]string{"svc", "restart", "srv-01", "nginx"}, "--confirm"},
		{[]string{"service", "restart", "srv-01", "nginx"}, "--confirm"},
		{[]string{"port", "open", "srv-01", "443"}, "--confirm"},
		{[]string{"firewall", "add", "srv-01", "allow 443/tcp"}, "--confirm"},
		{[]string{"service", "restart", "srv-01", "nginx", "--confirm"}, ""},
		{[]string{"port", "open", "srv-01", "443", "--confirm"}, ""},
		{[]string{"service", "start", "srv-01", "nginx"}, ""},
	} {
		before := fake.calls.Load()
		res := runExecFleet(t, dir, c.args...)
		reached := fake.calls.Load() > before
		if c.want == "" && !reached {
			t.Errorf("%v did not reach the server: %v", c.args, res.err)
		}
		if c.want != "" && (reached || res.err == nil || !strings.Contains(res.err.Error(), c.want)) {
			t.Errorf("%v: %v, reached the server: %t", c.args, res.err, reached)
		}
	}
}
