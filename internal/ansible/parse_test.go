// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/runs"
)

func parseAll(t *testing.T, structured bool, output string) Detail {
	t.Helper()
	var events []Event
	run := Run{}
	p := newParser("/p", []string{"web-01", "web-02", "web-03", "db-01"}, func(s string) string { return strings.ReplaceAll(s, "hunter2", "[REDACTED]") },
		func(e Event) { e.Seq = len(events) + 1; events = append(events, e) },
		func(stats []Recap) {
			for i := range stats {
				stats[i].Settle()
			}
			run.Recap = stats
		})
	readLines(strings.NewReader(output), func(line []byte) {
		if structured {
			p.jsonLine(line)
		} else {
			p.textLine(line)
		}
	})
	p.finish()
	return runs.Fold(run, events, false)
}

func resultsOf(d Detail, task string) map[string]Result {
	out := map[string]Result{}
	for _, play := range d.Plays {
		for _, t := range play.Tasks {
			if t.Name == task {
				for _, r := range t.Results {
					out[r.Server] = r
				}
			}
		}
	}
	return out
}

func jsonTask(id, name string) string {
	return fmt.Sprintf(`"task":{"duration":{"start":"2026-12-26T10:00:00Z"},"id":%q,"name":%q,"path":"/p/roles/x/tasks/main.yml:4"}`, id, name)
}

func TestJSONLines(t *testing.T) {
	line := func(event, rest string) string {
		return fmt.Sprintf(`{"_event":%q,"_timestamp":"2026-12-26T10:00:01.5Z",%s}`, event, rest) + "\n"
	}
	result := func(event, task, host, result string) string {
		return line(event, fmt.Sprintf(`"hosts":{%q:%s},%s`, host, result, jsonTask(task, "T"+task)))
	}
	d := parseAll(t, true, strings.Join([]string{
		"Using /p/ansible.cfg as config file\n",
		line("v2_playbook_on_play_start", `"play":{"name":"One","id":"a"},"tasks":[]`),
		line("v2_playbook_on_task_start", `"hosts":{},`+jsonTask("1", "T1")),
		result("v2_runner_on_ok", "1", "web-01", `{"action":"template","changed":true,"diff":[{"before":"","after":"a\nb\n"}]}`),
		result("v2_runner_on_failed", "1", "web-02", `{"action":"command","changed":true,"failed":true,"msg":"non-zero","rc":3,"stdout":"out","stderr":"password hunter2"}`),
		result("v2_runner_on_unreachable", "1", "web-03", `{"action":"command","msg":"gone","unreachable":true}`),
		line("v2_playbook_on_task_start", `"hosts":{},`+jsonTask("2", "T2")),
		line("v2_playbook_on_task_start", `"hosts":{},`+jsonTask("2", "T2")),
		result("v2_runner_on_skipped", "2", "web-01", `{"skipped":true,"skip_reason":"Conditional result was False"}`),
		result("v2_runner_on_ok", "2", "web-02", `{"action":"command","_ansible_no_log":true,"censored":"hidden","changed":false}`),
		line("v2_playbook_on_handler_task_start", `"hosts":{},`+jsonTask("3", "T3")),
		result("v2_runner_on_failed", "3", "web-02", `{"action":"command","failed":true,"msg":"One or more items failed","results":[{"item":"a","msg":"fine"},{"item":"b","failed":true,"msg":"bad","stderr":"why"}]}`),
		line("v2_playbook_on_stats", `"stats":{"web-01":{"ok":1,"changed":1,"failures":0,"skipped":1,"unreachable":0,"ignored":0,"rescued":0},"web-02":{"ok":2,"changed":1,"failures":1,"skipped":0,"unreachable":0,"ignored":1,"rescued":0},"web-03":{"ok":0,"changed":0,"failures":0,"skipped":0,"unreachable":1,"ignored":0,"rescued":0}}`),
	}, ""))

	if len(d.Plays) != 1 || d.Plays[0].Name != "One" || len(d.Plays[0].Tasks) != 3 {
		t.Fatalf("plays: %+v", d.Plays)
	}
	task := d.Plays[0].Tasks[0]
	if task.Path != "roles/x/tasks/main.yml:4" || task.Action != "template" || !d.Plays[0].Tasks[2].Handler {
		t.Errorf("task: %+v", task.Task)
	}
	first := resultsOf(d, "T1")
	if r := first["web-01"]; r.Status != StatusChanged || !strings.Contains(r.Diff, "+a\n+b\n") || r.DurationMS != 1500 {
		t.Errorf("changed: %+v", r)
	}
	if r := first["web-02"]; r.Status != StatusFailed || !r.Ignored || r.Message != "non-zero" || *r.ExitCode != 3 || r.Stdout != "out" || r.Stderr != "password [REDACTED]" {
		t.Errorf("failed: %+v", r)
	}
	if r := first["web-03"]; r.Status != StatusUnreachable || r.Message != "gone" {
		t.Errorf("unreachable: %+v", r)
	}
	second := resultsOf(d, "T2")
	if r := second["web-01"]; r.Status != StatusSkipped || r.Message != "Conditional result was False" {
		t.Errorf("skipped: %+v", r)
	}
	if r := second["web-02"]; r.Status != StatusOK || !r.Hidden || r.Message != "" {
		t.Errorf("no_log: %+v", r)
	}
	if r := resultsOf(d, "T3")["web-02"]; r.Items != 2 || r.Ignored || r.Message != "b: bad\nwhy" {
		t.Errorf("loop: %+v", r)
	}
	if len(d.Output) != 1 || d.Output[0].Text != "Using /p/ansible.cfg as config file" {
		t.Errorf("output: %+v", d.Output)
	}
	statuses := map[string]string{}
	for _, r := range d.Recap {
		statuses[r.Server] = r.Status
	}
	if fmt.Sprint(statuses) != "map[web-01:changed web-02:failed web-03:unreachable]" {
		t.Errorf("recap: %v", statuses)
	}
}

func TestOrdinaryOutput(t *testing.T) {
	d := parseAll(t, false, `
PLAY [One] *********************************************************************

TASK [ping] ********************************************************************
ok: [web-01]
fatal: [web-02]: UNREACHABLE! => {"changed": false, "msg": "Failed to connect", "unreachable": true}

TASK [loop] ********************************************************************
changed: [web-01] => (item=a)
failed: [web-01] (item=b (c)) => {"changed": true, "msg": "bad", "rc": 1}
...ignoring

TASK [say] *********************************************************************
ok: [web-01] => {"msg": "hello hunter2"}

TASK [skipped] *****************************************************************
skipping: [web-01]

TASK [away] ********************************************************************
changed: [web-01 -> localhost]

RUNNING HANDLER [restart] ******************************************************
fatal: [web-01]: FAILED! => {"changed": true, "msg": "non-zero", "rc": 3, "stderr": "why"}

PLAY RECAP *********************************************************************
web-01                     : ok=3    changed=2    unreachable=0    failed=1    skipped=1    rescued=0    ignored=1   
web-02                     : ok=0    changed=0    unreachable=1    failed=0    skipped=0    rescued=0    ignored=0   
`)
	for _, tc := range []struct{ task, server, status, message string }{
		{"ping", "web-01", StatusOK, ""}, {"ping", "web-02", StatusUnreachable, "Failed to connect"},
		{"loop", "web-01", StatusFailed, "b (c): bad"}, {"say", "web-01", StatusOK, "hello [REDACTED]"},
		{"skipped", "web-01", StatusSkipped, ""}, {"away", "web-01", StatusChanged, ""}, {"restart", "web-01", StatusFailed, "non-zero"},
	} {
		if r := resultsOf(d, tc.task)[tc.server]; r.Status != tc.status || r.Message != tc.message {
			t.Errorf("%s on %s: %+v", tc.task, tc.server, r)
		}
	}
	if r := resultsOf(d, "loop")["web-01"]; r.Items != 2 || !r.Ignored {
		t.Errorf("loop: %+v", r)
	}
	if len(d.Recap) != 2 || d.Recap[0].OK != 3 || d.Recap[0].Ignored != 1 || d.Recap[1].Status != StatusUnreachable || len(d.Output) != 0 {
		t.Errorf("recap: %+v, output: %+v", d.Recap, d.Output)
	}
}

// What a server sends must not reach a terminal as control characters, and
// large results are cut.
func TestTextsAreMadeSafe(t *testing.T) {
	p := newParser("/p", nil, func(s string) string { return s }, func(Event) {}, func([]Recap) {})
	if got := p.text("a\x1b[2Jb\u202e", 100); strings.ContainsAny(got, "\x1b\u202e") {
		t.Errorf("%q", got)
	}
	raw := json.RawMessage(mustJSON(map[string]any{"stdout": strings.Repeat("x", 1<<20), "rc": 0}))
	if r, ok := p.jsonResult("ok", raw); !ok || len(r.Stdout) > maxOutputBytes+8 {
		t.Errorf("%d bytes kept", len(r.Stdout))
	}
	var lines int
	readLines(strings.NewReader("a\n"+strings.Repeat("y", maxLineBytes+1)+"\nb"), func([]byte) { lines++ })
	if lines != 2 {
		t.Errorf("%d lines read around one that is too long", lines)
	}
}

func TestWhatFailed(t *testing.T) {
	t.Parallel()
	for want, last := range map[string][]string{
		"No matching distribution found for x==1": {"Collecting x", "ERROR: Could not find a version", "ERROR: No matching distribution found for x==1", "a notice"},
		"one / two": {"one", "two"},
		"":          nil,
	} {
		if got := whatFailed(last); got != want {
			t.Errorf("%q: %q, want %q", last, got, want)
		}
	}
}

// Only what is said of the run's servers, and of the controller itself, is a result.
func TestResultsAreOfTheServersOfTheRun(t *testing.T) {
	for _, structured := range []bool{false, true} {
		text := "PLAY [p] ****\nTASK [t] ****\nok: [localhost]\nchanged: [web-01]\nchanged: [w\x05\xff]\nfatal: [other]: UNREACHABLE! => {}\n" +
			"PLAY RECAP ****\nlocalhost : ok=1 changed=0 unreachable=0 failed=0\nother : ok=0 changed=0 unreachable=1 failed=0\n"
		if structured {
			text = `{"_event":"v2_playbook_on_play_start","play":{"name":"p"}}` + "\n"
			for _, host := range []string{"localhost", "web-01", `w\u0005`, "other"} {
				text += `{"_event":"v2_runner_on_ok","task":{"id":"1","name":"t"},"hosts":{"` + host + `":{}}}` + "\n"
			}
			text += `{"_event":"v2_playbook_on_stats","stats":{"localhost":{"ok":1},"other":{"unreachable":1}}}` + "\n"
		}
		d := parseAll(t, structured, text)
		if results := resultsOf(d, "t"); len(results) != 2 || results["localhost"].Status != StatusOK || results["web-01"].Server == "" {
			t.Errorf("%v: %+v", structured, results)
		}
		if len(d.Recap) != 1 || d.Recap[0].Server != "localhost" {
			t.Errorf("%v: %+v", structured, d.Recap)
		}
		if len(d.Output) < 2 || strings.ContainsRune(fmt.Sprint(d.Output), 5) {
			t.Errorf("%v: %+v", structured, d.Output)
		}
	}
}
