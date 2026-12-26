// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/pkg/proto"
)

type m = map[string]any

var quick = taskTimes{
	Poll: 20 * time.Millisecond, MaxPoll: 50 * time.Millisecond, Silence: time.Minute,
	RestartPoll: 10 * time.Millisecond, RestartLimit: 400 * time.Millisecond, Answer: 5 * time.Second,
}

func withTimes(times taskTimes) func(*Options) { return func(o *Options) { o.times = times } }

func (h *harness) startTask(t *testing.T, body m) string {
	t.Helper()
	return want[struct{ ID string }](t, h, "POST", "/api/app/tasks/run", body).ID
}

func (h *harness) task(t *testing.T, id string) taskDetail {
	t.Helper()
	return want[taskDetail](t, h, "GET", "/api/app/tasks/run?id="+id, nil)
}

// awaitTask follows a run to its end and returns it as it is then.
func (h *harness) awaitTask(t *testing.T, id string) taskDetail {
	t.Helper()
	next := h.stream(t, "/api/app/tasks/stream?id="+id)
	for {
		e, ok := next()
		if !ok {
			t.Fatal("the stream ended without done")
		}
		if e.name == "done" {
			return h.task(t, id)
		}
	}
}

// awaitSummary waits until the only server of a run is at that point.
func (h *harness) awaitSummary(t *testing.T, id, summary string) {
	t.Helper()
	next := h.stream(t, "/api/app/tasks/stream?id="+id)
	for {
		e, ok := next()
		var r taskResult
		if !ok || e.name != "result" || json.Unmarshal([]byte(e.data), &r) != nil {
			t.Fatalf("%q never came: %+v", summary, e)
		}
		if r.Summary == summary {
			return
		}
	}
}

func linux(name string) core.ServerRecord {
	return core.ServerRecord{Name: name, Observed: core.ServerObservation{OS: "linux", Reachable: true}}
}

func TestTaskCatalogAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := want[struct{ Tasks []tasks.Task }](t, h, "GET", "/api/app/tasks/catalog", nil)
	if len(got.Tasks) != 8 || got.Tasks[1].ID != tasks.InstallUpdates || got.Tasks[1].Confirm == "" || got.Tasks[3].Params[1].Choices[2].ID != "restart" {
		t.Errorf("catalog = %+v", got)
	}
	hello := want[helloAnswer](t, h, "GET", "/api/app/hello", nil)
	if !slices.Contains(hello.Features, "tasks") {
		t.Errorf("features = %v", hello.Features)
	}
}

func TestTaskRunsWithACommand(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("a"))
	h.addServer(t, linux("b"))
	h.addServer(t, linux("c"))
	h.execs.run = func(_ context.Context, server string, req execRequest) execOutcome {
		if id, ok := tasks.Identify(req.Command); !ok || id != tasks.Compare || req.TimeoutS == 0 {
			return execOutcome{Status: execError, Error: "wrong command " + req.Command}
		}
		switch server {
		case "b":
			return execOutcome{Status: execError, Error: "dial tcp 192.0.2.1:2222: connect: connection refused"}
		case "c":
			return execOutcome{Status: execBlocked, Error: `command blocked by cmd-policy deny pattern "uname"`}
		}
		return execOutcome{Status: execOK, Stdout: "fleet:root=0\nfleet:text=6.12.1\n"}
	}
	id := h.startTask(t, m{"task": "compare", "all": true, "params": m{"what": "kernel"}})
	got := h.awaitTask(t, id)
	if got.State != execDone || got.Task != "compare" || got.Title != "Compare" || got.Params["what"] != "kernel" || got.Total != 3 || got.EndedAt.IsZero() {
		t.Errorf("run = %+v", got)
	}
	text := fmt.Sprintf("%+v", got.Results)
	for i, w := range []taskResult{
		{Server: "a", State: tasks.Done, Summary: "6.12.1", Value: map[string]any{"text": "6.12.1"}},
		{Server: "b", State: tasks.Failed, Summary: "No answer", Details: "dial tcp 192.0.2.1:2222: connect: connection refused"},
		{Server: "c", State: tasks.Refused, Summary: "The command policy does not allow it", Details: `command blocked by cmd-policy deny pattern "uname"`},
	} {
		if fmt.Sprint(got.Results[i]) != fmt.Sprint(w) {
			t.Errorf("result %d of %s; want %+v", i, text, w)
		}
	}
	runs := want[struct{ Runs []m }](t, h, "GET", "/api/app/tasks/runs", nil)
	if len(runs.Runs) != 1 || runs.Runs[0]["id"] != id || runs.Runs[0]["results"] != nil {
		t.Errorf("runs = %+v", runs)
	}
	// A stream starts with every server and goes on where one broke off.
	next := h.stream(t, "/api/app/tasks/stream?id="+id)
	last := ""
	for range 3 {
		e, _ := next()
		last = e.id
	}
	if e, ok := next(); !ok || e.name != "done" || strings.Contains(e.data, "results") {
		t.Errorf("after the results: %+v", e)
	}
	if e, ok := h.stream(t, "/api/app/tasks/stream?after="+last+"&id="+id)(); !ok || e.name != "done" {
		t.Errorf("after the last result: %+v", e)
	}
}

func TestTaskRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("web"))
	windows := linux("win")
	windows.Observed.OS = "windows"
	h.addServer(t, windows)
	h.policy = func(command string) error {
		switch {
		case strings.Contains(command, "zoneinfo"):
			return &PolicyError{Pattern: "zoneinfo"}
		case strings.Contains(command, "systemctl stop"):
			return &PolicyError{Pattern: "systemctl stop", Confirm: true}
		}
		return nil
	}
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		t.Error("a refused task ran")
		return execOutcome{Status: execError}
	}
	const path = "/api/app/tasks/run"
	web := []string{"web"}
	h.refused(t, "POST", path, m{"task": "dance", "servers": web}, 400, "bad-request")
	h.refused(t, "POST", path, m{"task": "compare", "servers": web}, 400, "bad-request")
	h.refused(t, "POST", path, m{"task": "check-updates"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"task": "check-updates", "servers": []string{"nope"}}, 400, "unknown-server")
	h.refused(t, "POST", path, m{"task": "service", "servers": web, "params": m{"unit": "a;b", "action": "stop"}}, 400, "bad-request")
	h.refused(t, "POST", path, m{"task": "compare", "servers": web, "params": m{"what": "timezone"}, "confirm": true}, 403, "blocked")
	h.refused(t, "POST", path, m{"task": "service", "servers": web, "params": m{"unit": "nginx", "action": "stop"}}, 409, "confirm-required")
	h.refused(t, "POST", path, m{"task": "install-updates", "servers": web}, 409, "confirm-required")
	h.refused(t, "POST", path, m{"task": "restart", "servers": web}, 409, "confirm-required")
	h.refused(t, "POST", path, m{"task": "install-updates", "servers": web, "confirm": true, "require_approval": true}, 400, "bad-request")
	h.refused(t, "GET", path+"?id=none", nil, 404, "not-found")
	h.refused(t, "GET", "/api/app/tasks/stream?id=none", nil, 404, "not-found")
	h.refused(t, "POST", "/api/app/tasks/cancel?id=none", nil, 404, "not-found")

	got := h.awaitTask(t, h.startTask(t, m{"task": "open-port", "servers": []string{"win"}, "params": m{"port": "443"}}))
	if r := got.Results[0]; r.State != tasks.Refused || r.Summary != "Not possible on Windows" || got.Title != "Open port 443" || got.Params["port"] != "443" {
		t.Errorf("a port on Windows: %+v", got)
	}
}

func TestTaskWaitsForApproval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("web"))
	h.execs.run = func(_ context.Context, _ string, req execRequest) execOutcome {
		if !req.RequireApproval {
			return execOutcome{Status: execError, Error: "it was to wait"}
		}
		return execOutcome{Status: execStaged, ApprovalID: "ab12"}
	}
	got := h.awaitTask(t, h.startTask(t, m{"task": "check-updates", "servers": []string{"web"}, "require_approval": true}))
	if r := got.Results[0]; r.State != taskApproval || r.ApprovalID != "ab12" {
		t.Errorf("%+v", got)
	}
}

func TestCancelledTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, name := range servers(execParallel + 3) {
		h.addServer(t, linux(name))
	}
	var running atomic.Int32
	h.execs.run = func(ctx context.Context, _ string, _ execRequest) execOutcome {
		running.Add(1)
		<-ctx.Done()
		return execOutcome{Status: execError, Error: "signal: interrupt"}
	}
	id := h.startTask(t, m{"task": "disk-space", "all": true})
	for running.Load() < execParallel {
		time.Sleep(time.Millisecond)
	}
	if busy := want[helloAnswer](t, h, "GET", "/api/app/hello", nil).Busy; busy.Tasks != 1 {
		t.Errorf("busy = %+v", busy)
	}
	want[m](t, h, "POST", "/api/app/tasks/cancel?id="+id, nil)
	got := h.awaitTask(t, id)
	if got.State != taskCancelled || got.Counts[taskCancelled] != execParallel+3 || running.Load() != execParallel {
		t.Errorf("%+v, %d ran", got.taskSummary, running.Load())
	}
	h.refused(t, "POST", "/api/app/tasks/cancel?id="+id, nil, 409, "conflict")
}

// envelope is an agent's answer.
func envelope(payload any) (proto.Envelope, error) { return proto.Envelope{Payload: payload}, nil }

func TestServiceTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("web"))
	h.agent = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		p, err := proto.DecodePayload[proto.ServiceActionPayload](env.Payload)
		if err != nil || env.Action != "service.control" {
			return proto.Envelope{}, fmt.Errorf("%s: %v", env.Action, err)
		}
		switch p.Service {
		case "none.service":
			return proto.Envelope{Error: &proto.Error{Code: "service_control_failed", Message: "Failed to restart none.service: Unit none.service not found."}}, nil
		case "ssh.service":
			return proto.Envelope{Error: &proto.Error{Code: "service_control_failed", Message: "Failed to restart ssh.service: Access denied"}}, nil
		case "bad.service":
			return envelope(proto.ServiceInfo{Name: p.Service, ActiveState: "failed"})
		}
		return envelope(proto.ServiceInfo{Name: p.Service, ActiveState: "active", SubState: "running"})
	}
	for unit, w := range map[string][2]string{
		"nginx.service": {tasks.Done, "nginx was restarted"},
		"none.service":  {tasks.Failed, "There is no service none"},
		"ssh.service":   {tasks.Failed, tasks.NeedsRoot},
		"bad.service":   {tasks.Failed, "bad was restarted, but does not run"},
	} {
		got := h.awaitTask(t, h.startTask(t, m{"task": "service", "servers": []string{"web"}, "params": m{"unit": unit, "action": "restart"}}))
		if r := got.Results[0]; r.State != w[0] || r.Summary != w[1] || got.Title != "Restart "+strings.TrimSuffix(unit, ".service") {
			t.Errorf("%s: %+v", unit, got)
		}
	}
	events, _, err := h.eventsSince(time.Now().Add(-time.Hour), "web")
	if err != nil || !slices.ContainsFunc(events, func(e Event) bool { return e.Title == "Restarted nginx" && e.Detail == "" }) ||
		!slices.ContainsFunc(events, func(e Event) bool { return e.Title == "Restarted ssh (failed)" }) {
		t.Errorf("history: %+v, %v", events, err)
	}
}

// computer is a server that restarts: for some time it still runs, then it does
// not answer, then it runs a new start of its system.
type computer struct {
	down, up atomic.Int64 // when, in Unix nanoseconds; 0 is never
}

func (c *computer) answer(_ string, env proto.Envelope) (proto.Envelope, error) {
	p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
	if err != nil || env.Action != "shell.exec" || p.Command != tasks.BootID("linux") {
		return proto.Envelope{}, fmt.Errorf("unexpected %s %s", env.Action, p.Command)
	}
	now, boot := time.Now().UnixNano(), "first"
	if down := c.down.Load(); down != 0 && now >= down {
		if up := c.up.Load(); up == 0 || now < up {
			return proto.Envelope{}, errors.New("dial tcp: connect: no route to host")
		}
		boot = "second"
	}
	return envelope(proto.ExecResult{Stdout: "fleet:boot=" + boot + "\n"})
}

func TestRestartTask(t *testing.T) {
	t.Parallel()
	const ms = int64(time.Millisecond)
	for name, c := range map[string]struct {
		outcome      execOutcome
		down, up     int64 // after it was told to
		state, words string
	}{
		"goes and comes back":             {outcome: execOutcome{Status: execOK}, down: 40 * ms, up: 120 * ms, state: tasks.Done, words: "Back after 1 second"},
		"goes before it has answered":     {outcome: execOutcome{Status: execError, Error: "EOF"}, down: 1, up: 80 * ms, state: tasks.Done, words: "Back after 1 second"},
		"never comes back":                {outcome: execOutcome{Status: execOK}, down: 20 * ms, state: tasks.Failed, words: "No answer since the restart"},
		"answers, but did not restart":    {outcome: execOutcome{Status: execOK}, state: tasks.Failed, words: "It did not restart"},
		"may not be restarted":            {outcome: execOutcome{Status: execFailed, ExitCode: 77, Stdout: "fleet:root=0\nfleet:error=root\n"}, state: tasks.Refused, words: tasks.NeedsRoot},
		"the policy blocks it afterwards": {outcome: execOutcome{Status: execBlocked, Error: "deny"}, state: tasks.Refused, words: "The command policy does not allow it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			times := quick
			if c.up != 0 {
				times.RestartLimit = 20 * time.Second
			}
			h := newHarness(t, withTimes(times))
			h.addServer(t, linux("web"))
			var pc computer
			h.agent = pc.answer
			h.execs.run = func(_ context.Context, _ string, req execRequest) execOutcome {
				if id, _ := tasks.Identify(req.Command); id != tasks.Restart || !req.Confirm {
					return execOutcome{Status: execBlocked, Error: "wrong command"}
				}
				now := time.Now().UnixNano()
				if c.up != 0 {
					pc.up.Store(now + c.up)
				}
				if c.down != 0 {
					pc.down.Store(now + c.down)
				}
				return c.outcome
			}
			got := h.awaitTask(t, h.startTask(t, m{"task": "restart", "servers": []string{"web"}, "confirm": true}))
			if r := got.Results[0]; r.State != c.state || r.Summary != c.words {
				t.Errorf("%+v; want %s, %q", r, c.state, c.words)
			}
		})
	}
}

func TestRestartOfAServerThatIsOffIsNotTried(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("web"))
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		t.Error("it was told to restart")
		return execOutcome{Status: execError}
	}
	got := h.awaitTask(t, h.startTask(t, m{"task": "restart", "servers": []string{"web"}, "confirm": true}))
	if r := got.Results[0]; r.State != tasks.Failed || r.Summary != "No answer" {
		t.Errorf("%+v", r)
	}
}

func TestRestartIsFollowedByTheNextDaemon(t *testing.T) {
	t.Parallel()
	daemon := newController(t)
	times := quick
	times.RestartLimit = time.Minute
	h := newHarnessOn(t, daemon, withTimes(times))
	h.addServer(t, linux("web"))
	h.addServer(t, linux("later"))
	var pc computer
	h.agent = pc.answer
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		pc.down.Store(time.Now().UnixNano())
		return execOutcome{Status: execOK}
	}
	id := h.startTask(t, m{"task": "restart", "servers": []string{"web"}, "confirm": true})
	for pc.down.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := h.busy(); err.Tasks != 0 {
		t.Errorf("a restart that is under way does not need the daemon: %+v", err)
	}
	h.shutDown()

	h = newHarnessOn(t, daemon, withTimes(times))
	if got := h.task(t, id); got.State != taskRunning || got.Results[0].State != taskRunning || got.Results[0].Summary != "Restarting" {
		t.Fatalf("after the daemon restarted: %+v", got)
	}
	h.mu.Lock()
	h.agent = pc.answer
	h.mu.Unlock()
	pc.up.Store(time.Now().UnixNano())
	if got := h.awaitTask(t, id); got.Results[0].State != tasks.Done || !strings.HasPrefix(got.Results[0].Summary, "Back") {
		t.Errorf("%+v", got)
	}
}

func TestWhatNeededTheDaemonIsReportedAsUnknown(t *testing.T) {
	t.Parallel()
	daemon := newController(t)
	h := newHarnessOn(t, daemon)
	for _, name := range servers(execParallel + 1) {
		h.addServer(t, linux(name))
	}
	var running atomic.Int32
	h.execs.run = func(ctx context.Context, _ string, _ execRequest) execOutcome {
		running.Add(1)
		<-ctx.Done()
		return execOutcome{Status: execError, Error: ctx.Err().Error()}
	}
	id := h.startTask(t, m{"task": "check-updates", "all": true})
	for running.Load() < execParallel {
		time.Sleep(time.Millisecond)
	}
	h.shutDown()
	h = newHarnessOn(t, daemon)
	got := h.task(t, id)
	if got.State != taskCancelled || got.Counts[tasks.Failed] != execParallel || got.Counts[taskCancelled] != 1 || got.EndedAt.IsZero() || !strings.Contains(got.Results[0].Summary, "stopped before") {
		t.Errorf("%+v", got)
	}
}

func TestTasksThatAreRemembered(t *testing.T) {
	t.Parallel()
	daemon := newController(t)
	h := newHarnessOn(t, daemon)
	h.addServer(t, linux("web"))
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		return execOutcome{Status: execOK, Stdout: "fleet:text=UTC\n"}
	}
	var first, last string
	for i := range maxKeptTasks + 2 {
		last = h.startTask(t, m{"task": "compare", "servers": []string{"web"}, "params": m{"what": "timezone"}})
		h.awaitTask(t, last)
		if i == 0 {
			first = last
		}
	}
	h.refused(t, "GET", "/api/app/tasks/run?id="+first, nil, 404, "not-found")
	files, err := os.ReadDir(filepath.Join(daemon.ConfigDir, "data", "tasks"))
	if err != nil || len(files) != maxKeptTasks {
		t.Errorf("%d files, %v", len(files), err)
	}
	h.shutDown()
	if err := os.WriteFile(filepath.Join(daemon.ConfigDir, "data", "tasks", "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h = newHarnessOn(t, daemon)
	runs := want[struct{ Runs []taskSummary }](t, h, "GET", "/api/app/tasks/runs", nil).Runs
	if len(runs) != maxKeptTasks || runs[0].ID != last || h.task(t, last).Results[0].Summary != "UTC" {
		t.Errorf("%d runs, the newest %+v", len(runs), runs[0])
	}
}

// shellServer answers shell.exec with a real shell, in which the programs of
// dir come first.
type shellServer struct {
	dir string
	off atomic.Bool
}

func newShellServer(t *testing.T, programs map[string]string) *shellServer {
	t.Helper()
	testutil.NeedPOSIXShell(t)
	s := &shellServer{dir: t.TempDir()}
	for name, script := range programs {
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte("#!/bin/sh\nBOX="+s.dir+"\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	return s
}

func (s *shellServer) exec(ctx context.Context, command string) proto.ExecResult {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command) // #nosec G204 -- fleet's own command
	cmd.Env = append(os.Environ(), "PATH="+s.dir+":"+os.Getenv("PATH"))
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	return proto.ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: cmd.ProcessState.ExitCode()}
}

func (s *shellServer) answer(_ string, env proto.Envelope) (proto.Envelope, error) {
	p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
	if s.off.Load() || err != nil || env.Action != "shell.exec" {
		return proto.Envelope{}, errors.New("connection refused")
	}
	return envelope(s.exec(context.Background(), p.Command))
}

func (s *shellServer) make(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// slowApt has two updates and installs them once there is a file "go".
var slowApt = map[string]string{
	"id":          "echo 0",
	"dpkg-query":  "exit 0",
	"dpkg":        "exit 0",
	"systemd-run": "exit 1",
	"uname":       "echo none",
	"apt-get": `case " $* " in
*" update "*) echo "Reading package lists..." ;;
*" -s "*) if [ -e $BOX/installed ]; then echo "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded."; exit 0; fi
  echo "Inst openssl [1] (2 Debian-Security:13/stable-security [amd64])"
  echo "Inst zstd [1] (2 Debian:13.8/stable [amd64])" ;;
*" upgrade "*) echo x >>$BOX/begun; while [ ! -e $BOX/go ]; do sleep 0.05; done; echo "Setting up openssl"; : >$BOX/installed ;;
esac`,
}

// jobCommand stands in for `fleet job run`: it does what that does in this
// process.
func (h *harness) jobCommand(t *testing.T, s *shellServer) func(context.Context, []string) (*exec.Cmd, error) {
	return func(ctx context.Context, args []string) (*exec.Cmd, error) {
		if len(args) < 4 || args[0] != "job" || args[1] != "run" || !slices.Contains(args, "--confirm") {
			t.Errorf("unexpected command %q", args)
			return nil, errors.New("unexpected command")
		}
		command := args[len(args)-1]
		task, _ := tasks.Identify(command)
		_, err := h.daemon.Jobs().StartSpec(func(_, command string, _ core.ExecInput) (string, int, error) {
			r := s.exec(context.Background(), command)
			return r.Stdout, r.ExitCode, nil
		}, core.JobSpec{Server: args[len(args)-2], Command: command, Name: "Install updates", Task: task})
		if err != nil || task != tasks.InstallUpdates {
			t.Errorf("job run: %v, task %q", err, task)
		}
		return exec.CommandContext(ctx, "true"), nil
	}
}

func installHarness(t *testing.T, daemon *core.App, s *shellServer) *harness {
	t.Helper()
	var h *harness
	h = newHarnessOn(t, daemon, func(o *Options) {
		o.Command = func(ctx context.Context, args []string) (*exec.Cmd, error) { return h.jobCommand(t, s)(ctx, args) }
		o.times = quick
	})
	h.mu.Lock()
	h.agent = s.answer
	h.mu.Unlock()
	t.Cleanup(func() {
		s.make(t, "go") // no job goes on after a test that failed
		jobs, _ := daemon.Jobs().List()
		for _, job := range jobs {
			_ = os.Remove(job.Logfile)
		}
	})
	return h
}

func TestInstallUpdatesSurvivesEverything(t *testing.T) {
	t.Parallel()
	s := newShellServer(t, slowApt)
	daemon := newController(t)
	h := installHarness(t, daemon, s)
	h.addServer(t, linux("web"))
	install := m{"task": "install-updates", "servers": []string{"web"}, "confirm": true}
	id := h.startTask(t, install)
	h.awaitSummary(t, id, "Installing 2 updates")

	// It cannot be cancelled, started a second time, or cut short by a restart.
	h.refused(t, "POST", "/api/app/tasks/cancel?id="+id, nil, 409, "conflict")
	again := h.awaitTask(t, h.startTask(t, install))
	if r := again.Results[0]; r.State != tasks.Refused || !strings.Contains(r.Summary, "being installed") {
		t.Errorf("a second time: %+v", r)
	}
	restart := h.awaitTask(t, h.startTask(t, m{"task": "restart", "servers": []string{"web"}, "confirm": true}))
	if r := restart.Results[0]; r.State != tasks.Refused || !strings.Contains(r.Summary, "being installed") {
		t.Errorf("a restart meanwhile: %+v", r)
	}
	if h.busy().Tasks != 0 {
		t.Error("the daemon counts as busy, although nothing needs it")
	}

	// The connection breaks off, and the daemon ends.
	s.off.Store(true)
	h.awaitSummary(t, id, "Installing, but there is no connection right now")
	h.shutDown()
	h = installHarness(t, daemon, s)
	if got := h.task(t, id); got.State != taskRunning || got.Results[0].State != taskRunning {
		t.Fatalf("after the daemon restarted: %+v", got)
	}
	again = h.awaitTask(t, h.startTask(t, install))
	if r := again.Results[0]; r.State != tasks.Refused {
		t.Errorf("a second time after the daemon restarted: %+v", r)
	}
	s.off.Store(false)
	s.make(t, "go")
	got := h.awaitTask(t, id)
	if r := got.Results[0]; got.State != execDone || r.State != tasks.Done || r.Summary != "2 updates installed" || !strings.Contains(r.Details, "Setting up openssl") {
		t.Errorf("%+v", got)
	}
	begun, err := os.ReadFile(filepath.Join(s.dir, "begun"))
	if err != nil || string(begun) != "x\n" {
		t.Errorf("it was installed %d times, %v", len(begun)/2, err)
	}
	events, _, err := h.eventsSince(time.Now().Add(-time.Hour), "web")
	if err != nil || !slices.ContainsFunc(events, func(e Event) bool {
		return e.Title == "Installed updates" && e.Detail == "2 updates installed" && e.Task == tasks.InstallUpdates && e.Kind == kindDeploy
	}) {
		t.Errorf("history: %+v, %v", events, err)
	}
}

func TestCancelOfAnInstallationSparesTheServersThatWait(t *testing.T) {
	t.Parallel()
	s := newShellServer(t, slowApt)
	h := installHarness(t, newController(t), s)
	for _, name := range servers(execParallel + 2) {
		h.addServer(t, linux(name))
	}
	id := h.startTask(t, m{"task": "install-updates", "all": true, "confirm": true})
	for {
		if begun, _ := os.ReadFile(filepath.Join(s.dir, "begun")); len(begun) == 2*execParallel {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	want[m](t, h, "POST", "/api/app/tasks/cancel?id="+id, nil)
	if got := h.task(t, id); got.State != taskRunning || got.Counts[taskCancelled] != 2 || got.Counts[taskRunning] != execParallel {
		t.Errorf("after cancelling: %+v", got.taskSummary)
	}
	s.make(t, "go")
	got := h.awaitTask(t, id)
	if got.State != taskCancelled || got.Counts[tasks.Done] != execParallel || got.Counts[taskCancelled] != 2 {
		t.Errorf("at the end: %+v", got.taskSummary)
	}
}

func TestInstallationThatIsBrokenOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withTimes(quick))
	h.addServer(t, linux("web"))
	// The job is on record, but its server has lost it.
	command, err := tasks.Command(tasks.InstallUpdates, "linux", nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := h.daemon.Jobs().Start(func(string, string) (string, int, error) { return "fleet-job-pid:4242\n", 0, nil }, "web", command, "")
	if err != nil {
		t.Fatal(err)
	}
	h.agent = func(string, proto.Envelope) (proto.Envelope, error) {
		return envelope(proto.ExecResult{Stdout: "FLEETPROBE:dead:nolog:\n"})
	}
	jobs := core.JobsPath(h.daemon.ConfigDir)
	data, err := os.ReadFile(jobs) // #nosec G304 -- of this test
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	data = bytes.Replace(data, []byte(job.Started.Format(time.RFC3339Nano)), []byte(old), 1)
	if err := os.WriteFile(jobs, data, 0o600); err != nil {
		t.Fatal(err)
	}
	run := &taskRun{summary: taskSummary{ID: "x", Task: tasks.InstallUpdates}, changed: make(chan struct{})}
	s := &taskState{taskResult: taskResult{Server: "web", State: taskRunning}, Job: job.ID, found: true}
	run.results = []*taskState{s}
	if r := h.followInstall(run, s, "linux"); r.State != tasks.Failed || r.Summary != "It was broken off before it was finished" {
		t.Errorf("%+v", r)
	}
}

func TestInstallOnWindows(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withTimes(quick))
	record := linux("win")
	record.Observed.OS = "windows"
	h.addServer(t, record)
	const found = "fleet:manager=windows\r\nfleet:update=s KB1\r\nfleet:update=- KB2\r\nfleet:listed=0\r\nfleet:install\r\n"
	answers := []string{
		"fleet:running=1\r\nfleet:age=0\r\n",
		"fleet:running=1\r\nfleet:age=0\r\n" + found,
		"fleet:running=0\r\nfleet:age=1\r\n" + found + "fleet:done=KB1\r\nfleet:done=KB2\r\nfleet:restart=1\r\nfleet:installed=0\r\n",
	}
	var asked atomic.Int32
	h.agent = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		p, _ := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if p.Command != tasks.WindowsUpdateState() {
			return proto.Envelope{}, errors.New("unexpected command")
		}
		return envelope(proto.ExecResult{Stdout: answers[min(int(asked.Add(1))-1, len(answers)-1)]})
	}
	h.execs.run = func(_ context.Context, _ string, req execRequest) execOutcome {
		if id, _ := tasks.Identify(req.Command); id != tasks.InstallUpdates {
			return execOutcome{Status: execBlocked}
		}
		return execOutcome{Status: execOK, Stdout: "fleet:root=1\r\nfleet:started=1\r\n"}
	}
	got := h.awaitTask(t, h.startTask(t, m{"task": "install-updates", "servers": []string{"win"}, "confirm": true}))
	if r := got.Results[0]; r.State != tasks.Done || r.Summary != "2 updates installed, restart needed" {
		t.Errorf("%+v", r)
	}
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		return execOutcome{Status: execFailed, ExitCode: 77, Stdout: "fleet:root=0\r\nfleet:error=root\r\n"}
	}
	got = h.awaitTask(t, h.startTask(t, m{"task": "install-updates", "servers": []string{"win"}, "confirm": true}))
	if r := got.Results[0]; r.State != tasks.Refused || r.Summary != tasks.NeedsAdmin {
		t.Errorf("without rights: %+v", r)
	}
}

// awaitEnd waits until a run is over.
func (h *taskHub) awaitEnd(t *testing.T, id string) taskDetail {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if d, ok := h.detail(id); ok && d.State != taskRunning {
			return d
		}
	}
	t.Fatalf("the run %s does not end", id)
	return taskDetail{}
}

// Another task that ends on a server does not release it for a restart while
// updates are being installed.
func TestAServerStaysReservedForItsInstallation(t *testing.T) {
	t.Parallel()
	begun, finish := make(chan struct{}), make(chan struct{})
	h := newTaskHub(t.Context(), t.TempDir(), func(_ context.Context, run *taskRun, _ *taskState) taskResult {
		if run.summary.Task == tasks.InstallUpdates {
			close(begun)
			<-finish
		}
		return taskResult{State: tasks.Done}
	}, func() {})
	start := func(task string) string {
		t.Helper()
		id, err := h.start(taskSummary{Task: task}, taskOptions{}, []string{"web"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	install := start(tasks.InstallUpdates)
	<-begun
	h.awaitEnd(t, start(tasks.Compare))
	if r := h.awaitEnd(t, start(tasks.Restart)).Results[0]; r.State != tasks.Refused {
		t.Errorf("a restart in the middle of an installation: %+v", r)
	}
	close(finish)
	if r := h.awaitEnd(t, install).Results[0]; r.State != tasks.Done {
		t.Errorf("the installation: %+v", r)
	}
	if r := h.awaitEnd(t, start(tasks.Restart)).Results[0]; r.State != tasks.Done {
		t.Errorf("a restart afterwards: %+v", r)
	}
	h.wait()
}

// After the daemon restarted, what goes on has its server before anybody else,
// also when its turn has not come yet.
func TestWhatGoesOnKeepsItsServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var states []*taskState
	for _, name := range servers(execParallel + 1) {
		states = append(states, &taskState{taskResult: taskResult{Server: name, State: taskRunning}, Job: 1})
	}
	last := states[execParallel].Server
	before := newTaskHub(t.Context(), dir, nil, func() {})
	if err := before.save(&taskRun{summary: taskSummary{ID: "0123456789abcdef", Task: tasks.InstallUpdates, State: taskRunning, StartedAt: time.Now()}, results: states}); err != nil {
		t.Fatal(err)
	}

	finish := make(chan struct{})
	h := newTaskHub(t.Context(), dir, func(context.Context, *taskRun, *taskState) taskResult {
		<-finish
		return taskResult{State: tasks.Done}
	}, func() {})
	h.load()
	id, err := h.start(taskSummary{Task: tasks.InstallUpdates}, taskOptions{}, []string{last})
	if err != nil {
		t.Fatal(err)
	}
	if r := h.awaitEnd(t, id).Results[0]; r.State != tasks.Refused {
		t.Errorf("a second installation: %+v", r)
	}
	close(finish)
	for _, r := range h.awaitEnd(t, "0123456789abcdef").Results {
		if r.State != tasks.Done {
			t.Errorf("what went on: %+v", r)
		}
	}
	h.wait()
	if len(h.alone) != 0 {
		t.Errorf("still reserved: %v", h.alone)
	}
}
