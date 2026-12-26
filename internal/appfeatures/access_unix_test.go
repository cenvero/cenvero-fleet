// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/playbook"
	"github.com/cenvero/fleet/internal/transport"
)

// audited returns the entries of the audit log with this action.
func (d *daemon) audited(action string) []logs.AuditEntry {
	d.t.Helper()
	entries, err := d.core.AuditEntries()
	if err != nil {
		d.t.Fatal(err)
	}
	var out []logs.AuditEntry
	for _, e := range entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func text(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func TestSecretsNeverShowTheirValues(t *testing.T) {
	d := newDaemon(t)
	dir := d.core.ConfigDir
	const value = "correct-horse-battery"
	answers := text(d.post("secrets/set", m{"name": "db-password", "value": value, "new": true}))
	store := core.NewSecretStore(dir)
	if got, err := store.Get("db-password"); err != nil || got != value {
		t.Fatalf("stored %q, %v", got, err)
	}
	e := d.refused("POST", "secrets/set", m{"name": "db-password", "value": "other", "new": true}, 409, "exists")
	answers += text(e)
	d.refused("POST", "secrets/make", m{"name": "db-password"}, 409, "exists")
	if got, _ := store.Get("db-password"); got != value {
		t.Fatal("a new secret replaced one that was there")
	}
	for _, bad := range []m{{"name": "../x", "value": "v"}, {"name": "", "value": "v"}, {"name": "empty", "value": ""}} {
		d.refused("POST", "secrets/set", bad, 400, "bad-request")
	}
	d.refused("POST", "secrets/make", m{"name": "short", "length": 3}, 400, "bad-request")
	d.refused("POST", "secrets/rotate", m{"name": "none"}, 404, "not-found")
	d.refused("POST", "secrets/remove", m{"name": "none"}, 404, "not-found")

	d.post("secrets/make", m{"name": "api-key"})
	made, _ := store.Get("api-key")
	if len(made) != 40 {
		t.Errorf("%d characters were made", len(made))
	}
	answers += text(d.post("secrets/rotate", m{"name": "api-key", "length": 24}))
	rotated, _ := store.Get("api-key")
	if rotated == made || len(rotated) != 24 {
		t.Errorf("not another value: %d characters", len(rotated))
	}

	// What uses them: a playbook of the library, also when it is changed later,
	// and tokens.
	if _, err := core.NewTokenStore(dir).Create(core.Token{Name: "ci", AllowSecrets: []string{"db-password"}}); err != nil {
		t.Fatal(err)
	}
	usedBy := func(name string) string {
		t.Helper()
		answer := d.get("secrets/list")
		answers += text(answer)
		for _, s := range list(answer, "secrets") {
			if s["name"] == name {
				return text(s["used_by"])
			}
		}
		return ""
	}
	if got := usedBy("api-key"); got != "[]" {
		t.Errorf("used by %s", got)
	}
	book := filepath.Join(playbook.OwnFolder(dir), "release.yml")
	if err := os.MkdirAll(filepath.Dir(book), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(book, []byte(secretBook), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := usedBy("db-password"); got != `[{"kind":"playbook","name":"Release the shop"},{"kind":"token","name":"ci"}]` {
		t.Errorf("used by %s", got)
	}
	d.post("secrets/remove", m{"name": "db-password"})
	if got := usedBy("db-password"); got != "" {
		t.Error("it is still there")
	}
	log, err := os.ReadFile(core.AuditLogPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{value, made, rotated} {
		if strings.Contains(answers, secret) || strings.Contains(string(log), secret) {
			t.Error("a value got out")
		}
	}
	if e := d.audited("secret.rotate"); len(e) != 1 || e[0].Target != "api-key" || e[0].Details != "length=24" || !strings.HasSuffix(e[0].Operator, "(app)") {
		t.Errorf("%+v", e)
	}
	if n := len(d.audited("secret.set")); n != 2 {
		t.Errorf("%d entries about new secrets, want 2", n)
	}
}

func TestTokensShowTheirValueOnce(t *testing.T) {
	d := newDaemon(t)
	d.server("web-01")
	dir := d.core.ConfigDir
	store := core.NewTokenStore(dir)
	expires := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	answer := d.post("tokens/create", m{"name": "Build assistant", "kind": "agent", "servers": []string{"web-01"}, "groups": []string{"env=prod"},
		"allow_commands": []string{"exec", "logs"}, "read_only_default": true, "expires": expires})
	value := answer["value"].(string)
	shown := answer["token"].(m)
	token, err := store.Get(value)
	if err != nil || token.Name != "Build assistant" || token.Kind != "agent" || !token.Expires.Equal(expires) || !token.IsScoped() {
		t.Fatalf("%+v, %v", token, err)
	}
	if err := d.core.AuditLog.Append(logs.AuditEntry{Action: "exec", Target: "web-01", Operator: "token:Build assistant", Details: `cmd="uptime"`}); err != nil {
		t.Fatal(err)
	}
	listed := list(d.get("tokens/list"), "tokens")
	if len(listed) != 1 || listed[0]["prefix"] != value[:8] || listed[0]["use"].(m)["count"] != 1.0 || listed[0]["scoped"] != true || text(listed[0]["deny_commands"]) != "[]" {
		t.Errorf("%v", listed)
	}
	// Somebody uses it on the command line: the app hears of it, although nothing
	// about the token itself has changed.
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = logs.NewAuditLog(core.AuditLogPath(dir)).Append(logs.AuditEntry{Action: "exec", Target: "web-01", Operator: "token:Build assistant", Details: `cmd="uptime"`})
	}()
	d.stream("events", func(e event) bool { // one about its creation can still come first
		return strings.Contains(text(e.data["topics"]), "tokens") && list(d.get("tokens/list"), "tokens")[0]["use"].(m)["count"] == 2.0
	})
	activity := d.get("tokens/activity?prefix=" + value[:8])
	if entries := list(activity, "entries"); len(entries) != 2 || entries[0]["server"] != "web-01" {
		t.Errorf("%v", activity)
	}
	log, err := os.ReadFile(core.AuditLogPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for where, content := range map[string]string{"the token": text(shown), "the list": text(listed), "its activity": text(activity), "the audit log": string(log)} {
		if strings.Contains(content, value) || strings.Contains(content, token.Hash) {
			t.Errorf("%s has the value of the token, or its hash", where)
		}
	}

	for _, bad := range []m{
		{"name": "x", "kind": "robot"}, {"name": "x y  z"}, {"name": ""}, {"name": "x", "groups": []string{"prod"}},
		{"name": "x", "allow_commands": []string{"lgos"}}, {"name": "x", "deny_commands": []string{"file rm"}}, {"name": "x", "allow_secrets": []string{"none"}}, {"name": "x", "expires": time.Now().Add(-time.Hour)},
	} {
		d.refused("POST", "tokens/create", bad, 400, "bad-request")
	}
	if code, out := d.send("POST", "tokens/create", m{"name": "x", "servers": []string{"nowhere"}}); code == 200 {
		t.Errorf("a token for a server that does not exist: %v", out)
	}
	d.refused("POST", "tokens/create", m{"name": "Build assistant"}, 409, "exists")

	// A whole token is not taken for its beginning, and not repeated.
	if e := d.refused("POST", "tokens/revoke?prefix="+value, nil, 400, "bad-request"); strings.Contains(text(e), value) {
		t.Errorf("%v", e)
	}
	d.refused("POST", "tokens/revoke?prefix=00000000", nil, 404, "not-found")
	d.post("tokens/revoke?prefix="+value[:8], nil)
	if _, err := store.Get(value); err == nil {
		t.Error("the token still works")
	}
	if e := d.audited("token.revoke"); len(e) != 1 || e[0].Target != "Build assistant" {
		t.Errorf("%+v", e)
	}
}

func TestRulesOfTheApp(t *testing.T) {
	d := newDaemon(t)
	first := d.get("rules/list")
	rules := m{"never": []string{"rm -rf /"}, "ask": []string{"reboot"}, "hide": []string{`pin=\d+`}, "hide_usual": first["hide_usual"], "previous": first}
	saved := d.post("rules/save", rules)
	if text(saved["never"]) != `["rm -rf /"]` || !reflect.DeepEqual(saved, d.get("rules/list")) {
		t.Errorf("%v", saved)
	}
	d.refused("POST", "rules/save", rules, 409, "conflict") // what it was made from is old
	d.refused("POST", "rules/save", m{"never": []string{}, "ask": []string{}, "hide_usual": true}, 400, "bad-request")
	d.refused("POST", "rules/save", m{"never": []string{}, "ask": []string{}, "hide": []string{"("}, "hide_usual": true}, 400, "bad-request")
	if !reflect.DeepEqual(saved, d.get("rules/list")) {
		t.Error("something was saved that was refused")
	}
	for command, want := range map[string]string{"sudo rm -rf / ": `{"result":"never","rule":"rm -rf /"}`, "reboot now": `{"result":"ask","rule":"reboot"}`, "uptime": `{"result":"allow"}`} {
		if got := text(d.post("rules/try", m{"command": command})); got != want {
			t.Errorf("%s: %s", command, got)
		}
	}
	if got := d.post("rules/try", m{"text": "pin=1234 ok"}); got["hidden"] != true || strings.Contains(text(got), "1234") || !strings.Contains(text(got), "ok") {
		t.Errorf("%v", got)
	}
	d.refused("POST", "rules/try", m{}, 400, "bad-request")
	// The patterns of what to hide may be secrets themselves.
	if e := d.audited("policy.set"); len(e) != 1 || e[0].Details != "redact-patterns count=1" {
		t.Errorf("%+v", e)
	}
	if e := d.audited("cmd-policy.set"); len(e) != 2 || !strings.Contains(e[0].Details, "kind=deny") || !strings.Contains(e[1].Details, "reboot") {
		t.Errorf("%+v", e)
	}
}

func TestTagsOfTheApp(t *testing.T) {
	d := newDaemon(t)
	for _, name := range []string{"web-01", "web-02", "db-01"} {
		d.server(name)
	}
	d.post("tags/set", m{"servers": []string{"web-01", "web-02"}, "tags": m{"role": "web", "env": "prod"}})
	d.post("tags/set", m{"server": "web-02", "tags": m{"env": "staging", "role": ""}})
	d.post("tags/groups", m{"groups": []m{{"name": "Production", "expr": "env=prod", "color": "blue"}}, "previous": []m{}})
	got := d.get("tags/list")
	if want := `[{"server":"db-01","tags":{}},{"server":"web-01","tags":{"env":"prod","role":"web"}},{"server":"web-02","tags":{"env":"staging"}}]`; text(got["servers"]) != want {
		t.Errorf("%v", got["servers"])
	}
	if want := `[{"color":"blue","expr":"env=prod","name":"Production","servers":["web-01"]}]`; text(got["groups"]) != want {
		t.Errorf("%s", text(got["groups"]))
	}
	if want := `{"env":["prod","staging"],"role":["web"]}`; text(got["tags"]) != want {
		t.Errorf("%s", text(got["tags"]))
	}
	if match := d.get("tags/match?expr=env=staging"); text(match["servers"]) != `["web-02"]` {
		t.Errorf("%v", match)
	}
	if match := d.get("tags/match?expr=env=none"); text(match["servers"]) != "[]" {
		t.Errorf("%v", match)
	}
	d.refused("GET", "tags/match?expr=nonsense", nil, 400, "bad-request")
	for _, bad := range []m{{}, {"": "x"}, {"a b": "x"}, {"a": "x,y"}, {"a=b": "c"}} {
		d.refused("POST", "tags/set", m{"server": "web-01", "tags": bad}, 400, "bad-request")
	}
	if code, out := d.send("POST", "tags/set", m{"server": "nowhere", "tags": m{"a": "b"}}); code == 200 {
		t.Errorf("a tag of a server that does not exist: %v", out)
	}
	d.refused("POST", "tags/groups", m{"groups": []m{}, "previous": []m{}}, 409, "conflict")
	d.refused("POST", "tags/groups", m{}, 400, "bad-request")
	if e := d.audited("tag.set"); len(e) != 3 || e[2].Target != "web-02" || e[2].Details != `tags="env=staging,role="` {
		t.Errorf("%+v", e)
	}
}

func TestANewKeyFromTheApp(t *testing.T) {
	d := newDaemon(t)
	before := list(d.get("keys/list"), "keys")
	if len(before) != 1 || before[0]["current"] != true || before[0]["algorithm"] != "ed25519" || !strings.HasPrefix(before[0]["fingerprint"].(string), "SHA256:") {
		t.Fatalf("%v", before)
	}
	if plan := d.get("keys/plan"); text(plan["direct"]) != "[]" || plan["interrupted"] != false || text(plan["blockers"]) != "[]" {
		t.Errorf("%v", plan)
	}
	question := d.refused("POST", "keys/rotate", m{}, 409, "confirm-required")
	if text(question) == "" || list(d.get("keys/list"), "keys")[0]["fingerprint"] != before[0]["fingerprint"] {
		t.Error("the key was changed without a yes")
	}
	id := d.post("keys/rotate", m{"confirmed": true})["id"].(string)
	events := d.stream("keys/stream?id="+id, nil)
	last := events[len(events)-1]
	if last.name != "done" || last.data["ok"] != true || events[0].data["summary"] == "" {
		t.Fatalf("%v", events)
	}
	state := d.get("keys/rotate?id=" + id)
	if state["state"] != "done" || len(list(state, "stages")) < 3 {
		t.Errorf("%v", state)
	}
	after := list(d.get("keys/list"), "keys")
	if len(after) != 1 || after[0]["fingerprint"] == before[0]["fingerprint"] {
		t.Errorf("%v", after)
	}
	if e := d.audited("key.rotate"); len(e) != 1 || !strings.HasSuffix(e[0].Operator, "(app)") {
		t.Errorf("%+v", e)
	}
	d.refused("GET", "keys/rotate?id=none", nil, 404, "not-found")
}

// realAgent adds a server whose agent answers at a port of this machine, and
// returns the file with the keys it accepts.
func (d *daemon) realAgent(name string) string {
	d.t.Helper()
	key, err := os.ReadFile(filepath.Join(d.core.ConfigDir, "keys", "id_ed25519.pub"))
	if err != nil {
		d.t.Fatal(err)
	}
	accepts := filepath.Join(d.t.TempDir(), "authorized_keys")
	if err := os.WriteFile(accepts, key, 0o600); err != nil {
		d.t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = listener.Close() })
	server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(d.t.TempDir(), "host_key"), AuthorizedKeysPath: accepts}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _ = server.ServeConn(conn) }()
		}
	}()
	d.server(name, func(r *core.ServerRecord) {
		r.Mode, r.Address, r.Port, r.User = transport.ModeDirect, "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, "cenvero-agent"
	})
	return accepts
}

// One that is away stops the change, the old key stays, and the user is told
// which it was; without it the change goes through.
func TestANewKeyWithAServerThatIsAway(t *testing.T) {
	d := newDaemon(t)
	d.server("away-01", func(r *core.ServerRecord) { // nothing listens there
		r.Mode, r.Address, r.Port, r.User = transport.ModeDirect, "127.0.0.1", 1, "cenvero-agent"
	})
	accepts := d.realAgent("web-01")
	old, err := os.ReadFile(accepts)
	if err != nil {
		t.Fatal(err)
	}
	before := list(d.get("keys/list"), "keys")
	run := func(body m) m {
		t.Helper()
		body["confirmed"] = true
		id := d.post("keys/rotate", body)["id"].(string)
		return d.until("keys/rotate?id="+id, func(answer m) bool { return answer["state"] == "done" })["result"].(m)
	}
	result := run(m{})
	if e, _ := result["error"].(m); result["ok"] != false || e["code"] != "failed" || !strings.Contains(fmt.Sprint(result["details"]), "away-01") {
		t.Errorf("%v", result)
	}
	if after := list(d.get("keys/list"), "keys"); !reflect.DeepEqual(after, before) {
		t.Errorf("%v, before %v", after, before)
	}
	result = run(m{"skip_unreachable": true})
	if e, _ := result["error"].(m); result["ok"] != false || e["code"] != "partial" || !strings.Contains(fmt.Sprint(result["details"]), "away-01") {
		t.Errorf("%v", result)
	}
	if states := text(d.get("keys/list")["servers"]); states != `[{"server":"away-01","state":"old"},{"server":"web-01","state":"current"}]` {
		t.Error(states)
	}
	now, err := os.ReadFile(accepts)
	if err != nil || strings.Contains(string(now), strings.TrimSpace(string(old))) || !strings.Contains(string(now), "ssh-ed25519") {
		t.Errorf("the server that answers accepts %q, %v; before %q", now, err, old)
	}
	if plan := d.get("keys/plan"); text(plan["on_old_key"]) != `["away-01"]` {
		t.Errorf("%v", plan)
	}
}

func TestTheMoveToAPostQuantumKeyAsksFirst(t *testing.T) {
	d := newDaemon(t)
	if d.get("keys/plan")["can_move"] != true {
		d.refused("POST", "keys/move", m{"confirmed": true}, 501, "unsupported")
		return
	}
	d.refused("POST", "keys/move", m{}, 409, "confirm-required")
	id := d.post("keys/move", m{"confirmed": true})["id"].(string)
	if out := d.until("keys/rotate?id="+id, func(answer m) bool { return answer["state"] == "done" }); out["result"].(m)["ok"] != true {
		t.Fatalf("%v", out)
	}
	if key := list(d.get("keys/list"), "keys")[0]; key["post_quantum"] != true || key["current"] != true {
		t.Errorf("%v", key)
	}
	d.refused("POST", "keys/move", m{"confirmed": true}, 409, "conflict")
}

const secretBook = `name: Release the shop
inputs: {token: {label: Password, secret: db-password}}
steps:
- {name: print, apply: 'true'}
`
