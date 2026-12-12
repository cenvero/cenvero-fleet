// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// failExecsContaining makes every shell.exec whose command contains sub fail
// in transport (as when the connection drops mid-call), after the in-process
// agent has seen it; everything else goes to host.
func failExecsContaining(host *cliFirewallHost, sub string) {
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
			if env.Action == "shell.exec" {
				p, _ := proto.DecodePayload[proto.ExecPayload](env.Payload)
				if strings.Contains(p.Command, sub) {
					_, _ = host.call(ctx, server, env)
					return proto.Envelope{}, errors.New("test: connection reset by peer")
				}
			}
			return host.call(ctx, server, env)
		}
		a.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("test: no agent listening for web")
		}
	}
}

// FND-0597: an enable that fails after the server may have changed is audited:
// the attempt before anything is sent, and the failure, naming the armed
// timer, after.
func TestFwEnableFailureIsAuditedCLI(t *testing.T) {
	dir, host := setupFirewallCLI(t, transport.ModeReverse)
	host.probe = cliUFWActiveProbe()
	failExecsContaining(host, "ufw --force enable")

	r := runExecFleet(t, dir, "fw", "enable", "web", "--safe")
	if r.err == nil {
		t.Fatal("the enable step failed, so fw enable must fail")
	}
	requireAudit(t, dir, "firewall.enable.attempt", "fw --safe backend=ufw mode=reverse")
	requireAudit(t, dir, "firewall.enable.failed", "revert=fleet-fw-safe-revert-")
	if len(cliAudit(t, dir, "firewall.enable")) != 0 {
		t.Errorf("a failed enable must not be audited as firewall.enable")
	}
	if !strings.Contains(r.stderr, "cancel: fleet exec web 'systemctl stop fleet-fw-safe-revert-") {
		t.Errorf("stderr must say how to cancel the armed timer:\n%s", r.stderr)
	}
}

// FND-0597: a successful enable has its attempt audited too.
func TestFwEnableAttemptIsAuditedCLI(t *testing.T) {
	dir, host := setupFirewallCLI(t, transport.ModeReverse)
	host.probe = cliUFWActiveProbe()
	if r := runExecFleet(t, dir, "fw", "enable", "web", "--safe"); r.err != nil {
		t.Fatalf("fw enable --safe: %v", r.err)
	}
	requireAudit(t, dir, "firewall.enable.attempt", "fw --safe")
	requireAudit(t, dir, "firewall.enable", "fw --safe")
}

// FND-0597: fw allow that fails after reaching the server is audited, attempt
// and failure; it is not audited as an opened port.
func TestFwAllowFailureIsAuditedCLI(t *testing.T) {
	dir, host := setupFirewallCLI(t, transport.ModeReverse)
	failExecsContaining(host, "ufw allow")

	if r := runExecFleet(t, dir, "fw", "allow", "web", "443/tcp"); r.err == nil {
		t.Fatal("the allow failed, so fw allow must fail")
	}
	for _, action := range []string{"port.open.attempt", "port.open.failed"} {
		found := false
		for _, e := range cliAudit(t, dir, action) {
			found = found || (e.Target == "web/443/tcp" && strings.Contains(e.Details, "fw allow backend=ufw"))
		}
		if !found {
			t.Errorf("missing audit %s for web/443/tcp; have %+v", action, cliAudit(t, dir, action))
		}
	}
	if len(cliAudit(t, dir, "port.open")) != 0 {
		t.Errorf("a failed allow must not be audited as port.open")
	}
}

// FND-0417: arming was sent but its reply lost. Under the override the enable
// goes ahead, and the output names the timer the host may have armed and how
// to cancel it on either path.
func TestFwEnableUnconfirmedTimerIsNamedCLI(t *testing.T) {
	dir, host := setupFirewallCLI(t, transport.ModeReverse)
	host.probe = cliUFWActiveProbe()
	failExecsContaining(host, "systemd-run")

	r := runExecFleet(t, dir, "fw", "enable", "web", "--safe", "--force-i-have-console")
	if r.err != nil {
		t.Fatalf("fw enable with the override: %v (stderr=%q)", r.err, r.stderr)
	}
	for _, want := range []string{"may still have armed the self-revert timer fleet-fw-safe-revert-", "systemctl stop fleet-fw-safe-revert-", `pkill -f "[f]leet-fw-safe-revert-`} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
	requireAudit(t, dir, "firewall.enable", "revert=fleet-fw-safe-revert-")
}

// FND-0412: a too-short --undo-after is refused before anything is sent.
func TestFwEnableRefusesATooShortUndoAfterCLI(t *testing.T) {
	dir, host := setupFirewallCLI(t, transport.ModeReverse)
	r := runExecFleet(t, dir, "fw", "enable", "web", "--safe", "--undo-after", "5")
	if r.err == nil || !strings.Contains(r.err.Error(), "at least") {
		t.Fatalf("want a refusal naming the minimum; got %v", r.err)
	}
	if host.ranExec("") {
		t.Errorf("nothing may be sent to the server; execs=%q", host.execs)
	}
}
