// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// ufwProgram keeps the rules it lets in in a file.
const ufwProgram = `echo "ufw $*" >>"$BOX/calls"
case "$*" in
"status verbose")
  if [ -e "$BOX/on" ]; then
    printf 'Status: active\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n\nTo                         Action      From\n--                         ------      ----\n'
    while read -r port; do printf '%-26s ALLOW IN    Anywhere\n' "$port"; done <"$BOX/rules"
  else echo "Status: inactive"; fi ;;
"show added") echo "Added user rules (see 'ufw status' for running firewall):"; while read -r port; do echo "ufw allow $port"; done <"$BOX/rules" ;;
"--force enable") : >"$BOX/on" ;;
"allow "*) echo "$2" >>"$BOX/rules" ;;
esac
exit 0`

const ssProgram = `cat <<'END'
Netid State  Recv-Q Send-Q Local Address:Port  Peer Address:Port Process
udp   UNCONN 0      0            0.0.0.0:40123      0.0.0.0:*     users:(("chronyd",pid=1,fd=3))
tcp   LISTEN 0      511          0.0.0.0:80         0.0.0.0:*     users:(("nginx",pid=7,fd=6),("nginx",pid=8,fd=6))
tcp   LISTEN 0      511             [::]:80            [::]:*     users:(("nginx",pid=7,fd=7))
tcp   LISTEN 0      128        127.0.0.1:6379       0.0.0.0:*     users:(("redis-server",pid=9,fd=3))
tcp   LISTEN 0      128         10.0.0.5:5432       0.0.0.0:*     users:(("postgres",pid=10,fd=3))
END`

func portsDaemon(t *testing.T) (*daemon, *shells) {
	t.Helper()
	// Made first, so that its folder goes away after the daemon has stopped.
	s := newShells(t, map[string]string{"ufw": ufwProgram, "ss": ssProgram, "uname": "echo Linux"})
	d := newDaemon(t)
	d.server("web-01")
	d.server("far-01")
	s.away("far-01", true)
	s.write("web-01", "on", "")
	s.write("web-01", "rules", "80/tcp\n")
	s.write("web-01", "before.rules", "-A ufw-before-input -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT\n")
	s.write("web-01", "defaults", "DEFAULT_INPUT_POLICY=\"DROP\"\nDEFAULT_OUTPUT_POLICY=\"ACCEPT\"\n")
	d.play(s.answer)
	d.mu.Lock()
	d.agent = func(server string, env proto.Envelope) (proto.Envelope, error) {
		s.mu.Lock()
		s.did = append(s.did, env.Action)
		s.mu.Unlock()
		return proto.Envelope{Payload: proto.FirewallInfo{Enabled: true}}, nil
	}
	d.mu.Unlock()
	return d, s
}

func port(answer m, number float64) m {
	for _, p := range list(answer, "ports") {
		if p["port"] == number {
			return p
		}
	}
	return nil
}

func TestPortsOfAServer(t *testing.T) {
	d, _ := portsDaemon(t)
	all := d.get("ports/list?server=web-01") // the first answer is waited for
	web, redis, postgres := port(all, 80), port(all, 6379), port(all, 5432)
	if web["name"] != "nginx" || web["open"] != true || web["from"] != "anywhere" || web["listening"] != true || web["web"] != true || web["yours"] != nil {
		t.Errorf("%v", web)
	}
	if redis["local"] != true || redis["open"] != false || redis["name"] != "Redis" || postgres["open"] != false || postgres["program"] != "postgres" || port(all, 40123) != nil {
		t.Errorf("%v, %v", redis, postgres)
	}
	if firewall := all["firewall"].(m); firewall["enabled"] != true || firewall["kind"] != "ufw" || all["as_of"] == nil {
		t.Errorf("%v", all)
	}
	if rules := d.get("ports/firewall?server=web-01")["rules"].([]any); !slices.Equal(rules, []any{"ufw allow 80/tcp"}) {
		t.Errorf("%v", rules)
	}
	services := list(d.get("tunnels/suggest?server=web-01"), "services")
	if len(services) != 3 || services[0]["name"] != "nginx" || services[0]["web"] != true || services[1]["host"] != "10.0.0.5" || services[2]["host"] != nil {
		t.Errorf("%v", services)
	}
	away := d.until("ports/list?server=far-01", func(a m) bool { return a["error"] != nil })
	if away["error"] != "No answer" || len(away["ports"].([]any)) != 0 || away["as_of"] != nil {
		t.Errorf("%v", away)
	}
	d.refused("GET", "ports/list?server=nope", nil, 404, "unknown-server")
}

func TestAPortIsOpenedForAWhile(t *testing.T) {
	d, s := portsDaemon(t)
	d.get("ports/list?server=web-01")
	answer := d.post("ports/set", m{"server": "web-01", "port": 443, "open": true})
	guard := answer["guard"].(m)
	until, err := time.Parse(time.RFC3339, guard["until"].(string))
	if err != nil || answer["changed"] != true || guard["title"] != "Open port 443" || guard["state"] != "waiting" || time.Until(until) > 3*time.Minute || time.Until(until) < 2*time.Minute {
		t.Errorf("%v, %v", answer, err)
	}
	if guard["undo"] != "ufw --force delete allow 443/tcp" || s.guards() != "arm" || !strings.Contains(s.read("web-01", "rules"), "443/tcp") {
		t.Errorf("%v; %s; %s", guard, s.guards(), s.read("web-01", "calls"))
	}
	d.until("ports/list?server=web-01", func(a m) bool { return port(a, 443)["open"] == true })
	if all := list(d.get("guards/list"), "guards"); len(all) != 1 || all[0]["id"] != guard["id"] {
		t.Errorf("%v", all)
	}
	if now := list(d.get("now"), "items"); len(now) != 1 || now[0]["kind"] != "guard" || now[0]["state"] != "waiting" || now[0]["until"] == nil {
		t.Errorf("%v", now)
	}
	if glance := d.get("glance")["guards"].(m); glance["waiting"] != 1.0 || glance["until"] == nil {
		t.Errorf("%v", glance)
	}
	if kept := d.post("guards/keep?id="+guard["id"].(string), nil)["guard"].(m); kept["state"] != "kept" {
		t.Errorf("%v", kept)
	}
	d.refused("POST", "guards/undo?id="+guard["id"].(string), nil, 409, "conflict")

	if again := d.post("ports/set", m{"server": "web-01", "port": 443, "open": true}); again["changed"] != false || again["guard"] != nil {
		t.Errorf("open already: %v", again)
	}
	closed := d.post("ports/set", m{"server": "web-01", "port": 80, "open": false, "minutes": 10})["guard"].(m)
	if closed["undo"] != "ufw allow 80/tcp" || s.guards() != "arm confirm arm port.set" {
		t.Errorf("%v; %s", closed, s.guards())
	}
	d.post("guards/undo?id="+closed["id"].(string), nil)
	if !strings.HasSuffix(s.guards(), "revert") {
		t.Errorf("%s", s.guards())
	}

	d.rule(deny("ufw"))
	d.refused("POST", "ports/set", m{"server": "web-01", "port": 8443, "open": true}, 403, "blocked")
	d.rule(ask("ufw"))
	d.refused("POST", "ports/set", m{"server": "web-01", "port": 8443, "open": true}, 409, "confirm-required")
	d.refused("POST", "ports/set", m{"server": "web-01", "port": 0, "open": true}, 400, "bad-request")
	d.refused("POST", "ports/set", m{"server": "web-01", "port": 80}, 400, "bad-request")
	d.refused("POST", "ports/set", m{"server": "web-01", "port": 80, "open": true, "minutes": -1}, 400, "bad-request")
	d.refused("POST", "ports/set", m{"server": "far-01", "port": 80, "open": true}, 502, "failed")
	if strings.Contains(s.read("web-01", "rules"), "8443") {
		t.Error("changed against the policy")
	}
}

// Before the firewall is switched on, the app says what will be cut off.
func TestSwitchingTheFirewallOn(t *testing.T) {
	d, s := portsDaemon(t)
	s.write("web-01", "rules", "443/tcp\n")
	if err := removeAll(s.file("web-01", "on")); err != nil {
		t.Fatal(err)
	}
	e := d.refused("POST", "ports/firewall", m{"server": "web-01", "enabled": true}, 409, "confirm-required")
	cut := []string{}
	for _, c := range list(e, "conditions") {
		cut = append(cut, c["value"].(string))
	}
	if !slices.Equal(cut, []string{"nginx (80)", "PostgreSQL (5432)"}) || s.guards() != "" || strings.Contains(s.read("web-01", "calls"), "enable") {
		t.Errorf("%v; %s", cut, s.guards())
	}
	on := d.post("ports/firewall", m{"server": "web-01", "enabled": true, "confirmed": true})
	if on["guard"].(m)["undo"] != "ufw --force disable" || s.guards() != "arm" || !strings.Contains(s.read("web-01", "calls"), "ufw --force enable") {
		t.Errorf("%v; %s", on, s.read("web-01", "calls"))
	}
	if again := d.post("ports/firewall", m{"server": "web-01", "enabled": true}); again["changed"] != false {
		t.Errorf("%v", again)
	}
	off := d.post("ports/firewall", m{"server": "web-01", "enabled": false})
	if off["guard"].(m)["undo"] != "ufw --force enable" || !strings.HasSuffix(s.guards(), "arm firewall.disable") {
		t.Errorf("%v; %s", off, s.guards())
	}
	// Without the way back for its own answers a server would be lost.
	if err := removeAll(s.file("web-01", "on")); err != nil {
		t.Fatal(err)
	}
	s.write("web-01", "before.rules", "")
	d.refused("POST", "ports/firewall", m{"server": "web-01", "enabled": true, "confirmed": true}, 409, "lockout")
}

func TestANewFirewallRule(t *testing.T) {
	d, s := portsDaemon(t)
	rule := d.post("ports/rule", m{"server": "web-01", "rule": "allow from  10.0.0.0/8 to any port 5432"})
	if rule["guard"].(m)["undo"] != "ufw --force delete allow from 10.0.0.0/8 to any port 5432" || s.guards() != "arm firewall.add_rule" {
		t.Errorf("%v; %s", rule, s.guards())
	}
	if same := d.post("ports/rule", m{"server": "web-01", "rule": "allow 80/tcp"}); same["changed"] != false {
		t.Errorf("%v", same)
	}
	for _, bad := range []string{"", "disable", "allow 80; reboot", "delete allow 80", "allow 80 comment x"} {
		d.refused("POST", "ports/rule", m{"server": "web-01", "rule": bad}, 400, "bad-request")
	}
	entries, err := d.core.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.Action != "firewall.rule.add" || !strings.HasSuffix(last.Operator, "(app)") {
		t.Errorf("%+v", last)
	}
}

func TestAChangeWithAnUndo(t *testing.T) {
	d, s := portsDaemon(t)
	d.server("win-01", func(r *core.ServerRecord) { r.Observed.OS = "windows" })
	start := m{"server": "web-01", "title": "Another port for SSH", "command": "systemctl restart ssh", "undo": "restore ssh", "minutes": 5}
	guard := d.post("guards/start", start)["guard"].(m)
	if guard["state"] != "waiting" || guard["title"] != start["title"] || guard["command"] != start["command"] || guard["server"] != "web-01" {
		t.Errorf("%v", guard)
	}
	start["undo"] = ""
	d.refused("POST", "guards/start", start, 400, "bad-request")
	d.rule(ask("restore"))
	start["undo"] = "restore ssh"
	d.refused("POST", "guards/start", start, 409, "confirm-required")
	d.rule(deny("restore"))
	start["confirmed"] = true
	d.refused("POST", "guards/start", start, 403, "blocked")
	d.rule(nil)
	start["server"] = "win-01"
	d.refused("POST", "guards/start", start, 501, "unsupported")
	start["server"] = "far-01"
	d.refused("POST", "guards/start", start, 502, "failed")
	d.refused("POST", "guards/keep?id=web-01-77", nil, 404, "not-found")
	if s.guards() != "arm" {
		t.Errorf("%s", s.guards())
	}
}

// Both ways to name a protocol reach the server as the one every agent takes,
// and the undo is the one ufw takes.
func TestAFirewallRuleWithAProtocol(t *testing.T) {
	for _, rule := range []string{"allow from 10.0.0.0/8 to any port 5432/tcp", "allow from 10.0.0.0/8 to any port 5432 proto tcp"} {
		d, _ := portsDaemon(t)
		guard := d.post("ports/rule", m{"server": "web-01", "rule": rule})["guard"].(m)
		if guard["undo"] != "ufw --force delete allow from 10.0.0.0/8 to any port 5432 proto tcp" || guard["command"] != "ufw allow from 10.0.0.0/8 to any port 5432/tcp" {
			t.Errorf("%s: %v", rule, guard)
		}
	}
}
