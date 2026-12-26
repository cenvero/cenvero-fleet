// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/cenvero/fleet/internal/core"
)

func servers(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("s%02d", i)
	}
	return out
}

func TestExecPutsEqualAnswersTogether(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, name := range servers(5) {
		h.addServer(t, core.ServerRecord{Name: name})
	}
	h.execs.run = func(_ context.Context, server string, req execRequest) execOutcome {
		switch {
		case req.Command != "df -h":
			return execOutcome{Status: execError, Error: "wrong command " + req.Command}
		case server == "s03":
			return execOutcome{Status: execOK, Stdout: "98%\n"}
		case server == "s04":
			return execOutcome{Status: execFailed, ExitCode: 2, Stdout: "40%\n"}
		}
		return execOutcome{Status: execOK, Stdout: "40%\n"}
	}
	started := want[struct {
		ID      string   `json:"id"`
		Servers []string `json:"servers"`
	}](t, h, "POST", "/api/app/exec", map[string]any{"all": true, "command": "df -h"})
	if !slices.Equal(started.Servers, servers(5)) {
		t.Fatalf("runs on %v", started.Servers)
	}

	next := h.stream(t, "/api/app/exec/stream?id="+started.ID)
	groups := map[int]execGroup{}
	members := map[int][]string{}
	lastID := ""
	var done execSummary
	for {
		e, ok := next()
		if !ok {
			t.Fatal("the stream ended without done")
		}
		if e.name == "done" {
			if err := json.Unmarshal([]byte(e.data), &done); err != nil {
				t.Fatal(err)
			}
			break
		}
		lastID = e.id
		switch e.name {
		case "group":
			var g execGroup
			if err := json.Unmarshal([]byte(e.data), &g); err != nil {
				t.Fatal(err)
			}
			groups[g.ID] = g
		case "result":
			var r execResult
			if err := json.Unmarshal([]byte(e.data), &r); err != nil {
				t.Fatal(err)
			}
			if _, known := groups[r.Group]; !known {
				t.Errorf("a result came before its group: %+v", r)
			}
			members[r.Group] = append(members[r.Group], r.Server)
		}
	}
	if _, ok := next(); ok {
		t.Error("an event after done")
	}
	if done.State != execDone || done.Total != 5 || done.Counts[execOK] != 4 || done.Counts[execFailed] != 1 || done.EndedAt.IsZero() {
		t.Errorf("done = %+v", done)
	}
	if len(groups) != 3 || lastID != "8" {
		t.Errorf("%d groups, last event %s; want 3 groups and 5 results", len(groups), lastID)
	}

	detail := want[execDetail](t, h, "GET", "/api/app/exec?id="+started.ID, nil)
	if len(detail.Pending) != 0 || len(detail.Results) != 5 || len(detail.Groups) != 3 {
		t.Fatalf("detail = %+v", detail)
	}
	for _, g := range detail.Groups {
		slices.Sort(g.Servers)
		slices.Sort(members[g.ID])
		if !slices.Equal(g.Servers, members[g.ID]) {
			t.Errorf("group %d has %v, and the stream said %v", g.ID, g.Servers, members[g.ID])
		}
		if g.Stdout == "40%\n" && g.ExitCode == 0 && !slices.Equal(g.Servers, servers(3)) {
			t.Errorf("the common answer is of %v", g.Servers)
		}
	}
	// Going on after a break repeats nothing.
	next = h.stream(t, "/api/app/exec/stream?after=8&id="+started.ID)
	if e, ok := next(); !ok || e.name != "done" {
		t.Errorf("after the last event: %+v", e)
	}
	list := want[struct{ Execs []execSummary }](t, h, "GET", "/api/app/exec", nil)
	if len(list.Execs) != 1 || list.Execs[0].ID != started.ID {
		t.Errorf("list = %+v", list)
	}
}

func TestExecIsBoundedAndCanBeCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var now, most atomic.Int32
		hub := newExecHub(t.Context(), func(ctx context.Context, _ string, _ execRequest) execOutcome {
			if n := now.Add(1); n > most.Load() {
				most.Store(n)
			}
			defer now.Add(-1)
			<-ctx.Done()
			return execOutcome{Status: execError, Error: ctx.Err().Error()}
		}, func() {})
		id, err := hub.start(execRequest{Command: "sleep"}, servers(30))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if now.Load() != execParallel || most.Load() != execParallel {
			t.Fatalf("%d servers at once, %d at most; want %d", now.Load(), most.Load(), execParallel)
		}
		detail, _ := hub.detail(id)
		if detail.State != execRunning || len(detail.Pending) != 30 || hub.running() != 1 {
			t.Fatalf("while it runs: %+v", detail)
		}
		for range maxRunningExec - 1 {
			if _, err := hub.start(execRequest{Command: "sleep"}, servers(1)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := hub.start(execRequest{Command: "one too many"}, servers(1)); !errors.Is(err, errExecBusy) {
			t.Fatalf("one too many: %v", err)
		}
		if found, running := hub.stop(id); !found || !running {
			t.Fatal("it could not be cancelled")
		}
		synctest.Wait()
		detail, _ = hub.detail(id)
		if detail.State != execCancelled || detail.Counts[execCancelled] != 30 || len(detail.Groups) != 1 {
			t.Fatalf("after cancelling: %+v", detail)
		}
		if found, running := hub.stop(id); !found || running {
			t.Error("a finished command was cancelled")
		}
		for _, j := range hub.list() {
			hub.stop(j.ID)
		}
		hub.wait()
	})
}

func TestExecKeepsALimitedHistory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		output := "x"
		hub := newExecHub(t.Context(), func(_ context.Context, server string, _ execRequest) execOutcome {
			return execOutcome{Status: execOK, Stdout: server + output}
		}, func() {})
		run := func(n int) string {
			id, err := hub.start(execRequest{}, servers(n))
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return id
		}
		first := run(1)
		for range maxKeptExec {
			run(1)
		}
		if _, ok := hub.detail(first); ok || len(hub.list()) != maxKeptExec {
			t.Fatalf("%d are kept, the first of them %v", len(hub.list()), ok)
		}
		// Long outputs are cut, but still compared as a whole, and count
		// against the memory for all.
		output = strings.Repeat("y", maxExecOutputBytes)
		big := run(20)
		detail, _ := hub.detail(big)
		if g := detail.Groups[0]; len(detail.Groups) != 20 || !g.Truncated || len(g.Stdout) != maxExecOutputBytes {
			t.Fatalf("%d groups, truncated %v, %d bytes", len(detail.Groups), g.Truncated, len(g.Stdout))
		}
		for range 20 {
			run(20)
		}
		size := 0
		for _, j := range hub.jobs {
			size += j.bytes
		}
		if size > maxKeptExecBytes || len(hub.jobs) != len(hub.order) {
			t.Fatalf("%d bytes are kept in %d commands", size, len(hub.jobs))
		}
	})
}

func TestExecRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	h.addServer(t, core.ServerRecord{Name: "db"})
	if err := core.NewTagStore(h.app.ConfigDir).SetTags("web", map[string]string{"role": "web"}); err != nil {
		t.Fatal(err)
	}
	h.policy = func(command string) error {
		if strings.Contains(command, "mkfs") {
			return &PolicyError{Pattern: "mkfs"}
		}
		if strings.Contains(command, "reboot") {
			return &PolicyError{Pattern: "reboot", Confirm: true}
		}
		if command == "broken policy" {
			return errors.New("the policy cannot be read")
		}
		return nil
	}
	ran := make(chan string, 8)
	h.execs.run = func(_ context.Context, server string, req execRequest) execOutcome {
		ran <- fmt.Sprintf("%s %s %v", server, req.Command, req.Confirm)
		return execOutcome{Status: execOK}
	}
	type m = map[string]any
	const path = "/api/app/exec"
	h.refused(t, "POST", path, m{"servers": []string{"web"}}, 400, "bad-request")
	h.refused(t, "POST", path, m{"command": "id"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"command": "id", "all": true, "expr": "role=web"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"command": "id", "expr": "role=none"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"command": "id", "servers": []string{"web", "nope"}}, 400, "unknown-server")
	h.refused(t, "POST", path, m{"command": "id", "all": true, "timeout_s": -1}, 400, "bad-request")
	h.refused(t, "POST", path, m{"command": strings.Repeat("x", maxExecCommandBytes+1), "all": true}, 413, "too-large")
	h.refused(t, "POST", path, m{"command": "mkfs /dev/sda", "all": true, "confirm": true}, 403, "blocked")
	h.refused(t, "POST", path, m{"command": "broken policy", "all": true, "confirm": true}, 403, "blocked")
	h.refused(t, "POST", path, m{"command": "reboot", "all": true}, 409, "confirm-required")
	h.refused(t, "GET", path+"?id=none", nil, 404, "not-found")
	h.refused(t, "GET", path+"/stream?id=none", nil, 404, "not-found")
	h.refused(t, "POST", path+"/cancel?id=none", nil, 404, "not-found")
	h.refused(t, "GET", path+"/cancel?id=none", nil, 405, "method-not-allowed")
	if len(ran) != 0 {
		t.Fatalf("a refused command ran: %s", <-ran)
	}
	want[map[string]any](t, h, "POST", path, m{"command": "reboot", "expr": "role=web", "confirm": true})
	if got := <-ran; got != "web reboot true" {
		t.Errorf("ran %q", got)
	}
}

func TestExecArguments(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		req  execRequest
		want string
	}{
		{execRequest{Command: "id; ls --all"}, "exec|--json|--|web|id; ls --all"},
		{execRequest{Command: "--help", TimeoutS: 90, Shell: "bash", Login: true, Confirm: true, RequireApproval: true},
			"exec|--json|--timeout|1m30s|--shell|bash|--login|--confirm|--require-approval|--|web|--help"},
		{execRequest{Command: "env", Secrets: []string{"A=@a", "B=@b"}}, "exec|--json|--secret|A=@a|--secret|B=@b|--|web|env"},
		{execRequest{Command: "shown only", approval: "ab12"}, "approve|--yes|--json|--|ab12"},
	} {
		if got := strings.Join(execArgs("web", c.req), "|"); got != c.want {
			t.Errorf("execArgs(%+v) = %s, want %s", c.req, got, c.want)
		}
	}
}

func TestReadExecReply(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		stdout, stderr string
		err            error
		want           execOutcome
	}{
		{`{"server":"a","stdout":"x","exit_code":0}`, "", nil, execOutcome{Status: execOK, Stdout: "x"}},
		{`{"server":"a","stderr":"e","exit_code":3}`, "", nil, execOutcome{Status: execFailed, ExitCode: 3, Stderr: "e"}},
		{`{"server":"a","exit_code":137,"signal":"SIGKILL"}`, "", nil, execOutcome{Status: execFailed, ExitCode: 137, Signal: "SIGKILL"}},
		{`{"server":"a","stdout":"half","timed_out":true,"agent_error":"timed out after 1s"}`, "", nil, execOutcome{Status: execTimeout, Stdout: "half", Error: "timed out after 1s"}},
		{`{"server":"a","agent_error":"connection refused"}`, "", nil, execOutcome{Status: execError, Error: "connection refused"}},
		{`{"server":"a","status":"blocked","error":"by policy"}`, "", errors.New("exit status 1"), execOutcome{Status: execBlocked, Error: "by policy"}},
		{`{"server":"a","status":"staged","approval_id":"ab"}`, "note", nil, execOutcome{Status: execStaged, ApprovalID: "ab"}},
		{"", "Error: fleet is broken\n", errors.New("exit status 1"), execOutcome{Status: execError, Error: "fleet is broken"}},
		{"", "", errors.New("exit status 1"), execOutcome{Status: execError, Error: "exit status 1"}},
		{"garbage", "", nil, execOutcome{Status: execError, Error: "fleet exec gave no result"}},
	} {
		if got := readExecReply([]byte(c.stdout), c.stderr, c.err); got != c.want {
			t.Errorf("%q, %q: %+v, want %+v", c.stdout, c.stderr, got, c.want)
		}
	}
}
