// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/textdiff"
)

// Bounds on the texts kept of a result.
const (
	maxMessageBytes = 4 << 10
	maxOutputBytes  = 16 << 10
	maxDiffBytes    = 32 << 10
	maxNameBytes    = 512
	// maxLineBytes is the longest line read from Ansible: a result with the
	// content of a file, for example. A longer one is dropped.
	maxLineBytes = 64 << 20
)

// parser turns what ansible-playbook prints on its standard output into events.
type parser struct {
	project string
	hosts   map[string]bool     // the names a result can be of
	clean   func(string) string // redaction
	emit    func(Event)
	recap   func([]Recap)

	ids     int
	play    int
	task    int            // the current one
	byID    map[string]int // Ansible's task id -> ours
	started map[int]time.Time

	// What the ordinary output says in several lines.
	pending map[string]*Result // of the current task, by server
	order   []string
	inRecap bool
	stats   []Recap
}

// newParser returns a parser for a run in project on servers. A line that says
// something of any other name is no result: whatever is in it, it is output.
func newParser(project string, servers []string, clean func(string) string, emit func(Event), recap func([]Recap)) *parser {
	// The controller itself, which Ansible knows without being told.
	hosts := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}
	for _, server := range servers {
		hosts[server] = true
	}
	return &parser{project: project, hosts: hosts, clean: clean, emit: emit, recap: recap,
		byID: map[string]int{}, started: map[int]time.Time{}, pending: map[string]*Result{}}
}

// bound cuts s to limit bytes and says so.
func bound(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return safetext.Bound(s, limit) + "…"
}

// text makes a string from Ansible fit to keep and show: redacted, without
// control characters that would do something to a terminal, and bounded.
func (p *parser) text(s string, limit int) string {
	if s == "" {
		return ""
	}
	// Redacted first, as a cut could hide the pattern of a secret, but not in
	// full: this may be the content of a file.
	if len(s) > 4*limit {
		s = s[:4*limit]
	}
	// A command with a terminal ends its lines with CR LF.
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n")
	return bound(safetext.Terminal(p.clean(s), true), limit)
}

func (p *parser) nextID() int { p.ids++; return p.ids }

func (p *parser) startPlay(name string, at time.Time) {
	p.play, p.task = p.nextID(), 0
	p.emit(Event{At: at, Type: EventPlay, Play: &Play{ID: p.play, Name: p.text(name, maxNameBytes)}})
}

func (p *parser) startTask(task Task, at time.Time) int {
	if p.play == 0 {
		p.startPlay("", at)
	}
	task.ID, task.Play, task.Name = p.nextID(), p.play, p.text(task.Name, maxNameBytes)
	p.task = task.ID
	p.started[task.ID] = at
	p.emit(Event{At: at, Type: EventTask, Task: &task})
	return task.ID
}

// --- JSON lines ---

// jsonEvent is a line of the ansible.posix.jsonl callback.
type jsonEvent struct {
	Event string    `json:"_event"`
	At    time.Time `json:"_timestamp"`
	Play  *struct {
		Name string `json:"name"`
	} `json:"play"`
	Task *struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Path     string `json:"path"`
		Duration struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"duration"`
	} `json:"task"`
	Hosts map[string]json.RawMessage `json:"hosts"`
	Stats map[string]jsonStats       `json:"stats"`
}

type jsonStats struct {
	OK          int `json:"ok"`
	Changed     int `json:"changed"`
	Failures    int `json:"failures"`
	Skipped     int `json:"skipped"`
	Unreachable int `json:"unreachable"`
	Ignored     int `json:"ignored"`
	Rescued     int `json:"rescued"`
}

// jsonLine reads one line of output in JSON mode. Lines that are not from the
// callback (another callback's, verbose output) are passed on as they are.
func (p *parser) jsonLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var event jsonEvent
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &event) != nil || event.Event == "" {
		p.output("stdout", string(line))
		return
	}
	switch {
	case strings.HasSuffix(event.Event, "_play_start") && event.Play != nil:
		p.startPlay(event.Play.Name, event.At)
	case strings.HasSuffix(event.Event, "_task_start") && event.Task != nil:
		// A meta task comes once for each server.
		if p.byID[event.Task.ID] == 0 {
			p.byID[event.Task.ID] = p.startTask(Task{
				Name: event.Task.Name, Path: p.taskPath(event.Task.Path), Handler: strings.Contains(event.Event, "handler"),
			}, event.At)
		}
	case strings.HasPrefix(event.Event, "v2_runner_on_") && event.Task != nil:
		status := strings.TrimPrefix(event.Event, "v2_runner_on_")
		id := p.byID[event.Task.ID]
		if id == 0 {
			id = p.startTask(Task{Name: event.Task.Name, Path: p.taskPath(event.Task.Path)}, event.At)
			p.byID[event.Task.ID] = id
		}
		for server, raw := range event.Hosts {
			if !p.hosts[server] {
				p.output("stdout", string(line))
				continue
			}
			result, ok := p.jsonResult(status, raw)
			if !ok {
				continue
			}
			result.Task, result.Server = id, server
			start := event.Task.Duration.Start
			if start.IsZero() {
				start = p.started[id]
			}
			result.DurationMS = max(event.At.Sub(start).Milliseconds(), 0)
			p.emit(Event{At: event.At, Type: EventResult, Result: &result})
		}
	case event.Stats != nil:
		for server, s := range event.Stats {
			if !p.hosts[server] {
				continue
			}
			p.stats = append(p.stats, Recap{Server: server, OK: s.OK, Changed: s.Changed, Failed: s.Failures,
				Skipped: s.Skipped, Unreachable: s.Unreachable, Ignored: s.Ignored, Rescued: s.Rescued})
		}
		p.finish()
	}
}

// taskPath makes Ansible's file:line relative to the project.
func (p *parser) taskPath(path string) string {
	file, line := path, ""
	if i := strings.LastIndexByte(path, ':'); i > 0 {
		file, line = path[:i], path[i:]
	}
	if rel, err := filepath.Rel(p.project, file); err == nil && filepath.IsLocal(rel) {
		file = filepath.ToSlash(rel)
	}
	return p.text(file+line, maxNameBytes)
}

// moduleResult is what is read of a module's result.
type moduleResult struct {
	Action      string            `json:"action"`
	Changed     any               `json:"changed"`
	Msg         any               `json:"msg"`
	Rc          any               `json:"rc"`
	Stdout      any               `json:"stdout"`
	Stderr      any               `json:"stderr"`
	Module      any               `json:"module_stderr"`
	ModuleOut   any               `json:"module_stdout"`
	Reason      any               `json:"reason"`
	Censored    string            `json:"censored"`
	SkipReason  string            `json:"skip_reason"`
	Diff        json.RawMessage   `json:"diff"`
	Results     []json.RawMessage `json:"results"`
	Failed      any               `json:"failed"`
	Skipped     any               `json:"skipped"`
	Unreachable any               `json:"unreachable"`
	Item        any               `json:"item"`
	Label       any               `json:"_ansible_item_label"`
}

func truthy(v any) bool { b, ok := v.(bool); return ok && b }

// plain is a value of a result as text.
func plain(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		lines := make([]string, 0, len(v))
		for _, item := range v {
			lines = append(lines, plain(item))
		}
		return strings.Join(lines, "\n")
	default:
		var b bytes.Buffer
		encoder := json.NewEncoder(&b)
		encoder.SetEscapeHTML(false)
		if encoder.Encode(v) != nil {
			return fmt.Sprint(v)
		}
		return strings.TrimSpace(b.String())
	}
}

// jsonResult reads the result of a task on one server.
func (p *parser) jsonResult(status string, raw json.RawMessage) (Result, bool) {
	var m moduleResult
	_ = json.Unmarshal(raw, &m) // what can be read of it is enough
	result := Result{Action: p.text(m.Action, maxNameBytes)}
	switch {
	case status == "unreachable" || truthy(m.Unreachable):
		result.Status = StatusUnreachable
	case status == "failed":
		result.Status = StatusFailed
	case status == "skipped":
		result.Status = StatusSkipped
	case status == "ok" && truthy(m.Changed):
		result.Status = StatusChanged
	case status == "ok":
		result.Status = StatusOK
	default:
		return Result{}, false
	}
	p.fill(&result, m)
	return result, true
}

func (p *parser) fill(result *Result, m moduleResult) {
	if m.Censored != "" {
		result.Hidden = true
		return
	}
	message := plain(m.Msg)
	switch {
	case result.Status == StatusSkipped && message == "":
		message = m.SkipReason
	case message == "":
		message = plain(m.Reason)
	}
	stdout, stderr := plain(m.Stdout), plain(m.Stderr)
	if stdout == "" {
		stdout = plain(m.ModuleOut)
	}
	if stderr == "" {
		stderr = plain(m.Module)
	}
	diffs := diffText(m.Diff)
	if len(m.Results) > 0 {
		result.Items = len(m.Results)
		message = p.items(result.Status, m.Results, &diffs)
	}
	result.Message = p.text(message, maxMessageBytes)
	result.Stdout = p.text(stdout, maxOutputBytes)
	result.Stderr = p.text(stderr, maxOutputBytes)
	result.Diff = p.text(diffs, maxDiffBytes)
	if rc, ok := m.Rc.(float64); ok {
		code := int(rc)
		result.ExitCode = &code
	}
}

// items sums up the results of a loop: what went wrong with which item.
func (p *parser) items(status string, results []json.RawMessage, diffs *string) string {
	var lines []string
	for _, raw := range results {
		var m moduleResult
		_ = json.Unmarshal(raw, &m)
		if m.Censored == "" {
			*diffs += diffText(m.Diff)
		}
		if status != StatusFailed && status != StatusUnreachable || !truthy(m.Failed) && !truthy(m.Unreachable) {
			continue
		}
		label := plain(m.Label)
		if label == "" {
			label = plain(m.Item)
		}
		text := plain(m.Msg)
		if detail := plain(m.Stderr); detail != "" {
			text += "\n" + detail
		}
		if m.Censored != "" {
			label, text = "an item", "hidden (no_log)"
		}
		lines = append(lines, bound(label, 200)+": "+text)
		if len(lines) == 20 {
			break
		}
	}
	return strings.Join(lines, "\n")
}

// diffText renders the diff of a result as text. Ansible gives the two sides,
// or a prepared text, or a list of these.
func diffText(raw json.RawMessage) string {
	if len(raw) == 0 || raw[0] != '{' && raw[0] != '[' {
		return ""
	}
	type side struct {
		Before       any    `json:"before"`
		After        any    `json:"after"`
		BeforeHeader string `json:"before_header"`
		AfterHeader  string `json:"after_header"`
		Prepared     string `json:"prepared"`
	}
	var sides []side
	if raw[0] == '{' {
		sides = make([]side, 1)
		_ = json.Unmarshal(raw, &sides[0])
	} else {
		_ = json.Unmarshal(raw, &sides)
	}
	var b strings.Builder
	for _, s := range sides {
		if s.Prepared != "" {
			b.WriteString(strings.TrimRight(s.Prepared, "\n") + "\n")
			continue
		}
		before, after := sideText(s.Before), sideText(s.After)
		if before == after {
			continue
		}
		diff, _ := textdiff.UnifiedLimit(cmp.Or(s.BeforeHeader, "before"), cmp.Or(s.AfterHeader, "after"), before, after, 2*maxDiffBytes)
		b.WriteString(diff)
	}
	return b.String()
}

// sideText is one side of a diff: a text, or an object with the attributes
// that change.
func sideText(v any) string {
	if m, ok := v.(map[string]any); ok {
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return ""
		}
		return string(data) + "\n"
	}
	return plain(v)
}

// --- the ordinary output ---

var (
	bannerPattern = regexp.MustCompile(`^(PLAY|TASK|RUNNING HANDLER) \[(.*)\] \**$`)
	recapPattern  = regexp.MustCompile(`^(\S+)\s+: ok=(\d+)\s+changed=(\d+)\s+unreachable=(\d+)\s+failed=(\d+)(?:\s+skipped=(\d+)\s+rescued=(\d+)\s+ignored=(\d+))?`)
	hostPattern   = regexp.MustCompile(`^(ok|changed|skipping|failed|fatal): \[([^\]]+)\](?:: (FAILED|UNREACHABLE)!)?(?: \(item=(.*?)\))?(?: => (.*))?$`)
)

// textLine reads one line of what ansible.builtin.default prints. It is the
// way for an Ansible without the JSON callback.
func (p *parser) textLine(raw []byte) {
	line := strings.TrimRight(string(raw), "\r\n \t")
	if match := bannerPattern.FindStringSubmatch(line); match != nil {
		p.flushTask()
		p.inRecap = false
		if match[1] == "PLAY" {
			p.startPlay(match[2], time.Now().UTC())
			return
		}
		name := match[2]
		p.startTask(Task{Name: name, Handler: match[1] != "TASK"}, time.Now().UTC())
		return
	}
	switch {
	case line == "":
		return
	case strings.HasPrefix(line, "PLAY RECAP "):
		p.flushTask()
		p.inRecap = true
		return
	case strings.HasPrefix(line, "PLAY *"): // a play without a name
		p.flushTask()
		p.startPlay("", time.Now().UTC())
		return
	case line == "...ignoring":
		return
	}
	if p.inRecap {
		if m := recapPattern.FindStringSubmatch(line); m != nil && p.hosts[m[1]] {
			n := make([]int, len(m))
			for i := 2; i < len(m); i++ {
				n[i], _ = strconv.Atoi(m[i])
			}
			p.stats = append(p.stats, Recap{Server: m[1], OK: n[2], Changed: n[3], Unreachable: n[4], Failed: n[5], Skipped: n[6], Rescued: n[7], Ignored: n[8]})
			return
		}
	}
	m, server := hostPattern.FindStringSubmatch(line), ""
	if m != nil {
		server, _, _ = strings.Cut(m[2], " -> ")
	}
	if !p.hosts[server] || p.task == 0 {
		p.output("stdout", line)
		return
	}
	status := map[string]string{"ok": StatusOK, "changed": StatusChanged, "skipping": StatusSkipped, "failed": StatusFailed, "fatal": StatusFailed}[m[1]]
	if m[3] == "UNREACHABLE" {
		status = StatusUnreachable
	}
	result, seen := p.pending[server]
	if !seen {
		result = &Result{Task: p.task, Server: server, Status: status}
		p.pending[server] = result
		p.order = append(p.order, server)
	}
	result.DurationMS = time.Since(p.started[p.task]).Milliseconds()
	item := Result{Status: status}
	var module moduleResult
	if m[5] != "" && json.Unmarshal([]byte(m[5]), &module) == nil {
		p.fill(&item, module)
	}
	if m[4] == "" && !strings.Contains(line, "(item=") {
		if len(m[5]) > 0 || !seen {
			item.Task, item.Server, item.DurationMS, item.Items = result.Task, server, result.DurationMS, result.Items
			if result.Items > 0 && item.Message == "All items completed" {
				item.Message = result.Message
			}
			*result = item
		}
		return
	}
	// One item of a loop: the worst decides.
	result.Items++
	if statusRank(status) > statusRank(result.Status) {
		result.Status = status
	}
	if status == StatusFailed && item.Message != "" {
		result.Message = bound(strings.TrimPrefix(result.Message+"\n"+p.text(m[4], 200)+": "+item.Message, "\n"), maxMessageBytes)
	}
}

func statusRank(status string) int {
	switch status {
	case StatusSkipped:
		return 0
	case StatusOK:
		return 1
	case StatusChanged:
		return 2
	case StatusFailed:
		return 3
	}
	return 4
}

// flushTask passes on the results of the current task, which are complete once
// the next thing begins.
func (p *parser) flushTask() {
	for _, server := range p.order {
		p.emit(Event{Type: EventResult, Result: p.pending[server]})
	}
	p.order = nil
	clear(p.pending)
}

// finish passes on what is left at the end of the output.
func (p *parser) finish() {
	p.flushTask()
	if len(p.stats) > 0 {
		p.recap(p.stats)
		p.stats = nil
	}
}

// output passes on text that belongs to no task.
func (p *parser) output(stream, text string) {
	text = p.text(strings.TrimRight(text, "\r\n"), maxMessageBytes)
	if strings.TrimSpace(text) != "" {
		p.emit(Event{Type: EventOutput, Output: &Output{Stream: stream, Text: text}})
	}
}
