// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
)

// FL-029 — firewall-safe, and the agent-lockout gate.
//
// SAFETY-CRITICAL. Locking the controller out of its own agent is unrecoverable
// without console access, so the cardinal rule everywhere in this file is: a
// change that could block traffic runs only after fleet has READ the host's
// rules and confirmed the agent connection survives it. When it would not, or
// when the state cannot be read, the change is refused (fail closed) with an
// AgentLockoutError naming the exact command to run first. Only the deliberate
// --force-i-have-console override goes past a refusal, and callers audit-log
// every refusal and every override.
//
// What "survives" means depends on how the controller reaches the agent:
//   - direct mode: the agent listens on ServerRecord.Port (or, behind port
//     forwarding, on the port its own sockets show; see hostAgentPort), which
//     must stay allowed inbound (TCP) with no rule denying it;
//   - reverse mode: the agent dials out, so no inbound port matters, but the
//     input policy must keep established/related traffic (the replies on the
//     agent's own outbound connection) and outgoing traffic must stay allowed
//     so the agent can dial again after a disconnect.
//
// Two stacks share the gate: `fleet fw` (this file's FirewallEngine, four
// backends over shell.exec) and the legacy `fleet firewall` / `fleet port`
// RPCs (ufw on the agent), which App wires through the same decisions in
// app.go.
//
// All remote commands are built from shell-quoted, validated values. The engine
// logic is pure and exercised through a fake exec function (FirewallExec); it
// does not depend on *App.

// FirewallBackend identifies a detected/normalized host firewall engine.
type FirewallBackend string

const (
	FirewallBackendUnknown   FirewallBackend = "unknown"
	FirewallBackendNftables  FirewallBackend = "nftables"
	FirewallBackendIptables  FirewallBackend = "iptables"
	FirewallBackendFirewalld FirewallBackend = "firewalld"
	FirewallBackendUFW       FirewallBackend = "ufw"
)

// FirewallExec runs a remote command and returns combined stdout, the exit code,
// and a transport-level error (nil unless the call itself failed). It mirrors the
// shape of App.ExecCommand so the engine can be driven by a fake in tests.
type FirewallExec func(command string) (stdout string, exitCode int, err error)

// FirewallProtocol is a normalized L4 protocol for an allow/deny rule.
type FirewallProtocol string

const (
	ProtoTCP FirewallProtocol = "tcp"
	ProtoUDP FirewallProtocol = "udp"
)

// PortSpec is a validated port/proto pair (e.g. 443/tcp).
type PortSpec struct {
	Port  int
	Proto FirewallProtocol
}

func (p PortSpec) String() string {
	return fmt.Sprintf("%d/%s", p.Port, p.Proto)
}

// ParsePortSpec parses "<port>" or "<port>/<proto>" into a validated PortSpec.
// A bare port defaults to tcp. Ports must be 1-65535; proto must be tcp or udp.
func ParsePortSpec(spec string) (PortSpec, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return PortSpec{}, fmt.Errorf("empty port spec")
	}
	portPart, protoPart, hasProto := strings.Cut(spec, "/")
	portPart = strings.TrimSpace(portPart)
	port, err := strconv.Atoi(portPart)
	if err != nil {
		return PortSpec{}, fmt.Errorf("invalid port %q: must be a number", portPart)
	}
	if port < 1 || port > 65535 {
		return PortSpec{}, fmt.Errorf("invalid port %d: must be 1-65535", port)
	}
	proto := ProtoTCP
	if hasProto {
		switch strings.ToLower(strings.TrimSpace(protoPart)) {
		case "tcp", "":
			proto = ProtoTCP
		case "udp":
			proto = ProtoUDP
		default:
			return PortSpec{}, fmt.Errorf("invalid protocol %q: must be tcp or udp", protoPart)
		}
	}
	return PortSpec{Port: port, Proto: proto}, nil
}

// FirewallEngine is a pure, testable firewall driver bound to a single server's
// agent. It never depends on *App: callers pass an exec function.
type FirewallEngine struct {
	// AgentPort is the direct agent's listening port, which must stay reachable.
	AgentPort int
	// Exec runs a remote command. Required.
	Exec FirewallExec
	// Server names the server in refusals and remediation commands.
	Server string
	// Mode is how the controller reaches the agent. Anything but reverse is
	// treated as direct.
	Mode transport.Mode
	// Arm, when set, makes sure that the server takes the change back in time
	// unless a person keeps it, instead of the engine's own timer. undo is the
	// command for that. It is not called when there is nothing to take back.
	Arm func(undo string, delaySecs int) error
	// BeforeOverride, when set, runs before --force-i-have-console skips a
	// refusal (callers audit-log it there). An error stops the change.
	BeforeOverride func(*AgentLockoutError) error
}

func (e *FirewallEngine) link() AgentLink {
	return AgentLink{Server: e.Server, Mode: e.Mode, Port: e.AgentPort}
}

func (e *FirewallEngine) mode() string {
	if e.Mode == transport.ModeReverse {
		return transport.ModeReverse.String()
	}
	return transport.ModeDirect.String()
}

// FirewallStatusReport is the normalized result of a status probe.
type FirewallStatusReport struct {
	Backend     FirewallBackend `json:"backend"`
	Active      bool            `json:"active"`
	DefaultDrop bool            `json:"default_drop"`
	AgentPort   int             `json:"agent_port"`
	// RecordPort is the server record's port, set only when the agent listens
	// on another port as the server sees it (port forwarding): AgentPort is
	// then that port, which its firewall filters.
	RecordPort int `json:"record_port,omitempty"`
	// AgentPortAllowed is true when the agent port is allowed, and not denied,
	// in the rules `fleet fw enable` checks (for ufw, including rules pending
	// while it is inactive).
	AgentPortAllowed bool `json:"agent_port_allowed"`
	// Raw is the (trimmed) backend-native ruleset dump, for the operator's eyes.
	Raw string `json:"raw,omitempty"`
}

// DetectBackend probes the host and returns the first available, normalized
// firewall backend. It prefers higher-level managers (ufw/firewalld) over the
// raw engines so we drive the same tool the operator manages the host with.
func (e *FirewallEngine) DetectBackend() (FirewallBackend, error) {
	if e.Exec == nil {
		return FirewallBackendUnknown, fmt.Errorf("firewall engine: Exec is nil")
	}
	// Probe in priority order. `command -v <tool>` exits 0 when present.
	probes := []struct {
		tool    string
		backend FirewallBackend
	}{
		{"ufw", FirewallBackendUFW},
		{"firewall-cmd", FirewallBackendFirewalld},
		{"nft", FirewallBackendNftables},
		{"iptables", FirewallBackendIptables},
	}
	for _, p := range probes {
		cmd := "command -v " + shellQuote(p.tool) + " >/dev/null 2>&1 && echo yes || echo no"
		out, _, err := e.Exec(cmd)
		if err != nil {
			return FirewallBackendUnknown, err
		}
		if strings.TrimSpace(out) == "yes" {
			return p.backend, nil
		}
	}
	return FirewallBackendUnknown, nil
}

// Status detects the backend and returns a normalized status report.
func (e *FirewallEngine) Status() (FirewallStatusReport, error) {
	backend, err := e.DetectBackend()
	if err != nil {
		return FirewallStatusReport{}, err
	}
	report := FirewallStatusReport{Backend: backend, AgentPort: e.AgentPort}
	if backend == FirewallBackendUnknown {
		return report, nil
	}
	dump, err := e.dumpRuleset(backend)
	if err != nil {
		return report, err
	}
	rules, _, _ := strings.Cut(dump, guardMarker+"peers")
	report.Raw = strings.TrimSpace(rules)
	// For iptables, from the iptables listing alone: the ip6tables section
	// after it must not make an open IPv4 host read as default-drop.
	state := dump
	if backend == FirewallBackendIptables {
		state, _, _ = strings.Cut(dump, guardMarker+"ip6tables")
	}
	report.Active, report.DefaultDrop = backendState(backend, state)
	st := parseGuardState(backend, dump, nil, e.AgentPort)
	report.AgentPortAllowed = st.readErr == "" && st.agentAllowed && st.agentDenied == ""
	if st.recordPort != 0 && e.Mode != transport.ModeReverse {
		report.AgentPort, report.RecordPort = st.agentPort, st.recordPort
	}
	return report, nil
}

// ufwDumpCommand reads, without changing anything, what ufw enforces now and
// will enforce once enabled: status, the pending rule list (`ufw status` shows
// no rules while ufw is inactive), the default policies, and whether
// before.rules still accepts established/related traffic.
const ufwDumpCommand = "ufw status verbose 2>&1; " +
	"echo '" + guardMarker + "added'; ufw show added 2>&1; " +
	"echo '" + guardMarker + "defaults'; grep -E '^DEFAULT_(INPUT|OUTPUT)_POLICY=' /etc/default/ufw 2>&1; " +
	"echo '" + guardMarker + "before-rules'; grep -c -E -e '^-A ufw-before-input .*--(ct)?state RELATED,ESTABLISHED -j ACCEPT' /etc/ufw/before.rules 2>&1; " +
	"true"

// firewalldDumpCommand reads the running and permanent default zone when
// firewalld runs, or the permanent zone offline when it is stopped (the daemon
// is needed for firewall-cmd), plus whether the unit is enabled at boot. All
// permanent zones are listed too, for the sources and interfaces that put the
// controller's traffic in another zone than the default one. The
// policies and direct rules (running and permanent, or offline) are what can
// filter the server's outgoing traffic.
const firewalldDumpCommand = "if firewall-cmd --state >/dev/null 2>&1; then " +
	"echo '" + guardMarker + "firewalld-running'; firewall-cmd --list-all 2>&1; " +
	"echo '" + guardMarker + "permanent'; firewall-cmd --permanent --list-all 2>&1; " +
	"echo '" + guardMarker + "permanent-zones'; firewall-cmd --permanent --list-all-zones 2>&1; " +
	// Every active zone: the agent's traffic may arrive on an interface (or
	// from a source) bound to a zone other than the default one.
	"echo '" + guardMarker + "zones'; for z in $(firewall-cmd --get-active-zones 2>/dev/null | grep -v '^[[:space:]]'); do firewall-cmd --zone=\"$z\" --list-all 2>&1; done; " +
	"echo '" + guardMarker + "policies'; firewall-cmd --list-all-policies 2>&1; firewall-cmd --permanent --list-all-policies 2>&1; " +
	"echo '" + guardMarker + "direct'; firewall-cmd --direct --get-all-rules 2>&1; firewall-cmd --permanent --direct --get-all-rules 2>&1; " +
	"else echo '" + guardMarker + "firewalld-stopped'; echo '" + guardMarker + "permanent'; firewall-offline-cmd --list-all 2>&1; " +
	"echo '" + guardMarker + "permanent-zones'; firewall-offline-cmd --list-all-zones 2>&1; " +
	"echo '" + guardMarker + "policies'; firewall-offline-cmd --list-all-policies 2>&1; " +
	"echo '" + guardMarker + "direct'; firewall-offline-cmd --direct --get-all-rules 2>&1; fi; " +
	"echo \"" + guardMarker + "unit $(systemctl is-enabled firewalld 2>&1)\""

// dumpRuleset returns the backend-native, read-only state dump the gate and
// the status report parse.
func (e *FirewallEngine) dumpRuleset(backend FirewallBackend) (string, error) {
	var cmd string
	switch backend {
	case FirewallBackendUFW:
		cmd = ufwDumpCommand
	case FirewallBackendFirewalld:
		cmd = firewalldDumpCommand
	case FirewallBackendNftables:
		cmd = "nft list ruleset 2>&1 || true"
	case FirewallBackendIptables:
		// ip6tables in its own section: enable sets the IPv6 INPUT policy
		// too, so the gate and the undo need both families.
		cmd = "iptables -S 2>&1 || true; echo '" + guardMarker + "ip6tables'; " +
			"if command -v ip6tables >/dev/null 2>&1; then ip6tables -S 2>&1 || true; else echo 'ip6tables: command not found'; fi"
	default:
		return "", nil
	}
	// Also list the controller's connections to the agent port, so rules
	// restricted to its address, network or interface can be checked.
	out, _, err := e.Exec(cmd + "; " + agentPeersCommand)
	if err != nil {
		return out, err
	}
	// Connections can be many on a busy server; they are read line by line.
	if rules, _, _ := strings.Cut(out, guardMarker+"peers"); len(rules) > maxFirewallRules {
		return "", ErrTooManyRules
	}
	return out, nil
}

// maxFirewallRules bounds the rules of a server, in bytes, that fleet reads: the
// server decides what it answers.
const maxFirewallRules = 4 << 20

// ErrTooManyRules: looking through the rules of the firewall would take too long.
var ErrTooManyRules = errors.New("the firewall has more rules than Fleet looks through")

// AllowPort builds and applies the backend-native command that opens a port for
// the given protocol. Opening a port never reduces reachability, and none of
// the commands replaces the policy (see allowPortCommand), so it needs no gate.
func (e *FirewallEngine) AllowPort(backend FirewallBackend, spec PortSpec) (string, error) {
	cmd, err := allowPortCommand(backend, spec)
	if err != nil {
		return "", err
	}
	return e.run(cmd)
}

// Self-revert methods reported by the host when the timer is armed.
const (
	RevertMethodSystemd = "systemd-run"
	RevertMethodSetsid  = "setsid"
	revertArmedPrefix   = "fleet-fw-safe-revert:armed:"
	revertIDPrefix      = "fleet-fw-safe-revert-"
)

// MinUndoDelaySecs is the shortest --undo-after accepted. The timer is armed
// in one round trip and the enable is sent in the next, so a shorter delay can
// fire the undo before, or in the middle of, the enable, leaving the firewall
// on with nothing left to revert it.
const MinUndoDelaySecs = 30

// EnableSafeResult reports the outcome of a guarded `enable --safe`.
type EnableSafeResult struct {
	Backend   FirewallBackend `json:"backend"`
	Mode      string          `json:"mode"`
	AgentPort int             `json:"agent_port"`
	// RecordPort is the server record's port, set only when the agent listens
	// on another port as the server sees it (port forwarding): AgentPort is
	// then that port, the one enable checked and kept open.
	RecordPort int `json:"record_port,omitempty"`
	// AgentPortConfirmed is true when the agent port was already allowed before
	// anything changed (direct mode).
	AgentPortConfirmed bool `json:"agent_port_confirmed"`
	// AgentAllowCmd is the agent-port allow enable ran itself, which happens
	// only under --force-i-have-console when the port was not confirmed.
	AgentAllowCmd   string `json:"agent_allow_cmd,omitempty"`
	EnableCmd       string `json:"enable_cmd"`
	UndoCmd         string `json:"undo_cmd"`
	UndoScheduled   bool   `json:"undo_scheduled"`
	UndoDelaySecs   int    `json:"undo_delay_secs"`
	UndoScheduleErr string `json:"undo_schedule_err,omitempty"`
	// RevertMethod is how the host armed the self-revert: "systemd-run" or
	// "setsid". RevertID names the timer: the systemd unit, or the setsid job's
	// $0. CancelCmd, run on the server, cancels it. Nothing cancels it
	// automatically. When arming was sent but not confirmed (UndoScheduled is
	// false), RevertID and CancelCmd are still set: the host may have armed
	// the timer anyway, and CancelCmd tries both paths.
	RevertMethod string `json:"revert_method,omitempty"`
	RevertID     string `json:"revert_id,omitempty"`
	CancelCmd    string `json:"cancel_cmd,omitempty"`
	// RevertUnit is the systemd unit of the timer, set only on the systemd-run
	// path (the setsid path has no unit).
	RevertUnit string `json:"revert_unit,omitempty"`
	// IPv6Unfiltered, for iptables, says why enable left IPv6 alone (no
	// usable ip6tables); empty when it set the IPv6 policy too.
	IPv6Unfiltered string `json:"ipv6_unfiltered,omitempty"`
	// Overrode lists the refusals --force-i-have-console skipped.
	Overrode []string `json:"overrode,omitempty"`
}

// EnableSafe enables a default-drop firewall WITHOUT locking out the agent.
//
// Order of operations:
//  1. Read the host's state. Nothing has changed yet.
//  2. The gate: refuse unless the agent connection survives (direct: the agent
//     port is allowed and not denied; reverse: established/related traffic is
//     kept and outgoing traffic allowed). The refusal names the command to run
//     first (`fleet fw allow`). The state is read in full or the call refuses.
//  3. Only under --force-i-have-console, with the agent port not confirmed,
//     allow it now (idempotently) before anything tightens.
//  4. Arm the self-reverting (dead-man) undo, built from the snapshot taken in
//     step 1, and require the host to confirm which path armed it. If arming
//     fails we fail CLOSED and do not apply the firewall.
//  5. Only then apply the enable.
//
// forceIHaveConsole skips the refusals in steps 2 and 4 because the operator
// has asserted out-of-band console access; BeforeOverride runs first.
func (e *FirewallEngine) EnableSafe(backend FirewallBackend, forceIHaveConsole bool, undoDelaySecs int) (EnableSafeResult, error) {
	if e.Exec == nil {
		return EnableSafeResult{}, fmt.Errorf("firewall engine: Exec is nil")
	}
	reverse := e.Mode == transport.ModeReverse
	if !reverse && (e.AgentPort < 1 || e.AgentPort > 65535) {
		refusal := lockout("enable the firewall", fmt.Sprintf("the agent port %d is invalid, so fleet cannot tell which port must stay open; "+
			"set the server record's port to the port the agent listens on", e.AgentPort), "")
		refusal.Server, refusal.Op, refusal.Unskippable = e.Server, "fw.enable", true
		if refusal.Server == "" {
			refusal.Server = "<server>"
		}
		return EnableSafeResult{}, refusal
	}
	if backend == FirewallBackendUnknown {
		return EnableSafeResult{}, fmt.Errorf("no supported firewall backend detected; refusing to enable")
	}
	if undoDelaySecs <= 0 {
		undoDelaySecs = 60
	}
	if undoDelaySecs < MinUndoDelaySecs {
		return EnableSafeResult{}, fmt.Errorf("--undo-after %d is too short: the self-revert must not fire before the enable has finished, "+
			"so it must be at least %d seconds", undoDelaySecs, MinUndoDelaySecs)
	}
	result := EnableSafeResult{Backend: backend, Mode: e.mode(), UndoDelaySecs: undoDelaySecs}
	if !reverse {
		result.AgentPort = e.AgentPort
	}
	// The revert id names this run's timer, and the tag marks the rules this
	// run inserts, so its undo deletes exactly those.
	revertID := selfRevertUnitName()
	tag := safeRunTag(revertID)

	// 1) Read the state before changing anything.
	dump, derr := e.dumpRuleset(backend)
	state := parseGuardState(backend, dump, derr, e.AgentPort)
	agentPort := e.AgentPort
	if !reverse && state.recordPort != 0 {
		// Port forwarding: the server's firewall sees the port the agent
		// listens on there, so that is the one to keep open.
		agentPort = state.agentPort
		result.AgentPort, result.RecordPort = agentPort, e.AgentPort
	}
	result.AgentPortConfirmed = !reverse && state.readErr == "" && state.agentAllowed && state.agentDenied == ""
	if backend == FirewallBackendIptables && state.ip6Policy == "" {
		result.IPv6Unfiltered = state.ip6Note
		if state.readErr != "" {
			result.IPv6Unfiltered = "fleet could not read the firewall state"
		}
	}

	// 2) The gate.
	if refusal := enableLockout(e.link(), state, FixFwAllowCommand(e.Server, e.AgentPort)); refusal != nil {
		if err := e.overrideOrRefuse(forceIHaveConsole, refusal, &result); err != nil {
			return result, err
		}
	}

	// 3) The agent port is unconfirmed only under the override: allow it before
	//    anything tightens. Skipped when it was confirmed, so an operator's
	//    narrower allow (one source address, say) is never widened.
	if !reverse && !result.AgentPortConfirmed {
		allowCmd, err := allowPortCommand(backend, PortSpec{Port: agentPort, Proto: ProtoTCP})
		if err != nil {
			return result, err
		}
		result.AgentAllowCmd = allowCmd
		if _, err := e.run(allowCmd); err != nil {
			return result, fmt.Errorf("failed to allow agent port %d before enabling firewall: %w", agentPort, err)
		}
	}

	// 4) Arm the self-revert BEFORE applying, so even an apply that cuts us off
	//    rolls back on its own.
	undoCmd := undoCommand(backend, state, tag)
	result.UndoCmd = undoCmd
	scheduleCmd, armErr := armSelfRevertCommand(undoCmd, undoDelaySecs, revertID)
	if e.Arm != nil {
		if undoCmd != "true" {
			armErr = e.Arm(undoCmd, undoDelaySecs)
		}
		if result.UndoScheduled = armErr == nil; armErr != nil {
			return result, armErr
		}
	} else if armErr == nil {
		out, err := e.run(scheduleCmd)
		method := revertMethodFrom(out)
		switch {
		case err != nil:
			armErr = err
		case method == "":
			armErr = fmt.Errorf("the host did not confirm the timer was armed (output: %s)", firstLine(out))
		default:
			result.UndoScheduled = true
			result.RevertMethod = method
			result.RevertID = revertID
			result.CancelCmd = cancelRevertCommand(method, revertID)
			if method == RevertMethodSystemd {
				result.RevertUnit = revertID
			}
		}
		if armErr != nil {
			// The host may have armed it all the same (the reply was lost, or
			// cut before the confirmation): name it, so it can be cancelled.
			result.RevertID = revertID
			result.CancelCmd = cancelRevertCommand("", revertID)
		}
	}
	if armErr != nil {
		result.UndoScheduleErr = armErr.Error()
		reason := fmt.Sprintf("the auto-revert (dead-man) timer could not be armed (%v), and a default-deny "+
			"firewall without a confirmed self-revert risks a permanent lockout", armErr)
		if result.RevertID != "" {
			reason += fmt.Sprintf(" (the host may still have armed it as %s; cancel it with `%s`)", result.RevertID, result.CancelCmd)
		}
		refusal := lockout("enable the firewall", reason, "")
		if err := e.overrideOrRefuse(forceIHaveConsole, refusal, &result); err != nil {
			return result, err
		}
	}

	// 5) Apply. The dead-man is confirmed armed, or the operator explicitly
	//    accepted the risk with --force-i-have-console.
	enableCmd := enableCommand(backend, state, tag)
	result.EnableCmd = enableCmd
	if _, err := e.run(enableCmd); err != nil {
		return result, fmt.Errorf("enable firewall failed: %w", err)
	}
	return result, nil
}

// EnableSafeOptions are the choices of EnableFirewallSafe.
type EnableSafeOptions struct {
	ForceIHaveConsole bool
	Confirmed         bool // see FirewallGuardOptions
	UndoDelaySecs     int
	Arm               func(undo string, delaySecs int) error // see FirewallEngine.Arm
}

// EnableCommand is what stands for switching a firewall on, for the command policy.
// The commands themselves depend on the rules that are there.
func EnableCommand(backend FirewallBackend) string {
	switch backend {
	case FirewallBackendFirewalld:
		return "systemctl enable --now firewalld"
	case FirewallBackendNftables:
		return "nft chain inet fleet input '{ policy drop ; }'"
	case FirewallBackendIptables:
		return "iptables -P INPUT DROP"
	}
	return agentFirewallCommand(true)
}

// EnableFirewallSafe is FirewallEngine.EnableSafe for a server of the fleet, with
// its records in the audit log: the attempt before the server is touched, as a
// failed or lost reply may still have allowed a port, armed the timer or enabled
// the firewall, and then the outcome. auditErr says that the firewall was enabled
// but the outcome could not be recorded.
func (a *App) EnableFirewallSafe(serverName string, opts EnableSafeOptions) (result EnableSafeResult, auditErr, err error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return result, nil, err
	}
	// Guard the REAL agent port, from the record, never a guessed default: an
	// allow for the wrong port would leave the actual agent connection to be
	// dropped. A direct record without a valid port makes `enable` refuse.
	engine := &FirewallEngine{AgentPort: server.Port, Server: server.Name, Mode: server.Mode, Exec: a.FirewallExec(serverName),
		BeforeOverride: a.AuditLockoutOverride, Arm: opts.Arm}
	backend, err := engine.DetectBackend()
	if err != nil {
		return result, nil, err
	}
	if backend == FirewallBackendUnknown {
		return result, nil, fmt.Errorf("%w on %q", ErrNoFirewall, serverName)
	}
	if err := a.CheckCommands(opts.Confirmed, EnableCommand(backend)); err != nil {
		return result, nil, err
	}
	entry := func(action, details string) error {
		return a.AuditLog.Append(logs.AuditEntry{Action: action, Target: serverName, Operator: a.operator(), Details: details})
	}
	if err := entry("firewall.enable.attempt", fmt.Sprintf("fw --safe backend=%s mode=%s undo_after=%d force_i_have_console=%t",
		backend, engine.mode(), opts.UndoDelaySecs, opts.ForceIHaveConsole)); err != nil {
		return result, nil, fmt.Errorf("not enabling the firewall without an audit record: %w", err)
	}
	result, err = engine.EnableSafe(backend, opts.ForceIHaveConsole, opts.UndoDelaySecs)
	var refusal *AgentLockoutError
	switch {
	case errors.As(err, &refusal):
		// Refused before the firewall changed; the refusal entry is this
		// attempt's outcome.
		if auditErr := a.AuditLockoutRefusal(refusal); auditErr != nil {
			err = fmt.Errorf("%w (and the refusal could not be audit-logged: %v)", err, auditErr)
		}
		return result, nil, err
	case err != nil:
		if auditErr := entry("firewall.enable.failed", fmt.Sprintf("fw --safe backend=%s mode=%s undo_scheduled=%t revert=%s overrode=%d error=%q",
			result.Backend, result.Mode, result.UndoScheduled, result.RevertID, len(result.Overrode), err.Error())); auditErr != nil {
			err = fmt.Errorf("%w (and the failure could not be audit-logged: %v)", err, auditErr)
		}
		return result, nil, err
	}
	return result, entry("firewall.enable", fmt.Sprintf("fw --safe backend=%s mode=%s undo_scheduled=%t revert=%s overrode=%d",
		result.Backend, result.Mode, result.UndoScheduled, result.RevertID, len(result.Overrode))), nil
}

// overrideOrRefuse returns the refusal unless force is set; with force it runs
// BeforeOverride (the audit hook) and records what was skipped.
func (e *FirewallEngine) overrideOrRefuse(force bool, refusal *AgentLockoutError, result *EnableSafeResult) error {
	refusal.Server, refusal.Op = e.Server, "fw.enable"
	if refusal.Server == "" {
		refusal.Server = "<server>"
	}
	if !force {
		return refusal
	}
	if e.BeforeOverride != nil {
		if err := e.BeforeOverride(refusal); err != nil {
			return fmt.Errorf("not using --force-i-have-console without an audit record: %w", err)
		}
	}
	result.Overrode = append(result.Overrode, refusal.Reason)
	return nil
}

// run executes a command and turns a non-zero exit into an error with stderr.
func (e *FirewallEngine) run(command string) (string, error) {
	if e.Exec == nil {
		return "", fmt.Errorf("firewall engine: Exec is nil")
	}
	out, code, err := e.Exec(command)
	if err != nil {
		return out, err
	}
	if code != 0 {
		// The server's own output: keep escape sequences out of the
		// operator's terminal, and bound its size.
		msg := safetext.Bound(safetext.Terminal(strings.TrimSpace(out), true), 2000)
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", code)
		}
		return out, fmt.Errorf("%s", msg)
	}
	return out, nil
}

// --- command builders (pure, shell-quoted) ---

// nftEnsureChain makes sure fleet's own input chain exists. Creating a base
// chain without a policy gives it "accept"; re-adding an existing chain without
// a policy leaves its policy unchanged.
const nftEnsureChain = "nft add table inet fleet 2>/dev/null; " +
	"nft add chain inet fleet input '{ type filter hook input priority 0 ; }' 2>/dev/null; "

// nftRulePresentAwk reads `nft list chain` output and exits 0 only when the
// chain holds the rule `want` exactly (a trailing comment aside, so a rule an
// earlier enable tagged counts) ahead of any rule that drops or rejects. A
// rule that merely contains the text, such as one restricted to some source
// address or interface, does not count, and neither does one an earlier drop
// shadows.
const nftRulePresentAwk = `{ r = $0; sub(/^[ \t]+/, "", r); sub(/[ \t]+$/, "", r); sub(/ comment "[^"]*"$/, "", r) } ` +
	`r == want { found = 1; exit } ` +
	`r ~ /^(drop|reject)$/ || r ~ /^(drop|reject) / || r ~ / (drop|reject)$/ || r ~ / (drop|reject) / { exit } ` +
	`END { exit !found }`

// nftEnsureRule inserts a rule at the top of the fleet input chain unless the
// chain already holds exactly `match` (see nftRulePresentAwk).
func nftEnsureRule(match, insert string) string {
	return "{ nft list chain inet fleet input 2>/dev/null | awk -v want=" + shellQuote(match) + " " + shellQuote(nftRulePresentAwk) +
		" || nft insert rule inet fleet input " + insert + "; }"
}

// fleetSafeTag starts the comment on every rule `enable --safe` inserts. Each
// run adds its own suffix (safeRunTag), so its undo deletes only the rules
// that run inserted. Rules from older fleet versions carry the bare tag.
const fleetSafeTag = "fleet-fw-safe"

// safeRunTag is the comment tag for the rules one enable run inserts, derived
// from its revert id. It uses only [a-z0-9-], so iptables lists it unquoted.
func safeRunTag(revertID string) string {
	return fleetSafeTag + "-" + strings.TrimPrefix(revertID, revertIDPrefix)
}

// safeAccept is an accept rule enable makes sure of before the drop policy:
// match is its iptables match, and listed is how `iptables -S` prints that
// match (an ERE).
type safeAccept struct{ match, listed string }

var (
	safeAcceptLoopback    = safeAccept{"-i lo", "-i lo"}
	safeAcceptEstablished = safeAccept{"-m conntrack --ctstate ESTABLISHED,RELATED", "-m conntrack --ctstate (ESTABLISHED,RELATED|RELATED,ESTABLISHED)"}
	// IPv6 neighbour discovery is ICMPv6 that is neither established nor
	// related: without it a default-drop host loses IPv6 altogether.
	safeAcceptICMPv6 = safeAccept{"-p ipv6-icmp", "-p (ipv6-icmp|icmpv6)"}
)

// safeAccepts lists the accepts enable makes sure of in bin's INPUT chain.
func safeAccepts(bin string) []safeAccept {
	if bin == "ip6tables" {
		return []safeAccept{safeAcceptLoopback, safeAcceptEstablished, safeAcceptICMPv6}
	}
	return []safeAccept{safeAcceptLoopback, safeAcceptEstablished}
}

// iptablesEnsure inserts the accept at the top of bin's INPUT chain, tagged
// with this run's tag, unless an equivalent accept is already there: untagged,
// or tagged by any enable run, so a re-run adds no duplicates.
func iptablesEnsure(bin string, a safeAccept, tag string) string {
	anyTag := "^-A INPUT " + a.listed + " -m comment --comment \"?" + fleetSafeTag + "(-[0-9]+)*\"? -j ACCEPT$"
	return "{ " + bin + " -C INPUT " + a.match + " -j ACCEPT 2>/dev/null || " +
		bin + " -C INPUT " + a.match + " -m comment --comment " + fleetSafeTag + " -j ACCEPT 2>/dev/null || " +
		bin + " --list-rules INPUT 2>/dev/null | grep -qE -- " + shellQuote(anyTag) + " || " +
		bin + " -I INPUT 1 " + a.match + " -m comment --comment " + tag + " -j ACCEPT; }"
}

// allowPortCommand returns the backend-native, idempotent command to allow a
// port/proto. None of them replaces the policy: in particular firewalld is not
// `--reload`ed, because a reload swaps the running rules for the permanent
// ones and drops any runtime-only allow (possibly the agent's).
func allowPortCommand(backend FirewallBackend, spec PortSpec) (string, error) {
	portProto := spec.String() // "443/tcp" — digits + known proto, safe but quoted below
	proto, port := string(spec.Proto), strconv.Itoa(spec.Port)
	switch backend {
	case FirewallBackendUFW:
		return "ufw allow " + shellQuote(portProto), nil
	case FirewallBackendFirewalld:
		// firewall-cmd needs the daemon; while it is stopped, write the
		// permanent config offline (it loads when firewalld starts).
		return "if firewall-cmd --state >/dev/null 2>&1; then " +
			"firewall-cmd --permanent --add-port=" + shellQuote(portProto) + " && firewall-cmd --add-port=" + shellQuote(portProto) + "; " +
			"else firewall-offline-cmd --add-port=" + shellQuote(portProto) + "; fi", nil
	case FirewallBackendNftables:
		// Insert (highest priority) an accept so it precedes the drop policy.
		return nftEnsureChain + nftEnsureRule(proto+" dport "+port+" accept",
			shellQuote(proto)+" dport "+shellQuote(port)+" accept"), nil
	case FirewallBackendIptables:
		// Insert at the top of INPUT so the accept beats a later drop, in
		// ip6tables too when it works: enable sets the IPv6 policy as well.
		rule := "-p " + shellQuote(proto) + " --dport " + shellQuote(port) + " -j ACCEPT"
		return "{ iptables -C INPUT " + rule + " 2>/dev/null || iptables -I INPUT 1 " + rule + "; } && " +
			"if command -v ip6tables >/dev/null 2>&1 && ip6tables -S INPUT >/dev/null 2>&1; then " +
			"ip6tables -C INPUT " + rule + " 2>/dev/null || ip6tables -I INPUT 1 " + rule + "; fi", nil
	default:
		return "", fmt.Errorf("unsupported firewall backend %q", backend)
	}
}

// enableCommand returns the backend-native command to enable a default-drop
// policy. For nft and iptables it first accepts established/related traffic
// (replies on connections the host opened, including a reverse agent's own)
// and loopback, idempotently, and sets the drop policy only once the accepts
// are in place. The rules it inserts carry tag. For iptables it does the same
// in ip6tables (plus ICMPv6) when the read found a working ip6tables. ufw and
// firewalld accept both in their stock rules.
func enableCommand(backend FirewallBackend, st firewallGuardState, tag string) string {
	switch backend {
	case FirewallBackendUFW:
		// --force avoids the interactive y/n prompt.
		return "ufw --force enable"
	case FirewallBackendFirewalld:
		return "systemctl enable --now firewalld"
	case FirewallBackendNftables:
		// `nft chain ... { policy drop ; }` MODIFIES the existing chain's policy;
		// re-adding it with `nft add chain ... { ... policy drop ; }` would fail
		// "File exists".
		comment := "comment '\"" + tag + "\"'"
		cmd := nftEnsureChain +
			nftEnsureRule(`iif "lo" accept`, "iif lo accept "+comment) + " && " +
			nftEnsureRule("ct state established,related accept", "ct state established,related accept "+comment) + " && "
		if st.nftPolicy != "drop" {
			// The inet chain filters IPv6 too, and neighbour discovery is
			// ICMPv6 that is neither established nor related: without it a
			// default-drop host loses IPv6 altogether. Added only when this
			// run is the one that sets the drop policy.
			cmd += nftEnsureRule("meta l4proto ipv6-icmp accept", "meta l4proto ipv6-icmp accept "+comment) + " && "
		}
		return cmd + "nft chain inet fleet input '{ policy drop ; }'"
	case FirewallBackendIptables:
		// Every accept first, in both families, then the drop policies, so
		// no family drops before its accepts are in place.
		bins := []string{"iptables"}
		if st.ip6Policy != "" {
			bins = append(bins, "ip6tables")
		}
		var steps []string
		for _, bin := range bins {
			for _, a := range safeAccepts(bin) {
				steps = append(steps, iptablesEnsure(bin, a, tag))
			}
		}
		for _, bin := range bins {
			steps = append(steps, bin+" -P INPUT DROP")
		}
		return strings.Join(steps, " && ")
	default:
		return "true"
	}
}

// iptablesUndoPrelude defines the helpers of an iptables undo. fleet_ipt runs
// an iptables command with -w (wait for the xtables lock) and retries it, with
// a last try without -w for an iptables too old to know it. fleet_fail
// reports a step that still failed, on stderr (the systemd unit's journal)
// and to syslog, and makes the undo exit non-zero.
const iptablesUndoPrelude = "fleet_rc=0; " +
	"fleet_fail() { echo \"fleet-fw-safe undo: $1\" >&2; logger -t fleet-fw-safe \"undo: $1\" 2>/dev/null; fleet_rc=1; }; " +
	"fleet_ipt() { fleet_b=$1; shift; fleet_n=0; while [ \"$fleet_n\" -lt 10 ]; do \"$fleet_b\" -w \"$@\" && return 0; " +
	"fleet_n=$((fleet_n+1)); sleep 3; done; \"$fleet_b\" \"$@\"; }; "

// disableCommand returns the backend-native command that reopens the host. It
// is the undo when fleet could not read what the host had before (only under
// --force-i-have-console); otherwise undoCommand restores that state.
func disableCommand(backend FirewallBackend) string {
	switch backend {
	case FirewallBackendUFW:
		return "ufw --force disable"
	case FirewallBackendFirewalld:
		return "systemctl stop firewalld"
	case FirewallBackendNftables:
		// Undo ONLY fleet's `inet fleet` table, never the whole host ruleset:
		// flip its policy back to accept first so the host reopens at once, then
		// delete it. Both steps tolerate a missing table. We deliberately do NOT
		// `nft flush ruleset` — that would wipe every unrelated host rule.
		return "nft chain inet fleet input '{ policy accept ; }' 2>/dev/null; " +
			"nft delete table inet fleet 2>/dev/null || true"
	case FirewallBackendIptables:
		// Without a read, enable left ip6tables alone (see enableCommand).
		return iptablesUndoPrelude + "fleet_ipt iptables -P INPUT ACCEPT || fleet_fail 'could not set the iptables INPUT policy back to ACCEPT'; " +
			"exit $fleet_rc"
	default:
		return "true"
	}
}

// nftDeleteTaggedRules deletes, by handle, the fleet input chain rules that
// carry exactly tag: the ones one enable run inserted. A delete that fails is
// reported with fleet_fail (see nftUndoCommand).
func nftDeleteTaggedRules(tag string) string {
	return "for h in $(nft -a list chain inet fleet input 2>/dev/null | " +
		"sed -n 's/.*comment \"" + tag + "\".*# handle \\([0-9][0-9]*\\).*/\\1/p'); do " +
		"nft delete rule inet fleet input handle \"$h\" || fleet_fail \"could not delete the nft fleet input rule with handle $h\"; done"
}

// nftChainEmptyAwk reads `nft list chain` output and exits 0 only when the
// chain holds no rule: nothing but the table and chain lines, its type and
// policy line, and closing braces.
const nftChainEmptyAwk = `/^[ \t]*(table|chain|type|policy|})/ || NF == 0 { next } { n++ } END { exit n > 0 }`

// nftUndoCommand restores the fleet input chain's accept policy, then deletes
// the rules this run inserted (tag). When enable created the chain (or the
// whole table), it then deletes the chain only if nothing else was added to
// it since, and the table only if it holds nothing else: an allow added
// meanwhile (`fleet fw allow`) stays. A step that fails is written to stderr (the systemd unit's journal)
// and to syslog, and the undo exits non-zero.
func nftUndoCommand(tag string, createdChain, createdTable bool) string {
	// It starts with the policy, so the host reopens before anything else.
	cmd := "nft chain inet fleet input '{ policy accept ; }'; fleet_policy_rc=$?; " +
		"fleet_rc=0; fleet_fail() { echo \"fleet-fw-safe undo: $1\" >&2; logger -t fleet-fw-safe \"undo: $1\" 2>/dev/null; fleet_rc=1; }; " +
		// A chain that is gone (enable never created it, say) filters nothing.
		"[ \"$fleet_policy_rc\" = 0 ] || ! nft list chain inet fleet input >/dev/null 2>&1 || " +
		"fleet_fail 'could not set the nft fleet input chain policy back to accept'; " +
		nftDeleteTaggedRules(tag) + "; "
	if createdChain {
		// Only an empty chain: a delete of a chain that holds rules may take
		// them with it.
		cmd += "nft list chain inet fleet input 2>/dev/null | awk " + shellQuote(nftChainEmptyAwk) + " && " +
			"nft delete chain inet fleet input 2>/dev/null; "
	}
	if createdTable {
		cmd += "nft list table inet fleet 2>/dev/null | grep -qE '^[[:space:]]*(chain|set|map|flowtable|counter|quota|limit|ct) ' || " +
			"nft delete table inet fleet 2>/dev/null; "
	}
	return cmd + "exit $fleet_rc"
}

// undoCommand is what the self-revert runs: it reverses exactly what
// enableCommand changes, using the state read before the change. It restores
// the policy first, so the host reopens before anything else runs, and then
// deletes only the rules this run inserted (those carrying tag), never the
// accepts an earlier enable added.
//
// When the policy already dropped before the change, enable changed no policy
// and the undo leaves the rules alone too: deleting accepts under a drop
// policy can only cut access, for instance once an earlier run's timer has
// fired and removed the accepts that run added.
//
// What it cannot restore:
//   - It never removes an allow rule, including an agent-port allow made under
//     --force-i-have-console: removing an allow can only cut access, and the
//     undo exists to restore it.
//   - Changes anyone made between the enable and the undo are kept.
//   - ufw: the undo only turns ufw back off; rules stay in its config.
//   - firewalld: the undo restores the service's running/boot state only;
//     zone changes stay.
//   - nft and iptables: enable's changes are not persisted (nftables.conf,
//     iptables-save or netfilter-persistent are left alone), so a reboot also
//     drops them.
//   - When the earlier state could not be read, it falls back to
//     disableCommand, which reopens the host rather than restoring it.
func undoCommand(backend FirewallBackend, st firewallGuardState, tag string) string {
	if st.readErr != "" {
		return disableCommand(backend)
	}
	switch backend {
	case FirewallBackendUFW:
		if st.active {
			return "true" // ufw was already on: enable changed nothing to revert
		}
		return "ufw --force disable"
	case FirewallBackendFirewalld:
		switch {
		case st.active && st.firewalldBootEnabled == triNo:
			return "systemctl disable firewalld" // keep it running, as it was
		case st.active:
			return "true"
		case st.firewalldBootEnabled == triYes:
			return "systemctl stop firewalld"
		default:
			return "systemctl disable --now firewalld"
		}
	case FirewallBackendNftables:
		if st.nftChain && st.nftPolicy == "drop" {
			return "true"
		}
		return nftUndoCommand(tag, !st.nftChain, !st.nftTable)
	case FirewallBackendIptables:
		return iptablesUndoCommand(st, tag)
	default:
		return "true"
	}
}

// iptablesUndoCommand is undoCommand for iptables, and for ip6tables when
// enable drove it too. Each lock-bound step is retried; a step that still
// fails is logged and makes the undo exit non-zero.
func iptablesUndoCommand(st firewallGuardState, tag string) string {
	type family struct{ bin, prior string }
	families := []family{{"iptables", st.iptPolicy}}
	if st.ip6Policy != "" {
		families = append(families, family{"ip6tables", st.ip6Policy})
	}
	var policies, deletes []string
	for _, f := range families {
		if f.prior == "DROP" {
			continue // enable changed nothing here worth undoing (see undoCommand)
		}
		policies = append(policies, "fleet_ipt "+f.bin+" -P INPUT ACCEPT || fleet_fail 'could not set the "+f.bin+" INPUT policy back to ACCEPT'")
		for _, a := range safeAccepts(f.bin) {
			rule := a.match + " -m comment --comment " + tag + " -j ACCEPT"
			deletes = append(deletes, "while "+f.bin+" -w -C INPUT "+rule+" 2>/dev/null; do fleet_ipt "+f.bin+" -D INPUT "+rule+
				" || { fleet_fail 'could not delete the "+f.bin+" rule "+rule+"'; break; }; done")
		}
	}
	if len(policies) == 0 {
		return "true"
	}
	return iptablesUndoPrelude + strings.Join(append(policies, deletes...), "; ") + "; exit $fleet_rc"
}

// selfRevertSeq is a process-local counter that makes successive self-revert unit
// names unique within one controller process. Combined with the pid and the
// wall-clock nanosecond it yields a unit name that does not collide on a second
// run against the same host (the static name "fleet-fw-safe-revert" made
// systemd-run fail "unit already exists" on the 2nd enable).
var selfRevertSeq uint64

// selfRevertUnitName returns a charset-safe, per-invocation-unique name for the
// self-revert timer: the systemd unit, or the setsid job's $0. It uses only
// [a-z0-9-], so it is a valid systemd unit and safe in a pkill pattern.
func selfRevertUnitName() string {
	n := atomic.AddUint64(&selfRevertSeq, 1)
	return fmt.Sprintf("%s%d-%d-%d", revertIDPrefix, os.Getpid(), time.Now().UnixNano(), n)
}

// scheduleSelfRevertCommand wraps an undo command in a one-shot self-reverting
// timer so the host reverts after delaySecs unless the operator cancels it.
// This is the dead-man: if `enable` cut us off, the timer fires and reopens the
// host. It fires just the same after a good enable unless cancelled.
//
// systemd-run is preferred (it executes the argv directly; undoCmd is quoted as
// one argument to `/bin/sh -c`). Without it, or when it fails, a detached
// `setsid sh -c 'sleep N; <undo>' <id>` runs the undo; the id as $0 is what
// cancelRevertCommand kills. The command prints which path armed the timer;
// with neither tool it exits 1, since a backgrounded missing `setsid` would
// still exit 0 and report a timer that does not exist.
//
// It returns the scheduling command and a new revert id (the systemd unit name
// on that path).
func scheduleSelfRevertCommand(undoCmd string, delaySecs int) (cmd, id string, err error) {
	id = selfRevertUnitName()
	cmd, err = armSelfRevertCommand(undoCmd, delaySecs, id)
	if err != nil {
		return "", "", err
	}
	return cmd, id, nil
}

// armSelfRevertCommand is scheduleSelfRevertCommand for a revert id chosen by
// the caller (from selfRevertUnitName).
func armSelfRevertCommand(undoCmd string, delaySecs int, id string) (string, error) {
	if strings.TrimSpace(undoCmd) == "" {
		return "", fmt.Errorf("empty undo command")
	}
	if delaySecs <= 0 {
		delaySecs = 60
	}
	if delaySecs < MinUndoDelaySecs {
		return "", fmt.Errorf("self-revert delay %ds is under the %ds minimum", delaySecs, MinUndoDelaySecs)
	}
	secs := strconv.Itoa(delaySecs)
	systemdPath := "systemd-run --on-active=" + shellQuote(secs+"s") + " --unit=" + shellQuote(id) +
		" /bin/sh -c " + shellQuote(systemdLiteral(undoCmd)) + " >/dev/null 2>&1"
	setsidPath := "setsid sh -c " + shellQuote("sleep "+secs+"; "+undoCmd) + " " + shellQuote(id) +
		" </dev/null >/dev/null 2>&1 &"
	return "if command -v systemd-run >/dev/null 2>&1 && " + systemdPath + "; then " +
		"echo " + shellQuote(revertArmedPrefix+RevertMethodSystemd) + "; " +
		"elif command -v setsid >/dev/null 2>&1; then " + setsidPath + " " +
		"echo " + shellQuote(revertArmedPrefix+RevertMethodSetsid) + "; " +
		"else echo 'fleet-fw-safe-revert: neither systemd-run nor setsid is available' >&2; exit 1; fi", nil
}

// revertMethodFrom returns the arming path the schedule command reported, or
// "" when it reported none.
func revertMethodFrom(out string) string {
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case revertArmedPrefix + RevertMethodSystemd:
			return RevertMethodSystemd
		case revertArmedPrefix + RevertMethodSetsid:
			return RevertMethodSetsid
		}
	}
	return ""
}

// cancelRevertCommand is the command, run on the server, that cancels an armed
// self-revert. On the setsid path the bracket keeps pkill from matching the
// shell that runs it. With no method (arming was not confirmed, so the path is
// unknown) it tries the systemd timer, then the setsid job.
func cancelRevertCommand(method, id string) string {
	if id == "" {
		return "systemctl stop " + id + ".timer"
	}
	pkill := `pkill -f "[` + id[:1] + `]` + id[1:] + `"`
	switch method {
	case RevertMethodSetsid:
		return pkill
	case RevertMethodSystemd:
		return "systemctl stop " + id + ".timer"
	default:
		return "systemctl stop " + id + ".timer 2>/dev/null || " + pkill
	}
}

// --- the agent-lockout gate (pure) ---

// AgentLink is how the controller reaches one server's agent: the facts the
// lockout gate protects.
type AgentLink struct {
	Server string
	Mode   transport.Mode
	// Port is the agent's listening port (ServerRecord.Port). Only a direct
	// agent listens; a reverse agent dials out and listens on nothing.
	Port int
}

func (l AgentLink) reverse() bool { return l.Mode == transport.ModeReverse }

// ResolveAgentLink returns the link the gate protects for a server record.
// Every mode other than reverse is treated as direct, the stricter case. A
// direct record must carry a real port: guarding a guessed one could allow the
// wrong port and drop the real agent connection, so fleet refuses instead.
func ResolveAgentLink(record ServerRecord) (AgentLink, error) {
	link := AgentLink{Server: record.Name, Mode: record.Mode, Port: record.Port}
	if link.reverse() {
		return link, nil
	}
	if record.Port < 1 || record.Port > 65535 {
		return link, fmt.Errorf("the server record for %q has no valid agent port (%d), so fleet cannot tell which port must stay open; "+
			"set the record's port to the port the agent listens on and retry", record.Name, record.Port)
	}
	return link, nil
}

// AgentLockoutError is the gate's refusal of a firewall change that could cut
// fleet off from a server's agent. Fix, when set, is the exact command that
// makes the change safe: run it first, then retry.
type AgentLockoutError struct {
	Server string
	// Op names the refused operation for the audit log: firewall.enable,
	// firewall.rule.add, port.close or fw.enable.
	Op string
	// Change is what was refused, in words ("enable the firewall").
	Change string
	Reason string
	Fix    string
	// Unskippable marks a refusal --force-i-have-console does not skip: fleet
	// does not know which port the agent listens on, so it could not even
	// allow that port first.
	Unskippable bool
}

func (e *AgentLockoutError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "refusing to %s on %s: %s", e.Change, e.Server, e.Reason)
	if e.Fix != "" {
		fmt.Fprintf(&b, ". Run this first, then retry: %s", e.Fix)
	}
	if e.Unskippable {
		b.WriteString(". --force-i-have-console cannot skip this check")
		return b.String()
	}
	fmt.Fprintf(&b, ". Only a person with out-of-band console access to %s who accepts losing the agent may pass "+
		"--force-i-have-console to skip this check; scripts and AI agents must not", e.Server)
	return b.String()
}

// cliWord renders s as one argument of a shell command line shown to the
// operator: bare when it is plainly safe, single-quoted otherwise.
func cliWord(s string) string {
	if s == "" {
		return "<server>"
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-@:/", r)) {
			return shellQuote(s)
		}
	}
	return s
}

// FixPortOpenCommand is the remediation for the legacy (ufw RPC) path.
func FixPortOpenCommand(server string, port int) string {
	return fmt.Sprintf("fleet port open %s %d", cliWord(server), port)
}

// FixFwAllowCommand is the remediation for the `fleet fw` path.
func FixFwAllowCommand(server string, port int) string {
	return fmt.Sprintf("fleet fw allow %s %d/tcp", cliWord(server), port)
}

type triState int

const (
	triUnknown triState = iota
	triYes
	triNo
)

// firewallGuardState is what the gate read from a host before changing it.
type firewallGuardState struct {
	backend FirewallBackend
	// readErr is set when the state could not be read. The gate then fails
	// closed: nothing it cannot see is assumed safe.
	readErr string
	active  bool
	// agentAllowed / agentDenied describe the agent port (TCP) in the rules that
	// are, or will be once enabled, in force. agentDenied is the offending rule.
	agentAllowed bool
	agentDenied  string
	// agentRestricted is an allow that admits the agent port only from some
	// sources or interfaces, which does not confirm the controller is among
	// them (kept to explain the refusal).
	agentRestricted string
	// peers are the connections to the agent port the server listed, the
	// controller's among them (see parseAgentPeers).
	peers agentPeers
	// agentPort is the port the gate checked: the one the agent listens on as
	// the server sees it (hostAgentPort). recordPort is set only when that is
	// not the record's port, which the controller dials (port forwarding).
	agentPort, recordPort int
	// agentOut are a reverse agent's connections to the controller, by the
	// controller's port, as leaving packets see them (agentSockets.outbound).
	agentOut map[int]agentPeers
	// Reverse-mode facts.
	keepsEstablished triState
	outgoingBlocked  triState
	// outgoingWhy names what may block outgoing traffic beyond the default
	// policy: an outbound rule or a firewalld policy.
	outgoingWhy string
	// Snapshot for the undo.
	firewalldBootEnabled triState
	nftTable, nftChain   bool
	nftPolicy            string // "accept" or "drop" when nftChain
	iptPolicy            string // the INPUT policy, e.g. "ACCEPT"
	// ip6Policy is the ip6tables INPUT policy, set only when ip6tables listed
	// it: enable then sets the IPv6 policy too. Otherwise ip6Note says why
	// IPv6 is left alone.
	ip6Policy string
	ip6Note   string
	// agentZone is the firewalld zone, when not the default one, that takes in
	// the controller's connections and does not allow the agent port.
	agentZone string
	// agentMissingIPv6: the agent port is allowed in iptables but not in
	// ip6tables (and nothing there blocks or restricts it).
	agentMissingIPv6 bool
}

func lockout(change, reason, fix string) *AgentLockoutError {
	return &AgentLockoutError{Change: change, Reason: reason, Fix: fix}
}

// enableLockout decides whether turning on a default-deny inbound policy keeps
// the agent reachable. fix is the command that allows the agent port.
func enableLockout(link AgentLink, st firewallGuardState, fix string) *AgentLockoutError {
	const change = "enable the firewall"
	if st.readErr != "" {
		return lockout(change, fmt.Sprintf("fleet could not read the %s state (%s), so it cannot confirm the agent stays reachable", st.backend, st.readErr), "")
	}
	if link.reverse() {
		if st.keepsEstablished != triYes {
			return lockout(change, fmt.Sprintf("fleet could not confirm %s keeps accepting established/related traffic, which carries the reverse agent's own "+
				"outbound connection (for ufw, /etc/ufw/before.rules must keep its stock "+
				"`-A ufw-before-input -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT` rule)", st.backend), "")
		}
		if st.outgoingBlocked != triNo {
			if st.outgoingWhy != "" {
				return lockout(change, "outgoing traffic may be blocked: "+st.outgoingWhy+", so the reverse agent "+
					"could not dial the controller again after a disconnect", "")
			}
			fix := ""
			if st.backend == FirewallBackendUFW {
				fix = fmt.Sprintf("fleet exec %s 'ufw default allow outgoing'", cliWord(link.Server))
			}
			return lockout(change, "outgoing traffic would be blocked, or fleet could not read the outgoing policy, so the reverse agent "+
				"could not dial the controller again after a disconnect", fix)
		}
		return nil
	}
	// Behind port forwarding the server's firewall sees another port than the
	// one the controller dials: check that one, and say so.
	portNote := ""
	if st.recordPort != 0 && st.agentPort != link.Port {
		fix = refixAgentPort(fix, link.Server, link.Port, st.agentPort)
		portNote = fmt.Sprintf(" (fleet checked port %d, which the agent listens on as the server sees it; the server record says %d, "+
			"the port fleet dials, which port forwarding maps to it)", st.agentPort, link.Port)
		link.Port = st.agentPort
	}
	if refusal := directEnableLockout(change, link, st, fix); refusal != nil {
		refusal.Reason += portNote
		return refusal
	}
	return nil
}

// refixAgentPort rewrites a remediation command built for the record's port
// to name the port the server's firewall sees.
func refixAgentPort(fix, server string, from, to int) string {
	switch fix {
	case FixPortOpenCommand(server, from):
		return FixPortOpenCommand(server, to)
	case FixFwAllowCommand(server, from):
		return FixFwAllowCommand(server, to)
	}
	return ""
}

// directEnableLockout is enableLockout for a direct agent.
func directEnableLockout(change string, link AgentLink, st firewallGuardState, fix string) *AgentLockoutError {
	if st.agentDenied != "" {
		return lockout(change, fmt.Sprintf("a rule that may block port %d/tcp, which fleet uses to reach the agent, comes before any rule that allows it (%q): "+
			"it denies or rate-limits that port, a range or list including it, or all traffic from some address or interface, or fleet cannot read it. "+
			"Remove or narrow that rule, or allow the agent port ahead of it, first", link.Port, st.agentDenied), "")
	}
	if !st.agentAllowed {
		reason := fmt.Sprintf("port %d/tcp, which fleet uses to reach the agent, is not allowed by the rules that would be in force, "+
			"so enabling would lock fleet out", link.Port)
		switch {
		case st.agentMissingIPv6:
			reason = fmt.Sprintf("port %d/tcp, which fleet uses to reach the agent, is allowed in iptables but not in ip6tables, and enabling also "+
				"sets the IPv6 INPUT policy to DROP, so fleet would be locked out over IPv6", link.Port)
		case st.agentRestricted != "" && st.peers.known:
			reason = fmt.Sprintf("port %d/tcp, which fleet uses to reach the agent, is only allowed for some traffic (%q), and the server sees fleet's "+
				"connection coming from %s, which that rule does not take in. Allow the port for that address (or its network or interface) first",
				link.Port, st.agentRestricted, st.peers.remotes())
		case st.agentRestricted != "":
			reason = fmt.Sprintf("port %d/tcp, which fleet uses to reach the agent, is only allowed for some traffic (%q), and fleet could not list "+
				"the server's connections (with `ss` or `netstat`) to confirm the controller's is among it", link.Port, st.agentRestricted)
		case st.agentZone != "":
			// `fleet fw allow` writes to the default zone, which would not help.
			reason = fmt.Sprintf("port %d/tcp, which fleet uses to reach the agent, is not allowed in the firewalld zone %q, which takes in "+
				"fleet's connection by its source address or its interface, so enabling would lock fleet out", link.Port, st.agentZone)
			fix = firewalldZoneFix(link, st)
		}
		return lockout(change, reason, fix)
	}
	return nil
}

// firewalldZoneName matches the zone names firewalld itself accepts.
var firewalldZoneName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// firewalldZoneFix is the command that allows the agent port in st.agentZone,
// now and after a restart of firewalld.
func firewalldZoneFix(link AgentLink, st firewallGuardState) string {
	if !firewalldZoneName.MatchString(st.agentZone) {
		return ""
	}
	args := fmt.Sprintf("--zone=%s --add-port=%d/tcp", st.agentZone, link.Port)
	command := "firewall-offline-cmd " + args
	if st.active {
		command = "firewall-cmd " + args + " && firewall-cmd --permanent " + args
	}
	return fmt.Sprintf("fleet exec %s '%s'", cliWord(link.Server), command)
}

// applyAgentPortDecision records d in st.
func (st *firewallGuardState) applyAgentPortDecision(d agentPortDecision) {
	st.agentAllowed = d.allowed && d.blockedBy == ""
	st.agentDenied = d.blockedBy
	st.agentRestricted = d.restricted
}

// portCloseLockout refuses closing the direct agent's own port. No preparatory
// command makes that safe while the agent listens there.
func portCloseLockout(link AgentLink, port int) *AgentLockoutError {
	if link.reverse() || port != link.Port {
		return nil
	}
	return lockout(fmt.Sprintf("close port %d", port), fmt.Sprintf("fleet reaches the agent through port %d, so closing it would lock fleet out; "+
		"no command makes that safe while the agent listens there", port), "")
}

// ruleImpact is what a ufw rule (the `fleet firewall add` grammar) can block.
type ruleImpact int

const (
	ruleOpens         ruleImpact = iota // allow: only opens traffic
	ruleBlocksOther                     // blocks only ports other than the agent's
	ruleBlocksAgent                     // denies, rejects or limits the agent port
	ruleBlocksBroadly                   // blocks by address with no port
	ruleUnreadable                      // fleet cannot tell what it blocks
)

var (
	rulePortSpec = regexp.MustCompile(`^[0-9]{1,5}(:[0-9]{1,5})?(,[0-9]{1,5}(:[0-9]{1,5})?)*(/(tcp|udp))?$`)
	ruleAddress  = regexp.MustCompile(`^[0-9a-f.:]+(/[0-9]{1,3})?$`)
)

// classifyFirewallRule reads a ufw rule the way the controller must before
// sending it: conservatively. Agents of other versions accept other grammars,
// so anything outside the plain allow/deny/reject/limit forms is unreadable and
// the gate refuses it. The second result explains an unreadable rule.
func classifyFirewallRule(rule string, agentPort int) (ruleImpact, string) {
	fields := strings.Fields(strings.ToLower(rule))
	if len(fields) == 0 {
		return ruleUnreadable, "the rule is empty"
	}
	switch fields[0] {
	case "allow":
		return ruleOpens, ""
	case "deny", "reject", "limit":
	default:
		return ruleUnreadable, fmt.Sprintf("%q is not an allow, deny, reject or limit rule", fields[0])
	}
	udpOnly := false
	var ports []string
	for i := 1; i < len(fields); i++ {
		f, prev := fields[i], fields[i-1]
		switch {
		case f == "in" || f == "from" || f == "to" || f == "any" || f == "port":
		case f == "proto" && i+1 < len(fields) && (fields[i+1] == "tcp" || fields[i+1] == "udp"):
			udpOnly = fields[i+1] == "udp"
			i++
		case rulePortSpec.MatchString(f) && (i == 1 || prev == "port" || prev == "in"):
			ports = append(ports, f)
		case ruleAddress.MatchString(f) && strings.ContainsAny(f, ".:") && (prev == "from" || prev == "to"):
		default:
			return ruleUnreadable, fmt.Sprintf("fleet does not understand %q in it", f)
		}
	}
	if len(ports) == 0 {
		return ruleBlocksBroadly, ""
	}
	for _, spec := range ports {
		if portSpecCovers(spec, agentPort, udpOnly) {
			return ruleBlocksAgent, ""
		}
	}
	return ruleBlocksOther, ""
}

// portSpecCovers reports whether a ufw port spec (ports, ranges, lists, an
// optional /proto) matches TCP traffic to port.
func portSpecCovers(spec string, port int, udpOnly bool) bool {
	list, proto, _ := strings.Cut(spec, "/")
	if proto == "udp" || (proto == "" && udpOnly) {
		return false
	}
	for _, part := range strings.Split(list, ",") {
		lo, hi, isRange := strings.Cut(part, ":")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		if a <= port && port <= b {
			return true
		}
	}
	return false
}

// ruleLockout decides whether adding rule keeps the agent reachable. st is
// required only for ruleBlocksBroadly; fix is the command that allows the
// agent port.
func ruleLockout(link AgentLink, rule string, impact ruleImpact, why string, st *firewallGuardState, fix string) *AgentLockoutError {
	change := fmt.Sprintf("add firewall rule %q", rule)
	switch impact {
	case ruleOpens, ruleBlocksOther:
		return nil
	case ruleUnreadable:
		return lockout(change, "fleet cannot tell which traffic this rule blocks ("+why+"), so it cannot confirm the agent stays reachable", "")
	case ruleBlocksAgent:
		if link.reverse() {
			return nil // a reverse agent listens on no port
		}
		return lockout(change, fmt.Sprintf("it would deny, reject or rate-limit port %d/tcp, which fleet uses to reach the agent; "+
			"no command makes that safe while the agent listens there", link.Port), "")
	}
	// ruleBlocksBroadly: ufw appends the rule after the existing ones and the
	// first match wins, so it is safe once the agent's traffic is accepted
	// ahead of it.
	if st == nil {
		return lockout(change, "fleet did not read the firewall state", "")
	}
	if st.readErr != "" {
		return lockout(change, fmt.Sprintf("it blocks traffic without naming a port, and fleet could not read the %s state (%s)", st.backend, st.readErr), "")
	}
	if link.reverse() {
		if st.keepsEstablished != triYes {
			return lockout(change, fmt.Sprintf("it blocks traffic without naming a port, and fleet could not confirm %s accepts established/related "+
				"traffic (the reverse agent's own connection) ahead of it", st.backend), "")
		}
		return nil
	}
	if st.recordPort != 0 && st.agentPort != link.Port {
		// The port the server's firewall sees (see enableLockout).
		fix = refixAgentPort(fix, link.Server, link.Port, st.agentPort)
		link.Port = st.agentPort
	}
	if st.agentDenied != "" {
		return lockout(change, fmt.Sprintf("a rule already blocks port %d/tcp, which fleet uses to reach the agent (%q)", link.Port, st.agentDenied), "")
	}
	if !st.agentAllowed {
		return lockout(change, fmt.Sprintf("it blocks traffic without naming a port, and port %d/tcp (the agent's) is not allowed ahead of it, "+
			"so it could cut fleet off from the agent", link.Port), fix)
	}
	return nil
}

// --- reading the host ---

// guardMarker starts a section line in a probe dump ("#fleet-guard:<name> [text]").
const guardMarker = "#fleet-guard:"

// guardSections splits a probe dump at its marker lines. Text before the first
// marker is under "". Text after a marker's name on the same line starts that
// marker's section.
func guardSections(dump string) map[string]string {
	sections := map[string]*strings.Builder{}
	section := func(name string) *strings.Builder {
		if sections[name] == nil {
			sections[name] = &strings.Builder{}
		}
		return sections[name]
	}
	b := section("")
	for _, line := range strings.Split(strings.ReplaceAll(dump, "\r\n", "\n"), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), guardMarker); ok {
			name, value, _ := strings.Cut(rest, " ")
			b = section(name)
			if value = strings.TrimSpace(value); value != "" {
				b.WriteString(value + "\n")
			}
			continue
		}
		b.WriteString(line + "\n")
	}
	out := make(map[string]string, len(sections))
	for name, b := range sections {
		out[name] = b.String()
	}
	return out
}

// firstLine is the first non-empty line of a server's output, for an error
// message: cleaned of terminal escape sequences and bounded.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return safetext.Bound(safetext.Terminal(line, false), 300)
		}
	}
	return "no output"
}

func hasLinePrefix(text, prefix string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

// parseGuardState turns a backend's dump (dumpRuleset) into what the gate needs.
func parseGuardState(backend FirewallBackend, dump string, readErr error, port int) firewallGuardState {
	st := firewallGuardState{backend: backend, agentPort: port}
	if readErr != nil {
		st.readErr = readErr.Error()
		return st
	}
	// The backend's own dump comes first; the connection listing after it.
	if rules, peersPart, ok := strings.Cut(dump, guardMarker+"peers"); ok {
		sec := guardSections(guardMarker + "peers" + peersPart)
		sockets := parseAgentSockets(sec["agent"])
		routes := parseAgentRoutes(sec["routes"])
		// The server's firewall filters the port the agent listens on there,
		// which port forwarding can make differ from the record's.
		if host := hostAgentPort(port, sockets); host != port {
			st.agentPort, st.recordPort, port = host, port, host
		}
		st.peers = parseAgentPeers(sec["peers"], sec["addrs"], routes, port)
		st.agentOut = sockets.outbound(routes)
		dump = rules
	}
	switch backend {
	case FirewallBackendUFW:
		parseUFWGuard(&st, dump, port)
	case FirewallBackendFirewalld:
		parseFirewalldGuard(&st, dump, port)
	case FirewallBackendNftables:
		parseNftGuard(&st, dump, port)
	case FirewallBackendIptables:
		parseIptablesGuard(&st, dump, port)
	default:
		st.readErr = "no supported firewall backend was detected"
	}
	return st
}

// ufw prints only "Status: inactive" while it is off, so the rules that will be
// in force once it is enabled come from `ufw show added`.
func parseUFWGuard(st *firewallGuardState, dump string, port int) {
	sec := guardSections(dump)
	status := sec[""]
	low := strings.ToLower(status)
	if !hasLinePrefix(low, "status:") {
		st.readErr = "ufw did not report its status: " + firstLine(status)
		return
	}
	st.active = strings.Contains(low, "status: active")
	// `ufw show added` lists the user rules, in order, active or not, in
	// ufw's own command syntax, which is what the check parses.
	added, haveAdded := sec["added"]
	if !haveAdded || !strings.Contains(strings.ToLower(added), "added user rules") {
		st.readErr = "`ufw show added` did not list the rules: " + firstLine(added)
		return
	}
	st.applyAgentPortDecision(decideAgentPort(strings.Split(added, "\n"), port, true, classifyUFWRule, st.peers))

	// Stock ufw accepts established/related traffic in /etc/ufw/before.rules,
	// ahead of every user rule.
	if n, err := strconv.Atoi(strings.TrimSpace(sec["before-rules"])); err == nil {
		st.keepsEstablished = triNo
		if n > 0 {
			st.keepsEstablished = triYes
		}
	}
	st.outgoingBlocked = ufwOutgoing(st.active, low, sec["defaults"])
	// User `out` rules (`ufw deny out ...`) apply ahead of the default once
	// ufw is on, and can block the reverse agent's next dial even though the
	// default allows it.
	if rule := ufwOutboundBlock(strings.Split(added, "\n"), st.agentOut); rule != "" && st.outgoingBlocked == triNo {
		st.outgoingBlocked = triUnknown
		st.outgoingWhy = fmt.Sprintf("the ufw rule %q may block the agent's connection to the controller", rule)
	}
}

// ufwOutgoing reads the outgoing default: from `ufw status verbose` while ufw
// is active, otherwise from /etc/default/ufw (what enabling will apply).
func ufwOutgoing(active bool, lowStatus, defaults string) triState {
	if active {
		for _, line := range strings.Split(lowStatus, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "default:") {
				continue
			}
			switch {
			case strings.Contains(line, "allow (outgoing)"):
				return triNo
			case strings.Contains(line, "(outgoing)"):
				return triYes
			}
		}
	}
	for _, line := range strings.Split(defaults, "\n") {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "DEFAULT_OUTPUT_POLICY=")
		if !ok {
			continue
		}
		if strings.Trim(value, `"' `) == "ACCEPT" {
			return triNo
		}
		return triYes
	}
	return triUnknown
}

// firewalld: when it is running, enable leaves the runtime rules alone and
// enables the daemon at boot, so the agent port must be in both the runtime
// and the permanent zone. When it is stopped, `systemctl enable --now` loads
// the permanent zone, read offline.
func parseFirewalldGuard(st *firewallGuardState, dump string, port int) {
	sec := guardSections(dump)
	runtime, running := sec["firewalld-running"]
	_, stopped := sec["firewalld-stopped"]
	permanent := sec["permanent"]
	listed := func(what, text string) bool {
		if !strings.Contains(strings.ToLower(text), "ports:") {
			st.readErr = "firewalld did not list its " + what + ": " + firstLine(text)
			return false
		}
		return true
	}
	// The port must be allowed, and blocked by nothing, in the zone that
	// carries the controller's connections: the one whose sources include its
	// address, else the one bound to its interface, else the default zone.
	// When fleet cannot tell, every zone in use must allow it. That holds for
	// the zones in force and for the permanent ones, which a restart of
	// firewalld (or its first start) puts in force.
	var inForce []firewalldZoneInfo
	switch {
	case running:
		if !listed("running zone", runtime) || !listed("permanent zone", permanent) {
			return
		}
		st.active = true
		inForce = []firewalldZoneInfo{parseFirewalldZone(strings.TrimSpace(runtime))}
		if blocks := firewalldZoneBlocks(sec["zones"]); len(blocks) > 0 {
			inForce = zonesForPeers(parseFirewalldZones(blocks), inForce[0].name, st.peers)
		}
	case stopped:
		if !listed("permanent zone", permanent) {
			return
		}
	default:
		st.readErr = "fleet could not tell whether firewalld is running: " + firstLine(dump)
		return
	}
	permanentDefault := parseFirewalldZone(strings.TrimSpace(permanent))
	afterRestart := []firewalldZoneInfo{permanentDefault}
	if listing, ok := sec["permanent-zones"]; ok {
		if !listed("permanent zones", listing) {
			return
		}
		here := map[string]bool{}
		for _, r := range inForce {
			here[r.name] = true
		}
		var used, also []firewalldZoneInfo
		for _, z := range parseFirewalldZones(firewalldZoneBlocks(listing)) {
			switch {
			case z.name == permanentDefault.name || len(z.sources) > 0 || len(z.interfaces) > 0:
				used = append(used, z)
			case here[z.name]:
				// Bound from elsewhere (NetworkManager), or only for now.
				also = append(also, z)
			}
		}
		if len(used) > 0 {
			afterRestart = append(zonesForPeers(used, permanentDefault.name, st.peers), also...)
		}
	}
	d, missing := firewalldZonesDecision(append(inForce, afterRestart...), port, st.peers)
	st.applyAgentPortDecision(d)
	if missing != permanentDefault.name {
		st.agentZone = missing
	}
	switch strings.TrimSpace(sec["unit"]) {
	case "enabled":
		st.firewalldBootEnabled = triYes
	case "disabled":
		st.firewalldBootEnabled = triNo
	}
	// firewalld accepts established/related traffic in every zone. It filters
	// outgoing traffic only through policies from HOST and direct OUTPUT
	// rules, which enabling it at boot (or starting it) applies.
	st.keepsEstablished = triYes
	policies, havePolicies := sec["policies"]
	direct, haveDirect := sec["direct"]
	var ports []int
	for p := range st.agentOut {
		ports = append(ports, p)
	}
	switch why, known := firewalldEgress(policies, havePolicies, direct, haveDirect, ports); {
	case !known:
		st.outgoingBlocked = triUnknown
		st.outgoingWhy = "fleet could not read firewalld's policies and direct rules"
	case why != "":
		st.outgoingBlocked = triYes
		st.outgoingWhy = why
	default:
		st.outgoingBlocked = triNo
	}
}

// nft: enable sets the policy of fleet's own `inet fleet` input chain only. An
// accept in another table does not stop that chain dropping the packet, so the
// agent port must be accepted in the fleet chain itself.
func parseNftGuard(st *firewallGuardState, dump string, port int) {
	for _, line := range strings.Split(strings.ToLower(dump), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "error:") || strings.Contains(line, "operation not permitted") ||
			strings.Contains(line, "permission denied") || strings.Contains(line, "not found") {
			st.readErr = "nft could not list the ruleset: " + line
			return
		}
	}
	table, ok := nftBlock(dump, "table inet fleet {")
	st.nftTable = ok
	chain, ok := nftBlock(table, "chain input {")
	st.nftChain = st.nftTable && ok
	if st.nftChain {
		st.nftPolicy = "accept"
		if strings.Contains(strings.ToLower(chain), "policy drop;") {
			st.nftPolicy = "drop"
		}
		st.applyAgentPortDecision(decideAgentPort(strings.Split(chain, "\n"), port, true, classifyNftRule, st.peers))
	}
	st.active = st.nftPolicy == "drop"
	// enableCommand accepts established/related and loopback before the drop.
	st.keepsEstablished = triYes
	st.outgoingBlocked = triNo
}

// nftBlock returns the body of the first `header` block in nft list output.
func nftBlock(text, header string) (string, bool) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != header {
			continue
		}
		depth := 1
		var body []string
		for _, l := range lines[i+1:] {
			depth += strings.Count(l, "{") - strings.Count(l, "}")
			if depth <= 0 {
				return strings.Join(body, "\n"), true
			}
			body = append(body, l)
		}
		return strings.Join(body, "\n"), true
	}
	return "", false
}

// iptables: enable changes the INPUT policy, so only INPUT's own rules count.
// When ip6tables works, enable sets its INPUT policy too, so the agent port
// must be allowed there as well.
func parseIptablesGuard(st *firewallGuardState, dump string, port int) {
	v4, v6, haveV6 := strings.Cut(dump, guardMarker+"ip6tables")
	var input []string
	st.iptPolicy, input = iptablesInput(v4)
	if st.iptPolicy == "" {
		st.readErr = "iptables did not list the INPUT chain: " + firstLine(v4)
		return
	}
	st.active = st.iptPolicy != "ACCEPT"
	d := decideAgentPort(input, port, true, classifyIptablesRule, st.peers)
	var input6 []string
	if haveV6 {
		st.ip6Policy, input6 = iptablesInput(v6)
	}
	switch {
	case !haveV6:
		st.ip6Note = "fleet did not read ip6tables"
	case st.ip6Policy == "":
		st.ip6Note = "ip6tables did not list its INPUT chain: " + firstLine(v6)
	case st.peers.allIPv4():
		// Every connection to the agent port is IPv4, which the IPv6 policy
		// does not touch. Requiring an IPv6 allow here could only be met by
		// an unrestricted one, widening an operator's narrower IPv4 allow.
	default:
		d6 := decideAgentPort(input6, port, true, classifyIptablesRule, st.peers)
		st.agentMissingIPv6 = d.allowed && d.blockedBy == "" && !d6.allowed && d6.blockedBy == "" && d6.restricted == ""
		d.allowed = d.allowed && d6.allowed
		if d.blockedBy == "" && d6.blockedBy != "" {
			d.blockedBy = "ip6tables: " + d6.blockedBy
		}
		if d.restricted == "" && d6.restricted != "" {
			d.restricted = "ip6tables: " + d6.restricted
		}
	}
	st.applyAgentPortDecision(d)
	// enableCommand accepts established/related and loopback before the drop.
	st.keepsEstablished = triYes
	st.outgoingBlocked = triNo
}

// allIPv4 reports whether the server listed connections to the agent port and
// every one of them is IPv4 (an IPv4-mapped IPv6 address included: ip6tables
// never sees that traffic).
func (p agentPeers) allIPv4() bool {
	if !p.known || len(p.conns) == 0 {
		return false
	}
	for _, c := range p.conns {
		if !c.remote.Unmap().Is4() {
			return false
		}
	}
	return true
}

// iptablesInput returns the INPUT policy and the INPUT rules of an
// `iptables -S` (or `ip6tables -S`) listing; the policy is "" when the listing
// has none.
func iptablesInput(listing string) (policy string, input []string) {
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(line)
		if p, ok := strings.CutPrefix(line, "-P INPUT "); ok {
			policy = strings.TrimSpace(p)
		}
		if strings.HasPrefix(line, "-A INPUT ") {
			input = append(input, line)
		}
	}
	return policy, input
}

// --- normalization helpers (pure) ---

// backendState reads from a dumped ruleset whether the backend filters inbound
// traffic now, and whether it drops what no rule allows.
func backendState(backend FirewallBackend, dump string) (active, defaultDrop bool) {
	low := strings.ToLower(dump)
	switch backend {
	case FirewallBackendUFW:
		return strings.Contains(low, "status: active"), strings.Contains(low, "deny (incoming)") || strings.Contains(low, "deny incoming")
	case FirewallBackendFirewalld:
		zone, running := guardSections(dump)["firewalld-running"]
		// A zone rejects what it does not allow, unless its target is ACCEPT.
		return running, running && !hasLinePrefix(strings.ToLower(zone), "target: accept")
	case FirewallBackendNftables:
		// Only a chain on the input hook filters inbound traffic, whatever it
		// is called, and an empty one that accepts by default filters nothing.
		for _, c := range nftInputChains(low) {
			active = active || c.drop || c.rules > 0
			defaultDrop = defaultDrop || c.drop
		}
		return active, defaultDrop
	case FirewallBackendIptables:
		policy, rules := iptablesInput(dump)
		return policy != "" && (policy != "ACCEPT" || len(rules) > 0), policy != "" && policy != "ACCEPT"
	default:
		return false, false
	}
}

// nftInputChain is one base chain on the input hook.
type nftInputChain struct {
	drop  bool // its policy
	rules int
	lines []string // the rules
}

// nftInputChains finds the base chains on the input hook in `nft list ruleset`
// output.
func nftInputChains(ruleset string) []nftInputChain {
	var chains []nftInputChain
	var c nftInputChain
	inside, hooked, depth := false, false, 0
	finish := func() {
		if inside && hooked {
			chains = append(chains, c)
		}
		c, inside, hooked, depth = nftInputChain{}, false, false, 1
	}
	for line := range strings.SplitSeq(ruleset, "\n") {
		rule := strings.TrimSpace(line)
		if strings.HasPrefix(rule, "chain ") && strings.HasSuffix(rule, "{") {
			finish() // also a chain without an end: they are never in each other
			inside = true
			continue
		}
		if !inside {
			continue
		}
		if depth += strings.Count(line, "{") - strings.Count(line, "}"); depth <= 0 {
			finish()
			continue
		}
		switch {
		case strings.HasPrefix(rule, "type ") && strings.Contains(rule, " hook "):
			hooked = strings.Contains(rule, "type filter hook input ")
			c.drop = strings.Contains(rule, "policy drop")
		case rule == "" || strings.HasPrefix(rule, "#") || strings.HasPrefix(rule, "comment "):
		default:
			c.rules++
			c.lines = append(c.lines, rule)
		}
	}
	finish()
	return chains
}

// SortedBackends returns the supported backends in a stable order (for help/tests).
func SortedBackends() []FirewallBackend {
	bs := []FirewallBackend{
		FirewallBackendUFW,
		FirewallBackendFirewalld,
		FirewallBackendNftables,
		FirewallBackendIptables,
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i] < bs[j] })
	return bs
}
