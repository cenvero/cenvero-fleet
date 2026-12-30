// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// firewallTools is a folder with stand-ins for the firewall programs and what a
// shell needs besides. It is all that is on the PATH of env.
func firewallTools(t *testing.T, programs map[string]string) (bin string, env []string) {
	t.Helper()
	testutil.NeedPOSIXShell(t)
	bin = t.TempDir()
	for _, name := range []string{"sh", "grep", "sed", "awk", "echo", "cat", "true", "ls"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nBOX="+bin+"\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	return bin, []string{"PATH=" + bin}
}

// firewallHost is an app with one server whose commands run in a real shell
// that finds only stand-ins for the firewall programs.
func firewallHost(t *testing.T, programs map[string]string) (*App, *[]string) {
	t.Helper()
	_, tools := firewallTools(t, programs)
	app := newDashboardTestApp(t)
	var actions []string
	app.ReverseRPC = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		actions = append(actions, env.Action)
		if env.Action != "shell.exec" {
			return proto.Envelope{Payload: proto.FirewallInfo{Enabled: true}}, nil
		}
		p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		cmd := exec.Command("/bin/sh", "-c", p.Command) // #nosec G204 -- fleet's own command
		cmd.Env = tools
		out, err := cmd.Output()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return proto.Envelope{}, err
		}
		return proto.Envelope{Payload: proto.ExecResult{Stdout: string(out), ExitCode: cmd.ProcessState.ExitCode()}}, nil
	}
	if err := app.SaveServer(ServerRecord{Name: "web", Mode: transport.ModeReverse, Port: 2222}); err != nil {
		t.Fatal(err)
	}
	return app, &actions
}

func portActions(t *testing.T, app *App) string {
	t.Helper()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "port.") {
			out = append(out, e.Action+" "+e.Target)
		}
	}
	return strings.Join(out, "; ")
}

func TestPortsOnFirewalld(t *testing.T) {
	const firewalld = `case "$*" in
--state|*--get-active-zones|*--list-rich-rules|*polic*|*rules) ;;
*--add-port=*) echo "${2:-$1}" | sed 's/.*=//' >"$BOX/open"; case "$*" in *permanent*) ;; *) echo "${1#*=}" >"$BOX/open" ;; esac ;;
*--remove-port=*) : >"$BOX/open" ;;
--list-ports) cat "$BOX/open" 2>/dev/null; true ;;
--list-services) echo "ssh https" ;;
*--service=ssh*) echo "22/tcp" ;;
*--service=https*) echo "443/tcp 443/udp" ;;
*--list-all*) echo "public (active)"; echo "  target: default" ;;
esac`
	app, _ := firewallHost(t, map[string]string{"firewall-cmd": firewalld, "systemctl": "echo enabled"})
	change, err := app.AllowPort("web", PortSpec{Port: 8080, Proto: ProtoTCP}, FirewallGuardOptions{})
	if err != nil || change.Backend != FirewallBackendFirewalld || !change.Active {
		t.Fatalf("open: %+v, %v", change, err)
	}
	if _, err := app.ClosePort("web", PortSpec{Port: 8080, Proto: ProtoTCP}, FirewallGuardOptions{}); err != nil {
		t.Fatalf("close: %v", err)
	}
	var still *PortStillOpenError
	if _, err := app.ClosePort("web", PortSpec{Port: 443, Proto: ProtoTCP}, FirewallGuardOptions{}); !errors.As(err, &still) || !strings.Contains(still.Rule, "https") {
		t.Errorf("a port that a service opens: %v", err)
	}
	if got, want := portActions(t, app), "port.open.attempt web/8080/tcp; port.open web/8080/tcp; port.close.attempt web/8080/tcp; port.close web/8080/tcp; port.close.attempt web/443/tcp; port.close.failed web/443/tcp"; got != want {
		t.Errorf("audit log: %s", got)
	}
	denyCommands(t, app, "add-port=1/udp")
	var refused *PolicyError
	if _, err := app.AllowPort("web", PortSpec{Port: 1, Proto: ProtoUDP}, FirewallGuardOptions{Confirmed: true}); !errors.As(err, &refused) || !strings.Contains(refused.Command, "--add-port='1/udp'") {
		t.Errorf("a command that is refused: %v", err)
	}
}

func TestPortsOnUFW(t *testing.T) {
	const ufw = `case "$*" in
"show added") echo "Added user rules:"; echo "ufw allow 22/tcp"; [ -e "$BOX/closed" ] || echo "ufw allow 53/udp"; [ -e "$BOX/both" ] && echo "ufw allow 53"; true ;;
*"delete allow 53/udp") : >"$BOX/closed" ;;
status*) echo "Status: active" ;;
esac`
	app, actions := firewallHost(t, map[string]string{"ufw": ufw})
	if _, err := app.ClosePort("web", PortSpec{Port: 53, Proto: ProtoUDP}, FirewallGuardOptions{}); err != nil {
		t.Errorf("close a UDP port: %v", err)
	}
	if len(*actions) == 0 || strings.Contains(strings.Join(*actions, " "), "port.set") {
		t.Errorf("the agent would have closed the TCP port too: %v", *actions)
	}
	// A TCP port is closed by the agent.
	if _, err := app.ClosePort("web", PortSpec{Port: 80, Proto: ProtoTCP}, FirewallGuardOptions{}); err != nil || (*actions)[len(*actions)-1] != "port.set" {
		t.Errorf("close a TCP port: %v, %v", err, *actions)
	}
	app, _ = firewallHost(t, map[string]string{"ufw": strings.Replace(ufw, `[ -e "$BOX/both" ]`, "true", 1)})
	var still *PortStillOpenError
	if _, err := app.ClosePort("web", PortSpec{Port: 53, Proto: ProtoUDP}, FirewallGuardOptions{}); !errors.As(err, &still) || still.Rule != "ufw allow 53" {
		t.Errorf("a rule for both protocols: %v", err)
	}
}

func TestPortsOnRawFirewalls(t *testing.T) {
	const iptables = `case "$*" in
"-S INPUT"|-S) echo "-P INPUT $(cat "$BOX/policy")"; [ -e "$BOX/gone" ] || echo "-A INPUT -p tcp -m tcp --dport 443 -j ACCEPT"; echo "-A INPUT -p tcp -m multiport --dports 8000:8100 -j ACCEPT" ;;
"-D INPUT -p tcp --dport 443 -j ACCEPT") [ -e "$BOX/gone" ] && exit 1; : >"$BOX/gone" ;;
*-D*) exit 1 ;;
esac`
	host := func(policy string) *App {
		app, _ := firewallHost(t, map[string]string{"iptables": strings.Replace(iptables, `$(cat "$BOX/policy")`, policy, 1)})
		return app
	}
	if _, err := host("ACCEPT").ClosePort("web", PortSpec{Port: 443, Proto: ProtoTCP}, FirewallGuardOptions{}); !errors.Is(err, ErrFirewallAcceptsAll) {
		t.Errorf("a firewall that lets everything in: %v", err)
	}
	app := host("DROP")
	if _, err := app.ClosePort("web", PortSpec{Port: 443, Proto: ProtoTCP}, FirewallGuardOptions{}); err != nil {
		t.Errorf("close: %v", err)
	}
	var still *PortStillOpenError
	if _, err := app.ClosePort("web", PortSpec{Port: 8080, Proto: ProtoTCP}, FirewallGuardOptions{}); !errors.As(err, &still) {
		t.Errorf("a port in a range: %v", err)
	}
	const nft = `case "$*" in
"list ruleset"|"-a list chain inet fleet input")
  echo "table inet fleet {"; echo "	chain input {"; echo "		type filter hook input priority filter; policy drop;"
  if [ ! -e "$BOX/gone" ]; then case "$*" in -a*) echo "		tcp dport 443 accept # handle 7" ;; *) echo "		tcp dport 443 accept" ;; esac; fi
  echo "	}"; echo "}" ;;
"delete rule inet fleet input handle 7") : >"$BOX/gone" ;;
esac`
	app, _ = firewallHost(t, map[string]string{"nft": nft})
	if _, err := app.ClosePort("web", PortSpec{Port: 443, Proto: ProtoTCP}, FirewallGuardOptions{}); err != nil {
		t.Errorf("nftables: %v", err)
	}
	app, _ = firewallHost(t, nil)
	if _, err := app.AllowPort("web", PortSpec{Port: 443, Proto: ProtoTCP}, FirewallGuardOptions{}); !errors.Is(err, ErrNoFirewall) {
		t.Errorf("no firewall: %v", err)
	}
}

// The port through which fleet reaches the agent stays open on every firewall.
func TestClosePortKeepsTheAgentsPort(t *testing.T) {
	for _, tool := range []string{"ufw", "firewall-cmd", "nft", "iptables"} {
		t.Run(tool, func(t *testing.T) {
			bin, _ := firewallTools(t, map[string]string{tool: `echo "$*" >>"$BOX/calls"`})
			t.Setenv("PATH", bin)
			manager := &fakeFirewallManager{status: proto.FirewallInfo{Enabled: true}}
			app := directFirewallHarness(t, manager)
			var lockout *AgentLockoutError
			if _, err := app.ClosePort("loopback", PortSpec{Port: 2222, Proto: ProtoTCP}, FirewallGuardOptions{}); !errors.As(err, &lockout) {
				t.Errorf("closing the agent's port: %v", err)
			}
			calls, _ := os.ReadFile(filepath.Join(bin, "calls")) // #nosec G304 -- of this test
			for _, word := range []string{"delete", "remove", "-D"} {
				if strings.Contains(string(calls), word) {
					t.Errorf("a rule was taken away:\n%s", calls)
				}
			}
			if len(manager.actions) != 0 {
				t.Errorf("the agent was asked to: %v", manager.actions)
			}
			if auditEntries(t, app, "firewall.lockout.refused") == nil {
				t.Error("the refusal is not in the audit log")
			}
		})
	}
}

func TestRuleOpensPort(t *testing.T) {
	t.Parallel()
	tcp, udp := PortSpec{Port: 443, Proto: ProtoTCP}, PortSpec{Port: 443, Proto: ProtoUDP}
	for line, want := range map[string][2]bool{
		"ufw allow 443":                                            {true, true},
		"ufw allow 443/tcp":                                        {true, false},
		"ufw limit 440:450/udp":                                    {false, true},
		"ufw allow from 10.0.0.443 to any":                         {false, false},
		"ufw allow proto tcp from any to any port 80,443":          {true, false},
		"service https: 80/tcp 443/tcp":                            {true, false},
		"-A INPUT -p udp -m udp --dport 443 -j ACCEPT":             {false, true},
		"tcp dport { 80, 443 } accept":                             {true, false},
		"tcp dport 400-500 accept":                                 {true, false},
		`rule family="ipv4" port port="443" protocol="tcp" accept`: {true, false},
		"ufw allow 4430":                                           {false, false},
	} {
		if got := [2]bool{ruleOpensPort(line, tcp), ruleOpensPort(line, udp)}; got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}
