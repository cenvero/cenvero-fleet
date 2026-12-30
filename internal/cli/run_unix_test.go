// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
)

// What `fleet run` prints about a playbook of commands is what it has always
// printed.
func TestRunPrintsAsBefore(t *testing.T) {
	dir := setupRealAgent(t)
	box := t.TempDir()
	playbook := writeLocalScript(t, "deploy.yaml", `name: deploy
steps:
  - name: there
    check: echo yes
    apply: exit 1
  - name: install
    apply: echo hello
    rollback: echo undone > `+box+`/undone
  - name: careful
    apply: "true"
  - name: broken
    apply: echo out; echo why >&2; exit 3
  - name: never
    apply: "true"
`)
	res := runExecFleet(t, dir, "run", playbook, "box", "--dry-run")
	if want := "Playbook: deploy (dry-run)\nTargets (1): box\nSteps:\n  1. there\n       check:    echo yes\n       apply:    exit 1\n  2. install\n       apply:    echo hello\n       rollback: echo undone > " + box + "/undone\n  3. careful\n       apply:    true\n  4. broken\n       apply:    echo out; echo why >&2; exit 3\n  5. never\n       apply:    true\n"; res.err != nil || res.stdout != want {
		t.Errorf("--dry-run: %v\n%s", res.err, res.stdout)
	}
	res = runExecFleet(t, dir, "run", playbook, "box")
	if want := `Playbook: deploy

box [FAILED]
  satisfied        there
  applied          install
  applied          careful
  failed           broken
                   why
  skipped          never
  error: step "broken" failed
`; res.err == nil || res.err.Error() != `playbook "deploy" failed on one or more servers` || res.stdout != want {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	res = runExecFleet(t, dir, "run", playbook, "box", "--on-fail", "rollback")
	if want := "  satisfied        there\n  rolledback       install\n  rollback-skipped careful\n  failed           broken\n"; res.err == nil || !strings.Contains(res.stdout, want) {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	if text, _ := os.ReadFile(filepath.Join(box, "undone")); string(text) != "undone\n" { // #nosec G304 -- of this test
		t.Errorf("undone: %q", text)
	}
	if res = runExecFleet(t, dir, "run", playbook, "box", "--on-fail", "explode"); res.err == nil || !strings.Contains(res.err.Error(), "invalid --on-fail") {
		t.Errorf("%v", res.err)
	}
}

func TestRunVersionTwo(t *testing.T) {
	dir := setupRealAgent(t)
	box := t.TempDir()
	playbook := writeLocalScript(t, "page.yaml", `name: The page
inputs: {title: {label: Title}}
steps:
  - name: page
    file: {to: `+box+`/page, text: "{{title}}\n", values: true}
  - name: sure
    ask: Is it fine?
  - name: end
    apply: echo "$title" > `+box+`/end
`)
	got := func(name string) string {
		text, _ := os.ReadFile(filepath.Join(box, name)) // #nosec G304 -- of this test
		return string(text)
	}
	if res := runExecFleet(t, dir, "run", playbook, "box"); res.err == nil || !strings.Contains(res.err.Error(), "Title is missing") {
		t.Errorf("without an input: %v", res.err)
	}
	if res := runExecFleet(t, dir, "run", playbook, "box", "--set", "title"); res.err == nil || !strings.Contains(res.err.Error(), "NAME=VALUE") {
		t.Errorf("%v", res.err)
	}
	if res := runExecFleet(t, dir, "run", playbook, "box", "--set", "title=x"); res.err == nil || !strings.Contains(res.err.Error(), "--yes") || got("page") != "" {
		t.Errorf("nobody to ask: %v", res.err)
	}
	if res := runExecFleet(t, dir, "run", playbook, "--all", "--set", "title=a b", "--trial"); res.err != nil || got("page") != "" ||
		!strings.Contains(res.stdout, "  would change     page: Would make the file\n") || !strings.Contains(res.stdout, "+a b") || !strings.Contains(res.stdout, "nothing was changed") {
		t.Errorf("a trial: %v\n%s", res.err, res.stdout)
	}
	if res := runExecFleet(t, dir, "run", playbook, "box", "--set", "title=a b", "--yes"); res.err != nil || got("page") != "a b\n" || got("end") != "a b\n" ||
		!strings.Contains(res.stdout, "  applied          page: Made the file\n  satisfied        sure: Answered yes in advance\n  applied          end\n") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}

	// Somebody at a terminal answers.
	was := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = was })
	if res := runFleetWithInput(t, dir, "what?\nno\n", "run", playbook, "box", "--set", "title=c"); res.err == nil || !strings.Contains(res.err.Error(), "was no") || got("page") != "c\n" || got("end") != "a b\n" ||
		!strings.Contains(res.stderr, "Is it fine?") || !strings.Contains(res.stderr, "Please answer") {
		t.Errorf("no: %v\n%s\n%s", res.err, res.stdout, res.stderr)
	}
	if res := runFleetWithInput(t, dir, "y\n", "run", playbook, "box", "--set", "title=d"); res.err != nil || got("end") != "d\n" {
		t.Errorf("yes: %v\n%s", res.err, res.stderr)
	}
	stdinIsTerminal = was

	res := runExecFleet(t, dir, "run", playbook, "box", "--set", "title=d", "--yes", "--json")
	var last runs.Event
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	for i, line := range lines {
		last = runs.Event{}
		if err := json.Unmarshal([]byte(line), &last); err != nil || last.Seq != i+1 {
			t.Fatalf("%v in %s", err, line)
		}
	}
	if res.err != nil || last.Run == nil || last.Run.State != runs.StateSucceeded {
		t.Errorf("%v, %+v", res.err, last)
	}

	if res := runExecFleet(t, dir, "playbook", "runs", "--json"); res.err != nil || strings.Count(res.stdout, `"title": "The page"`) != 5 {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	if res := runExecFleet(t, dir, "playbook", "show", last.Run.ID); res.err != nil || !strings.Contains(res.stdout, "Title: d\n") || !strings.Contains(res.stdout, "Already as it should be") || !strings.Contains(res.stdout, "succeeded in ") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	if res := runExecFleet(t, dir, "playbook", "cancel", last.Run.ID); res.err == nil {
		t.Error("a run that has ended was stopped")
	}
}

func TestRunWaitsForApproval(t *testing.T) {
	dir := setupRealAgent(t)
	box := t.TempDir()
	playbook := writeLocalScript(t, "touch.yaml", "name: Touch\ninputs: {word: {label: Word, default: hi}}\nsteps:\n  - name: touch\n    apply: echo \"$word\" > "+box+"/x\n")
	stage := func() string {
		t.Helper()
		res := runExecFleet(t, dir, "run", playbook, "box", "--set", "word=yo", "--require-approval")
		if res.err != nil || !strings.Contains(res.stdout, "fleet approve ") {
			t.Fatalf("%v\n%s", res.err, res.stdout)
		}
		return strings.TrimSpace(res.stdout[strings.LastIndex(res.stdout, " "):])
	}
	id := stage()
	if _, err := os.Stat(filepath.Join(box, "x")); err == nil {
		t.Fatal("it did not wait")
	}
	if res := runExecFleet(t, dir, "approvals", "list"); res.err != nil || !strings.Contains(res.stdout, core.ApprovalPlaybookServer) || !strings.Contains(res.stdout, "word=yo") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	touch, err := os.ReadFile(playbook) // #nosec G304 -- of this test
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(playbook, []byte("name: Touch\nsteps:\n  - {name: other, apply: echo other}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runExecFleet(t, dir, "approve", id); res.err == nil || !strings.Contains(res.stdout, "Word: yo") || !strings.Contains(res.stdout, `    |     apply: echo "$word" > `) || !strings.Contains(res.stdout, "something else in the playbook's own folder now") {
		t.Errorf("without --yes: %v\n%s", res.err, res.stdout)
	}
	if res := runExecFleet(t, dir, "approve", id, "--yes"); res.err != nil {
		t.Errorf("%v\n%s", res.err, res.combined)
	}
	if text, _ := os.ReadFile(filepath.Join(box, "x")); string(text) != "yo\n" { // #nosec G304 -- of this test
		t.Errorf("%q", text)
	}
	if err := os.WriteFile(playbook, touch, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runExecFleet(t, dir, "approvals", "reject", stage()); res.err != nil || !strings.Contains(res.stdout, "rejected the run of") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
}

func TestPlaybookCommands(t *testing.T) {
	dir := setupRealAgent(t)
	if res := runExecFleet(t, dir, "playbook", "new", "My server", "--from", "nothing"); res.err == nil || !strings.Contains(res.stderr, "update-all") {
		t.Errorf("%v\n%s", res.err, res.stderr)
	}
	res := runExecFleet(t, dir, "playbook", "new", "My server", "--from", "web-server")
	if res.err != nil || !strings.HasSuffix(strings.TrimSpace(res.stdout), "my-server.yaml") {
		t.Fatalf("%v\n%s", res.err, res.stdout)
	}
	if res := runExecFleet(t, dir, "playbook", "list"); res.err != nil || !strings.Contains(res.stdout, "My server") || !strings.Contains(res.stdout, "never run") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	for _, name := range []string{"my-server", "my-server.yaml", strings.TrimSpace(res.stdout)} {
		if res := runExecFleet(t, dir, "playbook", "check", name); res.err != nil || !strings.Contains(res.stdout, "Installs nginx") {
			t.Errorf("%s: %v\n%s", name, res.err, res.stdout)
		}
	}
	if res := runExecFleet(t, dir, "run", "my-server", "box", "--dry-run"); res.err != nil || !strings.Contains(res.stdout, "Waits until port 80 is in use") {
		t.Errorf("%v\n%s", res.err, res.stdout)
	}
	bad := writeLocalScript(t, "bad.yaml", "name: Bad\nsteps:\n  - name: one\n    aply: x\n")
	if res := runExecFleet(t, dir, "playbook", "check", bad); res.err == nil || !strings.Contains(res.err.Error(), `playbook "Bad" step "one" (line 4): "aply" is not known here`) {
		t.Errorf("%v", res.err)
	}

	// Started from the web console, a run gets neither the controller's files
	// nor its secrets.
	t.Setenv(webConsoleRunEnv, "1")
	secret := writeLocalScript(t, "secret.yaml", "name: S\ninputs: {token: {secret: token}}\nsteps:\n  - {name: one, apply: x}\n")
	if res := runExecFleet(t, dir, "run", secret, "box"); res.err == nil || !strings.Contains(res.err.Error(), "never reach the browser") {
		t.Errorf("%v", res.err)
	}
	if res := runExecFleet(t, dir, "run", filepath.Join(dir, "tokens.json"), "box"); res.err == nil || !strings.Contains(res.err.Error(), "denied") {
		t.Errorf("%v", res.err)
	}
	if res := runExecFleet(t, dir, "run", "my-server", "box", "--dry-run"); res.err != nil {
		t.Errorf("fleet's own playbook: %v", res.err)
	}
}
