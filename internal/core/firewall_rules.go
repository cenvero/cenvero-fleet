// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The agent-lockout check has to know, from a firewall's own listing, whether
// new inbound TCP connections from the controller to the agent's port will
// still be accepted. Each backend's rules are parsed, in the order the
// firewall evaluates them, into a ruleMatch: what the rule does to new TCP
// traffic on the agent port, and to which part of it (some sources, some
// destination addresses, some interfaces).
//
// Restricted rules are resolved against the controller's own connections.
// While the check runs, fleet is connected to the agent port, so the server
// lists those connections (`ss`, or `netstat`) with the address the
// controller appears to come from (after any NAT) and the local address it
// reached, whose interface `ip addr` gives. An allow only from your
// controller's IP or network, only on your VPN interface, or only to one
// address of the server is then confirmed when every such connection
// matches it. A block that matches none of them does not count.
//
// Anything fleet cannot read or resolve counts against the change: a wrong
// "allowed" locks fleet out of the server, while a wrong refusal costs one
// `--force-i-have-console`.
type ruleEffect int

const (
	// effNeutral: the rule does not decide the controller's new TCP
	// connections to the agent port.
	effNeutral ruleEffect = iota
	// effAllows: it accepts them.
	effAllows
	// effAllowsRestricted: it accepts some traffic to the port, but fleet
	// cannot confirm the controller's is among it.
	effAllowsRestricted
	// effBlocks: it denies, rejects, drops or rate-limits traffic that
	// includes them.
	effBlocks
	// effUnknown: fleet cannot tell what it does to them.
	effUnknown
)

// ruleVerdict is what a rule does to new inbound TCP on the agent port,
// before its source, destination and interface restrictions are applied.
type ruleVerdict int

const (
	vNone    ruleVerdict = iota // does not concern that traffic
	vAccept                     // accepts it
	vBlock                      // denies, rejects, drops or limits it
	vUnknown                    // another chain decides, or fleet cannot read it
)

// ruleMatch is one parsed rule.
type ruleMatch struct {
	verdict ruleVerdict
	sources []netip.Prefix // nil: from anywhere
	dests   []netip.Prefix // nil: to any of the server's addresses
	ifaces  []string       // nil: on any interface
	// opaque marks a restriction fleet cannot evaluate (a rate limit, a
	// source port, a named set, a negation).
	opaque bool
}

func (m ruleMatch) restricted() bool {
	return m.opaque || len(m.sources) > 0 || len(m.dests) > 0 || len(m.ifaces) > 0
}

// agentConn is one established connection to the agent port, as the server
// sees it: remote is where its packets come from, local where they go.
type agentConn struct {
	local, remote netip.Addr
	// iface is the interface its packets cross, or "" when fleet cannot
	// tell. Nothing records the interface an established connection's
	// packets arrive on, so for an inbound connection it is set only when the
	// route back to remote (`ip route get`) leaves through the interface that
	// owns local: the address alone does not say, since Linux accepts a
	// packet for one interface's address on any interface. That is a
	// consistency check, not proof: with loose or no reverse-path filtering a
	// packet may still arrive elsewhere.
	iface string
}

// agentPeers are the connections to the agent port while the check ran. The
// controller's own is one of them.
type agentPeers struct {
	known bool
	conns []agentConn
}

// matchCount tells how many of the connections a restricted rule matches.
type matchCount int

const (
	matchNone matchCount = iota
	matchSome            // some, or fleet cannot tell for some
	matchAll
)

func (m ruleMatch) matchPeers(peers agentPeers) matchCount {
	yes, no := 0, 0
	for _, c := range peers.conns {
		switch m.matchConn(c) {
		case triYes:
			yes++
		case triNo:
			no++
		default:
			return matchSome
		}
	}
	switch {
	case yes > 0 && no == 0:
		return matchAll
	case yes == 0:
		return matchNone
	}
	return matchSome
}

func (m ruleMatch) matchConn(c agentConn) triState {
	if len(m.sources) > 0 && !prefixesContain(m.sources, c.remote) {
		return triNo
	}
	if len(m.dests) > 0 && !prefixesContain(m.dests, c.local) {
		return triNo
	}
	if len(m.ifaces) > 0 {
		if c.iface == "" {
			return triUnknown
		}
		found := false
		for _, i := range m.ifaces {
			if i == c.iface {
				found = true
			}
		}
		if !found {
			return triNo
		}
	}
	return triYes
}

func prefixesContain(ps []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// effect resolves m against the controller's connections.
func (m ruleMatch) effect(peers agentPeers) ruleEffect {
	switch m.verdict {
	case vNone:
		return effNeutral
	case vUnknown:
		return effUnknown
	}
	accept := m.verdict == vAccept
	if !m.restricted() {
		if accept {
			return effAllows
		}
		return effBlocks
	}
	if m.opaque || !peers.known || len(peers.conns) == 0 {
		if accept {
			return effAllowsRestricted
		}
		return effBlocks
	}
	switch m.matchPeers(peers) {
	case matchAll:
		if accept {
			return effAllows
		}
		return effBlocks
	case matchNone:
		return effNeutral // it decides other traffic, not the controller's
	}
	if accept {
		return effAllowsRestricted
	}
	return effBlocks
}

// agentPortDecision is what a ruleset means for the agent port.
type agentPortDecision struct {
	allowed bool
	// blockedBy is the rule that may cut the agent off (or "" when none).
	blockedBy string
	// restricted is an allow that admits the port only to some traffic that
	// fleet could not confirm includes the controller's, kept to explain a
	// refusal.
	restricted string
}

// decideAgentPort walks rules in evaluation order. With firstMatch (ufw,
// iptables, nftables) the first rule that decides the controller's traffic
// wins, so a block after an allow that admits it is shadowed; without it
// (firewalld, which evaluates deny rules ahead of allowed ports) any block
// refuses.
func decideAgentPort(rules []string, port int, firstMatch bool, classify func(string, int) ruleMatch, peers agentPeers) agentPortDecision {
	var d agentPortDecision
	if port < 1 {
		return d
	}
	for _, raw := range rules {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		m := classify(line, port)
		eff := m.effect(peers)
		if m.verdict == vAccept && m.restricted() && eff != effAllows && d.restricted == "" {
			d.restricted = line // an allow for some traffic only, not (known to be) the controller's
		}
		switch eff {
		case effAllows:
			d.allowed = true
			if firstMatch {
				return d
			}
		case effBlocks, effUnknown:
			if d.blockedBy == "" {
				d.blockedBy = line
			}
			if firstMatch {
				d.allowed = false
				return d
			}
		}
	}
	if d.blockedBy != "" {
		d.allowed = false
	}
	return d
}

// portListCovers reports whether a port spec in any backend's syntax covers
// port: "2222", "22,2222", "2000:3000" (ufw, iptables), "2000-3000" (nft,
// firewalld), "{ 22, 2222 }" (nft sets), each with an optional "/proto"
// (handled by the caller). Malformed parts never match.
func portListCovers(spec string, port int) bool {
	spec = strings.Trim(spec, "{} \"")
	for _, part := range strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || r == ' ' || r == '{' || r == '}' }) {
		part, _, _ = strings.Cut(part, "/")
		lo, hi, isRange := strings.Cut(part, ":")
		if !isRange {
			lo, hi, isRange = strings.Cut(part, "-")
		}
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

// anyAddress reports whether an address argument means "everywhere".
// "0.0.0.0/0" and "::/0" are not: each is every address of one family only.
func anyAddress(a string) bool {
	a = strings.Trim(strings.ToLower(a), `"'`)
	return a == "any" || a == "anywhere" || a == ""
}

var (
	anyIPv4 = netip.MustParsePrefix("0.0.0.0/0")
	anyIPv6 = netip.MustParsePrefix("::/0")
)

// restrictFamily limits m to IPv4 or IPv6 traffic: a family is a source
// restriction to every address of it. A rule whose sources leave nothing of
// that family is one fleet does not read.
func (m *ruleMatch) restrictFamily(ipv4 bool) {
	if len(m.sources) == 0 {
		m.sources = []netip.Prefix{anyIPv4}
		if !ipv4 {
			m.sources = []netip.Prefix{anyIPv6}
		}
		return
	}
	var kept []netip.Prefix
	for _, p := range m.sources {
		if p.Addr().Is4() == ipv4 {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		m.opaque = true
		return
	}
	m.sources = kept
}

// ctStateMatchesNew reports whether a conntrack state match (iptables
// --ctstate/--state, nft `ct state`) can take in the controller's new
// connection to the agent. Its SYN is tracked as NEW, so an accept counts only
// when NEW is among the states (or, negated, is not): an UNTRACKED-only accept
// does not take it in. A block stays conservative: fleet does not read the
// raw table, where a notrack rule could make that traffic UNTRACKED, so a
// block on UNTRACKED, or on any negated set, may still match it.
func ctStateMatchesNew(states string, negated, accept bool) bool {
	hasNew, hasUntracked := false, false
	for _, s := range strings.FieldsFunc(strings.ToLower(states), func(r rune) bool { return r == ',' || r == '{' || r == '}' || r == ' ' }) {
		switch s {
		case "new":
			hasNew = true
		case "untracked":
			hasUntracked = true
		}
	}
	if accept {
		return hasNew != negated
	}
	return negated || hasNew || hasUntracked
}

// parseAddrList reads addresses or networks ("10.0.0.5", "10.0.0.0/8",
// "2001:db8::/32", "{ 10.0.0.5, 10.1.0.0/16 }", "a,b"). It returns nil for
// "any", and ok=false when any part is not an address fleet can read (a host
// name, a named set).
func parseAddrList(s string) ([]netip.Prefix, bool) {
	s = strings.Trim(strings.TrimSpace(s), `"'{}`)
	if anyAddress(s) {
		return nil, true
	}
	var out []netip.Prefix
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		part = strings.Trim(part, `"'`)
		if anyAddress(part) {
			return nil, true
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return nil, false
		}
		a = a.Unmap().WithZone("")
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// uncertain is what a rule fleet cannot fully read means: an allow
// confirms nothing; a block may cut the controller off.
func uncertain(allow bool) ruleMatch {
	if allow {
		return ruleMatch{verdict: vNone}
	}
	return ruleMatch{verdict: vUnknown}
}

func verdictOf(allow bool) ruleVerdict {
	if allow {
		return vAccept
	}
	return vBlock
}

// --- ufw: the rules `ufw show added` lists, in order ---

var (
	ufwComment  = regexp.MustCompile(`\s+comment\s+('[^']*'|"[^"]*")`)
	ufwPortList = regexp.MustCompile(`^[0-9][0-9,:]*$`)
)

// classifyUFWRule reads one `ufw show added` line ("ufw allow 2222/tcp",
// "ufw allow from 203.0.113.7 to any port 2222 proto tcp", "ufw allow in on
// tailscale0 to any port 2222", "ufw deny from 10.0.0.0/8", ...).
func classifyUFWRule(line string, port int) ruleMatch {
	low := ufwComment.ReplaceAllString(strings.ToLower(strings.TrimSpace(line)), "")
	f := strings.Fields(low)
	if len(f) == 0 || f[0] != "ufw" {
		// The header ("Added user rules ...") and "(None)".
		if strings.HasPrefix(low, "added user rules") || low == "(none)" {
			return ruleMatch{verdict: vNone}
		}
		return ruleMatch{verdict: vUnknown}
	}
	f = f[1:]
	if len(f) > 0 && f[0] == "route" {
		return ruleMatch{verdict: vNone} // forwarded traffic, not traffic to this host
	}
	if len(f) == 0 {
		return ruleMatch{verdict: vUnknown}
	}
	var allow bool
	switch f[0] {
	case "allow":
		allow = true
	case "deny", "reject", "limit":
	default:
		return ruleMatch{verdict: vUnknown}
	}
	f = f[1:]
	m := ruleMatch{verdict: verdictOf(allow)}
	if len(f) > 0 && (f[0] == "in" || f[0] == "out") {
		if f[0] == "out" {
			return ruleMatch{verdict: vNone}
		}
		f = f[1:]
	}
	if len(f) > 1 && f[0] == "on" {
		m.ifaces = []string{f[1]}
		f = f[2:]
	}
	for len(f) > 0 && (f[0] == "log" || f[0] == "log-all") {
		f = f[1:]
	}
	if len(f) == 0 {
		return ruleMatch{verdict: vUnknown}
	}
	// Simple form: a port spec or an application/service name.
	if f[0] != "proto" && f[0] != "from" && f[0] != "to" {
		if len(f) != 1 {
			return uncertain(allow)
		}
		spec, proto, _ := strings.Cut(f[0], "/")
		if proto == "udp" {
			return ruleMatch{verdict: vNone}
		}
		if !ufwPortList.MatchString(spec) {
			// "ssh", "OpenSSH": fleet does not resolve service names.
			return uncertain(allow)
		}
		if !portListCovers(spec, port) {
			return ruleMatch{verdict: vNone}
		}
		return m
	}
	// Full form: [proto P] [from A [port P|app N]] [to A [port P|app N]].
	proto, fromPort, toPort := "", "", ""
	for i := 0; i < len(f); {
		word := f[i]
		if i+1 >= len(f) {
			return uncertain(allow)
		}
		switch word {
		case "proto":
			proto = f[i+1]
			i += 2
		case "from", "to":
			addrs, ok := parseAddrList(f[i+1])
			if !ok {
				return uncertain(allow)
			}
			p := ""
			i += 2
			if i+1 < len(f) && f[i] == "port" {
				p = f[i+1]
				i += 2
			} else if i+1 < len(f) && f[i] == "app" {
				return uncertain(allow) // an application profile: ports fleet does not resolve
			}
			if word == "from" {
				m.sources, fromPort = addrs, p
			} else {
				m.dests, toPort = addrs, p
			}
		default:
			return uncertain(allow)
		}
	}
	if proto != "" && proto != "tcp" && proto != "any" {
		return ruleMatch{verdict: vNone} // udp, icmp, …
	}
	if fromPort != "" {
		m.opaque = true // a source-port match: the controller's source port is random
	}
	if toPort != "" {
		if !ufwPortList.MatchString(toPort) {
			return uncertain(allow)
		}
		if !portListCovers(toPort, port) {
			return ruleMatch{verdict: vNone}
		}
	}
	return m
}

// classifyUFWOutRule reads one `ufw show added` line for what it does to a
// reverse agent's new outbound TCP connection to the controller's port
// (port < 1: unknown). Only `out` rules concern it. The connection it is
// matched against describes the packets: remote is their source (this
// server, "from"), local their destination (the controller, "to"). With the
// port unknown a block on some port may cover it, and an allow on some port
// confirms nothing.
func classifyUFWOutRule(line string, port int) ruleMatch {
	low := ufwComment.ReplaceAllString(strings.ToLower(strings.TrimSpace(line)), "")
	f := strings.Fields(low)
	if len(f) == 0 || f[0] != "ufw" {
		if low == "" || strings.HasPrefix(low, "added user rules") || low == "(none)" {
			return ruleMatch{verdict: vNone}
		}
		return ruleMatch{verdict: vUnknown}
	}
	f = f[1:]
	if len(f) == 0 {
		return ruleMatch{verdict: vUnknown}
	}
	if f[0] == "route" {
		return ruleMatch{verdict: vNone}
	}
	var allow bool
	switch f[0] {
	case "allow":
		allow = true
	case "deny", "reject", "limit":
	default:
		return ruleMatch{verdict: vUnknown}
	}
	f = f[1:]
	if len(f) == 0 || f[0] != "out" {
		return ruleMatch{verdict: vNone} // inbound
	}
	f = f[1:]
	m := ruleMatch{verdict: verdictOf(allow)}
	if len(f) > 1 && f[0] == "on" {
		m.ifaces = []string{f[1]}
		f = f[2:]
	}
	for len(f) > 0 && (f[0] == "log" || f[0] == "log-all") {
		f = f[1:]
	}
	covers := func(spec string) (ruleMatch, bool) {
		if !ufwPortList.MatchString(spec) {
			return uncertain(allow), false
		}
		if port < 1 {
			if allow {
				return ruleMatch{verdict: vNone}, false
			}
			m.opaque = true
			return m, true
		}
		if !portListCovers(spec, port) {
			return ruleMatch{verdict: vNone}, false
		}
		return m, true
	}
	if len(f) == 0 {
		return uncertain(allow)
	}
	if f[0] != "proto" && f[0] != "from" && f[0] != "to" {
		if len(f) != 1 {
			return uncertain(allow)
		}
		spec, proto, _ := strings.Cut(f[0], "/")
		if proto == "udp" {
			return ruleMatch{verdict: vNone}
		}
		r, _ := covers(spec)
		return r
	}
	proto, fromPort, toPort := "", "", ""
	for i := 0; i < len(f); {
		word := f[i]
		if i+1 >= len(f) {
			return uncertain(allow)
		}
		switch word {
		case "proto":
			proto = f[i+1]
			i += 2
		case "from", "to":
			addrs, ok := parseAddrList(f[i+1])
			if !ok {
				return uncertain(allow)
			}
			p := ""
			i += 2
			if i+1 < len(f) && f[i] == "port" {
				p = f[i+1]
				i += 2
			} else if i+1 < len(f) && f[i] == "app" {
				return uncertain(allow)
			}
			if word == "from" {
				m.sources, fromPort = addrs, p
			} else {
				m.dests, toPort = addrs, p
			}
		default:
			return uncertain(allow)
		}
	}
	if proto != "" && proto != "tcp" && proto != "any" {
		return ruleMatch{verdict: vNone}
	}
	if fromPort != "" {
		m.opaque = true // the agent's source port is random
	}
	if toPort != "" {
		r, ok := covers(toPort)
		if !ok {
			return r
		}
	}
	return m
}

// ufwOutboundBlock walks the `ufw show added` rules in order, as ufw does,
// for the reverse agent's outbound connections to the controller (by the
// controller's port; with none known, for an unknown port), and returns the
// first rule that may block one of them, or "".
func ufwOutboundBlock(rules []string, out map[int]agentPeers) string {
	if len(out) == 0 {
		out = map[int]agentPeers{0: {}}
	}
	ports := make([]int, 0, len(out))
	for port := range out {
		ports = append(ports, port)
	}
	slices.Sort(ports)
	for _, port := range ports {
		for _, raw := range rules {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			eff := classifyUFWOutRule(line, port).effect(out[port])
			if eff == effAllows {
				break
			}
			if eff == effBlocks || eff == effUnknown {
				return line
			}
		}
	}
	return ""
}

// --- iptables: `iptables -S` lines of the INPUT chain, in order ---

// classifyIptablesRule reads one "-A INPUT ..." line.
func classifyIptablesRule(line string, port int) ruleMatch {
	f := splitQuoted(line)
	if len(f) < 2 || f[0] != "-A" {
		return ruleMatch{verdict: vNone}
	}
	var m ruleMatch
	target, proto := "", ""
	var dports, states string
	hasState, stateNegated, hasPortMatch, dportNegated := false, false, false, false
	for i := 2; i < len(f); i++ {
		a := f[i]
		next := func() string {
			if i+1 < len(f) {
				i++
				return f[i]
			}
			return ""
		}
		negated := false
		if a == "!" {
			negated = true
			if i+1 >= len(f) {
				break
			}
			i++
			a = f[i]
		}
		switch a {
		case "-p", "--protocol":
			proto = strings.ToLower(next())
			if negated {
				m.opaque = true
			}
		case "-s", "--source", "-d", "--destination":
			addrs, ok := parseAddrList(next())
			switch {
			case negated || !ok:
				m.opaque = true
			case a == "-s" || a == "--source":
				m.sources = addrs
			default:
				m.dests = addrs
			}
		case "-i", "--in-interface":
			v := next()
			switch {
			case v == "lo" && !negated:
				return ruleMatch{verdict: vNone}
			case negated || strings.HasSuffix(v, "+"):
				m.opaque = true
			case v != "":
				m.ifaces = []string{v}
			}
		case "-o", "--out-interface":
			next()
		case "-m", "--match":
			switch next() {
			case "tcp", "udp", "multiport", "conntrack", "state", "comment":
			case "limit", "hashlimit", "recent", "set", "connlimit", "string", "owner", "geoip", "u32", "bpf":
				m.opaque = true
			}
		case "--dport", "--destination-port", "--dports", "--destination-ports":
			dports = next()
			hasPortMatch = true
			dportNegated = negated
		case "--sport", "--source-port", "--sports", "--source-ports":
			next()
			m.opaque = true
		case "--ctstate", "--state":
			states, hasState, stateNegated = next(), true, negated
		case "--comment":
			next()
		case "--syn":
		case "--tcp-flags":
			next()
			next()
		case "-j", "--jump", "-g", "--goto":
			target = next()
		case "--match-set", "--limit", "--limit-burst", "--name", "--seconds", "--hitcount", "--icmp-type", "--reject-with", "--log-prefix", "--log-level":
			next()
		default:
			if strings.HasPrefix(a, "-") {
				m.opaque = true // a match fleet does not know
			}
		}
	}
	allow := strings.ToUpper(target) == "ACCEPT"
	if hasState && !ctStateMatchesNew(states, stateNegated, allow) {
		return ruleMatch{verdict: vNone} // established/related/invalid, or an untracked-only accept
	}
	switch proto {
	case "", "tcp", "all", "6":
	default:
		return ruleMatch{verdict: vNone} // udp, icmp, …
	}
	if hasPortMatch {
		covers := portListCovers(dports, port)
		if dportNegated {
			if covers {
				return ruleMatch{verdict: vNone} // every port but the agent's
			}
			return uncertain(allow)
		}
		if !covers {
			return ruleMatch{verdict: vNone}
		}
	}
	switch strings.ToUpper(target) {
	case "ACCEPT":
		m.verdict = vAccept
	case "DROP", "REJECT", "TARPIT":
		m.verdict = vBlock
	case "LOG", "NFLOG", "ULOG", "RETURN", "":
		return ruleMatch{verdict: vNone}
	default:
		return ruleMatch{verdict: vUnknown} // a jump to another chain (fail2ban, ufw-*, …)
	}
	return m
}

// splitQuoted splits a line into words, keeping "quoted strings" together.
func splitQuoted(line string) []string {
	var out []string
	var b strings.Builder
	inQuote := false
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
		case (r == ' ' || r == '\t') && !inQuote:
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// --- nftables: the lines of fleet's own input chain, in order ---

var nftSet = regexp.MustCompile(`\{[^}]*\}`)

// classifyNftRule reads one rule line of an nft chain.
func classifyNftRule(line string, port int) ruleMatch {
	low := strings.ToLower(strings.TrimSpace(line))
	if low == "" || strings.HasPrefix(low, "type ") || strings.HasPrefix(low, "#") || strings.HasPrefix(low, "policy ") {
		return ruleMatch{verdict: vNone}
	}
	if i := strings.Index(low, " comment "); i >= 0 {
		low = low[:i]
	}
	// Keep { a, b } sets as one word.
	low = nftSet.ReplaceAllStringFunc(low, func(s string) string { return strings.ReplaceAll(s, " ", "") })
	f := strings.Fields(low)
	verdict := ""
	for _, w := range f {
		switch w {
		case "accept", "drop", "reject", "jump", "goto", "queue":
			verdict = w
		}
	}
	if verdict == "" {
		return ruleMatch{verdict: vNone} // counter, log, …
	}
	var m ruleMatch
	hasPort, covers, unsure := false, false, false
	for i := 0; i < len(f); i++ {
		w := f[i]
		arg := ""
		if i+1 < len(f) {
			arg = f[i+1]
		}
		switch {
		case w == "ct" && arg == "state":
			j, negated := i+2, false
			if j < len(f) && f[j] == "!=" {
				j, negated = j+1, true
			}
			if j < len(f) && !ctStateMatchesNew(f[j], negated, verdict == "accept") {
				return ruleMatch{verdict: vNone} // established/related/invalid, or an untracked-only accept
			}
			i = j
		case w == "ip" || w == "ip6":
			m.restrictFamily(w == "ip") // an IPv4 or IPv6 header match: that family only
		case w == "nfproto" && arg != "":
			switch arg {
			case "ipv4", "ipv6":
				m.restrictFamily(arg == "ipv4")
			default:
				m.opaque = true
			}
			i++
		case w == "protocol" && i > 0 && f[i-1] == "meta" && arg != "":
			switch arg {
			case "ip", "ip6":
				m.restrictFamily(arg == "ip")
			default:
				m.opaque = true
			}
			i++
		case w == "iif" || w == "iifname":
			v := strings.Trim(arg, `"`)
			switch {
			case v == "lo":
				return ruleMatch{verdict: vNone}
			case v == "!=" || strings.HasPrefix(v, "{") || strings.HasPrefix(v, "@") || strings.Contains(v, "*"):
				m.opaque = true
			default:
				m.ifaces = []string{v}
			}
			i++
		case (w == "udp" || w == "sctp" || w == "dccp") && (arg == "dport" || arg == "sport"):
			return ruleMatch{verdict: vNone}
		case w == "icmp" || w == "icmpv6" || w == "ipv6-icmp":
			return ruleMatch{verdict: vNone}
		case (w == "l4proto" || w == "protocol" || w == "nexthdr") && arg != "":
			if !strings.Contains(arg, "tcp") {
				return ruleMatch{verdict: vNone}
			}
			i++
		case w == "dport" && arg != "":
			hasPort = true
			if strings.HasPrefix(arg, "@") || arg == "!=" {
				unsure = true // a named set, or a negated match
			} else {
				covers = portListCovers(arg, port)
			}
			i++
		case w == "sport":
			m.opaque = true
			i++
		case w == "saddr" || w == "daddr":
			if arg == "!=" || strings.HasPrefix(arg, "@") {
				m.opaque = true
			} else if addrs, ok := parseAddrList(arg); !ok {
				m.opaque = true
			} else if w == "saddr" {
				m.sources = addrs
			} else {
				m.dests = addrs
			}
			i++
		case w == "limit" || w == "meter" || strings.HasPrefix(w, "@"):
			m.opaque = true
		case w == "!=":
			unsure = true
		}
	}
	allow := verdict == "accept"
	switch verdict {
	case "accept", "drop", "reject":
		if unsure {
			return uncertain(allow)
		}
		if hasPort && !covers {
			return ruleMatch{verdict: vNone}
		}
		m.verdict = verdictOf(allow)
		return m
	}
	// jump, goto, queue: another chain decides.
	if hasPort && !covers && !unsure {
		return ruleMatch{verdict: vNone}
	}
	return ruleMatch{verdict: vUnknown}
}

// --- firewalld: `firewall-cmd --list-all` of a zone ---

var firewalldRichPort = regexp.MustCompile(`port="([^"]+)"`)
var firewalldRichSource = regexp.MustCompile(`source address="([^"]+)"`)
var firewalldRichDest = regexp.MustCompile(`destination address="([^"]+)"`)
var firewalldRichFamily = regexp.MustCompile(`\bfamily="(ipv4|ipv6)"`)

// firewalldZoneInfo is one zone listing.
type firewalldZoneInfo struct {
	name       string
	sources    []netip.Prefix // the zone's "sources:" (traffic from them is this zone's)
	interfaces []string
	listing    string
}

// parseFirewalldZone reads a zone listing's header and bindings.
func parseFirewalldZone(listing string) firewalldZoneInfo {
	z := firewalldZoneInfo{listing: listing}
	for i, raw := range strings.Split(listing, "\n") {
		line := strings.TrimSpace(raw)
		if i == 0 {
			z.name, _, _ = strings.Cut(line, " ")
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "sources":
			if addrs, ok := parseAddrList(value); ok {
				z.sources = addrs
			}
		case "interfaces":
			z.interfaces = strings.Fields(value)
		}
	}
	return z
}

func parseFirewalldZones(blocks []string) []firewalldZoneInfo {
	zones := make([]firewalldZoneInfo, len(blocks))
	for i, b := range blocks {
		zones[i] = parseFirewalldZone(b)
	}
	return zones
}

// firewalldZonesDecision decides for zones that must all let the controller
// in. missing names one that simply does not allow the port.
func firewalldZonesDecision(zones []firewalldZoneInfo, port int, peers agentPeers) (all agentPortDecision, missing string) {
	all.allowed = true
	for _, z := range zones {
		d := firewalldDecision(z.listing, port, peers)
		if !d.allowed && d.blockedBy == "" && d.restricted == "" && missing == "" {
			missing = z.name
		}
		all.allowed = all.allowed && d.allowed
		all.blockedBy = cmp.Or(all.blockedBy, d.blockedBy)
		all.restricted = cmp.Or(all.restricted, d.restricted)
	}
	return all, missing
}

// firewalldDecision reads a zone listing. Allowed means its ports (or an
// accepting target) admit the agent port; any rich rule that may block the
// controller refuses, since firewalld applies deny rules ahead of the zone's
// allowed ports.
func firewalldDecision(zone string, port int, peers agentPeers) agentPortDecision {
	var lines []string
	inRich := false
	for _, raw := range strings.Split(zone, "\n") {
		line := strings.TrimSpace(raw)
		low := strings.ToLower(line)
		switch {
		case strings.HasPrefix(low, "rich rules:"):
			inRich = true
			continue
		case strings.HasPrefix(low, "rule "):
			lines = append(lines, "rich: "+line)
			continue
		case strings.Contains(low, ":") && !strings.HasPrefix(low, "rule"):
			inRich = false
		}
		if !inRich {
			lines = append(lines, line)
		}
	}
	return decideAgentPort(lines, port, false, classifyFirewalldLine, peers)
}

func classifyFirewalldLine(line string, port int) ruleMatch {
	low := strings.ToLower(line)
	if rule, ok := strings.CutPrefix(low, "rich: "); ok {
		return classifyFirewalldRich(rule, port)
	}
	key, value, ok := strings.Cut(low, ":")
	if !ok {
		return ruleMatch{verdict: vNone}
	}
	switch strings.TrimSpace(key) {
	case "ports":
		for _, spec := range strings.Fields(value) {
			list, proto, _ := strings.Cut(spec, "/")
			if proto != "udp" && proto != "sctp" && proto != "dccp" && portListCovers(list, port) {
				return ruleMatch{verdict: vAccept}
			}
		}
	case "protocols":
		for _, p := range strings.Fields(value) {
			if p == "tcp" {
				return ruleMatch{verdict: vAccept}
			}
		}
	case "target":
		if strings.TrimSpace(value) == "accept" {
			return ruleMatch{verdict: vAccept}
		}
	}
	return ruleMatch{verdict: vNone}
}

func classifyFirewalldRich(rule string, port int) ruleMatch {
	accept := strings.Contains(rule, " accept")
	block := strings.Contains(rule, " reject") || strings.Contains(rule, " drop")
	if !accept && !block {
		return ruleMatch{verdict: vNone} // log, audit, mark
	}
	if strings.Contains(rule, "forward-port") || strings.Contains(rule, "source-port") {
		return ruleMatch{verdict: vNone}
	}
	if strings.Contains(rule, `protocol="udp"`) && !strings.Contains(rule, `protocol="tcp"`) {
		return ruleMatch{verdict: vNone}
	}
	if strings.Contains(rule, "service name=") {
		return uncertain(accept)
	}
	m := ruleMatch{verdict: verdictOf(accept)}
	if strings.Contains(rule, " not ") || strings.Contains(rule, "limit value") || strings.Contains(rule, "ipset=") {
		m.opaque = true
	}
	if s := firewalldRichSource.FindStringSubmatch(rule); s != nil {
		if addrs, ok := parseAddrList(s[1]); ok {
			m.sources = addrs
		} else {
			m.opaque = true
		}
	}
	if d := firewalldRichDest.FindStringSubmatch(rule); d != nil {
		if addrs, ok := parseAddrList(d[1]); ok {
			m.dests = addrs
		} else {
			m.opaque = true
		}
	}
	if f := firewalldRichFamily.FindStringSubmatch(rule); f != nil {
		m.restrictFamily(f[1] == "ipv4") // the rule applies to that family only
	}
	if p := firewalldRichPort.FindStringSubmatch(rule); p != nil {
		if !portListCovers(p[1], port) {
			return ruleMatch{verdict: vNone}
		}
	} else if accept && m.restricted() {
		// A port-less restricted allow (all ports from some source): it
		// admits the agent port for that traffic too.
		return m
	}
	return m
}

// firewalldZoneBlocks splits the concatenated `firewall-cmd --zone=Z
// --list-all` listings of the active zones: each starts with an unindented
// "<zone> (active)" line.
func firewalldZoneBlocks(text string) []string {
	var zones []string
	var cur strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			if cur.Len() > 0 {
				zones = append(zones, cur.String())
				cur.Reset()
			}
		}
		if strings.TrimSpace(line) != "" {
			cur.WriteString(line + "\n")
		}
	}
	if cur.Len() > 0 {
		zones = append(zones, cur.String())
	}
	return zones
}

// firewalldEgress reads what may filter the server's own outbound traffic
// under firewalld: the policies (`--list-all-policies`, firewalld 0.9 and
// later) whose ingress zone is HOST (or ANY, read conservatively), and
// direct rules in the OUTPUT chain. ports are the controller ports the
// reverse agent dials, when known. It returns the reason outgoing traffic may
// be blocked, or "" with known=false when fleet could not read the listing.
func firewalldEgress(policies string, havePolicies bool, direct string, haveDirect bool, ports []int) (reason string, known bool) {
	if !havePolicies || !haveDirect {
		return "", false
	}
	if !strings.Contains(policies, "unrecognized arguments") { // firewalld before 0.9 has no policies
		for _, block := range firewalldZoneBlocks(policies) {
			lines := strings.Split(strings.TrimSpace(block), "\n")
			name, _, _ := strings.Cut(strings.TrimSpace(lines[0]), " ")
			fromHost, target := false, ""
			var rich []string
			for _, raw := range lines[1:] {
				line := strings.TrimSpace(raw)
				key, value, _ := strings.Cut(line, ":")
				switch {
				case key == "ingress-zones":
					for _, z := range strings.Fields(value) {
						fromHost = fromHost || z == "HOST" || z == "ANY"
					}
				case key == "target":
					target = strings.ToUpper(strings.TrimSpace(value))
				case strings.HasPrefix(line, "rule "):
					rich = append(rich, line)
				}
			}
			if target == "" {
				return "", false // not a policy listing (an error, say)
			}
			if !fromHost {
				continue
			}
			if target == "DROP" || target == "REJECT" {
				return fmt.Sprintf("firewalld policy %q drops or rejects the server's outbound traffic (target %s)", name, target), true
			}
			for _, rule := range rich {
				low := strings.ToLower(rule)
				if !strings.Contains(low, " reject") && !strings.Contains(low, " drop") {
					continue
				}
				if p := firewalldRichPort.FindStringSubmatch(low); p != nil && len(ports) > 0 {
					covered := false
					for _, port := range ports {
						covered = covered || portListCovers(p[1], port)
					}
					if !covered {
						continue
					}
				}
				return fmt.Sprintf("firewalld policy %q has a rule that may block the server's outbound traffic (%q)", name, rule), true
			}
		}
	}
	for _, raw := range strings.Split(direct, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 4 || (f[0] != "ipv4" && f[0] != "ipv6" && f[0] != "eb") {
			return "", false // not a direct rule listing
		}
		if f[2] == "OUTPUT" && (strings.Contains(line, "-j DROP") || strings.Contains(line, "-j REJECT")) {
			return fmt.Sprintf("a firewalld direct rule may block the server's outbound traffic (%q)", line), true
		}
	}
	return "", true
}

// zonesForPeers picks the active zones that carry the controller's
// connections: a zone whose sources include the connection's address,
// otherwise the zone bound to its interface, otherwise the default zone.
// With no connection information, or one fleet cannot place, every active
// zone counts.
func zonesForPeers(zones []firewalldZoneInfo, defaultZone string, peers agentPeers) []firewalldZoneInfo {
	if !peers.known || len(peers.conns) == 0 {
		return zones
	}
	picked := map[string]bool{}
	for _, c := range peers.conns {
		name := ""
		for _, z := range zones {
			if len(z.sources) > 0 && prefixesContain(z.sources, c.remote) {
				name = z.name
				break
			}
		}
		if name == "" && c.iface != "" {
			for _, z := range zones {
				for _, i := range z.interfaces {
					if i == c.iface {
						name = z.name
					}
				}
			}
		}
		if name == "" {
			if c.iface == "" {
				return zones // cannot place it
			}
			name = defaultZone
		}
		picked[name] = true
	}
	var out []firewalldZoneInfo
	for _, z := range zones {
		if picked[z.name] {
			out = append(out, z)
		}
	}
	if len(out) == 0 {
		return zones
	}
	return out
}

// --- the controller's connections, as the server sees them ---

// agentProcessName is the agent's process name, as `ss -p` and `netstat -p`
// show it.
const agentProcessName = "fleet-agent"

// agentPeersCommand lists, without changing anything, the established TCP
// connections and the server's addresses (for parseAgentPeers), the agent's
// own sockets, and the route to each peer of the agent's established
// connections.
//
// The probe runs in a /bin/sh the agent starts itself, so $PPID is the
// agent: its sockets show which port it really listens on (which differs
// from the record's port behind port forwarding) and, for a reverse agent,
// where it dials the controller.
const agentPeersCommand = "echo '" + guardMarker + "peers'; (ss -tn state established 2>/dev/null || netstat -tn 2>/dev/null | grep ESTABLISHED); " +
	"echo '" + guardMarker + "addrs'; ip -o addr show 2>/dev/null; " +
	`fleet_agent_socks=$( (ss -tanp 2>/dev/null | grep -F "pid=$PPID," || netstat -tanp 2>/dev/null | grep -F " $PPID/") | grep -F ` + agentProcessName + `); ` +
	"echo '" + guardMarker + "agent'; printf '%s\\n' \"$fleet_agent_socks\"; " +
	"echo '" + guardMarker + "routes'; printf '%s\\n' \"$fleet_agent_socks\" | awk " + agentConnPairsAwk +
	` | while read -r fleet_l fleet_r; do ip -o route get "$fleet_r" from "$fleet_l" 2>/dev/null; done; true`

// agentConnPairsAwk prints "local remote" (addresses only) for each
// established connection in `ss -tanp` or `netstat -tanp` lines, at most 32.
const agentConnPairsAwk = `'/ESTAB/ { n = 0; for (i = 1; i <= NF && n < 2; i++) if ($i ~ /:[0-9]+$/) a[++n] = $i; if (n < 2) next; ` +
	`for (j = 1; j <= 2; j++) { sub(/:[0-9]+$/, "", a[j]); gsub(/\[/, "", a[j]); gsub(/\]/, "", a[j]); sub(/^::ffff:/, "", a[j]); sub(/%.*/, "", a[j]) } ` +
	`k = a[1] " " a[2]; if (!(k in seen) && c < 32) { seen[k] = 1; c++; print k } }'`

// agentSockets is what the agent's own sockets show.
type agentSockets struct {
	listen []int       // the ports it listens on
	conns  []agentConn // its established connections
	ports  []int       // conns[i]'s local and remote port: [2*i], [2*i+1]
}

// maxAgentConns bounds the different connections of an agent, by their addresses,
// that rules are compared with, and maxAgentDials the different ports it dials.
// The server says what these are. With more, nothing counts as known.
const (
	maxAgentConns = 256
	maxAgentDials = 16
)

// parseAgentSockets reads the agent section: `ss -tanp` or `netstat -tanp`
// lines of the agent's process.
func parseAgentSockets(text string) agentSockets {
	var s agentSockets
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, agentProcessName) {
			continue
		}
		f := strings.Fields(line)
		listening := slices.Contains(f, "LISTEN")
		var addrs []netip.AddrPort
		for _, tok := range f {
			if p, ok := strings.CutPrefix(tok, "*:"); ok && listening {
				if n, err := strconv.ParseUint(p, 10, 16); err == nil {
					addrs = append(addrs, netip.AddrPortFrom(netip.IPv6Unspecified(), uint16(n)))
				}
				continue
			}
			if ap, ok := parseAddrPortToken(tok); ok {
				addrs = append(addrs, ap)
			}
		}
		switch {
		case listening && len(addrs) > 0:
			if p := int(addrs[0].Port()); !slices.Contains(s.listen, p) {
				if len(s.listen) == maxAgentConns {
					return agentSockets{} // no agent does that: nothing is known
				}
				s.listen = append(s.listen, p)
			}
		case !listening && len(addrs) >= 2 && (slices.Contains(f, "ESTAB") || slices.Contains(f, "ESTABLISHED")):
			s.conns = append(s.conns, agentConn{local: addrs[0].Addr().Unmap().WithZone(""), remote: addrs[1].Addr().Unmap().WithZone("")})
			s.ports = append(s.ports, int(addrs[0].Port()), int(addrs[1].Port()))
		}
	}
	return s
}

// hostAgentPort is the port the direct agent listens on as the server sees
// it, which its firewall filters. It differs from the record's port (the one
// the controller dials) behind port forwarding. It is the record's port
// unless the agent's sockets show it does not listen there, and listens on
// exactly one other port, which carries established connections.
func hostAgentPort(recordPort int, s agentSockets) int {
	if recordPort < 1 || len(s.listen) == 0 || slices.Contains(s.listen, recordPort) {
		return recordPort
	}
	var used []int
	for _, p := range s.listen {
		for i := range s.conns {
			if s.ports[2*i] == p && !slices.Contains(used, p) {
				used = append(used, p)
			}
		}
	}
	if len(s.listen) == 1 && len(used) == 1 {
		return used[0]
	}
	return recordPort
}

// outbound returns the agent's established connections that it dialled
// (not accepted on a listening port), grouped by the remote port, as packets
// leaving the server see them: remote is their source (this server), local
// their destination (the controller), iface the interface the route to the
// controller leaves through.
func (s agentSockets) outbound(routes map[[2]netip.Addr]string) map[int]agentPeers {
	type dial struct {
		port int
		conn agentConn
	}
	out := map[int]agentPeers{}
	seen := map[dial]bool{}
	for i, c := range s.conns {
		if slices.Contains(s.listen, s.ports[2*i]) {
			continue
		}
		d := dial{s.ports[2*i+1], agentConn{local: c.remote, remote: c.local, iface: routes[[2]netip.Addr{c.local, c.remote}]}}
		if seen[d] {
			continue
		}
		if seen[d] = true; len(seen) > maxAgentConns {
			return map[int]agentPeers{}
		}
		p := out[d.port]
		p.known = true
		p.conns = append(p.conns, d.conn)
		if out[d.port] = p; len(out) > maxAgentDials {
			return map[int]agentPeers{}
		}
	}
	return out
}

// parseAgentRoutes reads `ip -o route get R from L` lines ("203.0.113.7 from
// 10.0.0.5 via 10.0.0.1 dev eth0 uid 0 \ cache"), keyed by [L, R].
func parseAgentRoutes(text string) map[[2]netip.Addr]string {
	routes := map[[2]netip.Addr]string{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 {
			switch f[0] {
			case "local", "broadcast", "unicast", "multicast", "anycast":
				f = f[1:]
			}
		}
		if len(f) == 0 {
			continue
		}
		dst, err := netip.ParseAddr(f[0])
		if err != nil {
			continue
		}
		var src netip.Addr
		dev := ""
		for i := 1; i+1 < len(f); i++ {
			switch f[i] {
			case "from":
				src, _ = netip.ParseAddr(f[i+1])
			case "dev":
				dev = f[i+1]
			}
		}
		if src.IsValid() && dev != "" {
			routes[[2]netip.Addr{src.Unmap().WithZone(""), dst.Unmap().WithZone("")}] = dev
		}
	}
	return routes
}

// parseAgentPeers reads agentPeersCommand's sections: the connections whose
// local port is the agent's, and the interface each one's packets cross
// (see agentConn.iface): known only when the route back to the peer leaves
// through the interface that owns the local address.
func parseAgentPeers(peersText, addrsText string, routes map[[2]netip.Addr]string, port int) agentPeers {
	ifaceOf := map[netip.Addr]string{}
	for _, line := range strings.Split(addrsText, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || (f[2] != "inet" && f[2] != "inet6") {
			continue
		}
		name, _, _ := strings.Cut(f[1], "@")
		addr, _, _ := strings.Cut(f[3], "/")
		if a, err := netip.ParseAddr(addr); err == nil {
			ifaceOf[a.Unmap().WithZone("")] = strings.TrimSuffix(name, ":")
		}
	}
	var peers agentPeers
	seen := map[agentConn]bool{}
	for line := range strings.SplitSeq(peersText, "\n") {
		var addrs []netip.AddrPort
		for _, tok := range strings.Fields(line) {
			if ap, ok := parseAddrPortToken(tok); ok {
				addrs = append(addrs, ap)
			}
		}
		if len(addrs) < 2 {
			continue
		}
		local, remote := addrs[0], addrs[1]
		if int(local.Port()) != port {
			continue
		}
		la, ra := local.Addr().Unmap().WithZone(""), remote.Addr().Unmap().WithZone("")
		iface := ""
		if dev, ok := routes[[2]netip.Addr{la, ra}]; ok && dev == ifaceOf[la] {
			iface = dev
		}
		conn := agentConn{local: la, remote: ra, iface: iface}
		if seen[conn] {
			continue
		}
		if seen[conn] = true; len(seen) > maxAgentConns {
			return agentPeers{}
		}
		peers.conns = append(peers.conns, conn)
	}
	// Only a listing that shows the connection fleet is checking over counts.
	peers.known = len(peers.conns) > 0
	return peers
}

// parseAddrPortToken reads "10.0.0.5:2222", "[2001:db8::1]:2222",
// "::ffff:10.0.0.5:2222" (netstat) or "10.0.0.5.2222" (BSD netstat).
func parseAddrPortToken(tok string) (netip.AddrPort, bool) {
	if ap, err := netip.ParseAddrPort(tok); err == nil {
		return ap, true
	}
	i := strings.LastIndexAny(tok, ":.")
	if i <= 0 {
		return netip.AddrPort{}, false
	}
	host, portText := strings.Trim(tok[:i], "[]"), tok[i+1:]
	p, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a, uint16(p)), true
}

// remotes lists the distinct addresses the connections come from.
func (p agentPeers) remotes() string {
	seen := map[netip.Addr]bool{}
	var out []string
	for _, c := range p.conns {
		if !seen[c.remote] {
			seen[c.remote] = true
			out = append(out, c.remote.String())
		}
	}
	return strings.Join(out, ", ")
}
