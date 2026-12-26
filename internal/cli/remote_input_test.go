// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/jobs"
)

// runFleetWithInput is runExecFleet with something on standard input.
func runFleetWithInput(t *testing.T, dir, input string, args ...string) fleetRun {
	t.Helper()
	res := fleetRun{exitCode: -1}
	orig := exitProcess
	exitProcess = func(code int) { res.exitCode = code }
	defer func() { exitProcess = orig }()
	var stdout, stderr bytes.Buffer
	root := NewRootCommand()
	root.SetIn(strings.NewReader(input))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"--config-dir", dir}, args...))
	res.err = root.Execute()
	res.stdout, res.stderr = stdout.String(), stderr.String()
	res.combined = res.stdout + res.stderr
	return res
}

// An agent that would ignore the options is not sent the command: it would
// run something else. No retry helps either.
func TestExecOptionsNeedANewAgent(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"old": {}}, nil)
	for _, args := range [][]string{
		{"exec", "old", "--shell", "bash", "echo hi"},
		{"exec", "old", "--login", "echo hi"},
		{"job", "run", "old", "--login", "echo hi"},
		{"exec", "old", "--retry", "3", "--backoff", "1h", "--login", "echo hi"},
	} {
		started := time.Now()
		res := runExecFleet(t, dir, args...)
		if res.err == nil || !strings.Contains(res.err.Error(), "too old for --") || strings.Contains(res.combined, "ran") {
			t.Errorf("%v: err = %v\n%s", args, res.err, res.combined)
		}
		if time.Since(started) > time.Minute {
			t.Errorf("%v waited to try again", args)
		}
	}
	if jobs, err := core.NewJobStore(dir).List(); err != nil || len(jobs) != 0 {
		t.Errorf("a job that never started is tracked: %+v, %v", jobs, err)
	}
	// Variables do not need one.
	if res := runExecFleet(t, dir, "exec", "old", "--env", "A=1", "echo $A"); res.err != nil || !strings.Contains(res.stdout, "export A='1'; echo $A") {
		t.Errorf("--env on an old agent: %v\n%s", res.err, res.combined)
	}
}

// A staged script is kept as it was, shown to the approver in full, and run
// from the approval; input that nobody could review is not staged.
func TestApprovalHoldsTheScript(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	const script = "#!/bin/bash\n\techo one\necho \x1b[2Ktwo\n"
	res := runFleetWithInput(t, dir, script, "exec", "srv", "--require-approval", "--shell", "bash", "--login", "--env", "B=2", "--env", "A=x y", "--script", "-", "--", "v1", "-f")
	if res.err != nil {
		t.Fatalf("stage: %v", res.err)
	}
	list, err := core.NewApprovalStore(dir).List()
	if err != nil || len(list) != 1 {
		t.Fatalf("approvals = %+v, %v", list, err)
	}
	a := list[0]
	if a.Command != "script v1 -f" || a.Exec.Script != script {
		t.Fatalf("staged %+v, %+v", a, a.Exec)
	}
	want := []string{"exec", "--propagate-exit", "--shell", "bash", "--login", "--env", "A=x y", "--env", "B=2", "--script", "-", "--", "srv", "v1", "-f"}
	if got := approvedExecArgs("", a, false); !slices.Equal(got, want) {
		t.Fatalf("argv = %q\nwant   %q", got, want)
	}
	var shown bytes.Buffer
	describeApproval(&shown, a)
	for _, want := range []string{"    | #!/bin/bash\n", "    |     echo one\n", `    | "echo \x1b[2Ktwo"`, "control or invisible characters"} {
		if !strings.Contains(shown.String(), want) {
			t.Errorf("the approver does not see %q:\n%s", want, shown.String())
		}
	}
	if res := runFleetWithInput(t, dir, "x", "exec", "srv", "--require-approval", "--stdin", "sh -s"); res.err == nil || !strings.Contains(res.err.Error(), "--stdin") {
		t.Errorf("input was staged: %v", res.err)
	}
	if fake.calls.Load() != 0 {
		t.Errorf("the agent saw %d call(s)", fake.calls.Load())
	}
}

// What is shown names what runs; what differs is not the same request.
func TestRemoteCommandDisplay(t *testing.T) {
	t.Parallel()
	plain := newRemoteCommand("uptime", core.ExecInput{})
	if plain.display != "uptime" || plain.identity() != "uptime" || !slices.Equal(plain.checked, []string{"uptime"}) {
		t.Errorf("plain = %+v", plain)
	}
	script := newRemoteCommand("", core.ExecInput{Script: []byte("echo hi"), ScriptName: "a.sh", ScriptArgs: []string{"x y"}, Shell: "bash", Login: true, Stdin: []byte("in")})
	if want := "a.sh 'x y' (script 7 bytes sha256 "; !strings.HasPrefix(script.display, want) || !strings.Contains(script.display, ", shell bash, login, stdin 2 bytes sha256 ") {
		t.Errorf("display = %q", script.display)
	}
	if !slices.Equal(script.checked, []string{"a.sh 'x y'", "echo hi", "in"}) {
		t.Errorf("checked = %q", script.checked)
	}
	seen := map[string]bool{}
	for _, in := range []core.ExecInput{{}, {Shell: "bash"}, {Login: true}, {Env: map[string]string{"A": "1"}}, {Env: map[string]string{"A": "2"}}, {Stdin: []byte("x")}, {Script: []byte("x")}} {
		id := newRemoteCommand("uptime", in).identity()
		if seen[id] {
			t.Errorf("%+v is taken for another request", in)
		}
		seen[id] = true
	}
	undo := script.alongside("undo")
	if undo.command != "undo" || undo.input.Shell != "bash" || !undo.input.Login || undo.input.Script != nil || undo.input.Stdin != nil {
		t.Errorf("on-fail command = %+v", undo)
	}
}

// #99: `job wait` says by its exit status what happened.
func TestJobWaitExitStatus(t *testing.T) {
	fastJobPoll(t)
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {stdout: "fleet-job-pid:4242\n"}}, nil)
	for range 3 {
		if r := runExecFleet(t, dir, "job", "run", "srv", "--", "task"); r.err != nil {
			t.Fatalf("job run: %v", r.err)
		}
	}
	status := func(r fleetRun) int { return exitStatus(r.err) }

	// Running: the fake agent answers the probe with a live process.
	fake.mu.Lock()
	fake.behave["srv"] = fakeExecBehavior{stdout: "FLEETPROBE:alive:log:\noutput\n"}
	fake.mu.Unlock()
	r := runExecFleet(t, dir, "job", "wait", "1", "--timeout", "20ms", "--poll", "5ms", "--json")
	var got jobWaitJSON
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || !got.WaitTimedOut || got.Status != core.JobRunning || got.ID != 1 {
		t.Errorf("timed out: %+v, %v\n%s", got, err, r.stdout)
	}
	if status(r) != 124 || !errors.Is(r.err, core.ErrJobWaitTimeout) {
		t.Errorf("timed out: status %d, %v; want 124", status(r), r.err)
	}

	finishFakeJob(t, dir, fake, 1, 7)
	if r := runExecFleet(t, dir, "job", "wait", "1"); status(r) != 1 {
		t.Errorf("failed job: status %d, %v; want 1", status(r), r.err)
	}
	finishFakeJob(t, dir, fake, 2, 0)
	if r := runExecFleet(t, dir, "job", "wait", "2", "--json"); status(r) != 0 || strings.Contains(r.stdout, "wait_timed_out") {
		t.Errorf("good job: status %d, %v\n%s", status(r), r.err, r.stdout)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.RemoveServer("srv"); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	if r := runExecFleet(t, dir, "job", "wait", "3"); status(r) != 2 {
		t.Errorf("lost job: status %d, %v; want 2", status(r), r.err)
	}
	if r := runExecFleet(t, dir, "job", "wait", "99"); status(r) != 3 {
		t.Errorf("unknown job: status %d, %v; want 3", status(r), r.err)
	}
}

// #99: a job gets stored secrets, and its log is shown without them.
func TestJobSecrets(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {stdout: "fleet-job-pid:4242\n"}}, nil)
	secrets := core.NewSecretStore(dir)
	if err := secrets.Set("db", "s3cr3t-value"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--secret", "PW=literal"}, {"--secret", "PW=@none"}, {"--secret", "PW=@db", "--env", "PW=1"}} {
		if r := runExecFleet(t, dir, append(append([]string{"job", "run"}, args...), "srv", "--", "dump")...); r.err == nil || strings.Contains(r.combined+r.err.Error(), "literal ") {
			t.Errorf("%v: err = %v", args, r.err)
		}
	}
	r := runExecFleet(t, dir, "job", "run", "srv", "--env", "HOST=db1", "--secret", "PW=@db", "dump all")
	if r.err != nil {
		t.Fatalf("job run: %v", r.err)
	}
	rec, err := core.NewJobStore(dir).Get(1)
	if err != nil || rec.Command != "HOST=db1 PW=@db dump all" || !slices.Equal(rec.Secrets, []string{"PW=@db"}) {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	fake.mu.Lock()
	fake.behave["srv"] = fakeExecBehavior{stdout: "x"}
	fake.mu.Unlock()
	record, _ := json.Marshal(rec)
	if strings.Contains(r.combined+string(record), "s3cr3t-value") {
		t.Fatalf("the value is shown:\n%s\n%s", r.combined, record)
	}

	values, gone, err := jobs.LogSecrets(dir, rec)
	if err != nil || len(gone) != 0 || len(values) != 1 {
		t.Fatalf("log secrets = %d, %v, %v", len(values), gone, err)
	}
	store, err := core.NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := &redactedLog{out: &out, mask: jobs.NewMask(store, values)}
	log.write("using s3cr3t-")
	log.write("value now\nend")
	log.end()
	if got := out.String(); got != "using "+core.RedactPlaceholder+" now\nend\n" {
		t.Fatalf("log = %q", got)
	}
	if err := secrets.Remove("db"); err != nil {
		t.Fatal(err)
	}
	if _, gone, err := jobs.LogSecrets(dir, rec); err != nil || !slices.Equal(gone, []string{"db"}) {
		t.Fatalf("a secret that is gone: %v, %v", gone, err)
	}
}
