// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
)

const testAgentPort = 2222

func decide(t *testing.T, classify func(string, int) ruleMatch, rules ...string) agentPortDecision {
	t.Helper()
	return decideAgentPort(rules, testAgentPort, true, classify, agentPeers{})
}

// The agent port counts as allowed only when a rule accepts it from anywhere,
// inbound, before anything that may block it — never because the number
// appears somewhere in a line.
func TestUFWRulesDecideTheAgentPort(t *testing.T) {
	allowed := [][]string{
		{"ufw allow 2222"},
		{"ufw allow 2222/tcp"},
		{"ufw allow in 2222/tcp"},
		{"ufw allow 22,2222/tcp"},
		{"ufw allow 2000:3000/tcp"},
		{"ufw allow proto tcp from any to any port 2222"},
		{"ufw allow from any to any port 2222 proto tcp"},
		{"ufw allow 2222/tcp comment 'fleet agent port'"},
		{"ufw allow 2222/tcp", "ufw deny from 10.0.0.0/8"}, // first match: the allow comes first
		{"ufw deny 443/tcp", "ufw allow 2222/tcp"},         // a deny on another port
		{"ufw deny 2222/udp", "ufw allow 2222/tcp"},        // UDP only
		{"ufw allow out 2222/tcp", "ufw allow 2222/tcp"},   // outbound rules do not decide
		{"ufw route allow 2222/tcp", "ufw allow 2222/tcp"}, // forwarding does not decide
		{"Added user rules (see 'ufw status' for running firewall):", "ufw allow 2222/tcp"},
	}
	for _, rules := range allowed {
		if d := decide(t, classifyUFWRule, rules...); !d.allowed {
			t.Errorf("%q: not allowed (blocked by %q, restricted %q)", rules, d.blockedBy, d.restricted)
		}
	}
	refused := []struct {
		rules []string
		why   string // blocked or restricted
	}{
		// The holes the review found: an allow that does not admit the controller.
		{[]string{"ufw allow out 2222/tcp"}, ""},
		{[]string{"ufw route allow 2222/tcp"}, ""},
		{[]string{"ufw allow from 10.9.9.9 to any port 2222"}, "restricted"},
		{[]string{"ufw allow in on tailscale0 to any port 2222"}, "restricted"},
		{[]string{"ufw allow proto udp to any port 2222"}, ""},
		{[]string{"ufw allow 22222/tcp"}, ""},
		{[]string{"ufw allow 22/tcp"}, ""},
		{[]string{"ufw allow ssh"}, ""},
		// ...and blocks that do not name the exact port, ahead of the allow.
		{[]string{"ufw deny 2000:3000/tcp", "ufw allow 2222/tcp"}, "blocked"},
		{[]string{"ufw deny 22,2222/tcp", "ufw allow 2222/tcp"}, "blocked"},
		{[]string{"ufw deny from 10.0.0.0/8", "ufw allow 2222/tcp"}, "blocked"},
		{[]string{"ufw deny in on eth0", "ufw allow 2222/tcp"}, "blocked"},
		{[]string{"ufw reject proto tcp from any to any port 2222", "ufw allow 2222/tcp"}, "blocked"},
		{[]string{"ufw limit 2222/tcp"}, "blocked"},
		{[]string{"ufw deny smtp", "ufw allow 2222/tcp"}, "blocked"},       // a service fleet does not resolve
		{[]string{"ufw frobnicate 2222", "ufw allow 2222/tcp"}, "blocked"}, // a line fleet cannot read
	}
	for _, tc := range refused {
		d := decide(t, classifyUFWRule, tc.rules...)
		if d.allowed {
			t.Errorf("%q: allowed, want refused", tc.rules)
			continue
		}
		switch tc.why {
		case "blocked":
			if d.blockedBy == "" {
				t.Errorf("%q: refused without naming the blocking rule", tc.rules)
			}
		case "restricted":
			if d.restricted == "" {
				t.Errorf("%q: refused without explaining the restricted allow", tc.rules)
			}
		}
	}
}

func TestIptablesRulesDecideTheAgentPort(t *testing.T) {
	allowed := [][]string{
		{"-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT"},
		{"-A INPUT -p tcp -m multiport --dports 22,2222 -j ACCEPT"},
		{"-A INPUT -p tcp --dport 2000:3000 -j ACCEPT"},
		{"-A INPUT -j ACCEPT"},
		{"-A INPUT -i lo -j ACCEPT", "-A INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
			"-A INPUT -m conntrack --ctstate INVALID -j DROP", "-A INPUT -p icmp -j ACCEPT",
			"-A INPUT -p tcp -m multiport --dports 22 -j f2b-sshd",
			`-A INPUT -p tcp -m tcp --dport 2222 -m comment --comment "fleet-fw-safe" -j ACCEPT`},
		{"-A INPUT -p udp --dport 2222 -j DROP", "-A INPUT -p tcp --dport 2222 -j ACCEPT"},
	}
	for _, rules := range allowed {
		if d := decide(t, classifyIptablesRule, rules...); !d.allowed {
			t.Errorf("%q: not allowed (blocked by %q)", rules, d.blockedBy)
		}
	}
	refused := [][]string{
		{"-A INPUT -s 10.9.9.9/32 -p tcp --dport 2222 -j ACCEPT"},
		{"-A INPUT -i wg0 -p tcp --dport 2222 -j ACCEPT"},
		{"-A INPUT -p tcp --sport 2222 -j ACCEPT"},
		{"-A INPUT -p udp --dport 2222 -j ACCEPT"},
		{"-A INPUT -p tcp --dport 2000:3000 -j DROP", "-A INPUT -p tcp --dport 2222 -j ACCEPT"},
		{"-A INPUT -s 10.0.0.0/8 -j DROP", "-A INPUT -p tcp --dport 2222 -j ACCEPT"},
		{"-A INPUT -j ufw-before-input", "-A INPUT -p tcp --dport 2222 -j ACCEPT"}, // another chain decides
		{"-A INPUT -p tcp --dport 2222 -m limit --limit 5/min -j ACCEPT"},
	}
	for _, rules := range refused {
		if d := decide(t, classifyIptablesRule, rules...); d.allowed {
			t.Errorf("%q: allowed, want refused", rules)
		}
	}
}

func TestNftRulesDecideTheAgentPort(t *testing.T) {
	allowed := [][]string{
		{"tcp dport 2222 accept"},
		{"tcp dport { 22, 2222 } accept"},
		{"tcp dport 2000-3000 accept"},
		{`iifname "lo" accept`, "ct state established,related accept", "ct state invalid drop",
			"meta l4proto { icmp, ipv6-icmp } accept", "tcp dport 2222 ct state new accept"},
		{"udp dport 2222 drop", "tcp dport 2222 accept"},
	}
	for _, rules := range allowed {
		if d := decide(t, classifyNftRule, rules...); !d.allowed {
			t.Errorf("%q: not allowed (blocked by %q)", rules, d.blockedBy)
		}
	}
	refused := [][]string{
		{"ip saddr 10.9.9.9 tcp dport 2222 accept"},
		{`iifname "wg0" tcp dport 2222 accept`},
		{"udp dport 2222 accept"},
		{"tcp dport @agent_ports accept"},
		{"tcp dport 2000-3000 drop", "tcp dport 2222 accept"},
		{"ip saddr 10.0.0.0/8 drop", "tcp dport 2222 accept"},
		{"jump extra", "tcp dport 2222 accept"},
	}
	for _, rules := range refused {
		if d := decide(t, classifyNftRule, rules...); d.allowed {
			t.Errorf("%q: allowed, want refused", rules)
		}
	}
}

func TestFirewalldZoneDecidesTheAgentPort(t *testing.T) {
	zone := func(extra string) string {
		return "public (active)\n  target: default\n  interfaces: eth0\n  sources: \n  services: ssh\n" + extra +
			"  protocols: \n  forward-ports: \n  source-ports: \n  icmp-blocks: \n  rich rules: \n"
	}
	for _, z := range []string{
		zone("  ports: 2222/tcp 443/tcp\n"),
		zone("  ports: 2000-3000/tcp\n"),
		zone("  ports: 443/tcp 2222/tcp 53/udp\n"),
	} {
		if d := firewalldDecision(z, testAgentPort, agentPeers{}); !d.allowed {
			t.Errorf("not allowed (blocked by %q): %s", d.blockedBy, z)
		}
	}
	for _, z := range []string{
		zone("  ports: 22222/tcp\n"),
		zone("  ports: 2222/udp\n"),
		zone("  ports: 2222/tcp\n") + "\trule family=\"ipv4\" source address=\"10.0.0.0/8\" reject\n",
		zone("  ports: 2222/tcp\n") + "\trule family=\"ipv4\" port port=\"2000-3000\" protocol=\"tcp\" drop\n",
	} {
		if d := firewalldDecision(z, testAgentPort, agentPeers{}); d.allowed {
			t.Errorf("allowed, want refused: %s", z)
		}
	}
	// source-ports alone must not count (only the ports: line does).
	z := strings.Replace(zone(""), "  source-ports: \n", "  source-ports: 2222/tcp\n", 1)
	if d := firewalldDecision(z, testAgentPort, agentPeers{}); d.allowed {
		t.Error("source-ports 2222/tcp counted as allowing the agent port")
	}
}

// The end-to-end decision the enable gate makes from a ufw dump, including
// the two holes: a range deny and an outbound-only allow.
func TestUFWGuardRefusesTheReviewedHoles(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: testAgentPort}
	dump := func(added string) string {
		return "Status: inactive\n" + guardMarker + "added\n" + ufwAddedHeader + added
	}
	for name, added := range map[string]string{
		"range deny ahead of the allow": "ufw deny 2000:3000/tcp\nufw allow 2222/tcp\n",
		"address deny ahead":            "ufw deny from 10.0.0.0/8\nufw allow 2222/tcp\n",
		"outbound-only allow":           "ufw allow out 2222/tcp\n",
		"allow from one host":           "ufw allow from 10.9.9.9 to any port 2222\n",
	} {
		st := parseGuardState(FirewallBackendUFW, dump(added), nil, testAgentPort)
		if refusal := enableLockout(link, st, FixPortOpenCommand("web-01", testAgentPort)); refusal == nil {
			t.Errorf("%s: enabling was allowed", name)
		}
	}
	st := parseGuardState(FirewallBackendUFW, dump("ufw allow 2222/tcp\nufw deny from 10.0.0.0/8\n"), nil, testAgentPort)
	if refusal := enableLockout(link, st, ""); refusal != nil {
		t.Errorf("allow first, then a broad deny: refused: %v", refusal)
	}
	// Without `ufw show added`, fleet cannot read the rules: refuse.
	st = parseGuardState(FirewallBackendUFW, "Status: active\n\nTo Action From\n2222/tcp ALLOW IN Anywhere\n", nil, testAgentPort)
	if refusal := enableLockout(link, st, ""); refusal == nil {
		t.Error("allowed without `ufw show added`")
	}
}

// A server's output in firewall errors cannot carry terminal escape
// sequences to the operator's terminal.
func TestFirewallErrorsStripTerminalEscapes(t *testing.T) {
	eng := &FirewallEngine{Exec: func(string) (string, int, error) {
		return "ufw: \x1b]0;owned\x07\x1b[2Jbad rule", 1, nil
	}}
	_, err := eng.run("ufw status")
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) || strings.ContainsRune(err.Error(), 0x07) {
		t.Fatalf("error carries control characters: %q", err)
	}
	if line := firstLine("\x1b[31mStatus: weird\n"); strings.ContainsRune(line, 0x1b) {
		t.Fatalf("firstLine carries control characters: %q", line)
	}
}

// With firewalld running, the agent port must be allowed in every active
// zone: the controller's traffic may arrive through any of them.
func TestFirewalldGuardChecksEveryActiveZone(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: testAgentPort}
	zone := func(name, ports string) string {
		return name + " (active)\n  target: default\n  interfaces: eth0\n  ports: " + ports + "\n  rich rules: \n"
	}
	dump := func(zones string) string {
		return guardMarker + "firewalld-running\n" + zone("public", "2222/tcp") +
			guardMarker + "permanent\n" + zone("public", "2222/tcp") +
			guardMarker + "zones\n" + zones + guardMarker + "unit enabled\n"
	}
	ok := parseGuardState(FirewallBackendFirewalld, dump(zone("public", "2222/tcp")+zone("internal", "2222/tcp 80/tcp")), nil, testAgentPort)
	if refusal := enableLockout(link, ok, ""); refusal != nil {
		t.Fatalf("allowed in every zone, refused: %v", refusal)
	}
	missing := parseGuardState(FirewallBackendFirewalld, dump(zone("public", "2222/tcp")+zone("internal", "80/tcp")), nil, testAgentPort)
	if refusal := enableLockout(link, missing, ""); refusal == nil {
		t.Fatal("a zone without the agent port was not refused")
	}
}

// What the server lists while fleet is connected from 203.0.113.7 (seen
// after NAT) to its public address on eth0, and from 100.64.0.9 over
// Tailscale, with the route back to each peer.
const (
	ssFromController = "Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n" +
		"0      0      10.0.0.5:2222      203.0.113.7:51514\n" +
		"0      0      10.0.0.5:22        198.51.100.1:40000\n" // another service: not the agent port
	ssFromTailscale = "0 0 100.64.0.5:2222 100.64.0.9:60111\n"
	ipAddrs         = "1: lo    inet 127.0.0.1/8 scope host lo\n" +
		"2: eth0    inet 10.0.0.5/24 brd 10.0.0.255 scope global eth0\n" +
		"3: tailscale0    inet 100.64.0.5/32 scope global tailscale0\n"
	ipRoutes = "203.0.113.7 from 10.0.0.5 via 10.0.0.1 dev eth0 uid 0 \\    cache \n" +
		"100.64.0.9 from 100.64.0.5 dev tailscale0 table 52 uid 0 \\    cache \n"
)

func peersFrom(t *testing.T, ss string) agentPeers {
	t.Helper()
	return peersRouted(t, ss, ipRoutes)
}

func peersRouted(t *testing.T, ss, routes string) agentPeers {
	t.Helper()
	p := parseAgentPeers(ss, ipAddrs, parseAgentRoutes(routes), testAgentPort)
	if !p.known {
		t.Fatalf("no connections to the agent port read from %q", ss)
	}
	return p
}

func TestAgentPeersAreReadFromSSAndNetstat(t *testing.T) {
	p := peersFrom(t, ssFromController)
	if len(p.conns) != 1 || p.conns[0].remote.String() != "203.0.113.7" || p.conns[0].iface != "eth0" {
		t.Fatalf("ss: %+v", p.conns)
	}
	netstat := "tcp        0      0 10.0.0.5:2222           203.0.113.7:51514       ESTABLISHED\n" +
		"tcp6       0      0 ::ffff:10.0.0.5:2222    ::ffff:203.0.113.8:51515 ESTABLISHED\n" +
		"tcp        0      0 10.0.0.5:2222           203.0.113.7:51516       ESTABLISHED\n" // rules see no difference to the first
	p = peersFrom(t, netstat)
	if len(p.conns) != 2 || p.conns[1].remote.String() != "203.0.113.8" {
		t.Fatalf("netstat: %+v", p.conns)
	}
	v6 := "0 0 [2001:db8::5]:2222 [2001:db8:1::7]:51514\n"
	if p := parseAgentPeers(v6, "", nil, testAgentPort); !p.known || p.conns[0].remote.String() != "2001:db8:1::7" {
		t.Fatalf("ipv6: %+v", p)
	}
	if p := parseAgentPeers("", ipAddrs, nil, testAgentPort); p.known {
		t.Fatal("no listing counted as known")
	}
}

// FND-0455: a connection's interface is the one its packets cross, which the
// owner of its local address does not tell. It is known only when the route
// back to the peer leaves through the interface that owns the local address.
func TestAgentPeerInterfaceComesFromTheRoute(t *testing.T) {
	if p := peersFrom(t, ssFromController); p.conns[0].iface != "eth0" {
		t.Errorf("route and address agree on eth0: iface = %q", p.conns[0].iface)
	}
	// A full-tunnel VPN: the packets for eth0's address come in over wg0.
	viaWG := "203.0.113.7 from 10.0.0.5 dev wg0 table 51820 uid 0 \\    cache \n"
	if p := peersRouted(t, ssFromController, viaWG); p.conns[0].iface != "" {
		t.Errorf("route through wg0 to eth0's address: iface = %q, want unknown", p.conns[0].iface)
	}
	if p := peersRouted(t, ssFromController, ""); p.conns[0].iface != "" {
		t.Errorf("no route listing: iface = %q, want unknown", p.conns[0].iface)
	}
	routes := parseAgentRoutes("local 127.0.0.1 from 127.0.0.1 dev lo table local uid 0 \\    cache <local> \n" +
		"2001:db8::7 from 2001:db8::5 via fe80::1 dev eth0 proto ra src 2001:db8::5 metric 1024 pref medium\n" +
		"unreachable 192.0.2.1 from 10.0.0.5 table main uid 0\n")
	if len(routes) != 2 || routes[[2]netip.Addr{netip.MustParseAddr("2001:db8::5"), netip.MustParseAddr("2001:db8::7")}] != "eth0" {
		t.Errorf("routes: %v", routes)
	}
}

// Allowing the agent port only from the controller's address, its network,
// or only on the interface its connection uses, is confirmed — once the
// server shows fleet's connection coming from there.
func TestRestrictedAllowsAreConfirmedAgainstTheController(t *testing.T) {
	ctrl := peersFrom(t, ssFromController)
	ts := peersFrom(t, ssFromTailscale)
	viaWG := peersRouted(t, ssFromController, "203.0.113.7 from 10.0.0.5 dev wg0 table 51820 uid 0\n")
	tsNoRoute := peersRouted(t, ssFromTailscale, "")
	cases := []struct {
		name     string
		classify func(string, int) ruleMatch
		rules    []string
		peers    agentPeers
		allowed  bool
	}{
		{"ufw from the controller's IP", classifyUFWRule, []string{"ufw allow from 203.0.113.7 to any port 2222 proto tcp"}, ctrl, true},
		{"ufw from the controller's network", classifyUFWRule, []string{"ufw allow from 203.0.113.0/24 to any port 2222"}, ctrl, true},
		{"ufw from another host", classifyUFWRule, []string{"ufw allow from 198.51.100.9 to any port 2222"}, ctrl, false},
		{"ufw to the address it reaches", classifyUFWRule, []string{"ufw allow from any to 10.0.0.5 port 2222"}, ctrl, true},
		// The interface: confirmed only where the route back to the peer and
		// the owner of the address it reached agree (FND-0455).
		{"ufw on its interface", classifyUFWRule, []string{"ufw allow in on tailscale0 to any port 2222"}, ts, true},
		{"ufw on another interface", classifyUFWRule, []string{"ufw allow in on tailscale0 to any port 2222"}, ctrl, false},
		{"ufw on the address's interface, route elsewhere", classifyUFWRule, []string{"ufw allow in on eth0 to any port 2222"}, viaWG, false},
		{"ufw on the route's interface, address elsewhere", classifyUFWRule, []string{"ufw allow in on wg0 to any port 2222"}, viaWG, false},
		{"ufw on its interface, no route listing", classifyUFWRule, []string{"ufw allow in on tailscale0 to any port 2222"}, tsNoRoute, false},
		{"ufw all ports from the controller", classifyUFWRule, []string{"ufw allow from 203.0.113.7"}, ctrl, true},
		// A blocklist entry that is not the controller does not stand in the way.
		{"ufw deny of another host first", classifyUFWRule, []string{"ufw deny from 192.0.2.66", "ufw allow 2222/tcp"}, ctrl, true},
		{"ufw deny of the controller first", classifyUFWRule, []string{"ufw deny from 203.0.113.0/24", "ufw allow 2222/tcp"}, ctrl, false},
		{"iptables -s the controller", classifyIptablesRule, []string{"-A INPUT -s 203.0.113.7/32 -p tcp -m tcp --dport 2222 -j ACCEPT"}, ctrl, true},
		{"iptables -s another host", classifyIptablesRule, []string{"-A INPUT -s 198.51.100.9/32 -p tcp --dport 2222 -j ACCEPT"}, ctrl, false},
		{"iptables -i its interface", classifyIptablesRule, []string{"-A INPUT -i tailscale0 -p tcp --dport 2222 -j ACCEPT"}, ts, true},
		{"iptables -i the address's interface, route elsewhere", classifyIptablesRule, []string{"-A INPUT -i eth0 -p tcp --dport 2222 -j ACCEPT"}, viaWG, false},
		{"nft saddr set with the controller", classifyNftRule, []string{"ip saddr { 192.0.2.1, 203.0.113.0/24 } tcp dport 2222 accept"}, ctrl, true},
		{"nft iifname its interface", classifyNftRule, []string{`iifname "tailscale0" tcp dport 2222 accept`}, ts, true},
		{"nft iifname, no route listing", classifyNftRule, []string{`iifname "tailscale0" tcp dport 2222 accept`}, tsNoRoute, false},
		// Without the connection listing, a restricted allow still cannot be confirmed.
		{"no listing", classifyUFWRule, []string{"ufw allow from 203.0.113.7 to any port 2222"}, agentPeers{}, false},
	}
	for _, tc := range cases {
		d := decideAgentPort(tc.rules, testAgentPort, true, tc.classify, tc.peers)
		if d.allowed != tc.allowed {
			t.Errorf("%s: allowed = %v (blocked by %q, restricted %q), want %v", tc.name, d.allowed, d.blockedBy, d.restricted, tc.allowed)
		}
	}
	// Two connections, one from outside the allowed network: fleet cannot
	// tell which is its own, so it refuses.
	both := peersFrom(t, ssFromController+"0 0 10.0.0.5:2222 198.51.100.9:50000\n")
	if d := decideAgentPort([]string{"ufw allow from 203.0.113.0/24 to any port 2222"}, testAgentPort, true, classifyUFWRule, both); d.allowed {
		t.Error("allowed although one connection comes from outside the allowed network")
	}
}

// The whole check, from a ufw dump with the connection listing, and the
// refusal naming where the server sees fleet coming from.
func TestUFWGuardWithTheControllersAddress(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: testAgentPort}
	dump := func(added string) string {
		return "Status: inactive\n" + guardMarker + "added\n" + ufwAddedHeader + added +
			guardMarker + "peers\n" + ssFromController + guardMarker + "addrs\n" + ipAddrs
	}
	st := parseGuardState(FirewallBackendUFW, dump("ufw allow from 203.0.113.7 to any port 2222\n"), nil, testAgentPort)
	if refusal := enableLockout(link, st, ""); refusal != nil {
		t.Fatalf("allowed only from the controller's own IP, refused: %v", refusal)
	}
	st = parseGuardState(FirewallBackendUFW, dump("ufw allow from 198.51.100.9 to any port 2222\n"), nil, testAgentPort)
	refusal := enableLockout(link, st, "")
	if refusal == nil || !strings.Contains(refusal.Error(), "203.0.113.7") {
		t.Fatalf("refusal does not say where fleet connects from: %v", refusal)
	}
}

// firewalld: the zone that claims the controller's address decides, so a
// trusted zone for the admin network admits it even when the default zone
// does not list the port.
func TestFirewalldZoneForTheController(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: testAgentPort}
	public := "public (active)\n  target: default\n  interfaces: eth0\n  ports: 443/tcp\n  rich rules: \n"
	trusted := "trusted (active)\n  target: ACCEPT\n  sources: 203.0.113.0/24\n  ports: \n  rich rules: \n"
	dump := guardMarker + "firewalld-running\n" + public + guardMarker + "permanent\n" +
		"public\n  target: default\n  ports: 2222/tcp\n" + guardMarker + "zones\n" + public + trusted +
		guardMarker + "unit enabled\n" + guardMarker + "peers\n" + ssFromController + guardMarker + "addrs\n" + ipAddrs
	st := parseGuardState(FirewallBackendFirewalld, dump, nil, testAgentPort)
	if refusal := enableLockout(link, st, ""); refusal != nil {
		t.Fatalf("the controller's own trusted zone accepts it, refused: %v", refusal)
	}
}

// FND-0454: the controller's SYN is tracked as NEW, so an accept whose
// conntrack states leave NEW out (UNTRACKED only, or a negated NEW) does not
// take it in. A block on UNTRACKED still counts: a notrack rule fleet does not
// read could make that traffic untracked.
func TestConntrackStateMustIncludeNewForAnAccept(t *testing.T) {
	cases := []struct {
		name     string
		classify func(string, int) ruleMatch
		rules    []string
		allowed  bool
	}{
		{"iptables untracked accept", classifyIptablesRule, []string{"-A INPUT -m conntrack --ctstate UNTRACKED -j ACCEPT"}, false},
		{"iptables state untracked accept", classifyIptablesRule, []string{"-A INPUT -m state --state UNTRACKED -j ACCEPT"}, false},
		{"iptables not-new accept", classifyIptablesRule, []string{"-A INPUT -m conntrack ! --ctstate NEW -j ACCEPT"}, false},
		{"iptables new,untracked accept", classifyIptablesRule, []string{"-A INPUT -m conntrack --ctstate NEW,UNTRACKED -j ACCEPT"}, true},
		{"iptables not-invalid accept", classifyIptablesRule, []string{"-A INPUT -m conntrack ! --ctstate INVALID -j ACCEPT"}, true},
		{"iptables untracked drop first", classifyIptablesRule, []string{"-A INPUT -m conntrack --ctstate UNTRACKED -j DROP", "-A INPUT -p tcp --dport 2222 -j ACCEPT"}, false},
		{"nft untracked accept", classifyNftRule, []string{"ct state untracked accept"}, false},
		{"nft not-new accept", classifyNftRule, []string{"ct state != new accept"}, false},
		{"nft new accept", classifyNftRule, []string{"ct state { new, untracked } tcp dport 2222 accept"}, true},
		{"nft not-established drop first", classifyNftRule, []string{"ct state != established,related drop", "tcp dport 2222 accept"}, false},
		{"nft established drop first", classifyNftRule, []string{"ct state established,related drop", "tcp dport 2222 accept"}, true},
	}
	for _, tc := range cases {
		d := decide(t, tc.classify, tc.rules...)
		if d.allowed != tc.allowed {
			t.Errorf("%s: allowed = %v (blocked by %q), want %v", tc.name, d.allowed, d.blockedBy, tc.allowed)
		}
	}
}

// FND-0456: an IPv4-only or IPv6-only allow does not admit the controller
// when it connects over the other family, and with no connection listing it
// confirms nothing.
func TestFamilyOnlyRulesCoverTheirFamilyOnly(t *testing.T) {
	v4 := peersFrom(t, ssFromController)
	v6 := parseAgentPeers("0 0 [2001:db8::5]:2222 [2001:db8:1::7]:51514\n", "", nil, testAgentPort)
	cases := []struct {
		name     string
		classify func(string, int) ruleMatch
		rule     string
		peers    agentPeers
		allowed  bool
	}{
		{"nft nfproto ipv4 over IPv6", classifyNftRule, "meta nfproto ipv4 tcp dport 2222 accept", v6, false},
		{"nft nfproto ipv4 over IPv4", classifyNftRule, "meta nfproto ipv4 tcp dport 2222 accept", v4, true},
		{"nft nfproto ipv6 over IPv6", classifyNftRule, "meta nfproto ipv6 tcp dport 2222 accept", v6, true},
		{"nft ip protocol over IPv6", classifyNftRule, "ip protocol tcp tcp dport 2222 accept", v6, false},
		{"nft ip6 nexthdr over IPv4", classifyNftRule, "ip6 nexthdr tcp tcp dport 2222 accept", v4, false},
		{"nft meta protocol ip over IPv6", classifyNftRule, "meta protocol ip tcp dport 2222 accept", v6, false},
		{"nft ip saddr 0.0.0.0/0 over IPv6", classifyNftRule, "ip saddr 0.0.0.0/0 tcp dport 2222 accept", v6, false},
		{"nft ip saddr 0.0.0.0/0 over IPv4", classifyNftRule, "ip saddr 0.0.0.0/0 tcp dport 2222 accept", v4, true},
		{"nft nfproto ipv4 without a listing", classifyNftRule, "meta nfproto ipv4 tcp dport 2222 accept", agentPeers{}, false},
		{"ufw from 0.0.0.0/0 over IPv6", classifyUFWRule, "ufw allow from 0.0.0.0/0 to any port 2222", v6, false},
		{"ufw from ::/0 over IPv6", classifyUFWRule, "ufw allow from ::/0 to any port 2222", v6, true},
		{"ufw from any over IPv6", classifyUFWRule, "ufw allow from any to any port 2222", v6, true},
		{"iptables -s 0.0.0.0/0 over IPv6", classifyIptablesRule, "-A INPUT -s 0.0.0.0/0 -p tcp --dport 2222 -j ACCEPT", v6, false},
	}
	for _, tc := range cases {
		d := decideAgentPort([]string{tc.rule}, testAgentPort, true, tc.classify, tc.peers)
		if d.allowed != tc.allowed {
			t.Errorf("%s: allowed = %v (blocked by %q, restricted %q), want %v", tc.name, d.allowed, d.blockedBy, d.restricted, tc.allowed)
		}
	}
	zone := func(rich string) string {
		return "public (active)\n  target: default\n  interfaces: eth0\n  ports: \n  rich rules: \n\t" + rich + "\n"
	}
	for _, tc := range []struct {
		rich    string
		peers   agentPeers
		allowed bool
	}{
		{`rule family="ipv4" port port="2222" protocol="tcp" accept`, v6, false},
		{`rule family="ipv4" port port="2222" protocol="tcp" accept`, v4, true},
		{`rule family="ipv6" port port="2222" protocol="tcp" accept`, v6, true},
		{`rule family="ipv4" port port="2222" protocol="tcp" accept`, agentPeers{}, false},
		{`rule port port="2222" protocol="tcp" accept`, v6, true},
	} {
		if d := firewalldDecision(zone(tc.rich), testAgentPort, tc.peers); d.allowed != tc.allowed {
			t.Errorf("firewalld %s (%d conns): allowed = %v, want %v", tc.rich, len(tc.peers.conns), d.allowed, tc.allowed)
		}
	}
}

// agentSocketsSection is what the probe's agent section lists for a direct
// agent listening on 2222 with fleet connected (ss, then netstat).
func agentSocketsSection(port string) string {
	return "LISTEN 0 4096 0.0.0.0:" + port + " 0.0.0.0:* users:((\"fleet-agent\",pid=812,fd=3))\n" +
		"LISTEN 0 4096 [::]:" + port + " [::]:* users:((\"fleet-agent\",pid=812,fd=4))\n" +
		"ESTAB 0 0 10.0.0.5:" + port + " 203.0.113.7:51514 users:((\"fleet-agent\",pid=812,fd=7))\n"
}

func TestAgentSocketsAreReadFromSSAndNetstat(t *testing.T) {
	s := parseAgentSockets(agentSocketsSection("2222"))
	if !slices.Equal(s.listen, []int{2222}) || len(s.conns) != 1 || s.ports[0] != 2222 || s.ports[1] != 51514 {
		t.Fatalf("ss: %+v", s)
	}
	netstat := "tcp        0      0 0.0.0.0:2222            0.0.0.0:*               LISTEN      812/fleet-agent\n" +
		"tcp        0      0 10.0.0.5:2222           203.0.113.7:51514       ESTABLISHED 812/fleet-agent\n" +
		"tcp        0      0 0.0.0.0:8080            0.0.0.0:*               LISTEN      901/nginx\n"
	if s := parseAgentSockets(netstat); !slices.Equal(s.listen, []int{2222}) || len(s.conns) != 1 {
		t.Fatalf("netstat: %+v", s)
	}
	if s := parseAgentSockets("LISTEN 0 4096 *:2222 *:* users:((\"fleet-agent\",pid=812,fd=3))\n"); !slices.Equal(s.listen, []int{2222}) {
		t.Fatalf("ss *:port: %+v", s)
	}
}

// FND-0411: behind port forwarding the record holds the port the controller
// dials (22222) while the agent listens on 2222, which is what the server's
// firewall filters. The gate checks 2222 and says so; an allow of the record's
// port does not pass, and the fix it names opens 2222.
func TestEnableChecksThePortTheAgentListensOn(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: 22222}
	dump := func(added, agent string) string {
		return "Status: inactive\n" + guardMarker + "added\n" + ufwAddedHeader + added +
			guardMarker + "peers\n0 0 10.0.0.5:2222 203.0.113.7:51514\n" + guardMarker + "addrs\n" + ipAddrs +
			guardMarker + "agent\n" + agent
	}
	st := parseGuardState(FirewallBackendUFW, dump("ufw allow 22222/tcp\n", agentSocketsSection("2222")), nil, 22222)
	if st.agentPort != 2222 || st.recordPort != 22222 || !st.peers.known {
		t.Fatalf("checked port %d (record %d), peers %+v", st.agentPort, st.recordPort, st.peers)
	}
	refusal := enableLockout(link, st, FixPortOpenCommand("web-01", 22222))
	if refusal == nil {
		t.Fatal("allowing only the record's port must not pass: the server's firewall sees 2222")
	}
	for _, want := range []string{"port 2222/tcp", "fleet checked port 2222", "record says 22222", "fleet port open web-01 2222"} {
		if !strings.Contains(refusal.Error(), want) {
			t.Errorf("refusal must say %q: %v", want, refusal)
		}
	}
	if r := enableLockout(link, st, FixFwAllowCommand("web-01", 22222)); r == nil || !strings.Contains(r.Fix, "fleet fw allow web-01 2222/tcp") {
		t.Errorf("fw fix must name the port the server sees: %v", r)
	}
	st = parseGuardState(FirewallBackendUFW, dump("ufw allow 2222/tcp\n", agentSocketsSection("2222")), nil, 22222)
	if r := enableLockout(link, st, ""); r != nil {
		t.Fatalf("the port the agent listens on is allowed: %v", r)
	}
	// Without tight evidence the record's port stays the one checked.
	for name, agent := range map[string]string{
		"no agent section":             "",
		"listening on the record port": agentSocketsSection("22222"),
		"another process":              strings.ReplaceAll(agentSocketsSection("2222"), "fleet-agent", "sshd"),
		"no connection on it":          "LISTEN 0 4096 0.0.0.0:2222 0.0.0.0:* users:((\"fleet-agent\",pid=812,fd=3))\n",
		"two other ports":              agentSocketsSection("2222") + "LISTEN 0 4096 0.0.0.0:2223 0.0.0.0:* users:((\"fleet-agent\",pid=812,fd=5))\n",
	} {
		if st := parseGuardState(FirewallBackendUFW, dump("ufw allow 2222/tcp\n", agent), nil, 22222); st.agentPort != 22222 || st.recordPort != 0 {
			t.Errorf("%s: checked port %d, record %d; want the record's 22222", name, st.agentPort, st.recordPort)
		}
	}
}

// FND-0411 through fw enable --safe: the result reports both ports and, under
// the override, enable allows the port the server sees.
func TestEnableSafeUsesThePortTheAgentListensOn(t *testing.T) {
	dump := "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 22222 -j ACCEPT\n" + guardMarker + "ip6tables\nip6tables: command not found\n" +
		guardMarker + "peers\n0 0 10.0.0.5:2222 203.0.113.7:51514\n" + guardMarker + "addrs\n" + ipAddrs +
		guardMarker + "agent\n" + agentSocketsSection("2222")
	host := (&guardHost{}).on("iptables -S", dump).on("systemd-run", armedSystemd)
	eng := &FirewallEngine{AgentPort: 22222, Server: "web-01", Exec: host.exec}
	_, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err == nil || !strings.Contains(err.Error(), "fleet fw allow web-01 2222/tcp") {
		t.Fatalf("want a refusal naming the port the server sees; got %v", err)
	}
	res, err := eng.EnableSafe(FirewallBackendIptables, true, 60)
	if err != nil {
		t.Fatal(err)
	}
	if res.AgentPort != 2222 || res.RecordPort != 22222 || !strings.Contains(res.AgentAllowCmd, "--dport '2222'") {
		t.Errorf("result: agent port %d, record port %d, allow %q", res.AgentPort, res.RecordPort, res.AgentAllowCmd)
	}
	host = (&guardHost{}).on("command -v 'ufw'", "no").on("command -v 'firewall-cmd'", "no").on("command -v 'nft'", "no").
		on("command -v 'iptables'", "yes").on("iptables -S", dump)
	report, err := (&FirewallEngine{AgentPort: 22222, Exec: host.exec}).Status()
	if err != nil || report.AgentPort != 2222 || report.RecordPort != 22222 {
		t.Errorf("status: %+v, %v", report, err)
	}
}

// reverseUFWDump is a reverse agent's ufw probe: stock ufw with outgoing
// allowed, the added rules, and the agent's connection to the controller at
// 203.0.113.9:2222 (none when agent is false).
func reverseUFWDump(added string, agent bool) string {
	d := "Status: inactive\n" + guardMarker + "added\n" + ufwAddedHeader + added +
		guardMarker + "defaults\nDEFAULT_INPUT_POLICY=\"DROP\"\nDEFAULT_OUTPUT_POLICY=\"ACCEPT\"\n" +
		guardMarker + "before-rules\n1\n" + guardMarker + "peers\n" + guardMarker + "addrs\n" + ipAddrs + guardMarker + "agent\n"
	if agent {
		d += "ESTAB 0 0 10.0.0.5:41000 203.0.113.9:2222 users:((\"fleet-agent\",pid=812,fd=7))\n" +
			guardMarker + "routes\n203.0.113.9 from 10.0.0.5 via 10.0.0.1 dev eth0 uid 0\n"
	}
	return d
}

// FND-0409: in reverse mode an outbound ufw rule that may block the agent's
// connection to the controller refuses the enable, even with the outgoing
// default allowed; one that cannot match it does not.
func TestReverseEnableReadsOutboundUFWRules(t *testing.T) {
	link := AgentLink{Server: "edge", Mode: transport.ModeReverse, Port: 2222}
	cases := []struct {
		name    string
		added   string
		agent   bool
		refused bool
	}{
		{"no rules", "(None)\n", true, false},
		{"deny out to the controller's port", "ufw deny out 2222/tcp\n", true, true},
		{"reject out to the controller", "ufw reject out to 203.0.113.9\n", true, true},
		{"deny out all", "ufw deny out to any\n", true, true},
		{"deny out on its interface", "ufw deny out on eth0 to any port 2222\n", true, true},
		{"deny out on another interface", "ufw deny out on wg0 to any port 2222\n", true, false},
		{"deny out smtp only", "ufw deny out 25/tcp\n", true, false},
		{"deny out elsewhere", "ufw deny out to 198.51.100.0/24\n", true, false},
		{"allow to the controller first", "ufw allow out to 203.0.113.9 port 2222 proto tcp\nufw deny out to any\n", true, false},
		{"inbound deny only", "ufw deny 2222/tcp\n", true, false},
		{"deny out smtp, controller unknown", "ufw deny out 25/tcp\n", false, true},
		{"deny out elsewhere, controller unknown", "ufw deny out to 198.51.100.0/24\n", false, true},
	}
	for _, tc := range cases {
		st := parseGuardState(FirewallBackendUFW, reverseUFWDump(tc.added, tc.agent), nil, 2222)
		refusal := enableLockout(link, st, "")
		if (refusal != nil) != tc.refused {
			t.Errorf("%s: refusal = %v, want refused=%v", tc.name, refusal, tc.refused)
			continue
		}
		if refusal != nil && !strings.Contains(refusal.Error(), "ufw rule") {
			t.Errorf("%s: the refusal must name the rule: %v", tc.name, refusal)
		}
	}
}

// FND-0409 (firewalld): policies from HOST and direct OUTPUT rules filter
// outgoing traffic once firewalld runs. One that may block it, or a listing
// fleet could not read, refuses a reverse-mode enable.
func TestReverseEnableReadsFirewalldEgress(t *testing.T) {
	link := AgentLink{Server: "edge", Mode: transport.ModeReverse, Port: 2222}
	stock := "allow-host-ipv6 (active)\n  priority: -15000\n  target: CONTINUE\n  ingress-zones: ANY\n  egress-zones: HOST\n" +
		"  services: \n  ports: \n  rich rules: \n\trule family=\"ipv6\" icmp-type name=\"neighbour-advert\" accept\n"
	hostPolicy := func(target, rich string) string {
		return "lockdown\n  priority: -1\n  target: " + target + "\n  ingress-zones: HOST\n  egress-zones: ANY\n  services: \n  ports: \n  rich rules: \n" + rich
	}
	dump := func(policies, direct string) string {
		d := guardMarker + "firewalld-stopped\n" + guardMarker + "permanent\npublic\n  target: default\n  ports: \n"
		if policies != "-" {
			d += guardMarker + "policies\n" + policies
		}
		if direct != "-" {
			d += guardMarker + "direct\n" + direct
		}
		return d + guardMarker + "unit disabled\n" + guardMarker + "peers\n" + guardMarker + "agent\n" +
			"ESTAB 0 0 10.0.0.5:41000 203.0.113.9:2222 users:((\"fleet-agent\",pid=812,fd=7))\n"
	}
	cases := []struct {
		name             string
		policies, direct string
		refused          bool
	}{
		{"stock policies", stock, "", false},
		{"firewalld without policies", "usage: see firewall-cmd man page\nfirewall-offline-cmd: error: unrecognized arguments: --list-all-policies\n", "", false},
		{"HOST policy rejects", stock + hostPolicy("REJECT", ""), "", true},
		{"HOST policy drops the controller port", stock + hostPolicy("CONTINUE", "\trule port port=\"2222\" protocol=\"tcp\" drop\n"), "", true},
		{"HOST policy drops another port", stock + hostPolicy("CONTINUE", "\trule port port=\"25\" protocol=\"tcp\" reject\n"), "", false},
		{"HOST policy accepts", stock + hostPolicy("ACCEPT", ""), "", false},
		{"direct OUTPUT drop", stock, "ipv4 filter OUTPUT 0 -j DROP\n", true},
		{"direct INPUT drop", stock, "ipv4 filter INPUT 0 -s 192.0.2.1 -j DROP\n", false},
		{"policies unread", "-", "", true},
		{"direct unread", stock, "-", true},
		{"policy listing error", "Error: INVALID_POLICY\n", "", true},
	}
	for _, tc := range cases {
		st := parseGuardState(FirewallBackendFirewalld, dump(tc.policies, tc.direct), nil, 2222)
		if refusal := enableLockout(link, st, ""); (refusal != nil) != tc.refused {
			t.Errorf("%s: refusal = %v, want refused=%v", tc.name, refusal, tc.refused)
		}
	}
}

// FND-0410: a source or interface in the permanent configuration puts the
// controller's traffic in another zone than the default one. Starting (or
// restarting) firewalld puts that in force, so the port is checked there, and
// the command the refusal gives is for that zone.
func TestFirewalldChecksThePermanentZoneOfTheController(t *testing.T) {
	link := AgentLink{Server: "web-01", Port: testAgentPort}
	zone := func(name, bound, ports string) string {
		return name + "\n  target: default\n" + bound + "  ports: " + ports + "\n  rich rules: \n"
	}
	const fromController, eth0, elsewhere = "  sources: 203.0.113.0/24\n", "  interfaces: eth0\n", "  sources: 192.0.2.0/24\n"
	public := zone("public", "", "2222/tcp")
	for name, tc := range map[string]struct {
		zones   string
		refused string // the zone named
	}{
		"only the default zone":                {public, ""},
		"its address in a zone without it":     {public + zone("admin", fromController, "443/tcp"), "admin"},
		"its interface in a zone without it":   {public + zone("wan", eth0, "443/tcp"), "wan"},
		"its address in a zone that allows it": {zone("public", "", "443/tcp") + zone("admin", fromController, "2222/tcp"), ""},
		"another address in a zone without it": {public + zone("office", elsewhere, "443/tcp"), ""},
		"an unused zone without it":            {public + zone("home", "", "ssh"), ""},
	} {
		defaultZone := firewalldZoneBlocks(tc.zones)[0]
		tail := guardMarker + "permanent\n" + defaultZone + guardMarker + "permanent-zones\n" + tc.zones +
			guardMarker + "policies\n" + guardMarker + "direct\n" + guardMarker + "unit disabled\n" +
			guardMarker + "peers\n" + ssFromController + guardMarker + "addrs\n" + ipAddrs + guardMarker + "routes\n" + ipRoutes
		for state, dump := range map[string]string{
			"stopped": guardMarker + "firewalld-stopped\n" + tail,
			"running": guardMarker + "firewalld-running\n" + zone("public (active)", "", "2222/tcp") + tail,
		} {
			st := parseGuardState(FirewallBackendFirewalld, dump, nil, testAgentPort)
			refusal := enableLockout(link, st, FixFwAllowCommand("web-01", testAgentPort))
			if tc.refused == "" {
				if refusal != nil {
					t.Errorf("%s, %s: refused: %v", name, state, refusal)
				}
				continue
			}
			tool := "firewall-offline-cmd "
			if state == "running" {
				tool = "firewall-cmd --permanent "
			}
			if refusal == nil || !strings.Contains(refusal.Reason, `zone "`+tc.refused+`"`) ||
				!strings.Contains(refusal.Fix, tool+"--zone="+tc.refused+" --add-port=2222/tcp") {
				t.Errorf("%s, %s: refusal = %+v", name, state, refusal)
			}
		}
	}
	// A listing that failed is not a configuration without bindings.
	st := parseGuardState(FirewallBackendFirewalld, guardMarker+"firewalld-stopped\n"+guardMarker+"permanent\n"+public+
		guardMarker+"permanent-zones\nTraceback (most recent call last):\n"+guardMarker+"unit disabled\n", nil, testAgentPort)
	if refusal := enableLockout(link, st, ""); refusal == nil || !strings.Contains(refusal.Reason, "permanent zones") {
		t.Errorf("an unreadable zone list: %v", refusal)
	}
}
