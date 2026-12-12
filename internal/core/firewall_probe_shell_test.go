// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeProbeTools replaces fwShell's ss with one that answers the probe's two
// listings, and adds an ip that lists addresses and answers route lookups
// (logging each).
func fakeProbeTools(t *testing.T, h *fwShell) {
	t.Helper()
	for name, script := range map[string]string{
		"ss": "#!/bin/sh\ncase \"$*\" in\n" +
			"'-tn state established') cat \"$FAKE_STATE/ss\" ;;\n" +
			"'-tanp') cat \"$FAKE_STATE/ss-p\" ;;\n" +
			"*) exit 1 ;;\nesac\n",
		"ip": "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_STATE/ip.log\"\ncase \"$1 $2 $3\" in\n" +
			"'-o addr show') cat \"$FAKE_STATE/ip-addr\" ;;\n" +
			"'-o route get') printf '%s from %s dev %s uid 0 \\\\    cache \\n' \"$4\" \"$6\" \"$(cat \"$FAKE_STATE/dev\")\" ;;\n" +
			"esac\n",
	} {
		if err := os.WriteFile(filepath.Join(h.bin, name), []byte(script), 0o700); err != nil { // #nosec G306 -- test fake must be executable
			t.Fatal(err)
		}
	}
}

// The probe, run by a real /bin/sh: it picks the agent's own sockets by the
// shell's parent pid (the agent; here the test process), and looks up the
// route to each peer of the agent's established connections.
func TestAgentPeersProbeInARealShell(t *testing.T) {
	h := newFwShell(t)
	fakeProbeTools(t, h)
	pid := os.Getpid()
	h.write("ss", "Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n0 0 10.0.0.5:2222 203.0.113.7:51514\n")
	h.write("ss-p", "State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n"+
		fmt.Sprintf("LISTEN 0 4096 0.0.0.0:2222 0.0.0.0:* users:((\"fleet-agent\",pid=%d,fd=3))\n", pid)+
		fmt.Sprintf("ESTAB 0 0 10.0.0.5:2222 203.0.113.7:51514 users:((\"fleet-agent\",pid=%d,fd=7))\n", pid)+
		fmt.Sprintf("ESTAB 0 0 [2001:db8::5]:2222 [2001:db8::7]:40000 users:((\"fleet-agent\",pid=%d,fd=8))\n", pid)+
		fmt.Sprintf("ESTAB 0 0 [::ffff:10.0.0.5]:2222 [::ffff:198.51.100.4]:40001 users:((\"fleet-agent\",pid=%d,fd=9))\n", pid)+
		"ESTAB 0 0 10.0.0.5:22 192.0.2.50:40002 users:((\"sshd\",pid=1,fd=3))\n"+
		fmt.Sprintf("ESTAB 0 0 10.0.0.5:5432 192.0.2.60:40003 users:((\"postgres\",pid=%d1,fd=3))\n", pid))
	h.write("ip-addr", ipAddrs)
	h.write("dev", "eth0")
	out, code, _ := h.exec("true; " + agentPeersCommand)
	if code != 0 {
		t.Fatalf("probe exit %d: %s", code, out)
	}
	sec := guardSections(out)
	sockets := parseAgentSockets(sec["agent"])
	if len(sockets.listen) != 1 || sockets.listen[0] != 2222 || len(sockets.conns) != 3 {
		t.Fatalf("agent sockets %+v from:\n%s", sockets, out)
	}
	log := h.read("ip.log")
	for _, want := range []string{"-o route get 203.0.113.7 from 10.0.0.5", "-o route get 2001:db8::7 from 2001:db8::5", "-o route get 198.51.100.4 from 10.0.0.5"} {
		if !strings.Contains(log, want) {
			t.Errorf("route lookup %q missing; ip calls:\n%s", want, log)
		}
	}
	for _, unwanted := range []string{"192.0.2.50", "192.0.2.60"} {
		if strings.Contains(log, unwanted) {
			t.Errorf("looked up a route for another process's connection (%s); ip calls:\n%s", unwanted, log)
		}
	}
	peers := parseAgentPeers(sec["peers"], sec["addrs"], parseAgentRoutes(sec["routes"]), 2222)
	if !peers.known || len(peers.conns) != 1 || peers.conns[0].iface != "eth0" {
		t.Fatalf("peers %+v from:\n%s", peers, out)
	}
}

// statefulNft is a fake nft for the undo: the fleet input chain's rules (an
// `nft -a` listing) in <state>/nft.rules, and files that say the chain and
// table exist. Its chain delete takes the chain's rules with it, so only an
// undo that checks the chain is empty first keeps a later allow.
// <state>/nft.fail names a command (its argv joined) that fails.
const statefulNft = `#!/bin/sh
d="$FAKE_STATE"
printf '%s\n' "$*" >> "$d/nft.log"
if [ -f "$d/nft.fail" ] && [ "$*" = "$(cat "$d/nft.fail")" ]; then echo "Error: Could not process rule: Operation not permitted" >&2; exit 1; fi
case "$*" in
"chain inet fleet input { policy accept ; }") [ -f "$d/nft.chain" ] || exit 1; echo accept > "$d/nft.policy" ;;
"-a list chain inet fleet input"|"list chain inet fleet input") [ -f "$d/nft.chain" ] || exit 1; cat "$d/nft.rules" ;;
"delete rule inet fleet input handle "*) h=$7; grep -v "# handle $h\$" "$d/nft.rules" > "$d/nft.tmp"; mv "$d/nft.tmp" "$d/nft.rules" ;;
"delete chain inet fleet input") [ -f "$d/nft.chain" ] || exit 1; mv "$d/nft.chain" "$d/nft.chain.deleted"; : > "$d/nft.rules" ;;
"list table inet fleet") [ -f "$d/nft.table" ] || exit 1; echo 'table inet fleet {'; [ -f "$d/nft.chain" ] && printf '\tchain input {\n\t}\n'; echo '}' ;;
"delete table inet fleet") mv "$d/nft.table" "$d/nft.table.deleted"; [ -f "$d/nft.chain" ] && mv "$d/nft.chain" "$d/nft.chain.deleted"; : > "$d/nft.rules" ;;
*) exit 1 ;;
esac
`

func newStatefulNft(t *testing.T) *fwShell {
	t.Helper()
	h := newFwShell(t)
	if err := os.WriteFile(filepath.Join(h.bin, "nft"), []byte(statefulNft), 0o700); err != nil { // #nosec G306 -- test fake must be executable
		t.Fatal(err)
	}
	return h
}

func (h *fwShell) exists(name string) bool {
	_, err := os.Stat(filepath.Join(h.state, name))
	return err == nil
}

// U110 follow-up: when enable created the fleet table (here: under
// --force-i-have-console on a host without one), its undo deletes the rules
// it added, then the chain and table only if nothing else is in them. An allow
// added meanwhile (`fleet fw allow`) stays, with the policy back to accept.
func TestNftUndoOfACreatedTableKeepsALaterAllow(t *testing.T) {
	st := parseGuardState(FirewallBackendNftables, "", nil, 2222)
	if st.nftTable || st.nftChain {
		t.Fatalf("state %+v", st)
	}
	tag := safeRunTag("fleet-fw-safe-revert-1-2-3")
	undo := undoCommand(FirewallBackendNftables, st, tag)
	tagged := `ct state established,related accept comment "` + tag + `" # handle 9` + "\n" +
		`iif "lo" accept comment "` + tag + `" # handle 8` + "\n" +
		`meta l4proto ipv6-icmp accept comment "` + tag + `" # handle 7` + "\n"

	h := newStatefulNft(t)
	h.write("nft.table", "")
	h.write("nft.chain", "")
	h.write("nft.rules", tagged+"tcp dport 443 accept # handle 3\n")
	if out, code := h.fire(undo); code != 0 {
		t.Fatalf("undo exit %d: %s", code, out)
	}
	if !h.exists("nft.table") || !h.exists("nft.chain") || h.read("nft.rules") != "tcp dport 443 accept # handle 3\n" || h.read("nft.policy") != "accept\n" {
		t.Errorf("the later allow must stay, under policy accept; table=%t chain=%t rules=%q policy=%q; nft calls:\n%s",
			h.exists("nft.table"), h.exists("nft.chain"), h.read("nft.rules"), h.read("nft.policy"), h.read("nft.log"))
	}

	h = newStatefulNft(t)
	h.write("nft.table", "")
	h.write("nft.chain", "")
	h.write("nft.rules", tagged)
	if out, code := h.fire(undo); code != 0 {
		t.Fatalf("undo exit %d: %s", code, out)
	}
	if h.exists("nft.table") || h.exists("nft.chain") {
		t.Errorf("nothing else was added: the undo must remove the chain and table enable created; nft calls:\n%s", h.read("nft.log"))
	}
	// The timer fired before enable created anything: nothing to undo.
	h = newStatefulNft(t)
	if out, code := h.fire(undo); code != 0 {
		t.Errorf("no fleet chain to restore: undo exit %d: %s", code, out)
	}
}

// U110 follow-up: a failed nft undo step is reported (stderr and syslog) and
// makes the undo exit non-zero, instead of ending in `; true`.
func TestNftUndoReportsAFailedStep(t *testing.T) {
	tag := safeRunTag("fleet-fw-safe-revert-1-2-3")
	st := firewallGuardState{backend: FirewallBackendNftables, nftTable: true, nftChain: true, nftPolicy: "accept"}
	undo := undoCommand(FirewallBackendNftables, st, tag)
	for _, fail := range []string{"chain inet fleet input { policy accept ; }", "delete rule inet fleet input handle 9"} {
		h := newStatefulNft(t)
		h.write("nft.table", "")
		h.write("nft.chain", "")
		h.write("nft.rules", `ct state established,related accept comment "`+tag+`" # handle 9`+"\n")
		h.write("nft.fail", fail)
		out, code := h.fire(undo)
		if code == 0 {
			t.Errorf("%q failed, yet the undo exited 0: %s", fail, out)
		}
		if !strings.Contains(out, "fleet-fw-safe undo: could not") || !strings.Contains(h.read("logger.log"), "undo: could not") {
			t.Errorf("%q failed: want it on stderr and in syslog; output %q, logger %q", fail, out, h.read("logger.log"))
		}
	}
}

// U110 follow-up: the nft `inet fleet` chain filters IPv6 too, so enable
// accepts ICMPv6 (neighbour discovery) before it sets the drop policy.
func TestEnableSafeNftAcceptsICMPv6(t *testing.T) {
	h := newFwShell(t)
	h.write("nft.chain", nftListing("accept", "tcp dport 2222 accept # handle 3"))
	res, err := (&FirewallEngine{AgentPort: 2222, Exec: h.exec}).EnableSafe(FirewallBackendNftables, false, 60)
	if err != nil {
		t.Fatal(err)
	}
	icmp := strings.Index(res.EnableCmd, "nft insert rule inet fleet input meta l4proto ipv6-icmp accept comment")
	if icmp < 0 || icmp > strings.Index(res.EnableCmd, "policy drop") {
		t.Fatalf("enable must accept ICMPv6 before the drop policy:\n%s", res.EnableCmd)
	}
	if !strings.Contains(h.read("nft.log"), "insert rule inet fleet input meta l4proto ipv6-icmp accept comment") {
		t.Errorf("ICMPv6 accept not inserted; nft calls:\n%s", h.read("nft.log"))
	}
}
