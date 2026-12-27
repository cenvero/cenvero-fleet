// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/helpers"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestNotificationsNeverShowTheirAddress(t *testing.T) {
	d := newDaemon(t)
	var bodies, signs []string
	fail := false
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		bodies, signs = append(bodies, string(body)), append(signs, req.Header.Get(core.NotifySignatureHeader))
		if fail {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer hook.Close()
	const secret, path = "sign-with-this-secret", "/hooks/T0-very-secret"
	answers := text(d.post("notify/save", m{"kind": "webhook", "url": hook.URL + path, "events": []string{"offline", "alert"}, "internal": true, "secret": secret}))
	see := func() []m {
		t.Helper()
		got := d.get("notify/list")
		answers += text(got)
		return list(got, "targets")
	}
	target := see()[0]
	id := target["id"].(string)
	if id == "" || target["signed"] != true || target["internal"] != true || !strings.Contains(target["shown"].(string), "127.0.0.1") {
		t.Errorf("%v", target)
	}
	if events := list(d.get("notify/list"), "events"); len(events) != len(core.NotifyEvents) || slices.ContainsFunc(events, func(e m) bool { return e["title"] == "" || !core.ValidNotifyEvent(e["id"].(string)) }) {
		t.Errorf("%v", events)
	}

	if got := d.post("notify/test?id="+id, nil); got["arrived"] != true || len(bodies) != 1 || signs[0] == "" {
		t.Errorf("%v, %q", got, bodies)
	}
	fail = true
	got := d.post("notify/test?id="+id, nil)
	if answers += text(got); got["arrived"] != false || got["error"] == "" {
		t.Errorf("%v", got)
	}

	// A change without the address and the secret keeps both.
	answers += text(d.post("notify/save", m{"id": id, "kind": "webhook", "events": []string{"online"}, "internal": true}))
	if now := see()[0]; now["signed"] != true || text(now["events"]) != `["online"]` {
		t.Errorf("%v", now)
	}
	fail = false
	if got := d.post("notify/test?id="+id, nil); got["arrived"] != true {
		t.Errorf("the address is lost: %v", got)
	}
	d.post("notify/save", m{"id": id, "kind": "webhook", "events": []string{"online"}, "unsigned": true})
	if see()[0]["signed"] != false {
		t.Error("still signed")
	}
	if got := d.post("notify/test?id="+id, nil); got["arrived"] != false {
		t.Error("an address inside is reached although that was not allowed")
	} else {
		answers += text(got)
	}
	answers += text(d.refused("POST", "notify/save", m{"kind": "webhook", "url": hook.URL + path, "events": []string{"online"}}, 409, "exists"))
	answers += text(d.refused("POST", "notify/save", m{"kind": "webhook", "url": "ftp://x" + path, "events": []string{"online"}}, 400, "bad-request"))
	answers += text(d.refused("POST", "notify/save", m{"kind": "webhook", "url": "https://x.example" + path, "events": []string{"rain"}}, 400, "bad-request"))
	d.refused("POST", "notify/save", m{"kind": "webhook", "url": "https://x.example" + path}, 400, "bad-request")
	d.refused("POST", "notify/save", m{"id": "none", "events": []string{"online"}}, 404, "not-found")
	d.refused("POST", "notify/test?id=none", nil, 404, "not-found")
	d.refused("POST", "notify/remove?id=", nil, 404, "not-found")
	d.post("notify/remove?id="+id, nil)
	if len(see()) != 0 {
		t.Error("it is still there")
	}
	log, _ := os.ReadFile(core.AuditLogPath(d.core.ConfigDir))
	for _, hidden := range []string{path, "T0-very-secret", secret} {
		if strings.Contains(answers, hidden) || strings.Contains(string(log), hidden) {
			t.Errorf("%q got out", hidden)
		}
	}
	if len(d.audited("notify.add")) != 3 || len(d.audited("notify.remove")) != 1 {
		t.Error("changes are missing in the audit log")
	}
}

func TestBackupsOfTheApp(t *testing.T) {
	d := newDaemon(t)
	d.server("web-01")
	dir := d.core.ConfigDir
	if got := d.get("glance")["backup"]; text(got) != "{}" {
		t.Errorf("before the first one: %v", got)
	}
	made := d.post("backups/make", m{})["backup"].(m)
	file := made["file"].(string)
	if filepath.Dir(file) != core.BackupFolder(dir) {
		t.Errorf("made %s", file)
	}
	got := d.get("backups/list")
	if all := list(got, "backups"); len(all) != 1 || all[0]["file"] != file || got["making"] != false || got["schedule"].(m)["folder"] != core.BackupFolder(dir) {
		t.Errorf("%v", got)
	}
	if glance := d.get("glance")["backup"].(m); glance["last"] != made["created"] || glance["bytes"] != made["bytes"] {
		t.Errorf("%v", glance)
	}
	if c := d.get("backups/check?file=" + file); c["servers"] != 1.0 || c["keys"] != true || c["secrets"] != false {
		t.Errorf("%v", c)
	}
	other := filepath.Join(filepath.Dir(file), "letter.txt")
	if err := os.WriteFile(other, []byte("dear"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.refused("GET", "backups/check?file="+other, nil, 400, "bad-request")
	d.refused("POST", "backups/remove?file="+other, nil, 404, "not-found")
	for _, inside := range []string{dir, filepath.Join(dir, "data")} {
		if code, _ := d.send("POST", "backups/make", m{"folder": inside}); code != 403 {
			t.Errorf("a backup in %s: %d", inside, code)
		}
		if code, _ := d.send("POST", "backups/schedule", m{"every": "day", "folder": inside}); code != 403 {
			t.Errorf("backups in %s: %d", inside, code)
		}
	}
	if code, _ := d.send("GET", "backups/check?file="+core.ConfigPath(dir), nil); code != 403 {
		t.Errorf("a file of the controller: %d", code)
	}

	d.post("backups/schedule", m{"every": "week", "keep": 3, "folder": filepath.Dir(dir) + "/disk"})
	if s := d.get("backups/list")["schedule"].(m); s["every"] != "week" || s["keep"] != 3.0 || s["next"] == nil || !strings.HasSuffix(s["folder"].(string), "/disk") {
		t.Errorf("%v", s)
	}
	d.refused("POST", "backups/schedule", m{"every": "hour"}, 400, "bad-request")
	// The file manager does not know them, but this page does.
	disk := filepath.Dir(dir) + "/disk"
	there := d.post("backups/make", m{"folder": disk})["backup"].(m)["file"].(string)
	if c := d.get("backups/check?file=" + there); c["keys"] != true {
		t.Errorf("a backup in the folder of the schedule: %v", c)
	}
	d.post("backups/remove?file="+there, nil)
	d.post("backups/remove?file="+file, nil)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) || len(list(d.get("backups/list"), "backups")) != 0 {
		t.Errorf("not deleted: %v", err)
	}
	if len(d.audited("backup.remove")) != 2 || len(d.audited("backup.schedule")) != 1 || len(d.audited("config.backup")) != 2 {
		t.Error("changes are missing in the audit log")
	}
}

func TestTemplatesOfTheApp(t *testing.T) {
	d, _ := portsDaemon(t)
	web := m{"name": "web", "description": "A web server", "services": []m{{"name": "nginx", "critical": true}}, "ports": []int{80, 8443}, "rules": []string{}, "new": true}
	d.post("templates/save", web)
	d.refused("POST", "templates/save", web, 409, "exists")
	for _, bad := range []m{{"name": "../x"}, {"name": "x", "ports": []int{70000}}, {"name": "x", "services": []m{{"name": "nginx", "action": "explode"}}}, {"name": "x", "rules": []string{"; reboot"}}} {
		d.refused("POST", "templates/save", bad, 400, "bad-request")
	}
	before := d.get("templates/template?name=web")["template"].(m)
	if before["description"] != "A web server" || text(before["ports"]) != "[80,8443]" {
		t.Errorf("%v", before)
	}
	change := func(description string) m {
		return m{"name": "web", "description": description, "services": before["services"], "ports": before["ports"], "previous": before}
	}
	d.post("templates/save", change("Mine"))
	d.refused("POST", "templates/save", change("Theirs"), 409, "conflict")

	plan := d.post("templates/plan", m{"name": "web", "server": "web-01"})
	if text(plan) != `{"changes":2,"steps":[{"state":"same","title":"Open port 80"},{"state":"new","title":"Open port 8443"},{"state":"new","title":"Look after the service nginx"}]}` {
		t.Errorf("%s", text(plan))
	}
	d.refused("POST", "templates/plan", m{"name": "none", "server": "web-01"}, 404, "not-found")
	apply := m{"name": "web", "server": "web-01"}
	e := d.refused("POST", "templates/apply", apply, 409, "confirm-required")
	if !strings.Contains(text(e), "Open port 8443") || strings.Contains(text(e), "Open port 80") {
		t.Errorf("asks %s", text(e))
	}
	if s, _ := d.core.GetServer("web-01"); s.LastTemplate != "" || len(s.Services) != 0 {
		t.Error("done before anybody agreed")
	}
	d.rule(deny("ufw allow 8443"))
	apply["confirmed"] = true
	d.refused("POST", "templates/apply", apply, 403, "blocked")
	d.rule(nil)
	d.post("templates/remove?name=web", nil)
	d.refused("POST", "templates/remove?name=web", nil, 404, "not-found")
	if len(d.audited("template.save")) != 2 || len(d.audited("template.remove")) != 1 {
		t.Error("changes are missing in the audit log")
	}
}

func TestATemplateIsApplied(t *testing.T) {
	d := newDaemon(t)
	d.server("web-01")
	d.server("web-02")
	d.post("templates/save", m{"name": "app", "services": []m{{"name": "shop", "critical": true}}})
	d.post("templates/apply", m{"name": "app", "server": "web-01", "confirmed": true})
	if s, _ := d.core.GetServer("web-01"); s.LastTemplate != "app" || len(s.Services) != 1 || !s.Services[0].Critical {
		t.Errorf("%+v", s)
	}
	if all := list(d.get("templates/list"), "templates"); !slices.ContainsFunc(all, func(one m) bool { return one["name"] == "app" && text(one["used_by"]) == `["web-01"]` }) {
		t.Errorf("%v", all)
	}
	if e := d.refused("POST", "templates/apply", m{"name": "app", "server": "web-01"}, 409, "confirm-required"); e["conditions"] != nil {
		t.Errorf("asks about changes there are none of: %v", e)
	}
}

func TestScriptsOfTheApp(t *testing.T) {
	d := newDaemon(t)
	const script = "#!/bin/bash\n# Clean the cache\n\necho $TOKEN\n"
	d.post("scripts/save", m{"name": "clean", "text": script, "new": true})
	d.refused("POST", "scripts/save", m{"name": "clean", "text": "x", "new": true}, 409, "exists")
	d.refused("POST", "scripts/save", m{"name": "clean", "text": "x", "previous": "y"}, 409, "conflict")
	d.refused("POST", "scripts/save", m{"name": "../clean", "text": "x"}, 400, "bad-request")
	d.refused("POST", "scripts/save", m{"name": "empty", "text": " \n"}, 400, "bad-request")
	d.refused("POST", "scripts/save", m{"name": "long", "text": strings.Repeat("x", maxScript+1)}, 413, "too-large")
	d.post("scripts/save", m{"name": "clean", "text": script + "date\n", "previous": script})
	one := list(d.get("scripts/list"), "scripts")[0]
	if one["name"] != "clean" || one["title"] != "Clean the cache" || one["lines"] != 5.0 || one["text"] != nil {
		t.Errorf("%v", one)
	}
	if got := d.get("scripts/script?name=clean")["script"].(m); got["text"] != script+"date\n" {
		t.Errorf("%v", got)
	}
	d.refused("GET", "scripts/script?name=none", nil, 404, "not-found")
	d.refused("POST", "scripts/run", m{"name": "none", "servers": []string{"web-01"}}, 404, "not-found")
	d.refused("POST", "scripts/run", m{"servers": []string{"web-01"}}, 400, "bad-request")
	d.post("scripts/remove", m{"name": "clean"})
	d.refused("POST", "scripts/remove", m{"name": "clean"}, 404, "not-found")
	if e := d.audited("automation.set"); len(e) != 2 || strings.Contains(e[0].Details, "TOKEN") {
		t.Errorf("%+v", e)
	}
}

func TestAgentsAreUpdatedCarefully(t *testing.T) {
	before := version.Version
	t.Cleanup(func() { version.Version = before })
	version.Version = "v3.0.0"
	app := newController(t)
	live := map[string]string{}
	app.ReverseStatusLookup = func(name string) (core.ReverseSessionInfo, error) {
		return core.ReverseSessionInfo{Server: name, Connected: true, Hello: proto.HelloPayload{AgentVersion: live[name]}}, nil
	}
	d := startDaemon(t, app)
	for name, v := range map[string]string{"a": "v2.7.0", "b": "v2.7.0", "c": "v2.7.0", "new": "v3.0.0", "newer": "v3.1.0", "unknown": ""} {
		d.server(name, func(r *core.ServerRecord) { r.Observed.AgentVersion, r.Agent.Managed = v, true })
	}
	var asked []string
	d.agent = func(server string, env proto.Envelope) (proto.Envelope, error) {
		if env.Action != "update.apply" {
			return proto.Envelope{}, errors.New("unexpected " + env.Action)
		}
		asked = append(asked, server)
		if server == "b" {
			return proto.Envelope{Error: &proto.Error{Code: "download_failed", Message: "no space left"}}, nil
		}
		live[server] = "v3.0.0"
		return proto.Envelope{Payload: proto.UpdateApplyResult{Version: "v3.0.0", CurrentVersion: "v2.7.0", Applied: true, SHA256Verified: true, SignatureVerified: true, RestartScheduled: true}}, nil
	}
	states := func() map[string]any {
		t.Helper()
		out := map[string]any{}
		for _, a := range list(d.get("agents/list"), "agents") {
			out[a["server"].(string)] = a["state"]
		}
		return out
	}
	if got := text(states()); got != `{"a":"old","b":"old","c":"old","new":"current","newer":"newer","unknown":"unknown"}` {
		t.Error(got)
	}
	d.refused("POST", "agents/update", m{}, 400, "bad-request")
	d.refused("POST", "agents/update", m{"all": true, "at_once": 100}, 400, "bad-request")
	d.refused("POST", "agents/update", m{"servers": []string{"none"}}, 400, "unknown-server")
	d.refused("POST", "agents/update", m{"all": true}, 409, "confirm-required")
	if len(asked) != 0 {
		t.Error("updated before anybody agreed")
	}
	id := d.post("agents/update", m{"servers": []string{"a", "b", "c"}, "confirmed": true})["id"].(string)
	events := d.stream("agents/stream?id="+id, nil)
	end := text(events[len(events)-1].data)
	if !strings.Contains(end, `"partial"`) || !strings.Contains(end, "The agent of b could not be updated, so 1 other server was left alone") || !strings.Contains(end, "no space left") {
		t.Errorf("%s", end)
	}
	if !slices.Equal(asked, []string{"a", "b"}) {
		t.Errorf("asked %v", asked)
	}
	if got := states(); got["a"] != "current" || got["b"] != "old" || got["c"] != "old" {
		t.Errorf("%v", got)
	}

	if auto := d.get("agents/auto"); auto["enabled"] != true || auto["updates"] != false || auto["why"] == nil {
		t.Errorf("a Fleet that only tells about versions: %v", auto)
	}
	if auto := d.post("agents/auto", m{"enabled": false}); auto["enabled"] != false {
		t.Errorf("%v", auto)
	}
	d.refused("POST", "agents/auto", m{}, 400, "bad-request")
	if cfg, err := core.LoadConfig(core.ConfigPath(app.ConfigDir)); err != nil || cfg.Updates.AgentAutoSyncEnabled() {
		t.Errorf("not saved: %v", err)
	}
	version.Version = "dev"
	d.refused("POST", "agents/update", m{"all": true}, 501, "unsupported")
}

func TestANewServerCallsHome(t *testing.T) {
	d := newDaemon(t)
	d.refused("POST", "enroll/start", m{"name": "web-09"}, 409, "conflict")
	if got := d.get("enroll/list"); got["listening"] != false {
		t.Errorf("%v", got)
	}
	app := newController(t)
	if _, err := core.ModifyConfig(app.ConfigDir, func(cfg *core.Config) error { cfg.Runtime.ListenAddress = "0.0.0.0:9443"; return nil }); err != nil {
		t.Fatal(err)
	}
	d = startDaemon(t, app)
	d.server("db-01", func(r *core.ServerRecord) { r.Mode, r.Address = transport.ModeDirect, "192.0.2.4" })
	d.refused("POST", "enroll/start", m{}, 400, "bad-request")
	d.refused("POST", "enroll/start", m{"name": "db-01", "address": "fleet.example"}, 409, "exists")
	d.refused("POST", "enroll/start", m{"name": "web-09", "address": "fleet.example", "hours": 10000}, 400, "bad-request")
	e := d.post("enroll/start", m{"name": "web-09", "address": "fleet.example"})
	code := e["code"].(string)
	if e["controller"] != "fleet.example:9443" || e["line"] != nil || e["note"] == nil || strings.Contains(e["by_hand"].(string), code) {
		t.Errorf("a development build: %v", e)
	}
	got := d.get("enroll/list")
	if s := list(got, "servers"); len(s) != 1 || s[0]["server"] != "web-09" || s[0]["state"] != "waiting" || got["listening"] != true || got["port"] != 9443.0 {
		t.Errorf("%v", got)
	}
	log, _ := os.ReadFile(core.AuditLogPath(app.ConfigDir))
	if strings.Contains(text(got)+string(log), code) {
		t.Error("the code is shown again")
	}
	d.post("enroll/cancel?name=web-09", nil)
	d.refused("POST", "enroll/cancel?name=web-09", nil, 404, "not-found")
	if _, err := app.GetServer("web-09"); err == nil {
		t.Error("it is still on the list")
	}
}

// Templates and codes that are used in a terminal are noticed, readings are not.
func TestListsFollowWhatATerminalChangesOnServers(t *testing.T) {
	app := newController(t)
	for _, name := range []string{"web-01", "web-02"} {
		if err := app.SaveServer(core.ServerRecord{Name: name, Mode: transport.ModeReverse}); err != nil {
			t.Fatal(err)
		}
	}
	d := startDaemon(t, app)
	change := func(name string, do func(*core.ServerRecord)) {
		t.Helper()
		if err := d.core.UpdateServer(name, func(s *core.ServerRecord) error { do(s); return nil }); err != nil {
			t.Error(err)
		}
	}
	got := map[string]int{}
	step := 0
	secret, err := core.GenerateEnrollSecretTTL(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		do   func()
		want string // the topic; "" for none of these
	}{
		{func() { change("web-01", func(s *core.ServerRecord) { s.LastTemplate = "web" }) }, "templates"},
		{func() { change("web-02", func(s *core.ServerRecord) { s.EnrollSecret = secret }) }, "enroll"},
		{func() { change("web-02", func(s *core.ServerRecord) { s.Metrics.CPUPercent = 50 }) }, ""},
		{func() { change("web-02", func(s *core.ServerRecord) { s.EnrollSecret = "" }) }, "enroll"},
	}
	began := false
	d.stream("events", func(e event) bool {
		if e.name != "changed" {
			if !began {
				began = true
				steps[0].do()
			}
			return false
		}
		topics := text(e.data["topics"])
		for _, topic := range []string{"templates", "enroll"} {
			if strings.Contains(topics, `"`+topic+`"`) {
				got[topic]++
			}
		}
		// Every one of these changes a record, which "overview" says.
		if !strings.Contains(topics, `"overview"`) {
			return false
		}
		if want := steps[step].want; want != "" && !strings.Contains(topics, `"`+want+`"`) || want == "" && (strings.Contains(topics, `"templates"`) || strings.Contains(topics, `"enroll"`)) {
			t.Errorf("step %d says %s, want %q", step, topics, want)
		}
		if step++; step == len(steps) {
			return true
		}
		steps[step].do()
		return false
	})
	if got["templates"] != 1 || got["enroll"] != 2 {
		t.Errorf("%v", got)
	}
}

// The line writes the script to a file and runs that, so it can ask for the code.
func TestTheLineForANewServer(t *testing.T) {
	const script = "#!/bin/sh\nread -r CODE\necho \"got $CODE\"\n"
	line := scriptLine(script)
	if strings.Contains(line, "\n") {
		t.Error("more than one line")
	}
	_, packed, _ := strings.Cut(line, "echo ")
	packed, _, _ = strings.Cut(packed, " |")
	data, err := base64.StdEncoding.DecodeString(packed)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if plain, _ := io.ReadAll(z); string(plain) != script {
		t.Errorf("holds %q", plain)
	}
	bin, tmp := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + tmp}
	cmd.Stdin = strings.NewReader("a code\n")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "got a code\n" {
		t.Errorf("%q, %v", out, err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func settingOf(answer m, key string) m {
	for _, s := range list(answer, "settings") {
		if s["key"] == key {
			return s
		}
	}
	return nil
}

func TestSettingsOfTheApp(t *testing.T) {
	d := newDaemon(t)
	all := d.get("settings/list")
	if len(list(all, "settings")) != len(core.Settings()) {
		t.Errorf("%d settings", len(list(all, "settings")))
	}
	if s := settingOf(all, "transfer-streams"); s["kind"] != "number" || s["min"] != 1.0 || s["value"] != s["default"] {
		t.Errorf("%v", s)
	}
	answer := d.post("settings/save", m{"key": "transfer-streams", "value": 8, "previous": settingOf(all, "transfer-streams")["value"]})
	if answer["restart"] != false || answer["setting"].(m)["value"] != 8.0 {
		t.Errorf("%v", answer)
	}
	d.refused("POST", "settings/save", m{"key": "transfer-streams", "value": 2, "previous": 4}, 409, "conflict")
	d.refused("POST", "settings/save", m{"key": "transfer-streams", "value": 99}, 400, "bad-request")
	d.refused("POST", "settings/save", m{"key": "transfer-streams", "value": []int{1}}, 400, "bad-request")
	d.refused("POST", "settings/save", m{"key": "crypto.algorithm", "value": "rsa"}, 404, "not-found")

	// It counts without a restart, unless the answer says so.
	d.post("settings/save", m{"key": "edit-require-hash", "value": true})
	view, err := d.core.LocalView(core.AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	if !view.FileEditSettings().RequireHash {
		t.Error("the daemon goes on with the old value")
	}
	if got := d.post("settings/save", m{"key": "metrics-interval", "value": "5m"}); got["restart"] != true || got["setting"].(m)["value"] != "5m" {
		t.Errorf("%v", got)
	}
	if got := d.post("settings/save", m{"key": "metrics-interval", "value": "7m"}); !strings.Contains(text(got), `"value":"7m0s"`) || len(list(got["setting"].(m), "choices")) != 6 {
		t.Errorf("a value that is no usual choice: %v", got)
	}

	// Nobody locks the app out by mistake, or opens the port to others.
	off := m{"key": "app.enabled", "value": false}
	d.refused("POST", "settings/save", off, 409, "confirm-required")
	d.refused("POST", "settings/save", m{"key": "listen-address", "value": "0.0.0.0:9555"}, 409, "confirm-required")
	d.post("settings/save", m{"key": "listen-address", "value": "127.0.0.1:9555"})
	d.post("settings/save", m{"key": "app.enabled", "value": true})
	cfg, err := core.LoadConfig(core.ConfigPath(d.core.ConfigDir))
	if err != nil || !cfg.App.EndpointEnabled() || cfg.Runtime.ListenAddress != "127.0.0.1:9555" || cfg.Runtime.FileTransfer.ParallelStreams != 8 {
		t.Errorf("%+v, %v", cfg.Runtime, err)
	}
	if e := d.audited("config.set"); len(e) != 6 || e[0].Target != "transfer-streams" || e[0].Details != `value="8"` {
		t.Errorf("%+v", e)
	}
}

func TestHelpersLeaveChangedFilesAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	d := newDaemon(t)
	agent := func(id string) m {
		t.Helper()
		for _, a := range list(d.get("helpers/agents"), "agents") {
			if a["id"] == id {
				return a
			}
		}
		return nil
	}
	if a := agent("claude"); a["found"] != false || a["state"] != "none" {
		t.Errorf("%v", a)
	}
	mine := filepath.Join(home, ".claude", "commands", "mine.md")
	if err := errors.Join(os.MkdirAll(filepath.Dir(mine), 0o700), os.WriteFile(mine, []byte("mine"), 0o600), os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if a := agent("claude"); a["found"] != true {
		t.Errorf("%v", a)
	}
	install, remove := func(confirmed bool) (int, m) {
		return d.send("POST", "helpers/install", m{"id": "claude", "confirmed": confirmed})
	}, func(confirmed bool) (int, m) {
		return d.send("POST", "helpers/remove", m{"id": "claude", "confirmed": confirmed})
	}
	if code, got := install(false); code != 200 || text(got["copies"]) != "[]" {
		t.Fatalf("%d %v", code, got)
	}
	a := agent("claude")
	if a["state"] != "current" {
		t.Errorf("%v", a)
	}
	program, _ := helpers.Find("claude")
	files, _ := program.Files("")
	command := files[0].Path

	// As an earlier Fleet has written it: nothing of the user's is lost.
	old := "an earlier text"
	if err := os.WriteFile(command, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if agent("claude")["state"] != "changed" {
		t.Error("a change is not seen")
	}
	if code, got := install(false); code != 409 || !strings.Contains(text(got), command) {
		t.Errorf("%d %v", code, got)
	}
	if code, _ := remove(false); code != 409 {
		t.Errorf("removed: %d", code)
	}
	if data, _ := os.ReadFile(command); string(data) != old {
		t.Error("the file was touched")
	}
	code, got := install(true)
	copies, _ := got["copies"].([]any)
	if code != 200 || len(copies) != 1 {
		t.Fatalf("%d %v", code, got)
	}
	if data, _ := os.ReadFile(copies[0].(string)); string(data) != old {
		t.Error("no copy of what was there")
	}
	if code, got := remove(false); code != 200 {
		t.Errorf("%d %v", code, got)
	}
	for _, f := range files {
		if _, err := os.Stat(f.Path); err == nil {
			t.Errorf("%s is still there", f.Path)
		}
	}
	if data, _ := os.ReadFile(mine); string(data) != "mine" {
		t.Error("a file of the user is gone")
	}
	d.refused("POST", "helpers/install", m{"id": "none"}, 404, "not-found")
	if len(d.audited("helper.install")) != 2 || len(d.audited("helper.remove")) != 1 {
		t.Error("changes are missing in the audit log")
	}
}
