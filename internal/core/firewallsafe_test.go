// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeFirewall records every command and replies from a programmable table.
type fakeFirewall struct {
	calls    []string
	respond  func(cmd string) (string, int, error)
	failCmds map[string]bool
}

func (f *fakeFirewall) exec(cmd string) (string, int, error) {
	f.calls = append(f.calls, cmd)
	if f.failCmds[cmd] {
		return "", 1, nil
	}
	if f.respond != nil {
		return f.respond(cmd)
	}
	return "", 0, nil
}

func (f *fakeFirewall) sawSubstring(sub string) bool {
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func (f *fakeFirewall) indexOf(sub string) int {
	for i, c := range f.calls {
		if strings.Contains(c, sub) {
			return i
		}
	}
	return -1
}

func TestParsePortSpec(t *testing.T) {
	cases := []struct {
		in      string
		want    PortSpec
		wantErr bool
	}{
		{"443", PortSpec{443, ProtoTCP}, false},
		{"443/tcp", PortSpec{443, ProtoTCP}, false},
		{"53/udp", PortSpec{53, ProtoUDP}, false},
		{" 8080 / TCP ", PortSpec{8080, ProtoTCP}, false},
		{"0", PortSpec{}, true},
		{"70000", PortSpec{}, true},
		{"abc", PortSpec{}, true},
		{"443/sctp", PortSpec{}, true},
		{"", PortSpec{}, true},
	}
	for _, tc := range cases {
		got, err := ParsePortSpec(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParsePortSpec(%q): expected error, got %v", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParsePortSpec(%q): unexpected error %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParsePortSpec(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestDetectBackendPriority(t *testing.T) {
	// ufw and iptables both present -> ufw wins (higher priority manager).
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "command -v 'ufw'") || strings.Contains(cmd, "command -v 'iptables'") {
			return "yes", 0, nil
		}
		return "no", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	backend, err := eng.DetectBackend()
	if err != nil {
		t.Fatalf("DetectBackend: %v", err)
	}
	if backend != FirewallBackendUFW {
		t.Fatalf("backend = %q, want ufw", backend)
	}
}

func TestDetectBackendUnknown(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) { return "no", 0, nil }}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	backend, err := eng.DetectBackend()
	if err != nil {
		t.Fatalf("DetectBackend: %v", err)
	}
	if backend != FirewallBackendUnknown {
		t.Fatalf("backend = %q, want unknown", backend)
	}
}

// The allow command of each backend, run by a real shell: each tool gets
// exactly these arguments, and nothing else is run.
func TestAllowPortCommandArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs a POSIX shell")
	}
	for backend, want := range map[FirewallBackend][]string{
		FirewallBackendUFW: {"ufw [allow] [443/udp]"},
		FirewallBackendFirewalld: {"firewall-cmd [--state]", "firewall-cmd [--permanent] [--add-port=443/udp]",
			"firewall-cmd [--add-port=443/udp]"},
		FirewallBackendNftables: {"nft [add] [table] [inet] [fleet]",
			"nft [add] [chain] [inet] [fleet] [input] [{ type filter hook input priority 0 ; }]",
			"nft [list] [chain] [inet] [fleet] [input]",
			"nft [insert] [rule] [inet] [fleet] [input] [udp] [dport] [443] [accept]"},
		FirewallBackendIptables: {"iptables [-C] [INPUT] [-p] [udp] [--dport] [443] [-j] [ACCEPT]",
			"iptables [-I] [INPUT] [1] [-p] [udp] [--dport] [443] [-j] [ACCEPT]",
			"ip6tables [-S] [INPUT]", "ip6tables [-C] [INPUT] [-p] [udp] [--dport] [443] [-j] [ACCEPT]",
			"ip6tables [-I] [INPUT] [1] [-p] [udp] [--dport] [443] [-j] [ACCEPT]"},
	} {
		dir := t.TempDir()
		log := filepath.Join(dir, "log")
		// A check (-C) finds no rule, so the insert follows.
		script := "#!/bin/sh\n{ printf %s \"${0##*/}\"; printf ' [%s]' \"$@\"; echo; } >> " + shellQuote(log) + "\n[ \"$1\" != -C ]\n"
		for _, tool := range []string{"ufw", "firewall-cmd", "firewall-offline-cmd", "nft", "iptables", "ip6tables"} {
			if err := os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o700); err != nil { // #nosec G306 -- test fake must be executable
				t.Fatal(err)
			}
		}
		command, err := allowPortCommand(backend, PortSpec{443, ProtoUDP})
		if err != nil {
			t.Fatalf("%s: %v", backend, err)
		}
		cmd := exec.Command("/bin/sh", "-c", command) // #nosec G204 -- test runs the command it builds
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", backend, err, out)
		}
		data, _ := os.ReadFile(log)
		got := strings.Split(strings.TrimSpace(string(data)), "\n")
		slices.Sort(got) // the two sides of a pipe start in any order
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s ran\n%s\nwant\n%s", backend, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// FND-0413: active and default_drop come from what filters inbound traffic,
// not from words every listing has.
func TestBackendState(t *testing.T) {
	nft := func(chain string) string { return "table inet filter {\n" + chain + "}\n" }
	const hook = "\t\ttype filter hook input priority filter; policy "
	for name, tc := range map[string]struct {
		backend      FirewallBackend
		dump         string
		active, drop bool
	}{
		"iptables without rules":        {FirewallBackendIptables, "-P INPUT ACCEPT\n-P FORWARD DROP\n-P OUTPUT ACCEPT\n", false, false},
		"iptables with a rule":          {FirewallBackendIptables, "-P INPUT ACCEPT\n-A INPUT -p tcp --dport 25 -j DROP\n", true, false},
		"iptables dropping":             {FirewallBackendIptables, "-P INPUT DROP\n", true, true},
		"iptables unreadable":           {FirewallBackendIptables, "iptables: Permission denied (you must be root).\n", false, false},
		"nft stock ruleset":             {FirewallBackendNftables, nft("\tchain input {\n" + hook + "accept;\n\t}\n\tchain forward {\n\t\ttype filter hook forward priority filter; policy drop;\n\t}\n"), false, false},
		"nft with a rule":               {FirewallBackendNftables, nft("\tchain inbound {\n" + hook + "accept;\n\t\ttcp dport { 25, 465 } drop\n\t}\n"), true, false},
		"nft dropping":                  {FirewallBackendNftables, nft("\tchain in {\n" + hook + "drop;\n\t}\n"), true, true},
		"nft chain on no hook":          {FirewallBackendNftables, nft("\tchain input {\n\t\ttcp dport 25 drop\n\t}\n"), false, false},
		"nft empty":                     {FirewallBackendNftables, "", false, false},
		"firewalld running":             {FirewallBackendFirewalld, guardMarker + "firewalld-running\npublic (active)\n  target: default\n", true, true},
		"firewalld accepting":           {FirewallBackendFirewalld, guardMarker + "firewalld-running\ntrusted (active)\n  target: ACCEPT\n", true, false},
		"firewalld stopped":             {FirewallBackendFirewalld, guardMarker + "firewalld-stopped\n" + guardMarker + "permanent\npublic\n  target: default\n", false, false},
		"ufw inactive":                  {FirewallBackendUFW, "Status: inactive\n", false, false},
		"ufw active, denying":           {FirewallBackendUFW, "Status: active\nDefault: deny (incoming), allow (outgoing)\n", true, true},
		"ufw active, allowing incoming": {FirewallBackendUFW, "Status: active\nDefault: allow (incoming), allow (outgoing)\n", true, false},
	} {
		if active, drop := backendState(tc.backend, tc.dump); active != tc.active || drop != tc.drop {
			t.Errorf("%s: active %t, default drop %t; want %t, %t", name, active, drop, tc.active, tc.drop)
		}
	}
}

// TestEnableSafeConfirmsAgentPortBeforeEnable is the safety-critical invariant:
// the agent port must be confirmed allowed, from the host's own ruleset, before
// the enable command runs. A confirmed allow is not re-inserted, so an
// operator's narrower allow is never widened.
func TestEnableSafeConfirmsAgentPortBeforeEnable(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "-P INPUT ACCEPT\n-A INPUT -p tcp --dport 2222 -j ACCEPT", 0, nil
		}
		if strings.Contains(cmd, "systemd-run") {
			return "fleet-fw-safe-revert:armed:systemd-run", 0, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	res, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err != nil {
		t.Fatalf("EnableSafe: %v", err)
	}
	readIdx := fake.indexOf("iptables -S")
	armIdx := fake.indexOf("systemd-run --on-active='60s'")
	enableIdx := fake.indexOf("&& iptables -P INPUT DROP")
	if readIdx != 0 || armIdx < 0 || enableIdx < 0 || !(readIdx < armIdx && armIdx < enableIdx) {
		t.Fatalf("want read, then arm, then enable; got read=%d arm=%d enable=%d calls=%v", readIdx, armIdx, enableIdx, fake.calls)
	}
	if fake.sawSubstring("iptables -I INPUT 1 -p 'tcp' --dport '2222'") {
		t.Errorf("a confirmed agent allow must not be re-inserted; calls=%v", fake.calls)
	}
	if !res.AgentPortConfirmed || !res.UndoScheduled {
		t.Errorf("expected a confirmed agent port and an armed self-revert; got %+v", res)
	}
}

// TestEnableSafeRefusesLockout: if the resulting ruleset does NOT show the agent
// port open and --force is not set, EnableSafe must refuse and NOT enable.
func TestEnableSafeRefusesLockout(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "-P INPUT DROP", 0, nil // no agent-port accept present
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	_, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err == nil {
		t.Fatalf("expected EnableSafe to refuse lockout")
	}
	if !strings.Contains(err.Error(), "force-i-have-console") {
		t.Errorf("error should mention the force flag, got: %v", err)
	}
	if fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable must NOT run when lockout is refused; calls=%v", fake.calls)
	}
	// The gate runs before anything changes: the refusal names the allow to
	// run first instead of running it.
	if fake.sawSubstring("--dport '2222' -j ACCEPT") || !strings.Contains(err.Error(), "fleet fw allow") {
		t.Errorf("a refusal must change nothing and name `fleet fw allow`; err=%v calls=%v", err, fake.calls)
	}
}

// TestEnableSafeForceBypassesLockout: with --force, enable proceeds even when the
// ruleset check does not confirm the agent port, but still allows it first.
func TestEnableSafeForceBypassesLockout(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "-P INPUT DROP", 0, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	_, err := eng.EnableSafe(FirewallBackendIptables, true, 30)
	if err != nil {
		t.Fatalf("EnableSafe(force): %v", err)
	}
	if !fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable should run under --force; calls=%v", fake.calls)
	}
	if !fake.sawSubstring("--dport '2222' -j ACCEPT") {
		t.Errorf("agent allow must still run first under --force; calls=%v", fake.calls)
	}
}

// TestEnableSafeFailsClosedOnDumpError: if the ruleset dump ERRORS we cannot
// verify the agent port survives, so EnableSafe must refuse (fail CLOSED) and
// must NOT enable a default-drop firewall — otherwise a transient read failure
// could lock out the controller. Nothing changes before the refusal.
func TestEnableSafeFailsClosedOnDumpError(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "", 0, fmt.Errorf("transport read failed")
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	_, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err == nil {
		t.Fatalf("expected EnableSafe to refuse when the ruleset dump errors (fail-closed)")
	}
	if !strings.Contains(err.Error(), "force-i-have-console") {
		t.Errorf("refusal should mention the force flag, got: %v", err)
	}
	if fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable must NOT run when the dump fails; calls=%v", fake.calls)
	}
	if len(fake.calls) != 1 {
		t.Errorf("only the failed read may run before the refusal; calls=%v", fake.calls)
	}
}

// TestEnableSafeForceBypassesDumpError: --force-i-have-console bypasses the
// fail-closed dump-error refusal too (the operator accepts the lockout risk),
// but the agent-port allow still runs first.
func TestEnableSafeForceBypassesDumpError(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "", 0, fmt.Errorf("transport read failed")
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	if _, err := eng.EnableSafe(FirewallBackendIptables, true, 30); err != nil {
		t.Fatalf("EnableSafe(force) should proceed despite a dump error: %v", err)
	}
	if !fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable should run under --force even when the dump errors; calls=%v", fake.calls)
	}
	if !fake.sawSubstring("--dport '2222' -j ACCEPT") {
		t.Errorf("agent allow must still run first under --force; calls=%v", fake.calls)
	}
}

// TestEnableSafeFailsClosedWhenArmingRevertFails: the auto-revert (dead-man)
// timer is the safety net that auto-rolls-back a lockout. If ARMING it fails,
// EnableSafe must fail CLOSED — it must NOT apply the default-drop firewall (a
// permanent lockout with no rollback) and must return the arming error.
func TestEnableSafeFailsClosedWhenArmingRevertFails(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		// Agent port is confirmed open so the lockout guard (step 2) passes; the
		// only failure is arming the self-revert.
		if strings.Contains(cmd, "iptables -S") {
			return "-P INPUT ACCEPT\n-A INPUT -p tcp --dport 2222 -j ACCEPT", 0, nil
		}
		// Fail the self-revert scheduling command (unique unit name, so match on
		// the systemd-run wrapper substring rather than an exact string).
		if strings.Contains(cmd, "systemd-run") {
			return "no systemd on this host", 1, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	res, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err == nil {
		t.Fatalf("expected EnableSafe to abort when arming the auto-revert fails")
	}
	if !strings.Contains(err.Error(), "auto-revert") {
		t.Errorf("error should mention the auto-revert/dead-man timer, got: %v", err)
	}
	if !strings.Contains(err.Error(), "force-i-have-console") {
		t.Errorf("error should mention the force override, got: %v", err)
	}
	if fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable must NOT run when the auto-revert could not be armed; calls=%v", fake.calls)
	}
	if res.UndoScheduled {
		t.Errorf("UndoScheduled must be false when arming failed")
	}
	if res.RevertUnit != "" {
		t.Errorf("RevertUnit must be cleared when the timer was never armed, got %q", res.RevertUnit)
	}
	if res.UndoScheduleErr == "" {
		t.Errorf("UndoScheduleErr should record why arming failed")
	}
}

// TestEnableSafeForceBypassesArmingFailure: --force-i-have-console lets the
// operator proceed even when the auto-revert cannot be armed (they have
// out-of-band console access), so the enable still applies.
func TestEnableSafeForceBypassesArmingFailure(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "-A INPUT -p tcp --dport 2222 -j ACCEPT", 0, nil
		}
		if strings.Contains(cmd, "systemd-run") {
			return "no systemd on this host", 1, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	res, err := eng.EnableSafe(FirewallBackendIptables, true, 30)
	if err != nil {
		t.Fatalf("EnableSafe(force) should proceed despite an arming failure: %v", err)
	}
	if !fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable should run under --force even when arming the revert fails; calls=%v", fake.calls)
	}
	if res.UndoScheduled {
		t.Errorf("UndoScheduled must be false when arming failed even under --force")
	}
	if res.UndoScheduleErr == "" {
		t.Errorf("UndoScheduleErr should record the arming failure even under --force")
	}
}

func TestEnableSafeRejectsBadAgentPort(t *testing.T) {
	fake := &fakeFirewall{}
	eng := &FirewallEngine{AgentPort: 0, Exec: fake.exec}
	if _, err := eng.EnableSafe(FirewallBackendIptables, false, 60); err == nil {
		t.Fatalf("expected refusal for invalid agent port")
	}
	if len(fake.calls) != 0 {
		t.Errorf("nothing should be executed with an invalid agent port; calls=%v", fake.calls)
	}
}

// Under --force-i-have-console the engine allows the agent port itself; if
// that allow fails, nothing may tighten.
func TestEnableSafeAbortsIfAgentAllowFails(t *testing.T) {
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "iptables -S") {
			return "-P INPUT ACCEPT", 0, nil
		}
		if strings.Contains(cmd, "iptables -I INPUT 1 -p 'tcp' --dport '2222'") {
			return "iptables: Permission denied", 1, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	_, err := eng.EnableSafe(FirewallBackendIptables, true, 60)
	if err == nil {
		t.Fatalf("expected EnableSafe to abort when the agent allow fails")
	}
	if fake.sawSubstring("iptables -P INPUT DROP") {
		t.Errorf("enable must not run if the agent allow failed; calls=%v", fake.calls)
	}
}

func TestStatusNormalizesUFW(t *testing.T) {
	dump := "Status: active\nDefault: deny (incoming), allow (outgoing)\n\nTo                         Action      From\n--                         ------      ----\n2222/tcp                   ALLOW IN    Anywhere\n443/tcp                    ALLOW IN    Anywhere\n" +
		// The dump also runs `ufw show added`, whose rules the check reads.
		guardMarker + "added\n" + ufwAddedHeader + "ufw allow 2222/tcp\nufw allow 443/tcp\n"
	fake := &fakeFirewall{respond: func(cmd string) (string, int, error) {
		if strings.Contains(cmd, "command -v 'ufw'") {
			return "yes", 0, nil
		}
		if strings.HasPrefix(cmd, "command -v") {
			return "no", 0, nil
		}
		if strings.Contains(cmd, "ufw status") {
			return dump, 0, nil
		}
		return "", 0, nil
	}}
	eng := &FirewallEngine{AgentPort: 2222, Exec: fake.exec}
	report, err := eng.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if report.Backend != FirewallBackendUFW {
		t.Errorf("backend = %q, want ufw", report.Backend)
	}
	if !report.Active {
		t.Errorf("expected Active=true")
	}
	if !report.DefaultDrop {
		t.Errorf("expected DefaultDrop=true")
	}
	if !report.AgentPortAllowed {
		t.Errorf("expected AgentPortAllowed=true for port 2222")
	}
}

func TestScheduleSelfRevertCommand(t *testing.T) {
	cmd, unit, err := scheduleSelfRevertCommand("ufw --force disable", 45)
	if err != nil {
		t.Fatalf("scheduleSelfRevertCommand: %v", err)
	}
	if !strings.Contains(cmd, "systemd-run --on-active='45s'") {
		t.Errorf("missing on-active delay: %q", cmd)
	}
	if !strings.Contains(cmd, "/bin/sh -c 'ufw --force disable'") {
		t.Errorf("undo command not shell-quoted as a single arg: %q", cmd)
	}
	if !strings.Contains(cmd, "setsid sh -c 'sleep 45; ufw --force disable'") {
		t.Errorf("missing setsid fallback: %q", cmd)
	}
	if unit == "" {
		t.Errorf("expected a non-empty revert unit name")
	}
	// The unit name must be unique per invocation so a 2nd enable does not collide.
	if _, unit2, _ := scheduleSelfRevertCommand("ufw --force disable", 45); unit2 == unit {
		t.Errorf("revert unit name not unique: %q == %q", unit, unit2)
	}
	if _, _, err := scheduleSelfRevertCommand("", 60); err == nil {
		t.Errorf("expected error for empty undo command")
	}
}

func TestExecNilGuards(t *testing.T) {
	eng := &FirewallEngine{AgentPort: 2222}
	if _, err := eng.DetectBackend(); err == nil {
		t.Errorf("DetectBackend should error with nil Exec")
	}
	if _, err := eng.EnableSafe(FirewallBackendIptables, false, 60); err == nil {
		t.Errorf("EnableSafe should error with nil Exec")
	}
}

// Sanity: every supported backend produces non-empty enable/disable commands.
func TestEnableDisableCommandsNonEmpty(t *testing.T) {
	for _, b := range SortedBackends() {
		if strings.TrimSpace(enableCommand(b, firewallGuardState{backend: b}, "fleet-fw-safe-1-2-3")) == "" {
			t.Errorf("enableCommand(%s) empty", b)
		}
		if strings.TrimSpace(disableCommand(b)) == "" {
			t.Errorf("disableCommand(%s) empty", b)
		}
	}
	_ = fmt.Sprint(FirewallBackendUnknown)
}

// TestNftablesUndoScopedToFleetTable is the regression for the LOW finding: the
// nftables self-revert undo must remove ONLY the fleet table, never the whole
// host ruleset. A `nft flush ruleset` would wipe every unrelated host firewall
// rule, so it must not appear in the undo command.
func TestNftablesUndoScopedToFleetTable(t *testing.T) {
	undo := disableCommand(FirewallBackendNftables)
	if strings.Contains(undo, "flush ruleset") {
		t.Fatalf("nftables undo still flushes the whole ruleset (wipes all host rules):\n%s", undo)
	}
	// It must delete the fleet table specifically.
	if !strings.Contains(undo, "delete table inet fleet") {
		t.Fatalf("nftables undo should delete only the fleet table, got:\n%s", undo)
	}
	// And it should first reopen the fleet chain policy so the host reopens even
	// before the table delete lands.
	if !strings.Contains(undo, "policy accept") {
		t.Fatalf("nftables undo should reset the fleet chain policy to accept, got:\n%s", undo)
	}
}
