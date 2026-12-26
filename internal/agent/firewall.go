// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/pkg/proto"
)

// validUFWRule matches the safe subset of ufw rule syntax fleet supports:
//
//	allow|deny|limit|reject  PORT[/tcp|/udp]
//	allow|deny|limit|reject  from IP to any port PORT[/tcp|/udp| proto tcp| proto udp]
//
// This prevents passing subcommands like "disable", "reset", "delete allow ssh"
// or any shell-special characters via the firewall.add_rule RPC action.
var validUFWRule = regexp.MustCompile(
	`^(?i)(allow|deny|limit|reject)\s+` +
		`(` +
		`\d{1,5}(/tcp|/udp)?` + // allow 80 / allow 443/tcp
		`|from\s+[\d./a-fA-F:]+\s+to\s+any(\s+port\s+\d{1,5}(/tcp|/udp|\s+proto\s+(tcp|udp))?)` + // allow from IP to any port 22
		`)$`,
)

type FirewallManager interface {
	Status(context.Context) (proto.FirewallInfo, error)
	Enable(context.Context, bool) (proto.FirewallInfo, error)
	AddRule(context.Context, string) (proto.FirewallInfo, error)
	ListOpenPorts(context.Context) ([]int, error)
	SetPort(context.Context, int, bool) (proto.FirewallInfo, error)
}

type unsupportedFirewallManager struct {
	OS string
}

func (m unsupportedFirewallManager) Status(context.Context) (proto.FirewallInfo, error) {
	return proto.FirewallInfo{}, &RPCError{
		Code:    "unsupported_capability",
		Message: fmt.Sprintf("firewall management is not implemented for %s agents yet", m.OS),
	}
}

func (m unsupportedFirewallManager) Enable(context.Context, bool) (proto.FirewallInfo, error) {
	return proto.FirewallInfo{}, &RPCError{
		Code:    "unsupported_capability",
		Message: fmt.Sprintf("firewall management is not implemented for %s agents yet", m.OS),
	}
}

func (m unsupportedFirewallManager) AddRule(context.Context, string) (proto.FirewallInfo, error) {
	return proto.FirewallInfo{}, &RPCError{
		Code:    "unsupported_capability",
		Message: fmt.Sprintf("firewall management is not implemented for %s agents yet", m.OS),
	}
}

func (m unsupportedFirewallManager) ListOpenPorts(context.Context) ([]int, error) {
	return nil, &RPCError{
		Code:    "unsupported_capability",
		Message: fmt.Sprintf("port management is not implemented for %s agents yet", m.OS),
	}
}

func (m unsupportedFirewallManager) SetPort(context.Context, int, bool) (proto.FirewallInfo, error) {
	return proto.FirewallInfo{}, &RPCError{
		Code:    "unsupported_capability",
		Message: fmt.Sprintf("port management is not implemented for %s agents yet", m.OS),
	}
}

type ufwFirewallManager struct {
	Runner commandRunner
}

func defaultFirewallManager() FirewallManager {
	if runtime.GOOS == "linux" {
		return ufwFirewallManager{Runner: ufwExecRunner{}}
	}
	return unsupportedFirewallManager{OS: runtime.GOOS}
}

// ufwExecRunner runs ufw, and nothing else, in the C locale. The parsers below
// read ufw's English words ("Status: active", "ALLOW IN", the To/Action/From
// header), and ufw translates them for the locale it inherits from the agent.
type ufwExecRunner struct{}

func (ufwExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name != "ufw" {
		return nil, fmt.Errorf("refusing unapproved firewall command %q", name)
	}
	cmd := exec.CommandContext(ctx, "ufw", args...) // #nosec G204 -- fixed binary; arguments are validated rule words or fleet's own
	cmd.Env = cLocaleEnv(os.Environ())
	return cmd.CombinedOutput()
}

// cLocaleEnv is env with LC_ALL and LANGUAGE set to C. ufw is Python, whose
// gettext reads LANGUAGE before LC_ALL, so both are set.
func cLocaleEnv(env []string) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if key == "LC_ALL" || key == "LANGUAGE" {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "LC_ALL=C", "LANGUAGE=C")
}

func (m ufwFirewallManager) Status(ctx context.Context) (proto.FirewallInfo, error) {
	output, err := m.Runner.Run(ctx, "ufw", "status")
	if err != nil {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "firewall_status_failed",
			Message: nonEmptyCommandMessage(output, err),
		}
	}
	info, parseErr := parseUFWStatus(string(output))
	if parseErr != nil {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "firewall_status_failed",
			Message: parseErr.Error(),
		}
	}
	return info, nil
}

// statusAfterChange is Status once ufw has made a change. A failure of this
// read alone keeps the code firewall_status_failed, by which the controller
// knows that the change itself was made.
func (m ufwFirewallManager) statusAfterChange(ctx context.Context) (proto.FirewallInfo, error) {
	info, err := m.Status(ctx)
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return info, &RPCError{Code: rpcErr.Code, Message: "ufw made the change, but its status could not be read afterwards: " + rpcErr.Message}
	}
	return info, err
}

func (m ufwFirewallManager) Enable(ctx context.Context, enabled bool) (proto.FirewallInfo, error) {
	args := []string{"disable"}
	code := "firewall_disable_failed"
	if enabled {
		args = []string{"--force", "enable"}
		code = "firewall_enable_failed"
	}
	output, err := m.Runner.Run(ctx, "ufw", args...)
	if err != nil {
		return proto.FirewallInfo{}, &RPCError{
			Code:    code,
			Message: nonEmptyCommandMessage(output, err),
		}
	}
	return m.statusAfterChange(ctx)
}

func (m ufwFirewallManager) AddRule(ctx context.Context, rule string) (proto.FirewallInfo, error) {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "invalid_rule",
			Message: "firewall rule must not be empty",
		}
	}
	// Validate against the allowed rule syntax before passing anything to ufw.
	// This prevents "ufw disable", "ufw reset", "ufw delete allow ssh", etc.
	if !validUFWRule.MatchString(rule) {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "invalid_rule",
			Message: fmt.Sprintf("firewall rule %q does not match the supported format (e.g. \"allow 80\", \"allow 443/tcp\")", rule),
		}
	}
	output, err := m.Runner.Run(ctx, "ufw", ufwRuleArgs(rule)...)
	if err != nil {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "firewall_rule_failed",
			Message: nonEmptyCommandMessage(output, err),
		}
	}
	return m.statusAfterChange(ctx)
}

// ufwRuleArgs are the words of a rule as ufw takes them. After "port" it wants a
// number alone: it knows "22/tcp" only in the short form ("allow 22/tcp"), and
// answers "Bad port '22/tcp'" to "from ... to any port 22/tcp".
func ufwRuleArgs(rule string) []string {
	args := strings.Fields(strings.ToLower(rule))
	if n := len(args); n > 2 && args[n-2] == "port" {
		if port, proto, ok := strings.Cut(args[n-1], "/"); ok {
			args = append(args[:n-1], port, "proto", proto)
		}
	}
	return args
}

func (m ufwFirewallManager) ListOpenPorts(ctx context.Context) ([]int, error) {
	info, err := m.Status(ctx)
	if err != nil {
		return nil, err
	}
	return append([]int(nil), info.OpenPorts...), nil
}

func (m ufwFirewallManager) SetPort(ctx context.Context, port int, open bool) (proto.FirewallInfo, error) {
	if port < 1 || port > 65535 {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "invalid_port",
			Message: fmt.Sprintf("port %d is outside the valid range", port),
		}
	}
	if !open {
		return m.closePort(ctx, port)
	}
	output, err := m.Runner.Run(ctx, "ufw", "allow", strconv.Itoa(port))
	if err != nil {
		return proto.FirewallInfo{}, &RPCError{
			Code:    "port_open_failed",
			Message: nonEmptyCommandMessage(output, err),
		}
	}
	return m.statusAfterChange(ctx)
}

// maxUFWCloseDeletes bounds the deletes one port close runs.
const maxUFWCloseDeletes = 256

// closePort deletes every ufw rule that opens exactly port, in any form
// ("N", "N/tcp", "N/udp", limit, from one source, to one address, on one
// interface, IPv6), then checks that no rule still opens it. A delete of
// `allow N` alone would leave `allow N/tcp` in place, and ufw reports such a
// miss with exit status 0.
//
// While ufw is active its numbered listing names each rule exactly. ufw
// renumbers after each delete, so the listing is read again before every
// delete and the highest-numbered match goes first. While ufw is inactive
// that listing is empty, so the rules come from `ufw show added` and are
// deleted by their own words.
//
// A rule for a list or range that includes port is not deleted, since that
// would close its other ports too; the check then fails and names it.
func (m ufwFirewallManager) closePort(ctx context.Context, port int) (proto.FirewallInfo, error) {
	fail := func(format string, args ...any) (proto.FirewallInfo, error) {
		return proto.FirewallInfo{}, &RPCError{Code: "port_close_failed", Message: fmt.Sprintf(format, args...)}
	}
	run := func(args ...string) (string, error) {
		output, err := m.Runner.Run(ctx, "ufw", args...)
		if err != nil {
			return "", fmt.Errorf("ufw %s: %s", strings.Join(args, " "), nonEmptyCommandMessage(output, err))
		}
		return string(output), nil
	}
	active := false
	for deletes := 0; ; deletes++ {
		listing, err := run("status", "numbered")
		if err != nil {
			return fail("%v", err)
		}
		info, rules, err := parseUFWListing(listing)
		if err != nil {
			return fail("%v", err)
		}
		active = info.Enabled
		if !active {
			break
		}
		num := 0
		for _, r := range rules {
			if r.num > num && r.opensOnly(port) {
				num = r.num
			}
		}
		if num == 0 {
			break
		}
		if deletes >= maxUFWCloseDeletes {
			return fail("port %d: gave up after deleting %d ufw rules", port, deletes)
		}
		if _, err := run("--force", "delete", strconv.Itoa(num)); err != nil {
			return fail("%v", err)
		}
	}

	if active {
		info, err := m.statusAfterChange(ctx)
		if err != nil {
			return proto.FirewallInfo{}, err
		}
		// Ranges of any size count here, not only those OpenPorts expands.
		var left []string
		for _, line := range info.Rules {
			if r, ok := parseUFWStatusRule(line); ok && r.opens(port) {
				left = append(left, line)
			}
		}
		if len(left) > 0 {
			return fail("port %d is still open: ufw rules for a list or range of ports that includes it were left in place: %s",
				port, strings.Join(left, "; "))
		}
		return info, nil
	}

	// Inactive: nothing is enforced now, but the rules `ufw show added` lists
	// are what enabling ufw would apply.
	added, err := run("show", "added")
	if err != nil {
		return fail("%v", err)
	}
	for _, line := range strings.Split(added, "\n") {
		words, ok := ufwAddedRuleWords(line)
		if !ok || !ufwAddedRuleOpensOnly(words, port) {
			continue
		}
		if _, err := run(append([]string{"--force", "delete"}, words...)...); err != nil {
			return fail("%v", err)
		}
	}
	if added, err = run("show", "added"); err != nil {
		return fail("%v", err)
	}
	var left []string
	for _, line := range strings.Split(added, "\n") {
		if words, ok := ufwAddedRuleWords(line); ok && ufwAddedRuleOpens(words, port) {
			left = append(left, strings.TrimSpace(line))
		}
	}
	if len(left) > 0 {
		return fail("ufw is inactive, and these rules would still open port %d once it is enabled: %s", port, strings.Join(left, "; "))
	}
	return m.statusAfterChange(ctx)
}

func parseUFWStatus(output string) (proto.FirewallInfo, error) {
	info, _, err := parseUFWListing(output)
	return info, err
}

// parseUFWListing reads `ufw status`, `ufw status verbose` or `ufw status
// numbered` (in the C locale). OpenPorts are the ports an ALLOW or LIMIT rule
// admits inbound: a DENY, REJECT, outbound or forwarding rule opens nothing.
func parseUFWListing(output string) (proto.FirewallInfo, []ufwStatusRule, error) {
	info := proto.FirewallInfo{}
	var rules []ufwStatusRule
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	statusFound := false

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Status:") {
			statusFound = true
			status := strings.TrimSpace(strings.TrimPrefix(line, "Status:"))
			info.Enabled = strings.EqualFold(status, "active")
			continue
		}
		if !statusFound || isUFWHeaderLine(line) || strings.HasPrefix(line, "--") {
			continue
		}
		r, ok := parseUFWStatusRule(line)
		if !ok {
			// "Default: ...", "Logging: ...", "New profiles: ..." in the
			// verbose listing.
			if strings.Contains(line, ": ") {
				continue
			}
			info.Rules = append(info.Rules, line)
			continue
		}
		info.Rules = append(info.Rules, line)
		rules = append(rules, r)
		if !r.admitsInbound() {
			continue
		}
		for _, port := range ufwSpecPorts(r.portSpec()) {
			if !slices.Contains(info.OpenPorts, port) {
				info.OpenPorts = append(info.OpenPorts, port)
			}
		}
	}

	if !statusFound {
		return proto.FirewallInfo{}, nil, fmt.Errorf("could not parse ufw status output")
	}
	slices.Sort(info.OpenPorts)
	return info, rules, nil
}

func isUFWHeaderLine(line string) bool {
	fields := strings.Fields(line)
	return len(fields) >= 3 && strings.EqualFold(fields[0], "to") && strings.EqualFold(fields[1], "action") && strings.EqualFold(fields[2], "from")
}

// ufwStatusRule is one rule line of a ufw status listing, such as
// "[ 3] 10.0.0.5 443/tcp on eth0   ALLOW IN    203.0.113.0/24".
type ufwStatusRule struct {
	num    int      // the "[ N]" of a numbered listing, or 0
	to     []string // the To column, without "on IFACE" and "(v6)"-style notes
	action string   // ALLOW, DENY, REJECT or LIMIT
	dir    string   // IN, OUT or FWD; "" where the listing leaves IN out
}

func parseUFWStatusRule(line string) (ufwStatusRule, bool) {
	var r ufwStatusRule
	if rest, ok := strings.CutPrefix(line, "["); ok {
		n, after, ok := strings.Cut(rest, "]")
		num, err := strconv.Atoi(strings.TrimSpace(n))
		if !ok || err != nil {
			return r, false
		}
		r.num, line = num, after
	}
	f := strings.Fields(line)
	for i, w := range f {
		switch w {
		case "ALLOW", "DENY", "REJECT", "LIMIT":
		default:
			continue
		}
		if i == 0 {
			return r, false
		}
		r.action = w
		if i+1 < len(f) {
			switch f[i+1] {
			case "IN", "OUT", "FWD":
				r.dir = f[i+1]
			}
		}
		for j := 0; j < i; j++ {
			switch {
			case f[j] == "on" && j+1 < i:
				j++ // the interface
			case strings.HasPrefix(f[j], "("):
				// "(v6)", "(log)", "(log-all)"
			default:
				r.to = append(r.to, f[j])
			}
		}
		return r, len(r.to) > 0
	}
	return r, false
}

// admitsInbound reports whether the rule lets new inbound traffic in.
func (r ufwStatusRule) admitsInbound() bool {
	return (r.action == "ALLOW" || r.action == "LIMIT") && (r.dir == "" || r.dir == "IN")
}

// portSpec is the rule's destination port spec ("443", "443/tcp",
// "80,443/tcp", "6000:6007/tcp"), or "" when it names none: all ports, an
// address alone, or an application profile such as "Nginx Full".
func (r ufwStatusRule) portSpec() string {
	if len(r.to) == 0 {
		return ""
	}
	last := r.to[len(r.to)-1]
	if !ufwPortSpec.MatchString(last) {
		return ""
	}
	if len(r.to) == 2 && !strings.ContainsAny(r.to[0], ".:") && r.to[0] != "Anywhere" {
		return "" // a two-word application profile
	}
	if len(r.to) > 2 {
		return ""
	}
	return last
}

// opens reports whether the rule admits port inbound, alone or in a list or
// range of any size. Rules that name no port (all ports from a source, an
// application profile) are not counted.
func (r ufwStatusRule) opens(port int) bool {
	return r.admitsInbound() && ufwSpecCovers(r.portSpec(), port)
}

// opensOnly reports whether the rule admits port inbound and no other port.
func (r ufwStatusRule) opensOnly(port int) bool {
	return r.admitsInbound() && ufwSingleSpecPort(r.portSpec()) == port
}

// ufwPortSpec matches a ufw port spec. A spec with a list or range always
// names its protocol in ufw, which keeps an all-digit IPv6 address out.
var ufwPortSpec = regexp.MustCompile(`^([0-9]{1,5}(/[a-z]+)?|[0-9]{1,5}([:,][0-9]{1,5})+/[a-z]+)$`)

// maxUFWRangePorts bounds how many ports one range contributes to OpenPorts;
// a larger range stays listed in Rules only.
const maxUFWRangePorts = 1024

// ufwSpecPorts lists the ports a port spec covers.
func ufwSpecPorts(spec string) []int {
	if spec == "" {
		return nil
	}
	list, _, _ := strings.Cut(spec, "/")
	var ports []int
	for _, part := range strings.Split(list, ",") {
		lo, hi, isRange := strings.Cut(part, ":")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 1 || a > 65535 {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a || b > 65535 || b-a >= maxUFWRangePorts {
				continue
			}
		}
		for p := a; p <= b; p++ {
			ports = append(ports, p)
		}
	}
	return ports
}

// ufwSpecCovers reports whether a port spec covers port, in a range of any
// size.
func ufwSpecCovers(spec string, port int) bool {
	if spec == "" {
		return false
	}
	list, _, _ := strings.Cut(spec, "/")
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

// ufwSingleSpecPort is the port of a spec naming exactly one ("443",
// "443/tcp"), or 0.
func ufwSingleSpecPort(spec string) int {
	list, _, _ := strings.Cut(spec, "/")
	port, err := strconv.Atoi(list)
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

// ufwAddedRuleWords returns the words of one `ufw show added` line after
// "ufw", without a trailing comment clause, or false for any other line.
func ufwAddedRuleWords(line string) ([]string, bool) {
	line = strings.TrimSpace(line)
	if i := strings.Index(line, " comment "); i >= 0 {
		line = line[:i]
	}
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "ufw" {
		return nil, false
	}
	return f[1:], true
}

// ufwAddedPortSpec returns the destination port spec of a `ufw show added`
// rule that admits new inbound traffic (allow or limit), or "" for any other
// rule and for one that names no destination port.
func ufwAddedPortSpec(words []string) string {
	if len(words) == 0 || (words[0] != "allow" && words[0] != "limit") {
		return ""
	}
	f := words[1:]
	if len(f) > 0 && (f[0] == "in" || f[0] == "out") {
		if f[0] == "out" {
			return ""
		}
		f = f[1:]
	}
	if len(f) > 1 && f[0] == "on" {
		f = f[2:]
	}
	for len(f) > 0 && (f[0] == "log" || f[0] == "log-all") {
		f = f[1:]
	}
	if len(f) == 1 && f[0] != "proto" && f[0] != "from" && f[0] != "to" {
		if ufwPortSpec.MatchString(f[0]) {
			return f[0]
		}
		return ""
	}
	// Full form: the port after "to ADDRESS".
	for i := 0; i+3 < len(f); i++ {
		if f[i] == "to" && f[i+2] == "port" {
			return f[i+3]
		}
	}
	return ""
}

// ufwAddedRuleOpens reports whether a `ufw show added` rule admits port
// inbound, alone or in a list or range of any size. Rules that name no port
// are not counted.
func ufwAddedRuleOpens(words []string, port int) bool {
	return ufwSpecCovers(ufwAddedPortSpec(words), port)
}

// ufwAddedRuleOpensOnly reports whether a `ufw show added` rule admits port
// inbound and no other port.
func ufwAddedRuleOpensOnly(words []string, port int) bool {
	return ufwSingleSpecPort(ufwAddedPortSpec(words)) == port
}
