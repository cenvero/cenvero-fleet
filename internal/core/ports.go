// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/logs"
)

// Opening and closing one port on whatever firewall a server has, with the
// lock-out protection of firewallsafe.go. `fleet fw allow` and the apps use it.

// ErrNoFirewall says that a server has no firewall fleet knows.
var ErrNoFirewall = errors.New("no supported firewall backend (nft/iptables/firewalld/ufw) detected")

// ErrFirewallAcceptsAll refuses to close one port of a firewall that lets in
// everything it has no rule against: taking a rule away changes nothing there.
var ErrFirewallAcceptsAll = errors.New("the firewall lets everything in, so no single port can be closed")

// PortStillOpenError says that a port was not closed, because a rule that is
// not for this port alone opens it as well.
type PortStillOpenError struct {
	Port PortSpec
	Rule string
}

func (e *PortStillOpenError) Error() string {
	return fmt.Sprintf("port %s is still open: this rule opens it too and was left in place: %s", e.Port, e.Rule)
}

// PortChange says where a port was opened or closed.
type PortChange struct {
	Backend FirewallBackend
	// Active is false for a firewall that is switched off or filters nothing,
	// so the port was open before.
	Active bool
	// Unchanged says that the port was so already. Only a change with
	// FirewallGuardOptions.Before finds out.
	Unchanged bool
}

// portEngine returns the firewall engine for a server and what it drives.
func (a *App) portEngine(serverName string) (*FirewallEngine, ServerRecord, FirewallBackend, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return nil, ServerRecord{}, "", err
	}
	engine := &FirewallEngine{AgentPort: server.Port, Server: server.Name, Mode: server.Mode, Exec: a.FirewallExec(server.Name)}
	backend, err := engine.DetectBackend()
	if err == nil && backend == FirewallBackendUnknown {
		err = fmt.Errorf("%w on %q", ErrNoFirewall, server.Name)
	}
	return engine, server, backend, err
}

// before calls opts.Before for the opening or closing of a port. unchanged says
// that there is nothing to do.
func (e *FirewallEngine) before(spec PortSpec, open bool, opts FirewallGuardOptions) (unchanged bool, err error) {
	if opts.Before == nil {
		return false, nil
	}
	view, err := e.view()
	if err != nil {
		return false, err
	}
	undo, err := view.undoPort(spec, open)
	if err != nil || undo == "" {
		return true, err
	}
	return false, opts.Before(undo)
}

// AllowPort opens a port. check, when set, may refuse the command first.
func (a *App) AllowPort(serverName string, spec PortSpec, check func(command string) error) (PortChange, error) {
	return a.AllowPortGuarded(serverName, spec, check, FirewallGuardOptions{})
}

// AllowPortGuarded is AllowPort with options.
func (a *App) AllowPortGuarded(serverName string, spec PortSpec, check func(command string) error, opts FirewallGuardOptions) (PortChange, error) {
	engine, server, backend, err := a.portEngine(serverName)
	if err != nil {
		return PortChange{}, err
	}
	command, err := allowPortCommand(backend, spec)
	if err != nil {
		return PortChange{}, err
	}
	if check != nil {
		if err := check(command); err != nil {
			return PortChange{}, err
		}
	}
	if unchanged, err := engine.before(spec, true, opts); err != nil || unchanged {
		return PortChange{Backend: backend, Active: true, Unchanged: unchanged}, err
	}
	if err := a.auditedPortChange("port.open", "allow", server.Name, backend, spec, func() error {
		_, err := engine.run(command)
		return err
	}); err != nil {
		return PortChange{}, err
	}
	change := PortChange{Backend: backend, Active: true}
	if status, err := engine.Status(); err == nil {
		change.Active = status.Active
	}
	return change, nil
}

// auditedPortChange records the attempt before the server is touched, as a
// failed or lost reply may still have changed the port, and then the outcome.
func (a *App) auditedPortChange(action, word, server string, backend FirewallBackend, spec PortSpec, change func() error) error {
	entry := logs.AuditEntry{Action: action + ".attempt", Target: server + "/" + spec.String(), Operator: a.operator(), Details: fmt.Sprintf("fw %s backend=%s", word, backend)}
	if err := a.AuditLog.Append(entry); err != nil {
		return fmt.Errorf("not changing the port without an audit record: %w", err)
	}
	if err := change(); err != nil {
		entry.Action = action + ".failed"
		entry.Details += fmt.Sprintf(" error=%q (the port may have changed anyway)", err.Error())
		if auditErr := a.AuditLog.Append(entry); auditErr != nil {
			return fmt.Errorf("%w (and the failure could not be audit-logged: %v)", err, auditErr)
		}
		return err
	}
	entry.Action = action
	return a.AuditLog.Append(entry)
}

// ClosePort closes a port. Closing the one fleet reaches the agent through is
// refused with an AgentLockoutError. It succeeds only when no rule opens the
// port any more. On ufw a TCP port is closed by the agent, which closes the UDP
// port of that number with it.
func (a *App) ClosePort(serverName string, spec PortSpec, check func(command string) error) (PortChange, error) {
	return a.ClosePortGuarded(serverName, spec, check, FirewallGuardOptions{})
}

// ClosePortGuarded is ClosePort with options, whose override it does not use.
func (a *App) ClosePortGuarded(serverName string, spec PortSpec, check func(command string) error, opts FirewallGuardOptions) (PortChange, error) {
	opts.ForceIHaveConsole = false
	engine, server, backend, err := a.portEngine(serverName)
	if err != nil {
		return PortChange{}, err
	}
	change := PortChange{Backend: backend, Active: true}
	command, err := closePortCommand(backend, spec)
	if err != nil {
		return change, err
	}
	if check != nil {
		if err := check(command); err != nil {
			return change, err
		}
	}
	if backend == FirewallBackendUFW && spec.Proto == ProtoTCP {
		change.Unchanged = opts.Before != nil
		if before := opts.Before; before != nil {
			opts.Before = func(undo string) error { change.Unchanged = false; return before(undo) }
		}
		err := a.SetPortGuarded(server.Name, spec.Port, false, opts)
		return change, err
	}
	if spec.Proto == ProtoTCP { // the agent is never reached over UDP
		if err := a.firewallGate(server, "port.close", fmt.Sprintf("close port %d", spec.Port), FirewallGuardOptions{}, a.closeLockout(spec.Port)); err != nil {
			return change, err
		}
	}
	if backend != FirewallBackendUFW {
		dump, err := engine.dumpRuleset(backend)
		if err != nil {
			return change, err
		}
		if _, drops := backendState(backend, dump); !drops {
			return change, ErrFirewallAcceptsAll
		}
	}
	if unchanged, err := engine.before(spec, false, opts); err != nil || unchanged {
		change.Unchanged = unchanged
		return change, err
	}
	return change, a.auditedPortChange("port.close", "close", server.Name, backend, spec, func() error {
		if _, err := engine.run(command); err != nil {
			return err
		}
		rules, err := engine.run(openRulesCommand(backend))
		if err != nil {
			return fmt.Errorf("the rules could not be read to see whether the port is closed: %w", err)
		}
		for line := range strings.Lines(rules) {
			if ruleOpensPort(line, spec) {
				return &PortStillOpenError{Port: spec, Rule: strings.TrimSpace(line)}
			}
		}
		return nil
	})
}

// ErrCannotSwitchOff: fleet has no way to switch this kind of firewall off that
// could be taken back.
var ErrCannotSwitchOff = errors.New("only ufw and firewalld can be switched off from here")

// SwitchOffFirewall switches a server's firewall off, now and for the next
// start of the server. check, when set, may refuse the command first.
func (a *App) SwitchOffFirewall(serverName string, check func(command string) error, opts FirewallGuardOptions) (PortChange, error) {
	engine, server, backend, err := a.portEngine(serverName)
	if err != nil {
		return PortChange{}, err
	}
	change := PortChange{Backend: backend}
	command, undo := "", ""
	switch backend {
	case FirewallBackendUFW:
		command, undo = "ufw disable", "ufw --force enable"
	case FirewallBackendFirewalld:
		command, undo = "systemctl disable --now firewalld", "systemctl enable --now firewalld"
	default:
		return change, ErrCannotSwitchOff
	}
	view, err := engine.view()
	if err != nil {
		return change, err
	}
	if !view.Active && view.Unreadable == "" {
		change.Unchanged = true
		return change, nil
	}
	if view.bootState == triNo {
		undo = "systemctl start firewalld"
	}
	if check != nil {
		if err := check(command); err != nil {
			return change, err
		}
	}
	if opts.Before != nil {
		if err := opts.Before(undo); err != nil {
			return change, err
		}
	}
	if backend == FirewallBackendUFW {
		return change, a.SetFirewall(server.Name, false)
	}
	entry := logs.AuditEntry{Action: "firewall.disable.attempt", Target: server.Name, Operator: a.operator(), Details: "backend=" + string(backend)}
	if err := a.AuditLog.Append(entry); err != nil {
		return change, fmt.Errorf("not switching the firewall off without an audit record: %w", err)
	}
	if _, err := engine.run(command); err != nil {
		entry.Action = "firewall.disable.failed"
		entry.Details += fmt.Sprintf(" error=%q", err.Error())
		return change, errors.Join(err, a.AuditLog.Append(entry))
	}
	entry.Action = "firewall.disable"
	return change, a.AuditLog.Append(entry)
}

// closeLockout decides for firewallGate whether closing port cuts fleet off.
func (a *App) closeLockout(port int) func(AgentLink) *AgentLockoutError {
	return func(link AgentLink) *AgentLockoutError {
		if refusal := portCloseLockout(link, port); refusal != nil || link.reverse() {
			return refusal
		}
		// Behind port forwarding the server's firewall sees the port the
		// agent listens on there, not the record's: closing that one
		// locks fleet out just the same.
		if host := a.hostAgentLink(link); host.Port != link.Port {
			return portCloseLockout(host, port)
		}
		return nil
	}
}

// closePortCommand takes away the rules that open exactly this port. That none
// is there is no error.
func closePortCommand(backend FirewallBackend, spec PortSpec) (string, error) {
	portProto, proto, port := shellQuote(spec.String()), string(spec.Proto), strconv.Itoa(spec.Port)
	switch backend {
	case FirewallBackendUFW:
		return "ufw --force delete allow " + portProto + " && ufw --force delete limit " + portProto, nil
	case FirewallBackendFirewalld:
		return "if firewall-cmd --state >/dev/null 2>&1; then " +
			"firewall-cmd --permanent --remove-port=" + portProto + " && firewall-cmd --remove-port=" + portProto + "; " +
			"else firewall-offline-cmd --remove-port=" + portProto + "; fi", nil
	case FirewallBackendNftables:
		// Only in fleet's own chain, by the handle, which `nft -a` lists last.
		return "for h in $(nft -a list chain inet fleet input 2>/dev/null | " +
			"sed -n 's/^[[:space:]]*" + proto + " dport " + port + " accept.*# handle \\([0-9][0-9]*\\)$/\\1/p'); do " +
			"nft delete rule inet fleet input handle \"$h\" || exit 1; done", nil
	case FirewallBackendIptables:
		rule := "-p " + proto + " --dport " + port + " -j ACCEPT"
		return "for i in iptables ip6tables; do command -v $i >/dev/null 2>&1 || continue; " +
			"n=0; while [ $n -lt 50 ] && $i -D INPUT " + rule + " 2>/dev/null; do n=$((n+1)); done; done", nil
	}
	return "", fmt.Errorf("unsupported firewall backend %q", backend)
}

// openRulesCommand lists what lets traffic in, one rule or service a line.
func openRulesCommand(backend FirewallBackend) string {
	switch backend {
	case FirewallBackendUFW:
		return "ufw show added | grep -E '^ufw (allow|limit) ' || true"
	case FirewallBackendFirewalld:
		return "if firewall-cmd --state >/dev/null 2>&1; then firewall-cmd --list-ports && firewall-cmd --list-rich-rules && " +
			"for s in $(firewall-cmd --list-services); do echo \"service $s: $(firewall-cmd --permanent --service=\"$s\" --get-ports)\"; done; " +
			"else firewall-offline-cmd --list-ports; fi"
	case FirewallBackendNftables:
		return "nft list ruleset | grep ' dport .*accept' || true"
	case FirewallBackendIptables:
		return "{ iptables -S INPUT; ip6tables -S INPUT 2>/dev/null; } | grep -e '-j ACCEPT' || true"
	}
	return "true"
}

// ruleOpensPort reports whether a line of openRulesCommand is about this port,
// alone or in a list or range. In doubt it says so.
func ruleOpensPort(line string, spec PortSpec) bool {
	line = strings.ToLower(line)
	other := "tcp"
	if spec.Proto == ProtoTCP {
		other = "udp"
	}
	for _, only := range []string{"-p " + other, "proto " + other, other + " dport", `protocol="` + other + `"`} {
		if strings.Contains(line, only) {
			return false
		}
	}
	return slices.ContainsFunc(strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t\r\n,{}\"=", r) }), func(word string) bool {
		ports, proto, _ := strings.Cut(word, "/")
		if proto == other {
			return false
		}
		first, last, ranged := strings.Cut(strings.Replace(ports, ":", "-", 1), "-")
		from, err := strconv.Atoi(first)
		if err != nil {
			return false
		}
		to := from
		if ranged {
			if to, err = strconv.Atoi(last); err != nil {
				return false
			}
		}
		return from <= spec.Port && spec.Port <= to
	})
}
