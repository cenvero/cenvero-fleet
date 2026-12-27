// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestServerDetailsHoldNoSecrets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{
		Name: "web", Address: "192.0.2.10", Mode: transport.ModeDirect, Port: 2222, User: "root",
		KeyPath: "/home/ada/.ssh/id_web", EnrollSecret: "enrol-me",
		Agent:    core.AgentInstall{Managed: true, LoginKey: "/home/ada/.ssh/login", LastError: "cannot read /home/ada/.ssh/login"},
		Observed: core.ServerObservation{Reachable: true},
		Services: []core.ServiceRecord{{Name: "nginx.service", ActiveState: "active", LogPath: "/var/log/nginx.log"}},
	})
	audit(t, h.app, "exec.run", "web", `command="uptime" exit_code=0`)
	code, body := h.do(t, "GET", "/api/app/server?name=web", nil)
	var got struct {
		Server   struct{ Name, Status string }
		Record   serverDetails
		Services []serviceInfo
		Events   []Event
	}
	if err := json.Unmarshal(body, &got); err != nil || code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got.Server.Name != "web" || got.Server.Status != "online" || got.Record.Port != 2222 || !got.Record.AgentManaged ||
		len(got.Services) != 1 || !got.Services[0].Tracked || len(got.Events) != 1 {
		t.Errorf("details %s", body)
	}
	for _, secret := range []string{"enrol-me", "/home/ada", "enroll", "key_path", "login_key"} {
		if strings.Contains(string(body), secret) {
			t.Errorf("the answer holds %q: %s", secret, body)
		}
	}
	h.refused(t, "GET", "/api/app/server?name=none", nil, 404, "unknown-server")
	h.refused(t, "GET", "/api/app/server", nil, 400, "bad-request")
}

func TestServices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web", Services: []core.ServiceRecord{{Name: "nginx.service", ActiveState: "failed", Critical: true}}})
	type answer struct {
		Live     bool
		Error    string
		Services []serviceInfo
	}
	got := want[answer](t, h, "GET", "/api/app/services?server=web", nil)
	if got.Live || got.Error == "" || len(got.Services) != 1 || !got.Services[0].Failed || !got.Services[0].Critical {
		t.Fatalf("a server that does not answer: %+v", got)
	}

	var asked []string
	state := "failed"
	h.mu.Lock()
	h.agent = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		asked = append(asked, env.Action)
		switch env.Action {
		case "service.list":
			return proto.Envelope{Payload: []proto.ServiceInfo{{Name: "nginx.service", ActiveState: state}, {Name: "cron.service", ActiveState: "active"}}}, nil
		case "service.control":
			state = "active"
			return proto.Envelope{Payload: proto.ServiceInfo{Name: "nginx.service", ActiveState: state}}, nil
		case "shell.exec":
			return proto.Envelope{Payload: proto.ExecResult{ExitCode: 1, Stderr: "Failed to enable unit"}}, nil
		}
		return proto.Envelope{}, errors.New("unexpected " + env.Action)
	}
	h.policy = func(command string) error {
		if command == "systemctl stop nginx.service" {
			return &PolicyError{Pattern: "systemctl stop"}
		}
		if command == "systemctl restart nginx.service" {
			return &PolicyError{Pattern: "restart", Confirm: true}
		}
		return nil
	}
	h.mu.Unlock()
	if got = want[answer](t, h, "GET", "/api/app/services?server=web", nil); !got.Live || len(got.Services) != 2 || !got.Services[0].Tracked || got.Services[1].Tracked {
		t.Fatalf("live services: %+v", got)
	}
	type m = map[string]any
	const path = "/api/app/services"
	h.refused(t, "POST", path, m{"server": "web", "unit": "nginx.service", "action": "stop"}, 403, "blocked")
	h.refused(t, "POST", path, m{"server": "web", "unit": "nginx.service", "action": "restart"}, 409, "confirm-required")
	h.refused(t, "POST", path, m{"server": "web", "unit": "nginx.service", "action": "destroy"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"server": "web", "unit": "--now nginx; reboot", "action": "start"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"server": "none", "unit": "nginx.service", "action": "start"}, 404, "unknown-server")
	h.refused(t, "POST", path, m{"server": "web", "unit": "nginx.service", "action": "enable"}, 502, "failed")
	if slices.Contains(asked, "service.control") {
		t.Fatal("a refused action reached the server")
	}
	done := want[struct{ Service serviceInfo }](t, h, "POST", path, m{"server": "web", "unit": "nginx.service", "action": "restart", "confirm": true})
	if done.Service.ActiveState != "active" || done.Service.Failed {
		t.Errorf("after the restart: %+v", done)
	}
}

func TestLogStream(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(o *Options) {
		o.Journal = func(ctx context.Context, _ *core.App, server, unit, search string, lines int, out io.Writer) error {
			fmt.Fprintf(out, "%s %s %q %d\nsecond li", server, unit, search, lines)
			_, _ = io.WriteString(out, "ne\n")
			if unit == "open.service" {
				<-ctx.Done()
				return ctx.Err()
			}
			return errors.New("no journal files were found")
		}
	})
	h.addServer(t, core.ServerRecord{Name: "web", Services: []core.ServiceRecord{{Name: "app.service"}}})
	next := h.stream(t, "/api/app/logs/stream?server=web&unit=app.service&search=x&lines=7")
	if e, _ := next(); e.name != "source" || !strings.Contains(e.data, `"journal"`) {
		t.Fatalf("first event %+v", e)
	}
	var lines []string
	for {
		e, ok := next()
		if !ok {
			t.Fatal("no end")
		}
		if e.name == "end" {
			if !strings.Contains(e.data, "no journal files were found") {
				t.Errorf("end %s", e.data)
			}
			break
		}
		var batch struct{ Lines []string }
		if err := json.Unmarshal([]byte(e.data), &batch); err != nil || e.name != "lines" {
			t.Fatalf("event %+v", e)
		}
		lines = append(lines, batch.Lines...)
	}
	if !slices.Equal(lines, []string{`web app.service "x" 7`, "second line"}) {
		t.Errorf("lines %q", lines)
	}
	h.refused(t, "GET", "/api/app/logs/stream?server=web&unit=app.service&source=file", nil, 404, "not-found")
	h.refused(t, "GET", "/api/app/logs/stream?server=web&unit=$(reboot)", nil, 400, "bad-request")
	h.refused(t, "GET", "/api/app/logs/stream?server=none&unit=x", nil, 404, "unknown-server")

	// The daemon's end ends a stream that is open.
	next = h.stream(t, "/api/app/logs/stream?server=web&unit=open.service")
	if e, _ := next(); e.name != "source" {
		t.Fatalf("first event %+v", e)
	}
	h.stop()
	for {
		if _, ok := next(); !ok {
			break
		}
	}
}

func TestLogLinesNobodyReadsAreDropped(t *testing.T) {
	t.Parallel()
	q := &lineQueue{wake: make(chan struct{}, 1)}
	for i := range maxPendingLines + 5 {
		fmt.Fprintf(q, "line %d\r\n", i)
	}
	lines, dropped := q.take()
	if len(lines)+dropped != maxPendingLines+5 || dropped == 0 || lines[len(lines)-1] != fmt.Sprintf("line %d", maxPendingLines+4) {
		t.Errorf("%d lines and %d dropped; the last is %q", len(lines), dropped, lines[len(lines)-1])
	}
	if lines, dropped := q.take(); len(lines) != 0 || dropped != 0 {
		t.Errorf("a second time: %d lines, %d dropped", len(lines), dropped)
	}
}

// Lines come in any pieces, and one large piece takes no longer than many small
// ones.
func TestLogLinesInAnyPieces(t *testing.T) {
	t.Parallel()
	q := &lineQueue{wake: make(chan struct{}, 1)}
	long := strings.Repeat("x", 3*maxLogLineBytes)
	for _, piece := range []string{"one\r\ntw", "o\n\n-- No ", "entries --\nth", "", "ree\n", long, long, "\nfour\nnot yet"} {
		if n, err := q.Write([]byte(piece)); n != len(piece) || err != nil {
			t.Fatal(n, err)
		}
	}
	lines, _ := q.take()
	if want := []string{"one", "two", "", "three", long[:maxLogLineBytes], "four"}; !slices.Equal(lines, want) {
		t.Errorf("%d lines: %.100q", len(lines), lines)
	}
	testutil.Within(t, 20*time.Second, func() {
		_, _ = q.Write(bytes.Repeat([]byte("\n"), 8<<20))
	})
	if lines, dropped := q.take(); len(lines)+dropped != 8<<20 {
		t.Errorf("%d lines and %d dropped", len(lines), dropped)
	}
}

func TestApprovals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	approvals := core.NewApprovalStore(h.app.ConfigDir)
	stage := func(command string) string {
		t.Helper()
		id, err := approvals.StageRequest("web", command, 0, nil, core.ApprovalOrigin{Operator: "token:ci", TokenHash: "secret-hash"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, second := stage("reboot"), stage("echo a\rb")
	code, body := h.do(t, "GET", "/api/app/approvals", nil)
	var list struct{ Approvals []approvalInfo }
	if err := json.Unmarshal(body, &list); err != nil || code != 200 || len(list.Approvals) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(string(body), "secret-hash") {
		t.Errorf("the token's hash is in the answer: %s", body)
	}
	for _, a := range list.Approvals {
		if a.Unusual != (a.ID == second) || a.RequestedBy != "token:ci" {
			t.Errorf("approval %+v", a)
		}
	}

	const path = "/api/app/approvals"
	type m = map[string]any
	h.refused(t, "POST", path, m{"id": "none", "decision": "approve"}, 404, "not-found")
	h.refused(t, "POST", path, m{"id": first, "decision": "maybe"}, 400, "bad-request")
	rejected := want[struct{ Approval approvalInfo }](t, h, "POST", path, m{"id": first, "decision": "reject", "reason": "not today"})
	if rejected.Approval.Status != core.ApprovalRejected {
		t.Errorf("rejected: %+v", rejected)
	}
	entries, _ := h.app.AuditEntries()
	if last := entries[len(entries)-1]; last.Action != "approval.reject" || !strings.Contains(last.Details, `reason="not today"`) {
		t.Errorf("audit entry %+v", last)
	}
	h.refused(t, "POST", path, m{"id": first, "decision": "approve"}, 409, "not-pending")

	approved := want[struct {
		ExecID string `json:"exec_id"`
	}](t, h, "POST", path, m{"id": second, "decision": "approve"})
	next := h.stream(t, "/api/app/exec/stream?id="+approved.ExecID)
	for {
		e, ok := next()
		if !ok || e.name == "done" {
			break
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.commands) != 1 || strings.Join(h.commands[0], " ") != "approve --yes --json -- "+second {
		t.Errorf("ran %q", h.commands)
	}
}

func TestUpdates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := want[map[string]any](t, h, "GET", "/api/app/updates", nil)
	if got["available"] != false || got["channel"] != "stable" || got["can_apply"] != true || got["command"] != "fleet update apply" || got["managed_by"] != "" {
		t.Errorf("updates = %v", got)
	}
}
