// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
)

// withAgents puts real agents in this process behind the servers.
func (c *client) withAgents() {
	c.t.Helper()
	servers, err := c.app.ListServers()
	if err != nil {
		c.t.Fatal(err)
	}
	for _, s := range servers {
		s.Mode, s.Port, s.User, s.Observed.OS = transport.ModeDirect, 2222, "cenvero-agent", "linux"
		if err := c.app.SaveServer(s); err != nil {
			c.t.Fatal(err)
		}
	}
	srv := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(c.home, "host-key"), AuthorizedKeysPath: filepath.Join(c.app.ConfigDir, "keys", "id_ed25519.pub")}
	c.app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		client, server := testutil.NewBufferedConnPair("127.0.0.1:40000", address)
		go func() { _ = srv.ServeConn(server) }()
		return client, nil
	}
}

// until reads a run until it is in that state.
func (c *client) until(id, state string) m {
	c.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		run := c.do("GET", "run?id="+id, nil, 200)
		if run["state"] == state {
			return run
		}
		if time.Now().After(end) || run["ended_at"] != nil {
			c.t.Fatalf("not %s: %v", state, run)
		}
	}
}

type event struct {
	Type   string
	Run    m
	Task   m
	Result m
}

// follow reads the stream of a run to its end.
func (c *client) follow(id string, after string) []event {
	c.t.Helper()
	response, err := http.Get(c.server.URL + Prefix + "run/stream?id=" + id + "&after=" + after)
	if err != nil {
		c.t.Fatal(err)
	}
	defer response.Body.Close()
	var events []event
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			var e event
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				c.t.Fatal(err)
			}
			events = append(events, e)
		}
	}
	return events
}

const shop = `name: Release the shop
hosts: role=web
inputs: {version: {label: Version, default: "4.12"}}
steps:
- {name: Try it, check: "false", apply: 'echo "$version"', rollback: "true"}
- {name: Look, ask: "Is {{version}} fine?"}
- {name: Go, apply: "true"}
`

func TestARunFromStartToEnd(t *testing.T) {
	c := newClient(t)
	c.withAgents()
	path := c.write("fleet/playbooks/shop.yaml", shop)

	plan := c.do("POST", "check", m{"playbook": path}, 200)
	if plan["title"] != "Release the shop" || !slices.Equal(plan["servers"].([]any), []any{"web-01", "web-02"}) || plan["confirm_required"] != false || len(plan["digest"].(string)) != 64 || len(plan["warnings"].([]any)) != 1 {
		t.Errorf("%v", plan)
	}
	c.do("POST", "check", m{"playbook": "shop.yaml"}, 400, "bad-request")
	c.do("POST", "check", m{"playbook": c.write("elsewhere.yaml", shop)}, 400, "bad-request")
	c.do("POST", "check", m{"playbook": path, "servers": []string{"nope"}}, 400, "bad-request")
	c.do("POST", "check", m{"playbook": path, "servers": []string{"web-01"}, "all": true}, 400, "bad-request")
	c.do("POST", "check", m{"playbook": path, "inputs": m{"wersion": "1"}}, 400, "bad-request")
	c.do("POST", "runs", m{"playbook": path, "on_fail": "cry"}, 400, "bad-request")

	run := c.do("POST", "runs", m{"playbook": path, "servers": []string{"web-01"}, "inputs": m{"version": "5"}, "at_once": 1, "on_fail": "rollback"}, 202)
	id := run["id"].(string)
	input := run["inputs"].([]any)[0].(m)
	if run["title"] != "Release the shop" || run["on_fail"] != "rollback" || input["label"] != "Version" || input["value"] != "5" || run["source"] != "app" || len(run["recap"].([]any)) != 1 {
		t.Errorf("%v", run)
	}
	followed := make(chan []event, 1)
	go func() { followed <- c.follow(id, "0") }()
	asking := c.until(id, "asking")
	question := asking["question"].(m)
	if question["text"] != "Is 5 fine?" || !slices.Equal(question["servers"].([]any), []any{"web-01"}) {
		t.Errorf("%v", question)
	}
	tasks := asking["plays"].([]any)[0].(m)["tasks"].([]any)
	if len(tasks) != 3 || tasks[1].(m)["action"] != "ask" || tasks[1].(m)["results"].([]any)[0].(m)["status"] != "running" || len(tasks[2].(m)["results"].([]any)) != 0 {
		t.Errorf("%v", tasks)
	}
	if listed := c.do("GET", "runs", nil, 200)["runs"].([]any)[0].(m); listed["state"] != "asking" || listed["question"].(m)["text"] != "Is 5 fine?" {
		t.Errorf("%v", listed)
	}
	c.do("POST", "run/answer", m{"id": id}, 400, "bad-request")
	if answered := c.do("POST", "run/answer", m{"id": id, "yes": true}, 200); answered["state"] == "asking" {
		t.Errorf("%v", answered)
	}
	c.until(id, "succeeded")
	c.do("POST", "run/answer", m{"id": id, "yes": true}, 409, "conflict")
	c.do("POST", "run/cancel", m{"id": id}, 409, "conflict")
	c.do("GET", "run?id=20260101-000000-00000000", nil, 404, "not-found")

	var seen []string
	events := <-followed
	for _, e := range events {
		if e.Result != nil {
			seen = append(seen, e.Result["status"].(string))
		}
	}
	if !slices.Equal(seen, []string{"running", "changed", "running", "ok", "running", "changed"}) || events[len(events)-1].Run["state"] != "succeeded" {
		t.Errorf("results %v, the end %v", seen, events[len(events)-1])
	}
	if last := c.do("GET", "library", nil, 200)["folders"].([]any)[0].(m)["playbooks"].([]any)[0].(m)["last_run"].(m); last["id"] != id || last["state"] != "succeeded" {
		t.Errorf("%v", last)
	}
	c.mu.Lock()
	n := 0
	for _, topic := range c.topics {
		if topic == TopicRuns {
			n++
		}
	}
	c.mu.Unlock()
	if n < 4 { // begun, asked, answered, ended
		t.Errorf("%d times playbooks.runs", n)
	}

	trial := c.do("POST", "runs", m{"playbook": path, "check": true}, 202)
	if done := c.until(trial["id"].(string), "succeeded"); done["check"] != true || !strings.Contains(done["plays"].([]any)[0].(m)["tasks"].([]any)[0].(m)["results"].([]any)[0].(m)["message"].(string), "Would") {
		t.Errorf("%v", done)
	}
	// Stopped while it asks.
	run = c.do("POST", "runs", m{"playbook": path, "servers": []string{"web-01"}}, 202)
	c.until(run["id"].(string), "asking")
	c.do("POST", "run/cancel", m{"id": run["id"]}, 202)
	c.until(run["id"].(string), "canceled")
}

func TestApprovingAndThePolicy(t *testing.T) {
	c := newClient(t)
	c.withAgents()
	path := c.write("fleet/playbooks/a.yaml", "name: A\nsteps:\n- {name: a, apply: echo hello}\n")
	body := m{"playbook": path, "servers": []string{"web-01"}, "require_approval": true}
	run := c.do("POST", "runs", body, 202)
	if run["state"] != "waiting" || run["approval_id"] == nil {
		t.Fatalf("%v", run)
	}
	c.do("POST", "run/approve", m{"id": run["id"]}, 202)
	c.until(run["id"].(string), "succeeded")
	c.do("POST", "run/approve", m{"id": run["id"]}, 409, "conflict")
	run = c.do("POST", "runs", body, 202)
	if rejected := c.do("POST", "run/reject", m{"id": run["id"]}, 200); rejected["state"] != "rejected" {
		t.Errorf("%v", rejected)
	}
	run = c.do("POST", "runs", body, 202)
	c.write("fleet/playbooks/a.yaml", "name: A\nsteps:\n- {name: a, apply: echo other}\n")
	shown, _ := c.do("GET", "run?id="+run["id"].(string), nil, 200)["requested"].(map[string]any)
	if text, _ := shown["playbook"].(string); !strings.Contains(text, "echo hello") || shown["changed"] != true || shown["folder"] == "" {
		t.Errorf("%v", shown)
	}
	c.do("POST", "run/reject", m{"id": run["id"]}, 200)

	policy, err := core.NewCmdPolicyStore(c.app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetConfirmPatterns([]string{"echo"}); err != nil {
		t.Fatal(err)
	}
	body = m{"playbook": path, "servers": []string{"web-01"}}
	if plan := c.do("POST", "check", body, 200); plan["confirm_required"] != true || plan["confirm_reason"] == nil {
		t.Errorf("%v", plan)
	}
	c.do("POST", "runs", body, 409, "confirm-required")
	body["confirm"] = true
	c.until(c.do("POST", "runs", body, 202)["id"].(string), "succeeded")
	if err := policy.SetDenyPatterns([]string{"echo"}); err != nil {
		t.Fatal(err)
	}
	c.do("POST", "runs", body, 403, "blocked")
	c.do("POST", "check", body, 403, "blocked")
}
