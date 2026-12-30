// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package ansible

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/ansible/entry"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// The test binary stands in for fleet when the fake Ansible calls it back.
func TestMain(m *testing.M) {
	if code, ok := entry.Main(os.Args); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// fakeAnsible is a program with ansible-playbook's interface as far as Fleet
// uses it. The "playbook" is a shell script after its first line, run with ssh
// set to the program Fleet gave.
const fakeAnsible = `#!/bin/sh
case "$1" in --version) echo "ansible-playbook [core 2.22.1]"; exit 0;; esac
echo "$@" > "$OUT/args"; env > "$OUT/env"; pwd > "$OUT/cwd"
while [ "$1" != -- ]; do
  case "$1" in
    --inventory) "$2" --list > "$OUT/inventory"; shift;;
    --become-password-file) cat "$2" > "$OUT/become"; shift;;
  esac
  shift
done
ssh="$ANSIBLE_SSH_EXECUTABLE"
event() { printf '{"_event":"%s","_timestamp":"2026-12-26T10:00:00Z",%s}\n' "$1" "$2"; }
task() { event v2_playbook_on_task_start "\"hosts\":{},\"task\":{\"id\":\"$1\",\"name\":\"$1\",\"path\":\"$PWD/site.yml:1\"}"; }
result() { event "v2_runner_on_$1" "\"hosts\":{\"$3\":$4},\"task\":{\"id\":\"$2\",\"name\":\"$2\"}"; }
stats() { event v2_playbook_on_stats "\"stats\":{$1}"; }
event v2_playbook_on_play_start '"play":{"name":"P"}'
sed 1d "$2" > "$OUT/script"; . "$OUT/script"
`

const fakeDoc = `#!/bin/sh
echo '{"ansible.posix.jsonl": {"doc": {"name": "jsonl"}}}'
`

type fixture struct {
	t      *testing.T
	app    *core.App
	engine *Engine
	out    string // what the fake Ansible wrote down
	dir    string // the project

	mu       sync.Mutex
	commands []string
}

func newFixture(t *testing.T) *fixture {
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
	for name, address := range map[string]string{"web-01": "10.0.0.1", "web-02": "10.0.0.2", "db-01": "10.0.0.3"} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: address, Mode: transport.ModeDirect, Port: 2222, User: "cenvero-agent"}); err != nil {
			t.Fatal(err)
		}
	}
	tags := core.NewTagStore(configDir)
	for server, kv := range map[string]map[string]string{"web-01": {"role": "web"}, "web-02": {"role": "web", GroupsTag: "webservers+eu-west"}} {
		if err := tags.SetTags(server, kv); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, "bin")
	f := &fixture{t: t, app: app, out: filepath.Join(home, "out"), dir: filepath.Join(home, "project")}
	for _, dir := range []string{bin, f.out, f.dir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{"ansible-playbook": fakeAnsible, "ansible-doc": fakeDoc} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("OUT", f.out)
	t.Setenv("FLEET_TOKEN", "must-not-reach-ansible")
	if f.engine, err = New(app, SourceCLI); err != nil {
		t.Fatal(err)
	}
	f.engine.stream = f.stream
	t.Cleanup(f.engine.Close)
	return f
}

// stream runs a command here instead of on a server.
func (f *fixture) stream(ctx context.Context, server string, spec transport.ExecStreamSpec, _ time.Duration, stdio transport.ExecStdio) (int, error) {
	f.mu.Lock()
	f.commands = append(f.commands, server+": "+spec.Command)
	f.mu.Unlock()
	if server == "db-01" {
		return 0, transport.NotSent(errors.New("connection refused"))
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", spec.Command)
	cmd.Stdout, cmd.Stderr = stdio.Stdout, stdio.Stderr
	cmd.WaitDelay = 100 * time.Millisecond
	// As on a server, a command that has ended does not wait for more input. With
	// cmd.Stdin it would, for as long as the other side leaves its input open.
	if stdio.Stdin != nil {
		in, err := cmd.StdinPipe()
		if err != nil {
			return 0, err
		}
		go func() { _, _ = io.Copy(in, stdio.Stdin); _ = in.Close() }()
	}
	_ = cmd.Run()
	return cmd.ProcessState.ExitCode(), ctx.Err()
}

func (f *fixture) playbook(script string) string {
	f.t.Helper()
	path := filepath.Join(f.dir, "site.yml")
	if err := os.WriteFile(path, []byte("- hosts: all # a play\n"+script), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *fixture) wrote(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.out, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *fixture) run(req Request) Detail {
	f.t.Helper()
	plan, err := f.engine.Plan(req)
	if err != nil {
		f.t.Fatal(err)
	}
	active, err := f.engine.Start(context.Background(), plan, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	run := active.Wait()
	detail, err := f.engine.Detail(run.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return detail
}

func (f *fixture) audit() string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.app.ConfigDir, "logs", "_audit.log"))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func TestRun(t *testing.T) {
	f := newFixture(t)
	path := f.playbook(`
task one
out=$(printf 'input' | "$ssh" -o ConnectTimeout=5 -tt web-01 'cat; echo " over"; exit 3'); echo "$out $?" > "$OUT/one"
"$ssh" 10.0.0.2 'echo by address' > "$OUT/address"
"$ssh" db-01 true 2> "$OUT/unreachable"; echo $? >> "$OUT/unreachable"
result ok one web-01 '{"action":"command","changed":true}'
result unreachable one db-01 '{"msg":"gone","unreachable":true}'
stats '"web-01":{"ok":1,"changed":1},"db-01":{"unreachable":1}'
echo '[WARNING]: careful' >&2
exit 4
`)
	d := f.run(Request{Playbook: path, All: true, Check: true, Tags: []string{"a", "b"}, ExtraVars: []string{"k=v", `{"secret": "in-json"}`}, BecomePassword: "typed-pw"})
	if d.State != StateFailed || *d.ExitCode != 4 || len(d.Recap) != 2 || d.Recap[0].Server != "db-01" || d.Recap[0].Status != StatusUnreachable || d.Recap[1].Status != StatusChanged {
		t.Fatalf("run: %+v", d.Run)
	}
	if got := f.wrote("one"); got != "input over 3\n" {
		t.Errorf("command: %q", got)
	}
	if got := f.wrote("address"); got != "by address\n" {
		t.Errorf("command by address: %q", got)
	}
	if got := f.wrote("unreachable"); !strings.Contains(got, "cannot connect to db-01: connection refused") || !strings.HasSuffix(got, "255\n") {
		t.Errorf("unreachable: %q", got)
	}
	args, env := f.wrote("args"), f.wrote("env")
	for _, want := range []string{"--check", "--tags a,b", "-e k=v", "-- " + path} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments %q have no %q", args, want)
		}
	}
	if strings.Contains(args, "typed-pw") || strings.Contains(args, "in-json") || strings.Contains(env, "typed-pw") || f.wrote("become") != "typed-pw\n" {
		t.Errorf("the password did not go through a file: %q", args)
	}
	for _, want := range []string{"ANSIBLE_SSH_TRANSFER_METHOD=piped", "ANSIBLE_STDOUT_CALLBACK=ansible.posix.jsonl", "ANSIBLE_TRANSPORT=ssh"} {
		if !strings.Contains(env, want) {
			t.Errorf("no %s in the environment", want)
		}
	}
	if strings.Contains(env, "must-not-reach-ansible") {
		t.Error("FLEET_TOKEN was passed on")
	}
	if inv := f.wrote("inventory"); !strings.Contains(inv, `"role_web":{"hosts":["web-01","web-02"]}`) || !strings.Contains(inv, `"eu_west":{"hosts":["web-02"]}`) || !strings.Contains(inv, `"ansible_host":{"__ansible_unsafe":"10.0.0.1"}`) {
		t.Errorf("inventory: %s", inv)
	}
	if r := resultsOf(d, "one")["web-01"]; r.Status != StatusChanged {
		t.Errorf("result: %+v", r)
	}
	if len(d.Output) != 1 || d.Output[0].Text != "[WARNING]: careful" {
		t.Errorf("output: %+v", d.Output)
	}
	audit := f.audit()
	for _, want := range []string{"ansible.run", "ansible.result", "ansible.end", d.Digest, d.ID} {
		if !strings.Contains(audit, want) {
			t.Errorf("no %q in the audit log", want)
		}
	}
	if strings.Contains(audit, "typed-pw") {
		t.Error("the password is in the audit log")
	}
	ticket := ""
	for line := range strings.Lines(env) {
		if value, ok := strings.CutPrefix(line, entry.TicketEnv+"="); ok {
			ticket = strings.TrimSpace(value)
		}
	}
	if len(ticket) != 64 {
		t.Fatalf("ticket %q", ticket)
	}
	_ = filepath.Walk(f.app.ConfigDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if data, _ := os.ReadFile(path); bytes.Contains(data, []byte(ticket)) {
				t.Errorf("the ticket is in %s", path)
			}
			if strings.Contains(path, "/ansible/runs/") && info.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %s", path, info.Mode())
			}
		}
		return nil
	})
	if live, err := os.ReadDir(filepath.Join(f.engine.dir, "live")); err != nil || len(live) != 0 {
		t.Errorf("the live folder is not empty: %v %v", live, err)
	}
}

func TestGateServesOnlyItsRun(t *testing.T) {
	f := newFixture(t)
	path := f.playbook(`
"$ssh" web-02 'echo reached' > "$OUT/other" 2>&1; echo $? >> "$OUT/other"
FLEET_ANSIBLE_TICKET=00 "$ssh" web-01 'echo reached' > "$OUT/ticket" 2>&1; echo $? >> "$OUT/ticket"
FLEET_ANSIBLE_TICKET= "$ssh" web-01 'echo reached' > "$OUT/none" 2>&1; echo $? >> "$OUT/none"
stats '"web-01":{"ok":1}'
`)
	f.run(Request{Playbook: path, Servers: []string{"web-01"}})
	for _, name := range []string{"other", "ticket", "none"} {
		if got := f.wrote(name); strings.Contains(got, "reached") || !strings.HasSuffix(got, "255\n") {
			t.Errorf("%s: %q", name, got)
		}
	}
	if len(f.commands) != 0 {
		t.Errorf("commands ran: %v", f.commands)
	}
	if audit := f.audit(); strings.Count(audit, "ansible.refused") != 2 {
		t.Errorf("refusals in the audit log: %d", strings.Count(audit, "ansible.refused"))
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was not made", path)
		}
	}
}

func TestCancel(t *testing.T) {
	f := newFixture(t)
	defer func(wait time.Duration) { interruptWait = wait }(interruptWait)
	interruptWait = 500 * time.Millisecond
	// The run ignores being interrupted, and works here and on a server.
	path := f.playbook(`
trap '' INT TERM
(sleep 300 & echo $! > "$OUT/local"; wait) &
"$ssh" web-01 'echo $$ > "$OUT/remote"; exec sleep 300'
wait
`)
	for name, stop := range map[string]func(*ActiveRun) error{
		"here":     func(a *ActiveRun) error { a.Cancel(); return nil },
		"by a CLI": func(a *ActiveRun) error { _, err := f.engine.Cancel(a.ID); return err },
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(f.out, "remote"))
			plan, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}})
			if err != nil {
				t.Fatal(err)
			}
			active, err := f.engine.Start(context.Background(), plan, nil)
			if err != nil {
				t.Fatal(err)
			}
			waitFile(t, filepath.Join(f.out, "remote"))
			if err := stop(active); err != nil {
				t.Fatal(err)
			}
			run := active.Wait()
			if run.State != StateCanceled {
				t.Fatalf("state %s", run.State)
			}
			for _, name := range []string{"local", "remote"} {
				pid := strings.TrimSpace(f.wrote(name))
				if out, err := exec.Command("ps", "-o", "stat=,args=", "-p", pid).Output(); err == nil && !strings.HasPrefix(string(out), "Z") {
					t.Errorf("%s still runs: %s", name, out)
				}
			}
			if _, err := f.engine.Cancel(run.ID); !errors.Is(err, ErrNotStoppable) {
				t.Errorf("cancelling twice: %v", err)
			}
		})
	}
}

// A daemon can be told to stop while runs are being started: none of them may
// go on without it.
func TestCloseWhileStarting(t *testing.T) {
	f := newFixture(t)
	path := f.playbook(`echo $$ >> "$OUT/pids"; exec sleep 300`)
	plan, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}})
	if err != nil {
		t.Fatal(err)
	}
	const runs = 6
	started := make(chan *ActiveRun, runs)
	var starting sync.WaitGroup
	for i := range runs {
		starting.Go(func() {
			time.Sleep(time.Duration(i) * 5 * time.Millisecond)
			active, err := f.engine.Start(context.Background(), plan, nil)
			if err != nil && !errors.Is(err, ErrClosed) && !errors.Is(err, context.Canceled) {
				t.Errorf("start: %v", err)
			}
			if err == nil {
				started <- active
			}
		})
	}
	time.Sleep(15 * time.Millisecond)
	f.engine.Close()
	starting.Wait()
	close(started)
	for active := range started {
		if run := active.Wait(); run.State != StateCanceled && run.State != StateError {
			t.Errorf("run %s is %s after the engine was closed", run.ID, run.State)
		}
	}
	if n := f.engine.Active(); n != 0 {
		t.Errorf("%d runs are left", n)
	}
	pids, _ := os.ReadFile(filepath.Join(f.out, "pids"))
	for _, pid := range strings.Fields(string(pids)) {
		if out, err := exec.Command("ps", "-o", "stat=,args=", "-p", pid).Output(); err == nil && !strings.HasPrefix(string(out), "Z") {
			t.Errorf("still running: %s", out)
		}
	}
	if _, err := f.engine.Start(context.Background(), plan, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("a run after Close: %v", err)
	}
}

func TestRunThatNeverGotGoing(t *testing.T) {
	f := newFixture(t)
	d := f.run(Request{Playbook: f.playbook("echo '[ERROR]: no such role' >&2; exit 1\n"), Servers: []string{"web-01"}})
	if d.State != StateError || !strings.Contains(d.Error, "no such role") {
		t.Fatalf("%+v", d.Run)
	}
}

func TestApproval(t *testing.T) {
	f := newFixture(t)
	path := f.playbook("echo ran >> \"$OUT/ran\"\nstats '\"web-01\":{\"ok\":1}'\n")
	stage := func() Run {
		t.Helper()
		plan, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := f.engine.Stage(plan, core.ApprovalOrigin{Operator: "bot"})
		if err != nil || run.State != StateWaiting {
			t.Fatalf("%+v, %v", run, err)
		}
		return run
	}
	run := stage()
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done := active.Wait(); done.State != StateSucceeded || done.ApprovedBy == "" {
		t.Fatalf("%+v", done)
	}
	if cwd := strings.TrimSpace(f.wrote("cwd")); cwd == f.dir || !strings.Contains(cwd, run.ID) {
		t.Errorf("the run was not made from a private copy but from %s", cwd)
	}
	if _, err := f.engine.Copy(run.ID); !errors.Is(err, runs.ErrNoCopy) {
		t.Errorf("the copy is still there: %v", err)
	}
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil || approval.Status != core.ApprovalExecuted {
		t.Errorf("approval: %+v, %v", approval, err)
	}
	if core.ValidateApprovalServer(approval.Server) == nil {
		t.Error("an older fleet would take the request for a command")
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil {
		t.Error("a run was approved twice")
	}

	run = stage()
	copied, err := f.engine.Copy(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "project", "site.yml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "the copy of site.yml") {
		t.Errorf("a changed copy: %v", err)
	}
	if err := f.engine.Reject(run.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.engine.Get(run.ID); got.State != StateRejected {
		t.Errorf("state %s", got.State)
	}
	if _, err := os.Stat(copied); err == nil {
		t.Error("the copy of a rejected request is still there")
	}

	// One from a fleet that made no copy.
	run = stage()
	f.engine.Forget(run.ID)
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); !errors.Is(err, runs.ErrNoCopy) {
		t.Errorf("without a copy: %v", err)
	}
	if d, err := f.engine.Detail(run.ID); err != nil || d.Requested != nil {
		t.Errorf("%+v, %v", d.Requested, err)
	}

	// Tags decide which groups a server is in.
	run = stage()
	if err := core.NewTagStore(f.app.ConfigDir).SetTags("web-01", map[string]string{"role": "database"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "the tags of its servers have changed") {
		t.Errorf("other tags: %v", err)
	}

	run = stage()
	if err := f.app.UpdateServer("web-01", func(s *core.ServerRecord) error { s.Address = "10.9.9.9"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "10.9.9.9") {
		t.Errorf("a server that leads elsewhere: %v", err)
	}
	if got := f.wrote("ran"); got != "ran\n" {
		t.Errorf("what ran: %q", got)
	}
}

func TestPolicyAndTargets(t *testing.T) {
	f := newFixture(t)
	path := f.playbook("")
	policy, err := core.NewCmdPolicyStore(f.app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetConfirmPatterns([]string{"a play"}); err != nil {
		t.Fatal(err)
	}
	plan, err := f.engine.Plan(Request{Playbook: path, Group: "role=web"})
	if err != nil || plan.Confirm == "" || !slices.Equal(plan.Servers, []string{"web-01", "web-02"}) {
		t.Fatalf("%+v, %v", plan, err)
	}
	if err := policy.SetDenyPatterns([]string{"ansible run*--tags danger"}); err != nil {
		t.Fatal(err)
	}
	var denied *DeniedError
	if _, err := f.engine.Plan(Request{Playbook: path, All: true, Tags: []string{"danger"}}); !errors.As(err, &denied) {
		t.Errorf("denied options: %v", err)
	}
	for name, req := range map[string]Request{
		"no servers": {Playbook: path}, "two ways": {Playbook: path, All: true, Group: "role=web"}, "unknown server": {Playbook: path, Servers: []string{"nope"}},
		"no match": {Playbook: path, Group: "role=none"}, "no playbook": {Playbook: path + "x", All: true}, "missing variables": {Playbook: path, All: true, ExtraVars: []string{"@nope.yml"}},
	} {
		if _, err := f.engine.Plan(req); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestStoreWhileRunning(t *testing.T) {
	f := newFixture(t)
	path := f.playbook("task slow\nwhile [ ! -e \"$OUT/go\" ]; do sleep 0.02; done\nresult ok slow web-01 '{}'\nstats '\"web-01\":{\"ok\":1}'\n")
	plan, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}})
	if err != nil {
		t.Fatal(err)
	}
	active, err := f.engine.Start(context.Background(), plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Another process: it sees the run go on, and follows it to its end.
	other, err := New(f.app, SourceApp)
	if err != nil {
		t.Fatal(err)
	}
	if run, err := other.Get(active.ID); err != nil || run.State != StateRunning {
		t.Fatalf("%+v, %v", run, err)
	}
	var types []string
	err = other.Follow(context.Background(), active.ID, 0, func(e Event) error {
		types = append(types, e.Type)
		if e.Task != nil {
			return os.WriteFile(filepath.Join(f.out, "go"), nil, 0o600)
		}
		return nil
	}, func() error { return nil })
	if err != nil || !slices.Equal(types, []string{EventRun, EventPlay, EventTask, EventResult, EventRun}) {
		t.Fatalf("%v, %v", types, err)
	}
	active.Wait()

	// A run whose process died without a word.
	id, _ := runs.NewID(time.Now().Add(time.Hour))
	if err := f.engine.Runs.Create(id); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Runs.Write(Run{ID: id, State: StateRunning}); err != nil {
		t.Fatal(err)
	}
	if run, err := other.Get(id); err != nil || run.State != StateInterrupted {
		t.Fatalf("%+v, %v", run, err)
	}
	list, more, err := other.List(1, "", "")
	if err != nil || !more || len(list) != 1 || list[0].ID != id {
		t.Fatalf("%v %v %v", list, more, err)
	}
	if list, more, _ = other.List(5, id, ""); more || len(list) != 1 || list[0].ID != active.ID {
		t.Fatalf("the page after the first: %v %v", list, more)
	}
	for _, bad := range []string{"", "..", "../../x", "20261226-101500-3fa9c1d2/.."} {
		if _, err := other.Get(bad); !errors.Is(err, ErrNoRun) {
			t.Errorf("id %q: %v", bad, err)
		}
	}
}

func TestDigest(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("ansible.cfg", "[defaults]\n", 0o600)
	write("playbooks/site.yml", "- hosts: all\n", 0o600)
	p, err := openProject(filepath.Join(dir, "playbooks", "site.yml"))
	if err != nil || p.dir != dir || p.name != "playbooks/site.yml" {
		t.Fatalf("%+v, %v", p, err)
	}
	digest := func() string {
		t.Helper()
		sum, err := p.digest("", true)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	last := digest()
	changed := func(what string, want bool) {
		t.Helper()
		if now := digest(); (now != last) != want {
			t.Errorf("%s: changed is %v", what, now != last)
		} else {
			last = now
		}
	}
	write(".git/HEAD", "x", 0o600)
	changed("version control data", false)
	write("roles/a/tasks/main.yml", "x", 0o600)
	changed("a new file", true)
	write("roles/a/tasks/main.yml", "y", 0o600)
	changed("other content", true)
	write("roles/a/tasks/main.yml", "y", 0o700)
	changed("a file became a program", true)
	if err := os.Symlink("site.yml", filepath.Join(dir, "playbooks", "link.yml")); err != nil {
		t.Fatal(err)
	}
	changed("a link", true)

	into := t.TempDir()
	if sum, err := p.digest(into, true); err != nil || sum != last {
		t.Fatalf("copy: %s, %v; want %s", sum, err, last)
	}
	copied, err := openProject(filepath.Join(into, "playbooks", "site.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if sum, err := copied.digest("", true); err != nil || sum != last {
		t.Fatalf("the copy is not the same: %s, %v", sum, err)
	}

	outside := filepath.Join(t.TempDir(), "outside.yml")
	if err := os.WriteFile(outside, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "out.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.digest("", true); err == nil {
		t.Error("an approval would not cover what the link leads to")
	}
	before, err := p.digest("", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if after, err := p.digest("", false); err != nil || after == before {
		t.Errorf("a change behind a link went unnoticed (%v)", err)
	}
}

func TestLibrary(t *testing.T) {
	f := newFixture(t)
	f.playbook("")
	for name, text := range map[string]string{
		"deploy/app.yaml":        "- name: App\n  hosts: [a, b]\n  vars_prompt: []\n- import_playbook: ../site.yml\n",
		"roles/x/tasks/main.yml": "- hosts: all\n", "tasks.yml": "- name: a task\n  ping:\n", "vars.yml": "a: 1\n", "broken.yml": "- [", ".hidden/site.yml": "- hosts: all\n",
	} {
		path := filepath.Join(f.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.engine.AddFolder(f.dir); err != nil {
		t.Fatal(err)
	}
	folders, err := f.engine.Library()
	if err != nil || len(folders) != 1 {
		t.Fatalf("%v, %v", folders, err)
	}
	var got []string
	for _, p := range folders[0].Playbooks {
		got = append(got, fmt.Sprintf("%s %v %v", p.Name, p.Plays, p.Prompts))
	}
	if want := []string{"deploy/app.yaml [{App a,b} {../site.yml }] true", "site.yml [{ all}] false"}; !slices.Equal(got, want) {
		t.Errorf("playbooks: %q\nwant %q", got, want)
	}
	for path, want := range map[string]bool{filepath.Join(f.dir, "deploy", "app.yaml"): true, "/etc/passwd": false, filepath.Join(f.dir, "..", "out"): false} {
		if ok, err := f.engine.InLibrary(path); err != nil || ok != want {
			t.Errorf("%s in the library: %v, %v", path, ok, err)
		}
	}
	if _, err := f.engine.RemoveFolder(f.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.RemoveFolder(f.dir); err == nil {
		t.Error("a folder was removed twice")
	}
}

func TestFallbackAndMissingAnsible(t *testing.T) {
	f := newFixture(t)
	report := f.engine.Doctor(context.Background(), true)
	if !report.Ready || !report.Ansible.Structured || report.Ansible.Origin != "system" {
		t.Fatalf("%+v", report)
	}
	doc := findProgram("ansible-doc")
	if err := os.WriteFile(doc, []byte("#!/bin/sh\necho '{}'\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	path := f.playbook("echo 'PLAY [x] ***'; echo 'TASK [y] ***'; echo 'ok: [web-01]'; echo 'PLAY RECAP ***'; echo 'web-01 : ok=1 changed=0 unreachable=0 failed=0'\n")
	f.engine.Doctor(context.Background(), true)
	if _, err := f.engine.probe(context.Background(), findProgram("ansible-playbook"), place{dir: f.dir}, askAgain); err != nil {
		t.Fatal(err)
	}
	d := f.run(Request{Playbook: path, Servers: []string{"web-01"}})
	if !strings.Contains(f.wrote("env"), "ANSIBLE_STDOUT_CALLBACK=ansible.builtin.default") || resultsOf(d, "y")["web-01"].Status != StatusOK || d.State != StateSucceeded {
		t.Errorf("fallback: %+v", d)
	}
	old := "#!/bin/sh\necho 'ansible-playbook 2.9.27'\n"
	if err := os.WriteFile(findProgram("ansible-playbook"), []byte(old), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	if _, err := f.engine.find(context.Background(), place{dir: f.dir}, askAgain); err == nil || !strings.Contains(err.Error(), "at least ansible-core") {
		t.Errorf("an old Ansible: %v", err)
	}
}

func TestReadParagraphs(t *testing.T) {
	r, w := io.Pipe()
	go func() {
		_, _ = io.WriteString(w, "[ERROR]: one\nOrigin: x\n\n[WARNING]: two\n")
		_ = w.Close()
	}()
	var got []string
	readParagraphs(r, func(text string) { got = append(got, text) })
	if !slices.Equal(got, []string{"[ERROR]: one\nOrigin: x", "[WARNING]: two"}) {
		t.Errorf("%q", got)
	}
}

func TestSweepGates(t *testing.T) {
	parent, err := os.MkdirTemp("", "g") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(parent)
	stream := func(context.Context, string, transport.ExecStreamSpec, time.Duration, transport.ExecStdio) (int, error) {
		return 0, nil
	}
	open := func(parent string) *gate {
		t.Helper()
		g, err := openGate(context.Background(), parent, "/bin/true", Inventory{}, stream, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	live := open(parent)
	defer live.close()
	dead := filepath.Join(parent, "dead")
	if err := os.Mkdir(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, dir := range []string{live.dir, dead} {
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	open(parent).close()
	if _, err := os.Stat(live.dir); err != nil {
		t.Errorf("the folder of a live run is gone: %v", err)
	}
	if _, err := os.Stat(dead); err == nil {
		t.Error("the folder of a run that was killed is still there")
	}

	// A config dir too deep for a socket: the folder is elsewhere, and goes too.
	deep := filepath.Join(parent, strings.Repeat("d", maxSocketPath))
	g := open(deep)
	if strings.HasPrefix(g.dir, deep) || g.link == "" {
		t.Errorf("the gate is in %s", g.dir)
	}
	g.close()
	if left, err := os.ReadDir(deep); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
	if _, err := os.Stat(g.dir); err == nil {
		t.Error("the folder in the temporary directory is still there")
	}
}

// Whoever approves a run sees all of its options, to their end.
func TestTheApprovalHasWholeOptions(t *testing.T) {
	f := newFixture(t)
	path := f.playbook("true\n")
	stage := func(req Request) (Run, error) {
		req.Playbook, req.Servers = path, []string{"web-01"}
		plan, err := f.engine.Plan(req)
		if err != nil {
			t.Fatal(err)
		}
		return f.engine.Stage(plan, core.ApprovalOrigin{Operator: "token:bot"})
	}
	run, err := stage(Request{ExtraVars: []string{"note=" + strings.Repeat("x", 600) + "\u202e cmd=the-end"}, Diff: true, Pipelining: true, BecomePasswordSecret: "sudo"})
	if err != nil {
		t.Fatal(err)
	}
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	options := approval.Ansible.Options
	if len(options) != 6 || !strings.HasSuffix(options[1], "xx\u202e cmd=the-end") || !slices.Equal(options[2:], []string{"--diff", "--pipelining", "--become-pass-secret", "sudo"}) {
		t.Errorf("%q", options)
	}
	if !strings.HasSuffix(run.Options[1], `xx\u202e cmd=the-end`) { // on the page of the run
		t.Errorf("%q", run.Options)
	}
	if _, err := stage(Request{ExtraVars: []string{"note=" + strings.Repeat("x", core.MaxApprovalText)}}); !errors.Is(err, core.ErrApprovalTooLong) {
		t.Errorf("more than anybody could look through: %v", err)
	}
}
