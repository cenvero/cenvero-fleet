// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/transport"
)

// Which ports a firewall lets in, for people to look at. The rules are read
// with the parsers of the lock-out gate (firewall_rules.go), but in doubt a
// rule counts for nothing here: nothing is decided by it.

// Anywhere is what Admits says of a port everybody can reach.
const Anywhere = "anywhere"

// FirewallView is what a server's firewall lets in.
type FirewallView struct {
	Backend FirewallBackend
	// Active says that it filters anything at all, and DefaultDrop that it keeps
	// out what no rule lets in.
	Active, DefaultDrop bool
	// AgentPort is the port through which fleet reaches the agent, as the
	// server sees it, or 0 when the agent connects to fleet.
	AgentPort int
	// Unreadable says why the rules could not be read.
	Unreadable string
	// Rules are the rules as the firewall writes them.
	Rules []string

	chains    []ruleChain // a connection has to get through all of them
	classify  func(line string, port int) ruleMatch
	own       []string // the rules of fleet's own chain in nftables
	bootState triState // of firewalld
}

type ruleChain struct {
	rules []string // in order
	drops bool     // what none of them decides
}

// PortRange is a port or several in a row that a rule names.
type PortRange struct {
	First, Last int
	Proto       FirewallProtocol
}

// ReadFirewall reads what a server's firewall lets in. Without one that fleet
// knows the backend is FirewallBackendUnknown.
func (a *App) ReadFirewall(ctx context.Context, serverName string) (FirewallView, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return FirewallView{}, err
	}
	engine := &FirewallEngine{AgentPort: server.Port, Server: server.Name, Mode: server.Mode, Exec: a.firewallExec(ctx, server.Name)}
	return engine.view()
}

func (e *FirewallEngine) view() (FirewallView, error) {
	backend, err := e.DetectBackend()
	v := FirewallView{Backend: backend}
	if e.Mode != transport.ModeReverse {
		v.AgentPort = e.AgentPort
	}
	if err != nil || backend == FirewallBackendUnknown {
		return v, err
	}
	dump, err := e.dumpRuleset(backend)
	if err != nil {
		return v, err
	}
	st := parseGuardState(backend, dump, nil, e.AgentPort)
	v.Unreadable, v.bootState = st.readErr, st.firewalldBootEnabled
	if e.Mode != transport.ModeReverse {
		v.AgentPort = st.agentPort
	}
	rules, _, _ := strings.Cut(dump, guardMarker+"peers")
	if backend == FirewallBackendIptables {
		rules, _, _ = strings.Cut(rules, guardMarker+"ip6tables")
	}
	v.Active, v.DefaultDrop = backendState(backend, rules)
	switch backend {
	case FirewallBackendUFW:
		sections := guardSections(rules)
		for line := range strings.Lines(sections["added"]) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "ufw ") {
				v.Rules = append(v.Rules, line)
			}
		}
		inForce := ufwStatusRules(sections[""])
		if !v.Active {
			inForce = v.Rules // which will be once it is switched on
		}
		v.classify, v.chains = classifyUFWRule, []ruleChain{{rules: inForce, drops: v.DefaultDrop}}
	case FirewallBackendFirewalld:
		v.classify = classifyFirewalldLine
		if !v.Active {
			v.Rules = firewalldZoneRules(guardSections(rules)["permanent"])
			v.chains = []ruleChain{{rules: v.Rules}}
			break
		}
		listing, err := e.run(openRulesCommand(backend))
		if err == nil && len(listing) > maxFirewallRules {
			err = ErrTooManyRules
		}
		if err != nil {
			return v, err
		}
		v.Rules = firewalldRules(listing)
		v.chains = []ruleChain{{rules: v.Rules, drops: v.DefaultDrop}}
	case FirewallBackendNftables:
		v.classify = classifyNftRule
		if table, ok := nftBlock(rules, "table inet fleet {"); ok {
			chain, _ := nftBlock(table, "chain input {")
			v.own = strings.Split(chain, "\n")
		}
		for _, c := range nftInputChains(rules) {
			v.chains = append(v.chains, ruleChain{rules: c.lines, drops: c.drop})
			v.Rules = append(v.Rules, c.lines...)
		}
	case FirewallBackendIptables:
		policy, input := iptablesInput(rules)
		v.Rules = input
		v.classify, v.chains = classifyIptablesRule, []ruleChain{{rules: input, drops: policy != "ACCEPT"}}
	}
	return v, nil
}

var (
	ufwColumns = regexp.MustCompile(`\s{2,}`)
	ufwOnIface = regexp.MustCompile(`^(.*?)\s*\bon (\S+)$`)
)

// ufwStatusRules turns the table of `ufw status verbose` into lines of the kind
// `ufw show added` prints. The table is what counts: it has the ports of
// application profiles, which the other names only ("OpenSSH").
func ufwStatusRules(status string) []string {
	var out []string
	for line := range strings.Lines(status) {
		columns := ufwColumns.Split(strings.TrimSpace(line), -1)
		if len(columns) < 3 || strings.Contains(columns[0], "(v6)") {
			continue
		}
		action := strings.Fields(strings.ToLower(columns[1]))
		if len(action) == 0 || len(action) > 1 && action[1] != "in" {
			continue // OUT and FWD
		}
		word := action[0]
		switch word {
		case "limit":
			word = "allow" // it lets in who does not ask too often
		case "allow", "deny", "reject":
		default:
			continue
		}
		to, from, rule := columns[0], columns[2], "ufw "+word
		if m := ufwOnIface.FindStringSubmatch(to); m != nil {
			to, rule = m[1], rule+" in on "+m[2]
		}
		to, _, _ = strings.Cut(to, " (") // the name of the profile
		dest, port := "any", to
		if i := strings.LastIndex(to, " "); i >= 0 {
			dest, port = to[:i], to[i+1:]
		}
		if !ufwPortList.MatchString(strings.SplitN(port, "/", 2)[0]) {
			dest, port = port, "" // an address, or "Anywhere"
		}
		if strings.EqualFold(from, Anywhere) {
			from = "any"
		}
		if strings.EqualFold(dest, Anywhere) {
			dest = "any"
		}
		rule += " from " + from + " to " + dest
		if number, proto, _ := strings.Cut(port, "/"); number != "" {
			if rule += " port " + number; proto != "" {
				rule += " proto " + proto
			}
		}
		out = append(out, rule)
	}
	return out
}

// firewalldRules turns what openRulesCommand lists into lines as they are in the
// listing of a zone. Rules that keep something out come first, as firewalld
// applies them.
func firewalldRules(listing string) []string {
	var deny, allow []string
	for line := range strings.Lines(listing) {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "rule "):
			if classifyFirewalldRich(strings.ToLower(line), 0).verdict == vBlock || strings.HasSuffix(line, " drop") || strings.HasSuffix(line, " reject") {
				deny = append(deny, "rich: "+line)
			} else {
				allow = append(allow, "rich: "+line)
			}
		case strings.HasPrefix(line, "service "):
			_, ports, _ := strings.Cut(line, ": ")
			allow = append(allow, "ports: "+ports)
		default:
			allow = append(allow, "ports: "+line)
		}
	}
	return append(deny, allow...)
}

// zoneServices are the ports of the services a new zone of firewalld has. Those
// of any other are known only while it runs.
var zoneServices = map[string]string{"ssh": "22/tcp", "http": "80/tcp", "https": "443/tcp 443/udp", "cockpit": "9090/tcp", "dhcpv6-client": "546/udp", "mdns": "5353/udp"}

// firewalldZoneRules is firewalldRules for the listing of a zone.
func firewalldZoneRules(zone string) []string {
	var listing []string
	for line := range strings.Lines(zone) {
		line = strings.TrimSpace(line)
		if services, ok := strings.CutPrefix(line, "services: "); ok {
			for _, name := range strings.Fields(services) {
				listing = append(listing, "service "+name+": "+zoneServices[name])
			}
		} else if ports, ok := strings.CutPrefix(line, "ports: "); ok {
			listing = append(listing, ports)
		} else if strings.HasPrefix(line, "rule ") {
			listing = append(listing, line)
		}
	}
	return firewalldRules(strings.Join(listing, "\n"))
}

// SwitchedOn is the view as it will be once EnableSafe has switched the firewall
// on: then it keeps out what no rule lets in.
func (v FirewallView) SwitchedOn() FirewallView {
	v.chains = slices.Clone(v.chains)
	if v.Backend == FirewallBackendNftables {
		// That chain is one more to get through; what it has now is among the
		// others.
		v.chains = append(v.chains, ruleChain{rules: v.own, drops: true})
	} else {
		for i := range v.chains {
			v.chains[i].drops = true
		}
	}
	v.Active, v.DefaultDrop = true, true
	return v
}

// otherProtocol makes a rule for UDP one for TCP and the other way round, as
// the parsers only care about TCP.
var otherProtocol = strings.NewReplacer("tcp", "udp", "udp", "tcp")

// Admits says whether the firewall lets connections to a port in, and from
// where: Anywhere, or the addresses.
func (v FirewallView) Admits(spec PortSpec) (from string, open bool) {
	if !v.Active {
		return Anywhere, true
	}
	from = Anywhere
	for _, chain := range v.chains {
		some, ok := chain.admits(spec, v.classify)
		if !ok {
			return "", false
		}
		if some != Anywhere {
			from = some
		}
	}
	return from, true
}

func (c ruleChain) admits(spec PortSpec, classify func(string, int) ruleMatch) (from string, open bool) {
	var some []string
	seen := map[string]bool{}
	drops := c.drops
decide:
	for _, line := range c.rules {
		if spec.Proto == ProtoUDP {
			line = otherProtocol.Replace(line)
		}
		m := classify(strings.TrimSpace(line), spec.Port)
		switch where := m.where(); {
		case m.verdict == vAccept && where == Anywhere:
			return Anywhere, true
		case m.verdict == vAccept && !seen[where]:
			some, seen[where] = append(some, where), true
		case m.verdict == vBlock && !m.restricted():
			drops = true
			break decide
		}
	}
	if !drops {
		return Anywhere, true
	}
	return strings.Join(some, ", "), len(some) > 0
}

// where says from where traffic has to come for a rule to apply.
func (m ruleMatch) where() string {
	var parts []string
	for _, p := range m.sources {
		switch {
		case p.Bits() == 0: // all of one family
			return Anywhere
		case p.IsSingleIP():
			parts = append(parts, p.Addr().String())
		default:
			parts = append(parts, p.String())
		}
	}
	parts = append(parts, m.ifaces...)
	if len(parts) == 0 && m.opaque {
		return "some addresses"
	}
	if len(parts) == 0 {
		return Anywhere
	}
	return strings.Join(parts, ", ")
}

// namedPorts finds the ports a rule is about, in the syntax of every firewall.
var namedPorts = regexp.MustCompile(`(?:\bdports?|\bport|^ports:)[= ]+"?(\{[^}]*\}|[0-9][0-9,:/a-z -]*)`)

// maxRuleBytes bounds how much text Admits reads for all ports that somebody
// wants to know about: that takes a few seconds.
const maxRuleBytes = 64 << 20

// CanCheck reports whether Admits can be asked about so many ports. It looks
// through all rules for each, and both are what the server says.
func (v FirewallView) CanCheck(ports int) bool {
	size := 0
	for _, chain := range v.chains {
		for _, line := range chain.rules {
			size += len(line) + 16
		}
	}
	return ports <= maxRuleBytes/max(size, 1)
}

// Opened lists the ports that rules name and that are open, in the order of the
// rules. It fails with ErrTooManyRules when CanCheck does.
func (v FirewallView) Opened() ([]PortRange, error) {
	named := v.namedPorts()
	if !v.CanCheck(len(named)) {
		return nil, ErrTooManyRules
	}
	return slices.DeleteFunc(named, func(r PortRange) bool {
		_, open := v.Admits(PortSpec{Port: r.First, Proto: r.Proto})
		return !open
	}), nil
}

// namedPorts lists the ports that rules name, each once.
func (v FirewallView) namedPorts() []PortRange {
	var out []PortRange
	seen := map[PortRange]bool{}
	if !v.Active {
		return nil
	}
	for _, chain := range v.chains {
		for _, line := range chain.rules {
			for _, found := range namedPorts.FindAllStringSubmatch(line, -1) {
				for _, word := range strings.FieldsFunc(found[1], func(r rune) bool { return strings.ContainsRune("{}, ", r) }) {
					number, proto, _ := strings.Cut(word, "/")
					first, last, ranged := strings.Cut(strings.Replace(number, ":", "-", 1), "-")
					r := PortRange{Proto: ProtoTCP}
					if proto == "udp" || proto == "" && strings.Contains(line, "udp") && !strings.Contains(line, "tcp") {
						r.Proto = ProtoUDP
					}
					var err error
					if r.First, err = strconv.Atoi(first); err != nil {
						break // the words after the ports
					}
					if r.Last = r.First; ranged {
						if r.Last, err = strconv.Atoi(last); err != nil {
							break
						}
					}
					if !seen[r] {
						out, seen[r] = append(out, r), true
					}
				}
			}
		}
	}
	return out
}

// ---- taking a change back ----

// ufwPlain is a line of `ufw show added` that can be given to a shell as it is.
var ufwPlain = regexp.MustCompile(`^ufw (allow|deny|limit|reject)( [A-Za-z0-9.:/_-]+)+$`)

// ufwRestore is the command that brings back the rules for one port as they were
// listed. What is there still is left as it is.
func ufwRestore(rules []string, port int) []string {
	number := strconv.Itoa(port)
	var out []string
	for _, line := range rules {
		line = strings.TrimSpace(ufwComment.ReplaceAllString(line, ""))
		words := strings.Fields(line)
		if !ufwPlain.MatchString(line) || slices.Contains(words, "out") {
			continue
		}
		for i, word := range words {
			if word, _, _ = strings.Cut(word, "/"); word == number && (i == 2 || words[i-1] == "port") {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

func ufwUndo(first string, restore []string) string {
	steps := restore
	if first != "" {
		steps = append([]string{first}, restore...)
	}
	if len(steps) == 0 {
		return "true"
	}
	return strings.Join(steps, "; ")
}

// readable fails when nobody knows what a change would have to be taken back to.
func (v FirewallView) readable() error {
	if v.Unreadable != "" {
		return fmt.Errorf("fleet could not read the firewall, so it could not take the change back: %s", v.Unreadable)
	}
	return nil
}

// undoPort returns the command that takes the opening or closing of a port
// back, or "" when the port is so already.
func (v FirewallView) undoPort(spec PortSpec, open bool) (string, error) {
	if err := v.readable(); err != nil {
		return "", err
	}
	from, admitted := v.Admits(spec)
	if v.Active && open && admitted && from == Anywhere {
		return "", nil
	}
	if v.Active && !open && !admitted {
		return "", nil
	}
	if v.Backend == FirewallBackendUFW {
		restore := ufwRestore(v.Rules, spec.Port)
		if !open {
			return ufwUndo("", restore), nil
		}
		rule := "ufw allow " + spec.String()
		if slices.Contains(restore, rule) || slices.Contains(restore, "ufw allow "+strconv.Itoa(spec.Port)) {
			return "", nil // on the list of a firewall that is switched off
		}
		return ufwUndo("ufw --force delete allow "+spec.String(), restore), nil
	}
	if open {
		return closePortCommand(v.Backend, spec)
	}
	return allowPortCommand(v.Backend, spec)
}

// ufwListed is a rule of `fleet firewall add` as `ufw show added` lists it.
func ufwListed(rule string) string {
	words := strings.Fields(strings.ToLower(rule))
	if n := len(words); n > 2 && words[n-2] == "port" {
		if port, proto, ok := strings.Cut(words[n-1], "/"); ok {
			words = append(words[:n-1], port, "proto", proto)
		}
	}
	return "ufw " + strings.Join(words, " ")
}

// undoRule returns the command that takes a new rule back, or "" when it is
// there already.
func (v FirewallView) undoRule(rule string) (string, error) {
	if err := v.readable(); err != nil {
		return "", err
	}
	listed := ufwListed(rule)
	if !ufwPlain.MatchString(listed) {
		return "", fmt.Errorf("fleet cannot tell how to take the rule %q back", rule)
	}
	for _, line := range v.Rules {
		if strings.TrimSpace(ufwComment.ReplaceAllString(line, "")) == listed {
			return "", nil
		}
	}
	// ufw replaces a rule that only decides otherwise about the same.
	var restore []string
	for _, word := range strings.Fields(listed) {
		word, _, _ = strings.Cut(word, "/")
		if port, err := strconv.Atoi(word); err == nil {
			restore = append(restore, ufwRestore(v.Rules, port)...)
		}
	}
	return ufwUndo("ufw --force delete "+strings.TrimPrefix(listed, "ufw "), restore), nil
}
