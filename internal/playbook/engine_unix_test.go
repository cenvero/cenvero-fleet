// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package playbook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/pkg/proto"
)

// ---- commands, as they have always been ----

func TestCommandsInOrder(t *testing.T) {
	f := newFixture(t)
	note := func(s string) string { return "echo " + s + ` >> "$BOX/did"` }
	steps := func(fourth string) string {
		return `- name: one
  apply: ` + note("apply1") + `
  rollback: ` + note("rollback1") + `
- name: two
  check: ` + note("check2") + `; false
  apply: ` + note("apply2") + `
- name: done
  check: ` + note("check3") + `
  apply: ` + note("apply3") + `
  rollback: ` + note("rollback3") + `
- name: bad
  apply: ` + fourth + `
  rollback: ` + note("rollback4") + `
- name: never
  apply: ` + note("apply5") + "\n"
	}
	d := f.run(steps(note("apply4")+"; echo Boom. >&2; exit 3"), Request{OnFail: OnFailRollback}, runs.StateFailed)
	if got := strings.Join(f.lines("did"), " "); got != "apply1 check2 apply2 check3 apply4 rollback1" {
		t.Errorf("done: %s", got)
	}
	expect(t, d, "web-01", "changed Done / undone Undone", "changed Done / none The step has no command to undo it", "ok Already done",
		"failed The command reported an error: Boom", "skipped Not done, because a step before it failed")
	if r := result(t, d, "web-01", 4); r.ExitCode == nil || *r.ExitCode != 3 || r.Stderr != "Boom.\n" {
		t.Errorf("%+v", r)
	}
	if want := (runs.Recap{Server: "web-01", Status: "failed", OK: 3, Changed: 2, Failed: 1, Skipped: 1}); d.Recap[0] != want {
		t.Errorf("recap %+v", d.Recap)
	}

	f.put("did", "")
	f.run(steps("exit 1"), Request{}, runs.StateFailed)
	if got := strings.Join(f.lines("did"), " "); got != "apply1 check2 apply2 check3" {
		t.Errorf("without undo: %s", got)
	}
	f.put("did", "")
	d = f.run(steps("exit 0"), Request{}, runs.StateSucceeded)
	if d.Title != "Book" || d.OnFail != OnFailStop || d.ExitCode != nil || len(d.Plays) != 1 || len(d.Plays[0].Tasks) != 5 || d.Plays[0].Tasks[0].Action != KindCommand || d.EndedAt == nil {
		t.Errorf("%+v", d)
	}
}

// Somebody who looks on sees each step begin at once, and all of them from the
// start.
func TestEventsShowWhatIsGoingOn(t *testing.T) {
	f := newFixture(t)
	var got []string
	d := f.wait(f.start(f.plan("- {name: one, apply: 'true'}\n- {name: two, apply: 'true'}\n", Request{}), func(e runs.Event) {
		switch {
		case e.Task != nil:
			got = append(got, "task "+e.Task.Name)
		case e.Result != nil:
			got = append(got, fmt.Sprintf("%d %s", e.Result.Task, e.Result.Status))
		case e.Run != nil:
			got = append(got, e.Run.State)
		}
	}), runs.StateSucceeded)
	got = slices.Compact(got) // the recap may have been told in between
	got = slices.DeleteFunc(got, func(s string) bool { return s == "running" })
	if want := []string{"task one", "task two", "1 running", "1 changed", "2 running", "2 changed", "succeeded"}; !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	var followed []int
	if err := f.engine.Follow(context.Background(), d.ID, 2, func(e runs.Event) error { followed = append(followed, e.Seq); return nil }, func() error { return nil }); err != nil || followed[0] != 3 || followed[len(followed)-1] != d.LastSeq {
		t.Errorf("%v of %d, %v", followed, d.LastSeq, err)
	}
}

func TestUndoThatFailsIsSaid(t *testing.T) {
	f := newFixture(t)
	d := f.run("on_fail: rollback\nsteps:\n- {name: one, apply: echo out, rollback: 'echo no >&2; exit 9'}\n- {name: two, apply: exit 1}\n", Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed Done / failed Undoing it failed: no")
	if r := result(t, d, "web-01", 1); r.Stdout != "out\n" {
		t.Errorf("what it printed is lost: %+v", r)
	}
	// The one asked for on the command line wins.
	d = f.run("on_fail: rollback\nsteps:\n- {name: one, apply: 'true', rollback: 'true'}\n- {name: two, apply: exit 1}\n", Request{OnFail: OnFailStop}, runs.StateFailed)
	expect(t, d, "web-01", "changed Done")
}

// ---- options ----

func TestOptions(t *testing.T) {
	f := newFixture(t)
	d := f.run(`- {name: tagged, apply: "true", when: "role=web,zone=02"}
- {name: elsewhere, apply: "true", systems: [windows, darwin]}
- {name: fails, apply: "false", ignore_failure: true}
- {name: unchanged, check: "true", apply: "false"}
- {name: after unchanged, apply: "false", if_changed: [unchanged]}
- {name: changed, apply: "true"}
- {name: after changed, apply: "true", if_changed: [unchanged, changed]}
- name: third time
  apply: echo x >> "$BOX/tries-$server"; test "$(wc -l < "$BOX/tries-$server")" -ge 3
  retry: {times: 5, wait: 1ms}
- {name: too often, apply: 'echo x >> "$BOX/more"; exit 1', retry: {times: 2, wait: 1ms}}
`, Request{Servers: []string{"web-01", "web-02"}}, runs.StateFailed)
	expect(t, d, "web-01", "skipped Only for servers with role=web,zone=02", "skipped Not for Linux", "failed The command reported an error", "ok Already done",
		"skipped Not needed, because nothing changed before it", "changed Done", "changed Done", "changed Done", "failed The command reported an error")
	expect(t, d, "web-02", "changed Done")
	if r := result(t, d, "web-01", 3); !r.Ignored {
		t.Errorf("%+v", r)
	}
	if want := (runs.Recap{Server: "web-01", Status: "failed", OK: 5, Changed: 3, Failed: 1, Skipped: 3, Ignored: 1}); d.Recap[0] != want {
		t.Errorf("recap %+v", d.Recap[0])
	}
	if n := len(f.lines("more")); n != 6 { // three times on two servers
		t.Errorf("tried %d times", n)
	}
}

func TestTimeoutStopsTheCommand(t *testing.T) {
	f := newFixture(t)
	d := f.run("- {name: slow, apply: 'echo $$ > \"$BOX/pid\"; /bin/sleep 300', timeout: 2s}\n", Request{}, runs.StateFailed)
	if r := result(t, d, "web-01", 1); !strings.HasPrefix(r.Message, "Stopped, because it took longer than ") {
		t.Errorf("%+v", r)
	}
	if f.got("pid") != "" { // a slow machine may not have come that far
		f.gone("pid")
	}
}

// ---- rollout ----

func TestRollout(t *testing.T) {
	f := newFixture(t)
	all := []string{"web-01", "web-02", "web-03", "web-04", "web-05"}
	fails := func(names string) string {
		return `steps:
- {name: one, apply: 'echo "$server" >> "$BOX/did"; case "` + names + `" in *$server*) exit 1 ;; esac'}
- {name: two, apply: "true"}
`
	}
	for name, tc := range map[string]struct {
		text   string
		req    Request
		did    int // servers that were begun
		status string
	}{
		"one after the other, all of them": {fails("web-02"), Request{}, 5, "changed failed changed changed changed"},
		"the first one fails":              {"rollout: {first: 1, at_once: 100%}\n" + fails("web-01"), Request{}, 1, "failed skipped skipped skipped skipped"},
		"the first one is fine":            {"rollout: {first: 1, at_once: 100%}\n" + fails("web-03"), Request{}, 5, "changed changed failed changed changed"},
		"stop after one":                   {"rollout: {at_once: 2, stop_after: 1}\n" + fails("web-02"), Request{}, 2, "changed failed skipped skipped skipped"},
		"stop after two":                   {"rollout: {at_once: 1, stop_after: 2}\n" + fails("web-01 web-03"), Request{}, 3, "failed changed failed skipped skipped"},
		"a share":                          {"rollout: {at_once: 40%, stop_after: 1, pause: 1ms}\n" + fails("web-04"), Request{}, 4, "changed changed changed failed skipped"},
		"the command line wins":            {"rollout: {at_once: 1, stop_after: 1}\n" + fails("web-01"), Request{AtOnce: "3"}, 3, "failed changed changed skipped skipped"},
	} {
		f.put("did", "")
		tc.req.Servers = all
		d := f.run(tc.text, tc.req, runs.StateFailed)
		var status []string
		for _, r := range d.Recap {
			status = append(status, r.Status)
		}
		if got := strings.Join(status, " "); got != tc.status || len(f.lines("did")) != tc.did {
			t.Errorf("%s: %s, done %v", name, got, f.lines("did"))
		}
	}
	d := f.run("rollout: {stop_after: 1}\n"+fails("web-01"), Request{Servers: all}, runs.StateFailed)
	expect(t, d, "web-02", "skipped Not begun, because it failed on 1 server before")
}

// The servers of a group are worked on side by side, and when one of them
// fails, what was done is undone on all of the group, and on no other.
func TestAGroupIsUndoneTogether(t *testing.T) {
	f := newFixture(t)
	// Step one ends only once both servers of the group have begun it.
	d := f.run(`on_fail: rollback
rollout: {at_once: 2, stop_after: 1}
steps:
- {name: one, apply: 'echo x >> "$BOX/one"; until [ $(( $(wc -l < "$BOX/one") % 2 )) = 0 ]; do /bin/sleep 0.01; done', rollback: 'echo "$server" >> "$BOX/undone"', timeout: 1m}
- {name: two, apply: 'test "$server" != web-04'}
`, Request{Servers: []string{"web-01", "web-02", "web-03", "web-04", "web-05"}}, runs.StateFailed)
	undone := f.lines("undone")
	slices.Sort(undone)
	if !slices.Equal(undone, []string{"web-03", "web-04"}) {
		t.Errorf("undone on %v", undone)
	}
	expect(t, d, "web-01", "changed Done", "changed Done")
	expect(t, d, "web-03", "changed Done / undone Undone")
	expect(t, d, "web-05", "skipped Not begun, because it failed on 1 server before")
}

// ---- inputs and secrets ----

func TestInputsAreNeverCommandText(t *testing.T) {
	f := newFixture(t)
	evil := "x'; touch $BOX/evil; echo \"$(touch $BOX/evil)`touch $BOX/evil`\n%PATH%"
	text := `inputs:
  what: {}
  empty: {default: ""}
steps:
- {name: print, apply: 'printf "%s|%s|%s|%s|%s" "$what" "$empty" "$server" "$server_address" "$tag_role" > "$BOX/out"'}
- {name: docker, apply: "echo '{{.Names}} {{what}}'"}
- name: file
  file: {to: "` + f.box + `/file", text: "{{what}} on {{ server }} at {{server_address}}, {{tag_role}} {{.Names}}", values: true}
`
	d := f.run(text, Request{Inputs: map[string]string{"what": evil}}, runs.StateSucceeded)
	if got := f.got("out"); got != evil+"||web-01|10.0.0.1|web" {
		t.Errorf("%q", got)
	}
	if got := f.got("file"); got != evil+" on web-01 at 10.0.0.1, web {{.Names}}" {
		t.Errorf("%q", got)
	}
	if r := result(t, d, "web-01", 2); r.Stdout != "{{.Names}} {{what}}\n" {
		t.Errorf("a command was changed: %q", r.Stdout)
	}
	if _, err := os.Stat(filepath.Join(f.box, "evil")); err == nil {
		t.Error("an input was run as a command")
	}
	if len(d.Inputs) != 2 || d.Inputs[0].Label != "what" || !strings.HasPrefix(d.Inputs[0].Value, "x'; touch") {
		t.Errorf("%+v", d.Inputs)
	}
	for name, tc := range map[string]struct {
		text   string
		inputs map[string]string
		says   string
	}{
		"missing":     {text, nil, "what is missing"},
		"unknown":     {text, map[string]string{"what": "x", "wat": "y"}, `no input "wat"`},
		"no choice":   {"inputs: {a: {choices: [x, y], default: x}}\nsteps: [{name: a, apply: b}]\n", map[string]string{"a": "z"}, "not one of x, y"},
		"a package":   {"inputs: {a: {}}\nsteps: [{name: s, package: {name: '{{a}}'}}]\n", map[string]string{"a": "nginx;reboot"}, "not the name of a package"},
		"an option":   {"inputs: {a: {}}\nsteps: [{name: s, package: {name: '{{a}}'}}]\n", map[string]string{"a": "--purge"}, "not the name of a package"},
		"a path":      {"inputs: {a: {}}\nsteps: [{name: s, file: {to: '/etc/{{a}}', text: x}}]\n", map[string]string{"a": "../shadow"}, "not the whole path"},
		"no tag":      {"steps: [{name: s, ask: 'In {{tag_rack}}?'}]\n", nil, `no tag "rack"`},
		"a file name": {"steps: [{name: s, file: {to: /x, from: files/none}}]\n", nil, "there is no file files/none"},
	} {
		if _, err := f.tryPlan(tc.text, Request{Inputs: tc.inputs}); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSecretsAreMaskedEverywhere(t *testing.T) {
	f := newFixture(t)
	const secret = "p4ss w0rd'\"$x\\y"
	text := `inputs: {token: {label: Token, secret: deploy-token}}
steps:
- {name: print, apply: 'echo "it is $token"; echo "$token" >&2; printf %s "$token" > "$BOX/plain"'}
- name: config
  file: {to: "` + f.box + `/config", text: "key={{token}}\n", values: true}
- {name: fail, apply: 'echo "wrong: $token" >&2; exit 1'}
`
	if _, err := f.tryPlan(text, Request{}); err == nil || !strings.Contains(err.Error(), `no secret "deploy-token"`) {
		t.Errorf("without the secret: %v", err)
	}
	if err := core.NewSecretStore(f.app.ConfigDir).Set("deploy-token", secret); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tryPlan(text, Request{Inputs: map[string]string{"token": "x"}}); err == nil || !strings.Contains(err.Error(), "secret store") {
		t.Errorf("a secret that is given: %v", err)
	}
	var seen strings.Builder
	active := f.start(f.plan(text, Request{}), func(e runs.Event) {
		if e.Result != nil {
			fmt.Fprintf(&seen, "%+v\n", *e.Result)
		}
	})
	d := f.wait(active, runs.StateFailed)
	if f.got("plain") != secret || f.got("config") != "key="+secret {
		t.Errorf("the server got %q and %q", f.got("plain"), f.got("config"))
	}
	if info, err := os.Stat(filepath.Join(f.box, "config")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("a file with a secret is open to others: %v, %v", info, err)
	}
	if d.Inputs[0].Value != "from deploy-token" || !strings.Contains(table(d), core.RedactPlaceholder) {
		t.Errorf("%+v\n%s", d.Inputs, table(d))
	}
	if strings.Contains(seen.String(), "w0rd") {
		t.Errorf("an event has it:\n%s", seen.String())
	}
	_ = filepath.WalkDir(f.app.ConfigDir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if data, _ := os.ReadFile(path); strings.Contains(string(data), "w0rd") { // #nosec G304 -- of this test
				t.Errorf("%s has it", path)
			}
		}
		return nil
	})

	f.mu.Lock()
	f.old = []string{proto.CapabilityExecEnv}
	f.mu.Unlock()
	f.cut()
	f.forgetCapabilities("web-01")
	d = f.run(text, Request{}, runs.StateFailed)
	if r := result(t, d, "web-01", 1); !strings.Contains(r.Message, "Needs a newer agent") {
		t.Errorf("with an old agent: %+v", r)
	}
	if err := core.NewSecretStore(f.app.ConfigDir).Set("deploy-token", "abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Start(context.Background(), f.plan(text, Request{}), nil); err == nil || !strings.Contains(err.Error(), "could not be hidden") {
		t.Errorf("a short secret: %v", err)
	}
}

// ---- trial ----

func TestTrialRunsOnlyChecks(t *testing.T) {
	f := newFixture(t)
	d := f.run(`rollout: {first: 1, pause: 1h}
steps:
- {name: done, check: "true", apply: 'echo x >> "$BOX/did"'}
- {name: open, check: "false", apply: 'echo x >> "$BOX/did"', rollback: 'echo x >> "$BOX/did"'}
- {name: blind, apply: 'echo x >> "$BOX/did"'}
- {name: after, apply: 'echo x >> "$BOX/did"', if_changed: done}
- {name: sure, ask: 'Sure?'}
`, Request{All: true, Check: true}, runs.StateSucceeded)
	expect(t, d, "web-05", "ok Already done", "changed Would run its command, as it is not done yet", "changed Would run its command", "skipped Would not be needed", "skipped Would ask: Sure?")
	if f.got("did") != "" {
		t.Errorf("it did %q", f.got("did"))
	}
}

// ---- ask ----

func TestAsk(t *testing.T) {
	f := newFixture(t)
	text := `inputs: {version: {default: "2"}}
rollout: {first: 1, at_once: 100%}
steps:
- {name: one, apply: 'echo "$server" >> "$BOX/did"', rollback: 'echo "undo-$server" >> "$BOX/did"'}
- {name: sure, ask: "Is {{version}} fine?"}
- {name: two, apply: 'echo "two-$server" >> "$BOX/did"'}
`
	three := Request{Servers: []string{"web-01", "web-02", "web-03"}}
	var states []string
	active := f.start(f.plan(text, three), func(e runs.Event) {
		if e.Run != nil && (len(states) == 0 || states[len(states)-1] != e.Run.State) {
			states = append(states, e.Run.State)
		}
	})
	q := f.asks(active)
	if q.Text != "Is 2 fine?" || !slices.Equal(q.Servers, []string{"web-01"}) || f.got("did") != "web-01" {
		t.Errorf("%+v, did %q", q, f.got("did"))
	}
	// Any fleet process can answer, and only once.
	other := New(f.app, runs.SourceApp)
	if run, err := other.Answer(active.ID, true); err != nil || run.Question != nil && run.Question.ID == q.ID {
		t.Fatalf("%+v, %v", run, err)
	}
	q = f.asks(active)
	if !slices.Equal(q.Servers, []string{"web-02", "web-03"}) || q.ID != 2 {
		t.Errorf("%+v", q)
	}
	if _, err := other.Answer(active.ID, false); err != nil {
		t.Fatal(err)
	}
	d := f.wait(active, runs.StateCanceled)
	if r := result(t, d, "web-01", 2); !strings.HasPrefix(r.Message, "Answered yes by ") {
		t.Errorf("%+v", r)
	}
	if r := result(t, d, "web-02", 2); r.Status != runs.StatusSkipped || !strings.HasPrefix(r.Message, "Answered no by ") {
		t.Errorf("%+v", r)
	}
	if strings.Contains(f.got("did"), "undo") || strings.Contains(f.got("did"), "two-web-02") || !strings.Contains(f.got("did"), "two-web-01") || !strings.Contains(d.Error, "was no") {
		t.Errorf("did %q, error %q", f.got("did"), d.Error)
	}
	if !slices.Equal(states, []string{"running", "asking", "running", "asking", "running", "canceled"}) {
		t.Errorf("states %v", states)
	}
	if _, err := other.Answer(active.ID, true); !errors.Is(err, runs.ErrNotAsked) {
		t.Errorf("an answer to a run that has ended: %v", err)
	}

	// With rollback, no undoes this group.
	f.put("did", "")
	three.OnFail = OnFailRollback
	active = f.start(f.plan(text, three), nil)
	f.asks(active)
	if _, err := f.engine.Answer(active.ID, false); err != nil {
		t.Fatal(err)
	}
	d = f.wait(active, runs.StateCanceled)
	if got := f.lines("did"); !slices.Equal(got, []string{"web-01", "undo-web-01"}) || !strings.HasPrefix(result(t, d, "web-02", 1).Message, "Not begun, because the answer") {
		t.Errorf("did %v\n%s", got, table(d))
	}

	// Nobody there.
	f.engine.answerLimit = 20 * time.Millisecond
	d = f.run(text, Request{}, runs.StateCanceled)
	expect(t, d, "web-01", "changed Done", "skipped Nobody answered in time, which counts as no")
	// Answered in advance.
	d = f.run(text, Request{Yes: true}, runs.StateSucceeded)
	expect(t, d, "web-01", "changed Done", "ok Answered yes in advance", "changed Done")
	f.engine.answerLimit = time.Hour
	active = f.start(f.plan(text, Request{OnFail: OnFailRollback}), nil)
	f.asks(active)
	if _, err := f.engine.Cancel(active.ID); err != nil {
		t.Fatal(err)
	}
	d = f.wait(active, runs.StateCanceled)
	expect(t, d, "web-01", "changed Done", "skipped Not answered, because the run was stopped", "skipped Not done, because the run was stopped")
}

// ---- stopping, lost connections ----

func TestCancelStopsCommands(t *testing.T) {
	f := newFixture(t)
	text := `on_fail: rollback
steps:
- {name: one, apply: "true", rollback: 'echo undo >> "$BOX/did"'}
- {name: slow, apply: 'echo $$ > "$BOX/pid"; /bin/sleep 300', retry: {times: 3}, ignore_failure: true}
- {name: never, apply: 'echo x >> "$BOX/did"'}
`
	active := f.start(f.plan(text, Request{Servers: []string{"web-01", "web-02"}}), nil)
	f.await("pid")
	if _, err := New(f.app, runs.SourceApp).Cancel(active.ID); err != nil { // from another process
		t.Fatal(err)
	}
	d := f.wait(active, runs.StateCanceled)
	expect(t, d, "web-01", "changed Done", "failed Stopped before it was finished", "skipped Not done, because the run was stopped")
	expect(t, d, "web-02", "skipped Not begun, because the run was stopped")
	f.gone("pid")
	if f.got("did") != "" {
		t.Errorf("after the end it did %q", f.got("did"))
	}
	if _, err := f.engine.Cancel(active.ID); !errors.Is(err, runs.ErrNotStoppable) {
		t.Errorf("%v", err)
	}

	// A daemon that stops ends its runs, and says why.
	f.put("pid", "")
	active = f.start(f.plan(text, Request{}), nil)
	f.await("pid")
	f.engine.Close()
	f.wait(active, runs.StateInterrupted)
	f.gone("pid")
	if _, err := f.engine.Start(context.Background(), f.plan(text, Request{}), nil); !errors.Is(err, runs.ErrClosed) {
		t.Errorf("%v", err)
	}
}

func TestLongCommandsAreJobs(t *testing.T) {
	f := newFixture(t)
	d := f.run("- {name: long, apply: 'echo \"$server\"; exit 4', timeout: 20m}\n", Request{}, runs.StateFailed)
	if r := result(t, d, "web-01", 1); r.ExitCode == nil || *r.ExitCode != 4 || r.Stdout != "web-01\n" {
		t.Errorf("%+v", r)
	}
	active := f.start(f.plan("- {name: long, apply: 'echo $$ > \"$BOX/pid\"; /bin/sleep 300', timeout: 20m}\n", Request{}), nil)
	f.await("pid")
	active.Cancel()
	expect(t, f.wait(active, runs.StateCanceled), "web-01", "failed Stopped before it was finished")
	f.gone("pid")
}

func TestServersThatDoNotAnswer(t *testing.T) {
	f := newFixture(t)
	f.down["10.0.0.1:2222"] = true
	d := f.run("- {name: one, apply: 'true'}\n- {name: two, apply: 'true'}\n", Request{Servers: []string{"web-01", "web-02"}}, runs.StateFailed)
	expect(t, d, "web-01", "unreachable No answer", "skipped Not done, because a step before it failed")
	expect(t, d, "web-02", "changed Done", "changed Done")
	if d.Recap[0].Status != runs.StatusUnreachable || d.Recap[0].Unreachable != 1 {
		t.Errorf("%+v", d.Recap[0])
	}
	d = f.run("- {name: a, file: {to: /x, text: x}, retry: {times: 1, wait: 1ms}}\n", Request{}, runs.StateFailed)
	expect(t, d, "web-01", "unreachable No answer")

	// The connection breaks while a command runs: nobody knows what came of
	// it, so it is not run again.
	active := f.start(f.plan("- {name: one, apply: 'echo x >> \"$BOX/did\"; /bin/sleep 2', retry: {times: 3, wait: 1ms}}\n", Request{Servers: []string{"web-03"}}), nil)
	f.await("did")
	f.cut()
	d = f.wait(active, runs.StateFailed)
	expect(t, d, "web-03", "failed The connection was lost, so it is not known whether this was done")
	if n := len(f.lines("did")); n != 1 {
		t.Errorf("it ran %d times", n)
	}
	// A check that gives no answer keeps the step from being done.
	f.put("did", "")
	active = f.start(f.plan("- {name: one, check: 'echo x >> \"$BOX/did\"; /bin/sleep 2', apply: 'echo y >> \"$BOX/did\"'}\n", Request{Servers: []string{"web-03"}}), nil)
	f.await("did")
	f.cut()
	d = f.wait(active, runs.StateFailed)
	expect(t, d, "web-03", "failed It could not be found out whether this is done already, so it was not done")
	if f.got("did") != "x" {
		t.Errorf("did %q", f.got("did"))
	}
}

// A run whose process died says no more than is known, also to those who
// follow it.
func TestInterrupted(t *testing.T) {
	f := newFixture(t)
	id, err := runs.NewID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Runs.Create(id); err != nil {
		t.Fatal(err)
	}
	log, err := f.engine.Runs.OpenLog(runs.Run{ID: id, State: runs.StateAsking, Servers: []string{"web-01"}, Question: &runs.Question{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	log.Update(true, func(*runs.Run) {})
	log.Add(runs.Event{Type: runs.EventPlay, Play: &runs.Play{ID: 1}})
	log.Add(runs.Event{Type: runs.EventTask, Task: &runs.Task{ID: 1, Play: 1, Name: "a"}})
	log.Add(runs.Event{Type: runs.EventResult, Result: &runs.Result{Task: 1, Server: "web-01", Status: runs.StatusRunning}})
	log.Close()
	d, err := f.engine.Detail(id)
	if err != nil || d.State != runs.StateInterrupted || d.Question != nil {
		t.Fatalf("%+v, %v", d, err)
	}
	expect(t, d, "web-01", "failed Fleet ended before this was done, so its outcome is not known")
	var got []string
	err = f.engine.Follow(context.Background(), id, d.LastSeq, func(e runs.Event) error {
		if e.Result != nil {
			got = append(got, e.Result.Status)
		}
		if e.Run != nil {
			got = append(got, e.Run.State)
		}
		return nil
	}, func() error { return nil })
	if err != nil || !slices.Equal(got, []string{"failed", "interrupted"}) {
		t.Errorf("%v, %v", got, err)
	}
	if _, err := f.engine.Answer(id, true); !errors.Is(err, runs.ErrNotAsked) {
		t.Errorf("%v", err)
	}
}

// ---- policy, approval, audit ----

func TestPolicyCoversEveryKindOfStep(t *testing.T) {
	f := newFixture(t)
	policy, err := core.NewCmdPolicyStore(f.app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	for pattern, text := range map[string]string{
		"package nginx":       "- {name: s, package: {name: nginx}}\n",
		"apt install":         "- {name: s, package: {name: nginx}}\n",
		"service sshd":        "- {name: s, service: {name: sshd, state: stopped}}\n",
		"systemctl stop sshd": "- {name: s, service: {name: sshd, state: stopped}}\n",
		"file /etc/shadow":    "- {name: s, file: {to: /etc/shadow, text: x}}\n",
		"chmod -- 0777":       "- {name: s, file: {to: /x, text: x, mode: '0777'}}\n",
		"chown -- 'root'":     "- {name: s, file: {to: /x, text: x, owner: root}}\n",
		"updates all":         "- {name: s, updates: all}\n",
		"shutdown":            "- {name: s, restart: always}\n",
		"wait http://evil":    "- {name: s, wait: {url: 'http://evil/x'}}\n",
		"wipe-it":             "- {name: s, wait: {command: wipe-it}}\n",
		"undo-it":             "- {name: s, apply: x, rollback: undo-it}\n",
		"rm -rf /srv":         "inputs: {dir: {default: /srv}}\nsteps:\n- {name: s, apply: 'rm -rf \"$dir\"'}\n",
	} {
		if err := policy.SetDenyPatterns([]string{pattern}); err != nil {
			t.Fatal(err)
		}
		var denied *runs.DeniedError
		if _, err := f.tryPlan(text, Request{}); !errors.As(err, &denied) {
			t.Errorf("deny %q: %v", pattern, err)
		}
		if err := policy.SetDenyPatterns(nil); err != nil {
			t.Fatal(err)
		}
		if err := policy.SetConfirmPatterns([]string{pattern}); err != nil {
			t.Fatal(err)
		}
		if p, err := f.tryPlan(text, Request{}); err != nil || p.Confirm == "" {
			t.Errorf("confirm %q: %+v, %v", pattern, p, err)
		}
		if err := policy.SetConfirmPatterns(nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(core.CmdPolicyPath(f.app.ConfigDir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var denied *runs.DeniedError
	if _, err := f.tryPlan("- {name: s, apply: x}\n", Request{}); !errors.As(err, &denied) {
		t.Errorf("an unreadable policy: %v", err)
	}
}

func TestApprovalCoversTheContent(t *testing.T) {
	f := newFixture(t)
	f.write("files/page", "one\n")
	text := "- {name: page, file: {to: \"" + f.box + "/page\", from: files/page}}\n"
	stage := func() runs.Run {
		t.Helper()
		run, err := f.engine.Stage(f.plan(text, Request{Group: "zone=01"}), core.ApprovalOrigin{Operator: "someone"})
		if err != nil || run.State != runs.StateWaiting {
			t.Fatalf("%+v, %v", run, err)
		}
		return run
	}
	run := stage()
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil || approval.Playbook == nil || approval.Playbook.RunID != run.ID || approval.Playbook.Title != "Book" || approval.Ansible != nil {
		t.Fatalf("%+v, %v", approval, err)
	}
	// An older fleet takes it for a command, and must not run that.
	if core.ValidateApprovalServer(approval.Server) == nil {
		t.Errorf("%q could be the name of a server", approval.Server)
	}
	d, err := f.engine.Detail(run.ID)
	if err != nil || d.Requested == nil || d.Requested.Changed || !strings.Contains(d.Requested.Playbook, "files/page") || len(d.Requested.Files) != 1 || d.Requested.Files[0] != (runs.RequestedFile{Path: "files/page", Bytes: 4}) {
		t.Fatalf("%+v, %v", d.Requested, err)
	}
	// What is there by now is not what somebody approves, nor what runs.
	f.write("files/page", "two\n")
	if d, err = f.engine.Detail(run.ID); err != nil || !d.Requested.Changed || d.Requested.ChangedNote != "" {
		t.Errorf("%+v, %v", d.Requested, err)
	}
	copied := filepath.Join(d.Requested.Folder, "files", "page")
	if err := os.WriteFile(copied, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "the copy of") {
		t.Fatalf("another copy: %v", err)
	}
	if got, _ := f.engine.Get(run.ID); got.State != runs.StateWaiting {
		t.Errorf("%+v", got)
	}
	if err := os.WriteFile(copied, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	d = f.wait(active, runs.StateSucceeded)
	if _, err := f.engine.Copy(run.ID); err == nil || d.Requested != nil {
		t.Error("the copy is still there")
	}
	if f.got("page") != "one" || d.ApprovedBy == "" || d.ID != run.ID {
		t.Errorf("%q, %+v", f.got("page"), d)
	}
	if approval, _ = core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID); approval.Status != core.ApprovalExecuted {
		t.Errorf("%+v", approval)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil {
		t.Error("approved twice")
	}

	// A tag can be part of a command, so it is approved as well.
	run = stage()
	tags := core.NewTagStore(f.app.ConfigDir)
	if err := tags.SetTags("web-01", map[string]string{"folder": "/elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "the tags of its servers have changed") {
		t.Fatalf("other tags: %v", err)
	}
	if err := tags.SetTags("web-01", map[string]string{"folder": ""}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Cancel(run.ID); err != nil {
		t.Fatal(err)
	}

	// The server's name leads elsewhere now.
	run = stage()
	record, _ := f.app.GetServer("web-01")
	record.Address = "10.9.9.9"
	if err := f.app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "10.9.9.9") {
		t.Errorf("another machine: %v", err)
	}
	if got, err := f.engine.Cancel(run.ID); err != nil || got.State != runs.StateRejected {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil {
		t.Error("approved after it was rejected")
	}
	if _, err := f.engine.Copy(run.ID); err == nil {
		t.Error("the copy of a rejected request is still there")
	}

	// One from a fleet that made no copy.
	run = stage()
	f.engine.Forget(run.ID)
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); !errors.Is(err, runs.ErrNoCopy) {
		t.Errorf("without a copy: %v", err)
	}
}

func TestRunsAreAudited(t *testing.T) {
	f := newFixture(t)
	f.run("- {name: one, apply: exit 3}\n", Request{}, runs.StateFailed)
	entries, err := f.app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "playbook.") {
			got = append(got, e.Action+" "+e.Target+" "+e.Details)
		}
	}
	if len(got) != 4 || !strings.HasPrefix(got[0], `playbook.run web-01 playbook="Book" file=`) || got[1] != `playbook.exec web-01 playbook="Book" command="exit 3" exit_code=3` ||
		!strings.HasPrefix(got[2], `playbook.result web-01 playbook="Book" status=failed steps="one=failed" error="step \"one\" failed" run=`) ||
		!strings.Contains(got[3], `title="Book" check=false state=failed`) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	// A run whose output cannot be masked does not happen.
	if err := os.WriteFile(core.PolicyPath(f.app.ConfigDir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Start(context.Background(), f.plan("- {name: one, apply: exit 3}\n", Request{}), nil); err == nil || !strings.Contains(err.Error(), "redaction") {
		t.Errorf("%v", err)
	}
}

func TestApprovalShowsTheTagsThatMatter(t *testing.T) {
	f := newFixture(t)
	if err := core.NewTagStore(f.app.ConfigDir).SetTags("web-01", map[string]string{"size": "large"}); err != nil {
		t.Fatal(err)
	}
	text := "- {name: a, apply: 'echo {{tag_zone}}'}\n- {name: b, apply: x, when: role=web}\n"
	p := f.plan(text, Request{All: true})
	if used := p.tagsUsed(); !slices.Contains(used, "zone") || !slices.Contains(used, "role") || slices.Contains(used, "size") {
		t.Errorf("%v", used)
	}
	if got := p.tagValues("zone"); !strings.Contains(got, "01 on web-01") {
		t.Errorf("%q", got)
	}
	run, err := f.engine.Stage(p, core.ApprovalOrigin{Operator: "someone"})
	if err != nil {
		t.Fatal(err)
	}
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil || !slices.ContainsFunc(approval.Playbook.Shown, func(d core.ApprovalDetail) bool {
		return d.Label == "Tag zone" && strings.Contains(d.Value, "01 on web-01")
	}) {
		t.Errorf("%+v, %v", approval, err)
	}
}

// Whoever approves a run sees the inputs to their end, and which servers a tag's
// value is on.
func TestTheApprovalHasWholeInputs(t *testing.T) {
	f := newFixture(t)
	const text = "inputs: {note: {default: \"\"}, more: {default: \"\"}, rest: {default: \"\"}, last: {default: \"\"}, end: {default: \"\"}}\nsteps:\n- {name: a, apply: 'printf %s \"$note\" > \"$BOX/ran\"'}\n"
	value := "a harmless text\n" + strings.Repeat("x", 1000) + "\u202e and the end"
	run, err := f.engine.Stage(f.plan(text, Request{Inputs: map[string]string{"note": value}}), core.ApprovalOrigin{Operator: "bot"})
	if err != nil {
		t.Fatal(err)
	}
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(approval.Playbook.Shown, func(d core.ApprovalDetail) bool { return d.Value == value }) {
		t.Errorf("%+v", approval.Playbook.Shown)
	}
	if !strings.HasSuffix(run.Inputs[0].Value, `\u202e and the end`) { // on the page of the run
		t.Errorf("%q", run.Inputs[0].Value)
	}
	long := strings.Repeat("x", maxInput)
	_, err = f.engine.Stage(f.plan(text, Request{Inputs: map[string]string{"note": long, "more": long, "rest": long, "last": long, "end": long}}), core.ApprovalOrigin{Operator: "bot"})
	if !errors.Is(err, core.ErrApprovalTooLong) {
		t.Errorf("more than anybody could look through: %v", err)
	}
	// The record of a run that nobody has to approve is cut, and says so.
	kept, err := f.engine.newRun(f.plan(text, Request{Inputs: map[string]string{"note": value}}), func(s string) string { return s }, false)
	if err != nil || !strings.HasSuffix(kept.Inputs[0].Value, "xx…") {
		t.Errorf("%q, %v", kept.Inputs[0].Value, err)
	}
}
