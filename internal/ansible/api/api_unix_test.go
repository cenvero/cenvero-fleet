// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// A program that behaves like ansible-playbook as far as these tests look.
const fakeAnsible = `#!/bin/sh
case "$1" in --version) echo "ansible-playbook [core 2.22.1]"; exit 0;; esac
event() { printf '{"_event":"%s","_timestamp":"2026-12-26T10:00:00Z",%s}\n' "$1" "$2"; }
event v2_playbook_on_play_start '"play":{"name":"P"}'
event v2_playbook_on_task_start '"hosts":{},"task":{"id":"1","name":"T"}'
while [ -e "$HOME/wait" ]; do sleep 0.05; done
event v2_runner_on_ok '"hosts":{"web-01":{"action":"ping","changed":false}},"task":{"id":"1","name":"T"}'
event v2_playbook_on_stats '"stats":{"web-01":{"ok":1}}'
`

type client struct {
	t      *testing.T
	server *httptest.Server
	home   string
	app    *core.App

	mu     sync.Mutex
	topics []string
}

func newClient(t *testing.T) *client {
	t.Helper()
	home := t.TempDir()
	testutil.SetHome(t, home)
	configDir := filepath.Join(home, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if err := app.AddServer(core.ServerRecord{Name: "web-01", Address: "10.0.0.1", Mode: transport.ModeDirect, Port: 2222, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"bin", "books"} {
		if err := os.Mkdir(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c := &client{t: t, home: home, app: app}
	c.write("bin/ansible-playbook", fakeAnsible, 0o700)
	c.write("bin/ansible-doc", "#!/bin/sh\necho '{\"ansible.posix.jsonl\": {\"doc\": {}}}'\n", 0o700)
	c.write("books/site.yml", "- hosts: all\n", 0o600)
	t.Setenv("PATH", filepath.Join(home, "bin")+string(filepath.ListSeparator)+os.Getenv("PATH"))
	api, err := New(app, func(topic string) { c.mu.Lock(); c.topics = append(c.topics, topic); c.mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	c.server = httptest.NewServer(api)
	t.Cleanup(func() { api.Close(); c.server.Close() })
	return c
}

func (c *client) write(name, text string, mode os.FileMode) string {
	c.t.Helper()
	path := filepath.Join(c.home, name)
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		c.t.Fatal(err)
	}
	return path
}

// do sends a request and checks the status; an error's code is in the answer's
// error.code.
func (c *client) do(method, path string, body any, status int) map[string]any {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, c.server.URL+Prefix+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	if response.StatusCode != status {
		c.t.Fatalf("%s %s: %s, want %d\n%s", method, path, response.Status, status, data)
	}
	var answer map[string]any
	if err := json.Unmarshal(data, &answer); err != nil {
		c.t.Fatalf("%s %s: %v\n%s", method, path, err, data)
	}
	return answer
}

func code(answer map[string]any) any { return answer["error"].(map[string]any)["code"] }

func (c *client) waitTopic(topic string) {
	c.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		c.mu.Lock()
		i := slices.Index(c.topics, topic)
		if i >= 0 {
			c.topics = slices.Delete(c.topics, i, i+1)
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
	c.t.Fatalf("no %s event", topic)
}

func TestRunThroughTheAPI(t *testing.T) {
	c := newClient(t)
	site := filepath.Join(c.home, "books", "site.yml")
	run := map[string]any{"playbook": site, "all": true, "vars": map[string]any{"a": 1}}

	if status := c.do("GET", "status", nil, 200); status["ready"] != true || status["install"].(map[string]any)["state"] != "idle" {
		t.Errorf("status: %v", status)
	}
	if got := code(c.do("POST", "runs", run, 400)); got != "bad-request" {
		t.Errorf("a playbook outside the library: %v", got)
	}
	folders := c.do("POST", "library", map[string]any{"path": filepath.Dir(site)}, 200)["folders"].([]any)
	if len(folders) != 1 || len(folders[0].(map[string]any)["playbooks"].([]any)) != 1 {
		t.Fatalf("library: %v", folders)
	}
	c.waitTopic(TopicLibrary)
	if plan := c.do("POST", "check", run, 200); plan["name"] != "site.yml" || plan["confirm_required"] != false || plan["digest"] == "" {
		t.Errorf("check: %v", plan)
	}

	wait := c.write("wait", "", 0o600)
	started := c.do("POST", "runs", run, 202)
	id := started["id"].(string)
	if started["state"] != "running" || started["source"] != "app" {
		t.Fatalf("started: %v", started)
	}
	c.waitTopic(TopicRuns)
	response, err := http.Get(c.server.URL + Prefix + "run/stream?id=" + id + "&after=1")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var events []string
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if name, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
			if events = append(events, name); name == "task" {
				if err := os.Remove(wait); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if !slices.Equal(events, []string{"play", "task", "result", "run"}) {
		t.Errorf("stream: %v", events)
	}
	detail := c.do("GET", "run?id="+id, nil, 200)
	results := detail["plays"].([]any)[0].(map[string]any)["tasks"].([]any)[0].(map[string]any)["results"].([]any)
	if detail["state"] != "succeeded" || len(results) != 1 {
		t.Errorf("detail: %v", detail)
	}
	if list := c.do("GET", "runs?limit=1", nil, 200); len(list["runs"].([]any)) != 1 || list["more"] != false {
		t.Errorf("list: %v", list)
	}
	if got := code(c.do("POST", "run/cancel", map[string]any{"id": id}, 409)); got != "conflict" {
		t.Errorf("cancelling a finished run: %v", got)
	}
	if got := code(c.do("GET", "run?id=nope", nil, 404)); got != "not-found" {
		t.Errorf("unknown run: %v", got)
	}
	if got := code(c.do("GET", "nothing", nil, 404)); got != "not-found" {
		t.Errorf("unknown endpoint: %v", got)
	}

	policy, err := core.NewCmdPolicyStore(c.app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetConfirmPatterns([]string{"ansible run"}); err != nil {
		t.Fatal(err)
	}
	if got := code(c.do("POST", "runs", run, 409)); got != "confirm-required" {
		t.Errorf("a run to confirm: %v", got)
	}
	run["confirm"], run["require_approval"] = true, true
	waiting := c.do("POST", "runs", run, 202)
	if waiting["state"] != "waiting" || waiting["approval_id"] == "" {
		t.Fatalf("staged: %v", waiting)
	}
	if approved := c.do("POST", "run/approve", map[string]any{"id": waiting["id"]}, 202); approved["state"] != "running" {
		t.Errorf("approved: %v", approved)
	}
	waiting = c.do("POST", "runs", run, 202)
	if rejected := c.do("POST", "run/reject", map[string]any{"id": waiting["id"]}, 200); rejected["state"] != "rejected" {
		t.Errorf("rejected: %v", rejected)
	}
	if got := code(c.do("POST", "run/approve", map[string]any{"id": waiting["id"]}, 409)); got != "conflict" {
		t.Errorf("approving a rejected run: %v", got)
	}
	if err := policy.SetDenyPatterns([]string{"ansible run"}); err != nil {
		t.Fatal(err)
	}
	if got := code(c.do("POST", "runs", run, 403)); got != "blocked" {
		t.Errorf("a denied run: %v", got)
	}

	inv := c.do("GET", "inventory?servers=web-01", nil, 200)
	if len(inv["servers"].([]any)) != 1 || len(inv["groups"].([]any)) != 0 || len(inv["unsupported"].([]any)) != 0 {
		t.Errorf("inventory: %v", inv)
	}
	c.do("GET", "inventory", nil, 400)
	if left := c.do("POST", "library/remove", map[string]any{"path": filepath.Dir(site)}, 200)["folders"].([]any); len(left) != 0 {
		t.Errorf("removed: %v", left)
	}
}

// Closing the API, as when the daemon stops, ends the runs it started.
func TestCloseStopsRuns(t *testing.T) {
	c := newClient(t)
	c.do("POST", "library", map[string]any{"path": filepath.Join(c.home, "books")}, 200)
	c.write("wait", "", 0o600)
	id := c.do("POST", "runs", map[string]any{"playbook": filepath.Join(c.home, "books", "site.yml"), "all": true}, 202)["id"].(string)
	api := c.server.Config.Handler.(*API)
	if api.Busy() != 1 || len(api.Routes()) != 14 {
		t.Errorf("busy with %d runs, %d routes", api.Busy(), len(api.Routes()))
	}
	api.Close()
	if run, err := api.engine.Get(id); err != nil || run.State != "canceled" {
		t.Fatalf("%+v, %v", run, err)
	}
}
