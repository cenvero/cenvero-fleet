// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ports

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
)

// Changer changes the firewalls of servers. Every change goes through the
// lock-out protection of core and goes back after a while unless it is kept.
type Changer struct {
	App    *core.App
	Guards *guards.Keeper
	// Policy may refuse a command.
	Policy func(command string) error
	After  time.Duration
}

var (
	// ErrOnlyUFW: the agent adds rules to ufw only.
	ErrOnlyUFW = errors.New("rules can be added to ufw only so far")
	// ErrBadRule: it is not one the agent takes.
	ErrBadRule = errors.New(`a rule reads "allow 443/tcp" or "deny from 192.0.2.0/24 to any port 22"`)
)

// CutOffError asks before programs are cut off from the network.
type CutOffError struct{ Programs []string }

func (e *CutOffError) Error() string {
	return "these cannot be reached from outside any more once the firewall is on: " + strings.Join(e.Programs, ", ")
}

// Set opens or closes a port. There is no item when it was so already.
func (c Changer) Set(ctx context.Context, server string, spec core.PortSpec, open bool) (*guards.Item, error) {
	title := "Close port "
	if open {
		title = "Open port "
	}
	request := guards.Request{Server: server, Title: title + strings.TrimSuffix(spec.String(), "/tcp"), Command: title + spec.String(), After: c.After}
	return c.Guards.Around(ctx, request, func(before func(undo string) error) error {
		opts := core.FirewallGuardOptions{Before: before}
		var err error
		if open {
			_, err = c.App.AllowPortGuarded(server, spec, c.Policy, opts)
		} else {
			_, err = c.App.ClosePortGuarded(server, spec, c.Policy, opts)
		}
		return err
	})
}

// enabling is the command that stands for switching a firewall on, for the
// command policy.
var enabling = map[core.FirewallBackend]string{
	core.FirewallBackendUFW: "ufw --force enable", core.FirewallBackendFirewalld: "systemctl enable --now firewalld",
	core.FirewallBackendNftables: "nft chain inet fleet input '{ policy drop ; }'", core.FirewallBackendIptables: "iptables -P INPUT DROP",
}

// Switch switches the firewall on or off. Before it is switched on, a
// CutOffError names what would not be reachable any more, unless confirmed. The
// port through which fleet reaches the server is opened first where that is
// needed.
func (c Changer) Switch(ctx context.Context, server core.ServerRecord, on, confirmed bool) (*guards.Item, error) {
	request := guards.Request{Server: server.Name, Title: "Switch the firewall off", Command: "Switch the firewall off", After: c.After}
	if !on {
		return c.Guards.Around(ctx, request, func(before func(undo string) error) error {
			_, err := c.App.SwitchOffFirewall(server.Name, c.Policy, core.FirewallGuardOptions{Before: before})
			return err
		})
	}
	view, err := c.App.ReadFirewall(ctx, server.Name)
	switch {
	case err != nil:
		return nil, err
	case view.Backend == core.FirewallBackendUnknown:
		return nil, core.ErrNoFirewall
	case view.Unreadable != "":
		return nil, errors.New("fleet could not read the firewall: " + view.Unreadable)
	case view.Active && view.DefaultDrop:
		return nil, nil
	}
	if err := c.Policy(enabling[view.Backend]); err != nil {
		return nil, err
	}
	if !confirmed {
		state, err := Ask(ctx, c.App, server)
		if err != nil {
			return nil, err
		}
		if !view.SwitchedOn().CanCheck(len(state.Items)) {
			return nil, core.ErrTooManyRules
		}
		if programs := cutOff(state, view); len(programs) > 0 {
			return nil, &CutOffError{Programs: programs}
		}
	}
	request.Title, request.Command = "Switch the firewall on", "Switch the firewall on"
	return c.Guards.Around(ctx, request, func(before func(undo string) error) error {
		enable := func() error {
			_, auditErr, err := c.App.EnableFirewallSafe(server.Name, core.EnableSafeOptions{UndoDelaySecs: int(c.After / time.Second),
				Arm: func(undo string, _ int) error { return before(undo) }})
			return errors.Join(err, auditErr)
		}
		err := enable()
		var refusal *core.AgentLockoutError
		if errors.As(err, &refusal) && view.AgentPort > 0 && refusal.Fix == core.FixFwAllowCommand(server.Name, view.AgentPort) {
			// What the refusal says has to be done first.
			if _, err := c.App.AllowPort(server.Name, core.PortSpec{Port: view.AgentPort, Proto: core.ProtoTCP}, c.Policy); err != nil {
				return err
			}
			err = enable()
		}
		return err
	})
}

// rulePattern is what the agent takes (agent/firewall.go).
var rulePattern = regexp.MustCompile(`^(?i)(allow|deny|limit|reject)\s+(\d{1,5}(/tcp|/udp)?|from\s+[\d./a-f:]+\s+to\s+any\s+port\s+\d{1,5}(/tcp|/udp|\s+proto\s+(tcp|udp))?)$`)

var longProto = regexp.MustCompile(`(?i)\s+proto\s+(tcp|udp)$`)

// AddRule adds a rule in ufw's own words.
func (c Changer) AddRule(ctx context.Context, server, rule string) (*guards.Item, error) {
	rule = strings.Join(strings.Fields(rule), " ")
	if !rulePattern.MatchString(rule) {
		return nil, ErrBadRule
	}
	// The one way to write it that every agent knows.
	rule = longProto.ReplaceAllString(rule, "/$1")
	view, err := c.App.ReadFirewall(ctx, server)
	if err != nil {
		return nil, err
	}
	if view.Backend != core.FirewallBackendUFW {
		return nil, ErrOnlyUFW
	}
	if err := c.Policy("ufw " + rule); err != nil {
		return nil, err
	}
	return c.Guards.Around(ctx, guards.Request{Server: server, Title: "New firewall rule", Command: "ufw " + rule, After: c.After},
		func(before func(undo string) error) error {
			return c.App.AddFirewallRuleGuarded(server, rule, core.FirewallGuardOptions{Before: before})
		})
}
