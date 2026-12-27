// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
)

const ufwActive = `case "$*" in
"status verbose") cat <<'END'
Status: active
Logging: on (low)
Default: deny (incoming), allow (outgoing), disabled (routed)
New profiles: skip

To                         Action      From
--                         ------      ----
22/tcp (OpenSSH)           ALLOW IN    Anywhere
80,443/tcp (Nginx Full)    ALLOW IN    Anywhere
5432/tcp                   ALLOW IN    10.0.0.0/8                 # office
6379                       ALLOW IN    192.0.2.7
6379                       DENY IN     Anywhere
8443/tcp on eth1           ALLOW IN    Anywhere
53/udp                     LIMIT IN    Anywhere
60000:60010/udp            ALLOW IN    Anywhere
25/tcp                     ALLOW OUT   Anywhere
22/tcp (OpenSSH (v6))      ALLOW IN    Anywhere (v6)
END
;;
"show added") cat <<'END'
Added user rules (see 'ufw status' for running firewall):
ufw allow OpenSSH
ufw allow 'Nginx Full'
ufw allow from 10.0.0.0/8 to any port 5432 proto tcp comment 'office; reboot'
ufw allow from 192.0.2.7 to any port 6379
ufw deny 6379
ufw limit 53/udp
ufw allow 5432/udp
ufw allow out 5432/tcp
END
;;
esac`

func viewOf(t *testing.T, programs map[string]string) FirewallView {
	t.Helper()
	app, _ := firewallHost(t, programs)
	view, err := app.ReadFirewall(t.Context(), "web")
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func requireAdmits(t *testing.T, view FirewallView, want map[string]string) {
	t.Helper()
	for port, from := range want {
		spec, err := ParsePortSpec(port)
		if err != nil {
			t.Fatal(err)
		}
		if got, open := view.Admits(spec); open != (from != "") || got != from {
			t.Errorf("%s port %s: open %t from %q, want %q", view.Backend, port, open, got, from)
		}
	}
}

func TestWhichPortsUFWOpens(t *testing.T) {
	view := viewOf(t, map[string]string{"ufw": ufwActive})
	if view.Backend != FirewallBackendUFW || !view.Active || !view.DefaultDrop || view.Unreadable != "" || view.AgentPort != 0 {
		t.Fatalf("%+v", view)
	}
	requireAdmits(t, view, map[string]string{"22": Anywhere, "443": Anywhere, "5432": "10.0.0.0/8", "5432/udp": "", "6379": "192.0.2.7", "8443": "eth1", "53/udp": Anywhere, "53": "", "60005/udp": Anywhere, "25": "", "3306": ""})
	if got := fmt.Sprint(view.Opened()); got != "[{22 22 tcp} {80 80 tcp} {443 443 tcp} {5432 5432 tcp} {6379 6379 tcp} {8443 8443 tcp} {53 53 udp} {60000 60010 udp}] <nil>" {
		t.Errorf("ports named by rules: %s", got)
	}
	off := viewOf(t, map[string]string{"ufw": `case "$*" in "status verbose") echo "Status: inactive" ;; "show added") echo "Added user rules:"; echo "ufw allow 22/tcp" ;; esac`})
	requireAdmits(t, off, map[string]string{"22": Anywhere, "3306": Anywhere})
	requireAdmits(t, off.SwitchedOn(), map[string]string{"22": Anywhere, "3306": ""})
	secret := viewOf(t, map[string]string{"ufw": `echo "ERROR: You need to be root to run this script"; exit 1`})
	if secret.Unreadable == "" {
		t.Errorf("an agent without the rights: %+v", secret)
	}
	if _, err := secret.undoPort(PortSpec{Port: 80, Proto: ProtoTCP}, true); err == nil {
		t.Error("a change without knowing what it would go back to")
	}
}

func TestWhichPortsOtherFirewallsOpen(t *testing.T) {
	firewalld := viewOf(t, map[string]string{"firewall-cmd": `case "$*" in
--state) exit 0 ;;
--list-ports) echo "8080/tcp 9000-9010/udp" ;;
--list-rich-rules) echo 'rule family="ipv4" source address="10.0.0.0/8" port port="5432" protocol="tcp" accept'; echo 'rule port port="8080" protocol="tcp" drop' ;;
--list-services) echo "ssh https" ;;
"--permanent --service=ssh --get-ports") echo 22/tcp ;;
"--permanent --service=https --get-ports") echo "443/tcp 443/udp" ;;
--list-all|"--permanent --list-all") printf 'public (active)\n  target: default\n  services: ssh https\n  ports: 8080/tcp\n' ;;
esac`, "systemctl": "echo enabled"})
	if !firewalld.Active || !firewalld.DefaultDrop {
		t.Fatalf("%+v", firewalld)
	}
	requireAdmits(t, firewalld, map[string]string{"22": Anywhere, "443/udp": Anywhere, "443": Anywhere, "9005/udp": Anywhere, "9005": "", "5432": "10.0.0.0/8", "8080": "", "3306": ""})

	nft := viewOf(t, map[string]string{"nft": `cat <<'END'
table inet filter {
	chain input {
		type filter hook input priority filter; policy drop;
		ct state established,related accept
		iif "lo" accept
		tcp dport { 22, 80 } accept
		ip saddr 10.0.0.0/8 tcp dport 5432 accept
		udp dport 51820 accept
	}
	chain output {
		type filter hook output priority filter; policy accept;
		tcp dport 25 accept
	}
}
END`})
	requireAdmits(t, nft, map[string]string{"22": Anywhere, "80": Anywhere, "5432": "10.0.0.0/8", "51820/udp": Anywhere, "51820": "", "25": "", "443": ""})
	// Fleet's own chain is one more to get through.
	requireAdmits(t, nft.SwitchedOn(), map[string]string{"22": "", "443": ""})

	iptables := viewOf(t, map[string]string{"iptables": `cat <<'END'
-P INPUT ACCEPT
-A INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A INPUT -p tcp -m multiport --dports 80,443 -j ACCEPT
-A INPUT -s 192.0.2.0/24 -p tcp -m tcp --dport 3306 -j ACCEPT
-A INPUT -p tcp -m tcp --dport 3306 -j DROP
END`})
	requireAdmits(t, iptables, map[string]string{"80": Anywhere, "3306": "192.0.2.0/24", "8080": Anywhere})
	requireAdmits(t, iptables.SwitchedOn(), map[string]string{"80": Anywhere, "8080": ""})
	requireAdmits(t, viewOf(t, nil), map[string]string{"80": Anywhere})
}

// What a server lists goes back to it as a command, so nothing but plain rules
// may come through.
func TestTakingAPortChangeBack(t *testing.T) {
	view := viewOf(t, map[string]string{"ufw": ufwActive})
	undo := func(port string, open bool) string {
		t.Helper()
		spec, _ := ParsePortSpec(port)
		out, err := view.undoPort(spec, open)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct {
		port string
		open bool
		want string
	}{
		{"22", true, ""}, // open already
		{"3306", false, ""},
		{"3306", true, "ufw --force delete allow 3306/tcp"},
		{"5432", false, "ufw allow from 10.0.0.0/8 to any port 5432 proto tcp; ufw allow 5432/udp"},
		{"5432", true, "ufw --force delete allow 5432/tcp; ufw allow from 10.0.0.0/8 to any port 5432 proto tcp; ufw allow 5432/udp"},
		{"6379", true, "ufw --force delete allow 6379/tcp; ufw allow from 192.0.2.7 to any port 6379; ufw deny 6379"},
		{"22", false, "true"}, // by a profile, which stays
	} {
		if got := undo(c.port, c.open); got != c.want {
			t.Errorf("port %s, open %t: %q, want %q", c.port, c.open, got, c.want)
		}
	}
	hostile := []string{"ufw allow 80/tcp; reboot", "ufw allow 80/tcp && reboot", "ufw allow $(reboot) port 80", "ufw allow 80/tcp `reboot`", "ufw --force reset 80", "ufw allow 80/tcp\nreboot", "ufw allow 80/tcp comment 'a' ; reboot"}
	if got := ufwRestore(hostile, 80); len(got) != 0 {
		t.Errorf("%q", got)
	}
	for rule, want := range map[string]string{
		"allow 3306/tcp":                        "ufw --force delete allow 3306/tcp",
		"Deny  3306":                            "ufw --force delete deny 3306",
		"deny 6379":                             "",
		"allow from 192.0.2.7 to any port 6379": "",
		"deny from 10.0.0.0/8 to any port 5432/tcp":  "ufw --force delete deny from 10.0.0.0/8 to any port 5432 proto tcp; ufw allow from 10.0.0.0/8 to any port 5432 proto tcp; ufw allow 5432/udp",
		"allow from 10.0.0.0/8 to any port 5432/tcp": "",
	} {
		if got, err := view.undoRule(rule); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", rule, got, err, want)
		}
	}
	if _, err := view.undoRule("allow 80; reboot"); err == nil {
		t.Error("a rule that is none")
	}
}

// Before is called once nothing speaks against the change any more, right before
// it, and stops it with an error.
func TestAPortIsChangedOnlyAfterBefore(t *testing.T) {
	stop := errors.New("no")
	var calls []string
	hooks := func(err error) FirewallGuardOptions {
		return FirewallGuardOptions{Before: func(undo string) error { calls = append(calls, undo); return err }}
	}
	app, actions := firewallHost(t, map[string]string{"ufw": ufwActive})
	changed := func() bool {
		return strings.Contains(strings.Join(*actions, " "), "port.set") || strings.Contains(portActions(t, app), "port.open")
	}
	tcp := func(port int) PortSpec { return PortSpec{Port: port, Proto: ProtoTCP} }
	if _, err := app.AllowPortGuarded("web", tcp(3306), nil, hooks(stop)); !errors.Is(err, stop) || changed() {
		t.Errorf("open: %v, changed %t", err, changed())
	}
	if _, err := app.ClosePortGuarded("web", tcp(5432), nil, hooks(stop)); !errors.Is(err, stop) || changed() {
		t.Errorf("close: %v, changed %t", err, changed())
	}
	calls = nil
	if c, err := app.AllowPortGuarded("web", tcp(22), nil, hooks(nil)); err != nil || !c.Unchanged || len(calls) != 0 || changed() {
		t.Errorf("a port that is open: %+v, %v, %q", c, err, calls)
	}
	if c, err := app.ClosePortGuarded("web", tcp(5432), nil, hooks(nil)); err != nil || c.Unchanged || len(calls) != 1 || !changed() {
		t.Errorf("close for good: %+v, %v, %q", c, err, calls)
	}
	// The port of the agent is refused before anything is prepared.
	record, err := app.GetServer("web")
	if err != nil {
		t.Fatal(err)
	}
	record.Mode, record.Port = transport.ModeDirect, 2222
	calls = nil
	if err := app.firewallGate(record, "port.close", "close port 2222", FirewallGuardOptions{}, func(link AgentLink) *AgentLockoutError { return portCloseLockout(link, 2222) }); err == nil || len(calls) != 0 {
		t.Errorf("the agent's port: %v, %q", err, calls)
	}
}

func TestSwitchingAFirewallOff(t *testing.T) {
	app, actions := firewallHost(t, map[string]string{"ufw": ufwActive})
	undo := ""
	opts := FirewallGuardOptions{Before: func(u string) error { undo = u; return nil }}
	if c, err := app.SwitchOffFirewall("web", nil, opts); err != nil || c.Unchanged || undo != "ufw --force enable" || (*actions)[len(*actions)-1] != "firewall.disable" {
		t.Errorf("ufw: %+v, %v, %q, %v", c, err, undo, *actions)
	}
	refused := errors.New("policy")
	if _, err := app.SwitchOffFirewall("web", func(string) error { return refused }, opts); !errors.Is(err, refused) {
		t.Errorf("the policy: %v", err)
	}
	app, _ = firewallHost(t, map[string]string{"nft": "true"})
	if _, err := app.SwitchOffFirewall("web", nil, opts); !errors.Is(err, ErrCannotSwitchOff) {
		t.Errorf("nftables: %v", err)
	}
}

// With Arm the engine leaves its own timer alone, and changes nothing when the
// server cannot promise to go back.
func TestEnableSafeWithATimerOfTheCaller(t *testing.T) {
	var ran []string
	engine := &FirewallEngine{AgentPort: 2222, Server: "web", Mode: transport.ModeDirect, Exec: func(command string) (string, int, error) {
		if strings.Contains(command, "ufw status verbose") {
			return "Status: inactive\n" + guardMarker + "added\nAdded user rules:\nufw allow 2222/tcp\n" + guardMarker + "before-rules\n1\n", 0, nil
		}
		ran = append(ran, command)
		return "", 0, nil
	}}
	stop := errors.New("no timer")
	engine.Arm = func(string, int) error { return stop }
	if _, err := engine.EnableSafe(FirewallBackendUFW, false, 60); !errors.Is(err, stop) || len(ran) != 0 {
		t.Errorf("without a way back: %v, ran %q", err, ran)
	}
	undo := ""
	engine.Arm = func(u string, secs int) error {
		if undo = u; secs != 60 || len(ran) != 0 {
			t.Errorf("armed for %d s after %q", secs, ran)
		}
		return nil
	}
	if result, err := engine.EnableSafe(FirewallBackendUFW, false, 60); err != nil || !result.UndoScheduled || undo != "ufw --force disable" || len(ran) != 1 || ran[0] != "ufw --force enable" {
		t.Errorf("%+v, %v; undo %q, ran %q", result, err, undo, ran)
	}
}

// A server decides which rules its firewall has. However many these are, looking
// through them does not take the controller's time.
func TestHugeFirewallsAreReadInTime(t *testing.T) {
	view := func(rules string) (FirewallView, error) {
		engine := &FirewallEngine{Server: "web", Mode: transport.ModeDirect, AgentPort: 2222, Exec: func(command string) (string, int, error) {
			switch {
			case strings.HasPrefix(command, "nft list ruleset"):
				return rules, 0, nil
			case strings.HasPrefix(command, "command -v") && strings.Contains(command, "nft"):
				return "yes\n", 0, nil
			}
			return "no\n", 0, nil
		}}
		return engine.view()
	}
	many := func(line func(i int) string, limit int) string {
		var b strings.Builder
		for i := 0; b.Len() < limit; i++ {
			b.WriteString(line(i))
		}
		return b.String()
	}
	const head = "chain input {\ntype filter hook input priority 0; policy drop;\n"
	testutil.Within(t, 60*time.Second, func() {
		// Rules that name very many ports.
		named := head + many(func(i int) string { return fmt.Sprintf("tcp dport %d accept\n", 1+i%65535) }, maxFirewallRules/2)
		v, err := view(named)
		if err != nil {
			t.Error(err)
		}
		if _, err := v.Opened(); !errors.Is(err, ErrTooManyRules) {
			t.Errorf("rules for all ports: %v", err)
		}
		if v.CanCheck(1000) {
			t.Error("a thousand ports against all of these")
		}
		// Chains that never end.
		if _, err := view(many(func(int) string { return head }, maxFirewallRules-len(head))); err != nil {
			t.Error(err)
		}
		// Sections that begin again and again, and connections from everywhere.
		sections := guardSections(many(func(i int) string { return fmt.Sprintf("%speers\n%sx\n", guardMarker, guardMarker) }, 8<<20))
		if len(sections) != 3 {
			t.Errorf("%d sections", len(sections))
		}
		from := many(func(i int) string {
			return fmt.Sprintf("0 0 10.0.0.1:2222 10.%d.%d.%d:5000\n", i>>16&255, i>>8&255, i&255)
		}, 8<<20)
		if peers := parseAgentPeers(from, "", nil, 2222); peers.known || len(peers.conns) != 0 {
			t.Errorf("%d connections", len(peers.conns))
		}
		dials := many(func(i int) string {
			return fmt.Sprintf("ESTAB 0 0 10.0.0.1:%d 10.0.0.2:%d fleet-agent\n", 1+i%65535, 1+i%65535)
		}, 8<<20)
		if out := parseAgentSockets(dials).outbound(nil); len(out) != 0 {
			t.Errorf("%d ports", len(out))
		}
	})
	if _, err := view(strings.Repeat("x", maxFirewallRules+1)); !errors.Is(err, ErrTooManyRules) {
		t.Errorf("more than it reads: %v", err)
	}
}
