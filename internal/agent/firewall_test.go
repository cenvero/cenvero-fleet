// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

func TestParseUFWStatus(t *testing.T) {
	t.Parallel()

	output := `
Status: active

To                         Action      From
--                         ------      ----
22/tcp                     ALLOW       Anywhere
80/tcp                     ALLOW       Anywhere
443/tcp (v6)               ALLOW       Anywhere (v6)
Nginx Full                 ALLOW       Anywhere
`

	info, err := parseUFWStatus(output)
	if err != nil {
		t.Fatalf("parseUFWStatus() error = %v", err)
	}
	if !info.Enabled {
		t.Fatalf("expected active firewall status")
	}
	if len(info.Rules) != 4 {
		t.Fatalf("expected 4 parsed rules, got %d", len(info.Rules))
	}
	if !slices.Equal(info.OpenPorts, []int{22, 80, 443}) {
		t.Fatalf("unexpected parsed ports %#v", info.OpenPorts)
	}
}

// FND-0169: only ALLOW and LIMIT rules for inbound traffic open a port, and
// the port comes from the port spec in the To column, not from the first word
// of the line.
func TestParseUFWStatusReadsTheActionColumn(t *testing.T) {
	t.Parallel()
	output := `Status: active

To                         Action      From
--                         ------      ----
8080                       DENY        Anywhere
8081/tcp                   REJECT      Anywhere
25/tcp                     ALLOW OUT   Anywhere
8082                       ALLOW FWD   Anywhere
10.0.0.5 80/tcp            ALLOW       Anywhere
6000:6003/tcp              ALLOW       Anywhere
3000,3001/tcp              ALLOW       Anywhere
22/tcp                     LIMIT       Anywhere
Anywhere                   ALLOW       10.9.9.9
Anywhere on eth1           ALLOW       Anywhere
443/tcp on eth0            ALLOW       Anywhere
Nginx Full                 ALLOW       Anywhere
53/udp (v6)                ALLOW       Anywhere (v6)
2001:db8::5 8443/tcp (v6)  ALLOW       Anywhere (v6)
1000:9000/tcp              ALLOW       Anywhere
`
	info, err := parseUFWStatus(output)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{22, 53, 80, 443, 3000, 3001, 6000, 6001, 6002, 6003, 8443}
	if !slices.Equal(info.OpenPorts, want) {
		t.Fatalf("OpenPorts = %v, want %v", info.OpenPorts, want)
	}
	if len(info.Rules) != 15 {
		t.Fatalf("every rule line stays listed; got %d: %q", len(info.Rules), info.Rules)
	}

	numbered := `Status: active

     To                         Action      From
     --                         ------      ----
[ 1] 443/tcp                    ALLOW IN    Anywhere
[ 2] 8080                       DENY IN     Anywhere
[10] 25                         ALLOW OUT   Anywhere
`
	info, rules, err := parseUFWListing(numbered)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.OpenPorts, []int{443}) || len(rules) != 3 || rules[2].num != 10 || rules[2].dir != "OUT" {
		t.Fatalf("numbered listing: ports %v, rules %+v", info.OpenPorts, rules)
	}
}

// fakeUFWRule is one user rule of fakeUFW: added is its `ufw show added`
// form (after "ufw"); to, action, dir and from are its status columns.
type fakeUFWRule struct {
	added            string
	to, action, from string
	dir              string // IN or OUT
	v4, v6           bool
}

// fakeUFW emulates the ufw commands the agent runs, on an in-memory rule list.
// Like ufw it lists the IPv4 rules first, numbers the listing, renumbers after
// a delete, and reports a delete by spec that matches nothing with exit
// status 0.
type fakeUFW struct {
	active bool
	rules  []fakeUFWRule
	calls  []string
}

func (f *fakeUFW) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "ufw" {
		return nil, fmt.Errorf("unexpected command %q", name)
	}
	cmd := strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	switch {
	case cmd == "status" || cmd == "status numbered":
		return []byte(f.status(cmd == "status numbered")), nil
	case cmd == "show added":
		var b strings.Builder
		b.WriteString("Added user rules (see 'ufw status' for running firewall):\n")
		for _, r := range f.rules {
			b.WriteString("ufw " + r.added + "\n")
		}
		if len(f.rules) == 0 {
			b.WriteString("(None)\n")
		}
		return []byte(b.String()), nil
	case len(args) == 3 && args[0] == "--force" && args[1] == "delete":
		n, err := strconv.Atoi(args[2])
		if err != nil {
			break
		}
		entries := f.entries()
		if n < 1 || n > len(entries) {
			return []byte("ERROR: Could not find rule '" + args[2] + "'\n"), errors.New("exit status 1")
		}
		e := entries[n-1]
		if e.v6 {
			f.rules[e.rule].v6 = false
		} else {
			f.rules[e.rule].v4 = false
		}
		f.rules = slices.DeleteFunc(f.rules, func(r fakeUFWRule) bool { return !r.v4 && !r.v6 })
		return []byte("Rule deleted\n"), nil
	}
	if spec, ok := strings.CutPrefix(cmd, "--force delete "); ok {
		before := len(f.rules)
		f.rules = slices.DeleteFunc(f.rules, func(r fakeUFWRule) bool {
			added, _, _ := strings.Cut(r.added, " comment ")
			return added == spec
		})
		if len(f.rules) == before {
			return []byte("Could not delete non-existent rule\n"), nil
		}
		return []byte("Rule deleted\n"), nil
	}
	if spec, ok := strings.CutPrefix(cmd, "allow "); ok {
		f.rules = append(f.rules, fakeUFWRule{added: cmd, to: spec, action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true})
		return []byte("Rule added\n"), nil
	}
	return []byte("fake ufw: unexpected " + cmd + "\n"), errors.New("exit status 64")
}

type fakeUFWEntry struct {
	rule int
	v6   bool
}

func (f *fakeUFW) entries() []fakeUFWEntry {
	var out []fakeUFWEntry
	for _, v6 := range []bool{false, true} {
		for i, r := range f.rules {
			if (v6 && r.v6) || (!v6 && r.v4) {
				out = append(out, fakeUFWEntry{rule: i, v6: v6})
			}
		}
	}
	return out
}

func (f *fakeUFW) status(numbered bool) string {
	if !f.active {
		return "Status: inactive\n"
	}
	var b strings.Builder
	b.WriteString("Status: active\n\nTo                         Action      From\n--                         ------      ----\n")
	for n, e := range f.entries() {
		r := f.rules[e.rule]
		to, from, action := r.to, r.from, r.action
		if numbered || r.dir == "OUT" {
			action += " " + r.dir
		}
		if e.v6 {
			to += " (v6)"
			from += " (v6)"
		}
		if numbered {
			fmt.Fprintf(&b, "[%2d] ", n+1)
		}
		fmt.Fprintf(&b, "%-26s %-11s %s\n", to, action, from)
	}
	return b.String()
}

func (f *fakeUFW) added() []string {
	var out []string
	for _, r := range f.rules {
		out = append(out, r.added)
	}
	return out
}

func portCloseFixture(active bool) *fakeUFW {
	return &fakeUFW{active: active, rules: []fakeUFWRule{
		{added: "allow 22/tcp", to: "22/tcp", action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true},
		{added: "allow 443/tcp", to: "443/tcp", action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true},
		{added: "limit 443", to: "443", action: "LIMIT", dir: "IN", from: "Anywhere", v4: true, v6: true},
		{added: "deny 443/udp", to: "443/udp", action: "DENY", dir: "IN", from: "Anywhere", v4: true, v6: true},
		{added: "allow from 10.0.0.0/8 to any port 443 proto tcp comment 'office'", to: "443/tcp", action: "ALLOW", dir: "IN", from: "10.0.0.0/8", v4: true},
		{added: "allow out 443/tcp", to: "443/tcp", action: "ALLOW", dir: "OUT", from: "Anywhere", v4: true, v6: true},
		{added: "allow 80", to: "80", action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true},
	}}
}

// FND-0170: port close deletes every rule that opens the port, whatever its
// form, and leaves deny, outbound and other-port rules alone.
func TestUFWPortCloseDeletesEveryRuleForThePort(t *testing.T) {
	t.Parallel()
	for _, active := range []bool{true, false} {
		ufw := portCloseFixture(active)
		m := ufwFirewallManager{Runner: ufw}
		info, err := m.SetPort(context.Background(), 443, false)
		if err != nil {
			t.Fatalf("active=%t: close 443: %v (calls %q)", active, err, ufw.calls)
		}
		want := []string{"allow 22/tcp", "deny 443/udp", "allow out 443/tcp", "allow 80"}
		if !slices.Equal(ufw.added(), want) {
			t.Errorf("active=%t: rules left %q, want %q (calls %q)", active, ufw.added(), want, ufw.calls)
		}
		if slices.Contains(info.OpenPorts, 443) {
			t.Errorf("active=%t: 443 still reported open: %v", active, info.OpenPorts)
		}
		for _, r := range ufw.rules {
			if !r.v4 || !r.v6 {
				t.Errorf("active=%t: a rule left half deleted: %+v", active, r)
			}
		}
	}
}

// A rule for a list of ports is left in place, and the close fails naming it,
// rather than reporting the port closed or closing the other ports.
func TestUFWPortCloseReportsARuleItCannotDelete(t *testing.T) {
	t.Parallel()
	for _, active := range []bool{true, false} {
		for _, tc := range []struct{ added, to string }{
			{"allow 80,443/tcp", "80,443/tcp"},
			// Wider than the ranges OpenPorts expands.
			{"allow 1:9000/tcp", "1:9000/tcp"},
			{"allow proto tcp from any to any port 1:9000", "1:9000/tcp"},
		} {
			ufw := &fakeUFW{active: active, rules: []fakeUFWRule{
				{added: "allow 443/tcp", to: "443/tcp", action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true},
				{added: tc.added, to: tc.to, action: "ALLOW", dir: "IN", from: "Anywhere", v4: true, v6: true},
			}}
			_, err := ufwFirewallManager{Runner: ufw}.SetPort(context.Background(), 443, false)
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != "port_close_failed" || !strings.Contains(rpcErr.Message, tc.to[:len(tc.to)-4]) {
				t.Fatalf("active=%t %s: want port_close_failed naming the rule; got %v", active, tc.added, err)
			}
			if !slices.Equal(ufw.added(), []string{tc.added}) {
				t.Errorf("active=%t %s: rules left %q", active, tc.added, ufw.added())
			}
		}
	}
}

// FND-0171: ufw runs in the C locale, whatever locale the agent inherited, so
// its status reads the same on a translated host.
func TestUFWRunsInTheCLocale(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a Unix /bin/sh for the fake ufw")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$LC_ALL\" = C ] && [ \"$LANGUAGE\" = C ]; then echo 'Status: active'; else echo 'Status: aktiv'; fi\n" +
		"printf '\\nTo Action From\\n-- ------ ----\\n2222/tcp ALLOW Anywhere\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "ufw"), []byte(script), 0o700); err != nil { // #nosec G306 -- test fake must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LANGUAGE", "de")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	info, err := ufwFirewallManager{Runner: ufwExecRunner{}}.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Enabled || !slices.Equal(info.OpenPorts, []int{2222}) {
		t.Fatalf("ufw did not run in the C locale: %+v", info)
	}
	if _, err := (ufwExecRunner{}).Run(context.Background(), "sh", "-c", "true"); err == nil {
		t.Fatal("the ufw runner must run nothing but ufw")
	}
}

// recordingFirewall records each Enable call instead of touching a firewall.
type recordingFirewall struct {
	unsupportedFirewallManager
	mu    sync.Mutex
	calls []bool
}

func (f *recordingFirewall) Enable(_ context.Context, enable bool) (proto.FirewallInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, enable)
	return proto.FirewallInfo{Enabled: enable}, nil
}

// TestFirewallEnableIgnoresActionCase: the action is dispatched without regard
// to case, so the enable/disable decision must be too. "Firewall.Enable" used
// to reach the handler and then disable the firewall.
func TestFirewallEnableIgnoresActionCase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		action string
		enable bool
	}{
		{"firewall.enable", true},
		{"Firewall.Enable", true},
		{"FIREWALL.ENABLE", true},
		{"firewall.disable", false},
		{"Firewall.Disable", false},
	}
	for _, tc := range cases {
		fw := &recordingFirewall{}
		session, _ := startRPCAgent(t, Server{FirewallManager: fw})
		resp := callAgent(t, session, proto.Envelope{Action: tc.action}, 5*time.Second)
		if resp.Error != nil {
			t.Fatalf("%s: error %+v", tc.action, resp.Error)
		}
		if resp.Action != tc.action {
			t.Errorf("%s: reply action = %q, want the request's action echoed", tc.action, resp.Action)
		}
		fw.mu.Lock()
		calls := slices.Clone(fw.calls)
		fw.mu.Unlock()
		if len(calls) != 1 || calls[0] != tc.enable {
			t.Errorf("%s: Enable calls = %v, want [%v]", tc.action, calls, tc.enable)
		}
	}
}

// FND-0172: when only the read after a change fails, the answer says that the
// change was made, under the code the controller recognises.
func TestUFWChangeSaysWhenOnlyTheStatusFailed(t *testing.T) {
	t.Parallel()
	m := ufwFirewallManager{Runner: runnerFunc(func(args []string) ([]byte, error) {
		if args[0] == "status" {
			return []byte("ERROR: could not read the rules"), errors.New("exit status 1")
		}
		return []byte("Rule added"), nil
	})}
	for name, change := range map[string]func() error{
		"enable":    func() error { _, err := m.Enable(t.Context(), true); return err },
		"add rule":  func() error { _, err := m.AddRule(t.Context(), "deny 80"); return err },
		"open port": func() error { _, err := m.SetPort(t.Context(), 80, true); return err },
	} {
		var rpcErr *RPCError
		if err := change(); !errors.As(err, &rpcErr) || rpcErr.Code != "firewall_status_failed" ||
			!strings.Contains(rpcErr.Message, "made the change") || !strings.Contains(rpcErr.Message, "could not read the rules") {
			t.Errorf("%s: %v", name, err)
		}
	}
	var rpcErr *RPCError
	if _, err := m.Status(t.Context()); !errors.As(err, &rpcErr) || strings.Contains(rpcErr.Message, "made the change") {
		t.Errorf("a plain status read: %v", err)
	}
}

type runnerFunc func(args []string) ([]byte, error)

func (f runnerFunc) Run(_ context.Context, _ string, args ...string) ([]byte, error) { return f(args) }

// ufw knows "22/tcp" in its short form only: after "to any port" it answers
// "Bad port '22/tcp'", so the agent writes "port 22 proto tcp" there.
func TestUFWGetsAProtocolTheWayItTakesIt(t *testing.T) {
	t.Parallel()
	for rule, want := range map[string]string{
		"allow 443/tcp": "allow 443/tcp",
		"deny 53":       "deny 53",
		"allow from 192.0.2.0/24 to any port 22/tcp":       "allow from 192.0.2.0/24 to any port 22 proto tcp",
		"Deny from 192.0.2.7 to any port 53/UDP":           "deny from 192.0.2.7 to any port 53 proto udp",
		"allow from 192.0.2.0/24 to any port 22 proto tcp": "allow from 192.0.2.0/24 to any port 22 proto tcp",
		"allow from 2001:db8::/32 to any port 22":          "allow from 2001:db8::/32 to any port 22",
	} {
		var got []string
		m := ufwFirewallManager{Runner: runnerFunc(func(args []string) ([]byte, error) {
			got = append(got, strings.Join(args, " "))
			return []byte("Status: active\n"), nil
		})}
		if _, err := m.AddRule(t.Context(), rule); err != nil {
			t.Errorf("%s: %v", rule, err)
			continue
		}
		if !slices.Contains(got, want) && !slices.Contains(got, "ufw "+want) {
			t.Errorf("%s: ufw was asked %q, want %q", rule, got, want)
		}
	}
	for _, bad := range []string{"allow from 192.0.2.0/24 to any port 22 proto gre", "allow 22 proto tcp", "allow from 192.0.2.0/24 to any port 22/tcp proto tcp", "deny from any to any port 22 proto tcp; reboot"} {
		m := ufwFirewallManager{Runner: runnerFunc(func(args []string) ([]byte, error) {
			t.Errorf("%s: ufw was asked %q", bad, args)
			return nil, nil
		})}
		if _, err := m.AddRule(t.Context(), bad); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}
