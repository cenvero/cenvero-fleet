// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"net"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/tasks"
)

// Event is something that happened, as the timeline shows it.
type Event struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	// Server is the server it happened on, "" for the controller itself and
	// for several, which are then in Servers.
	Server  string   `json:"server"`
	Servers []string `json:"servers,omitempty"`
	Title   string   `json:"title"`
	Detail  string   `json:"detail"`
	// Operator is who did it, as in the audit log.
	Operator string `json:"operator,omitempty"`
	// Task is the task of internal/tasks that did it, if one did.
	Task string `json:"task,omitempty"`
	// Ref names the record it comes from: audit:<id>, job:<number> or
	// alert:<id>. Entries of old audit logs have no id.
	Ref string `json:"ref"`
}

// Kinds of events.
const (
	kindExec     = "exec"
	kindPlaybook = "playbook"
	kindDeploy   = "deploy"
	kindTransfer = "transfer"
	kindService  = "service"
	kindAlert    = "alert"
	kindOffline  = "offline"
	kindOnline   = "online"
	kindReboot   = "reboot"
	kindConfig   = "config"
)

const (
	// maxKeptEvents bounds the events held in memory (about 400 bytes each).
	maxKeptEvents = 20_000
	// maxEventScan is how much of the audit log is read at most to go back in
	// time.
	maxEventScan = 96 << 20
	// maxEventDetail bounds the text of one event.
	maxEventDetail = 300
	// eventOrderSlack covers entries of several processes that are not quite
	// in the order of their times.
	eventOrderSlack = 2 * time.Minute
)

// eventLog turns the audit log into events and keeps them, so that only what
// was appended has to be read the next time.
type eventLog struct {
	mu   sync.Mutex
	scan *logs.AuditScanner
	// events are oldest first and go back to since. cut says that there are
	// older ones after since that were not kept.
	events []Event
	since  time.Time
	loaded bool
	cut    bool
}

func newEventLog(path string) *eventLog { return &eventLog{scan: logs.NewAuditScanner(path)} }

// Since returns the events from since on, oldest first. cut reports that some
// are missing at the beginning.
func (l *eventLog) Since(since time.Time) (events []Event, cut bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current := false
	if l.loaded && (l.cut || !since.Before(l.since)) {
		current, err = l.scan.New(func(entry logs.AuditEntry) {
			if event, ok := describeAudit(entry); ok {
				l.events = append(l.events, event)
			}
		})
		if err != nil {
			l.loaded = false
			return nil, false, err
		}
	}
	if !current {
		if err := l.load(since); err != nil {
			return nil, false, err
		}
	}
	if extra := len(l.events) - maxKeptEvents; extra > 0 {
		l.events = slices.Clone(l.events[extra:])
		l.cut = true
	}
	slices.SortStableFunc(l.events, func(a, b Event) int { return a.At.Compare(b.At) })
	start, _ := slices.BinarySearchFunc(l.events, since, func(e Event, t time.Time) int {
		return cmp.Or(e.At.Compare(t), 1)
	})
	// With cut, what is missing is older than the oldest kept event.
	cut = l.cut && (len(l.events) == 0 || since.Before(l.events[0].At))
	return slices.Clone(l.events[start:]), cut, nil
}

func (l *eventLog) load(since time.Time) error {
	l.events, l.loaded = nil, false
	full := false
	cut, err := l.scan.Back(maxEventScan, func(entry logs.AuditEntry) bool {
		if entry.Timestamp.Before(since.Add(-eventOrderSlack)) {
			return false
		}
		if event, ok := describeAudit(entry); ok {
			l.events = append(l.events, event)
		}
		full = len(l.events) >= maxKeptEvents
		return !full
	})
	if err != nil {
		return err
	}
	slices.Reverse(l.events)
	l.since, l.cut, l.loaded = since, cut || full, true
	return nil
}

// auditEvents says how an audited action is shown. Actions that are not here
// (reads, the start of something whose end is recorded too, housekeeping) are
// no events.
var auditEvents = map[string]struct{ kind, title string }{
	"exec.run":       {kindExec, "Ran a command"},
	"webui.terminal": {kindExec, "Opened a terminal"},
	"guard.arm":      {kindExec, "Ran a guarded command"},
	"guard.revert":   {kindExec, "Reverted a guarded command"},
	"cron.add":       {kindConfig, "Added a scheduled job"},
	"cron.rm":        {kindConfig, "Removed a scheduled job"},

	"playbook.result": {kindPlaybook, "Ran a playbook"},
	"playbook.end":    {kindPlaybook, "Ran a playbook"},
	"ansible.end":     {kindPlaybook, "Ran a playbook"},

	"file.sync.stop":      {kindDeploy, "Synced a folder"},
	"template.apply":      {kindDeploy, "Applied a template"},
	"server.bootstrap":    {kindDeploy, "Installed the agent"},
	"agent.install":       {kindDeploy, "Installed the agent"},
	"agent.sync":          {kindDeploy, "Updated the agents"},
	"agent.update.failed": {kindDeploy, "Updating the agent failed"},

	"file.upload":   {kindTransfer, "Uploaded a file"},
	"file.download": {kindTransfer, "Downloaded a file"},
	"file.copy":     {kindTransfer, "Copied files"},
	"file.move":     {kindTransfer, "Moved files"},
	"file.edit":     {kindTransfer, "Edited a file"},
	"file.delete":   {kindTransfer, "Deleted files"},
	"file.rename":   {kindTransfer, "Renamed a file"},
	"file.extract":  {kindTransfer, "Unpacked an archive"},

	"service.start":   {kindService, "Started a service"},
	"service.stop":    {kindService, "Stopped a service"},
	"service.restart": {kindService, "Restarted a service"},
	"service.enable":  {kindService, "Enabled a service"},
	"service.disable": {kindService, "Disabled a service"},

	"server.offline": {kindOffline, "Went offline"},
	"server.online":  {kindOnline, "Came back online"},
	"server.reboot":  {kindReboot, "Restarted"},

	"config.set":        {kindConfig, "Changed a setting"},
	"config.import":     {kindConfig, "Imported a configuration"},
	"server.add":        {kindConfig, "Added the server"},
	"server.remove":     {kindConfig, "Removed the server"},
	"server.mode":       {kindConfig, "Changed the connection mode"},
	"server.move":       {kindConfig, "Changed where Fleet finds the server"},
	"server.configure":  {kindConfig, "Changed the configuration"},
	"firewall.enable":   {kindConfig, "Turned the firewall on"},
	"firewall.disable":  {kindConfig, "Turned the firewall off"},
	"firewall.add_rule": {kindConfig, "Added a firewall rule"},
	"firewall.rule.add": {kindConfig, "Added a firewall rule"},
	"port.open":         {kindConfig, "Opened a port"},
	"port.close":        {kindConfig, "Closed a port"},
	"key.rotate":        {kindConfig, "Changed the controller key"},
	"key.migrate":       {kindConfig, "Moved to a new controller key"},
	"policy.set":        {kindConfig, "Changed the redaction policy"},
	"update.apply":      {kindConfig, "Updated fleet"},
	"update.rollback":   {kindConfig, "Went back to the previous fleet"},
}

// describeAudit turns an audit entry into an event.
func describeAudit(entry logs.AuditEntry) (Event, bool) {
	action, _ := strings.CutSuffix(entry.Action, ".failed")
	known, ok := auditEvents[entry.Action]
	if !ok {
		if known, ok = auditEvents[action]; !ok {
			return Event{}, false
		}
		known.title += " (failed)"
	}
	e := Event{At: entry.Timestamp.UTC(), Kind: known.kind, Title: known.title, Operator: entry.Operator}
	if len(entry.Hash) >= 12 {
		e.Ref = "audit:" + entry.Hash[:12]
	}
	target, details := entry.Target, entry.Details
	if action == "agent.sync" && auditField(details, "synced") == "0" && auditField(details, "failed") == "0" {
		return Event{}, false // the hourly look that found nothing to do
	}
	if known.kind == kindTransfer && caseProbe.MatchString(details) {
		return Event{}, false
	}
	switch known.kind {
	case kindExec:
		e.Server = target
		if task, ok := tasks.Find(auditField(details, "task")); ok && strings.HasPrefix(details, "task=") {
			describeTask(&e, task, details)
			break
		}
		e.Detail = describeCommand(details)
	case kindPlaybook:
		if action == "ansible.end" {
			describeAnsible(&e, target, details)
			break
		}
		if action == "playbook.end" {
			describePlaybook(&e, target, details)
			break
		}
		if auditField(details, "run") != "" {
			return Event{}, false // the end of the run is an entry of its own
		}
		e.Server = target
		e.Detail = auditField(details, "playbook")
		if status := auditField(details, "status"); status != "" {
			e.Detail += " (" + status + ")"
		}
	case kindService:
		var unit string
		e.Server, unit, _ = strings.Cut(target, "/")
		verb, failed := strings.CutSuffix(e.Title, " a service (failed)")
		if verb, _ = strings.CutSuffix(verb, " a service"); unit != "" {
			e.Title = verb + " " + eventText(serviceTitle(unit))
			if failed {
				e.Title += " (failed)"
			}
		}
	case kindOffline:
		e.Server = target
		e.Detail = auditField(details, "error")
	case kindOnline:
		e.Server = target
	case kindReboot:
		e.Server = target
		// The entry is written when fleet notices; the server says when it was.
		if booted, err := time.Parse(time.RFC3339, auditField(details, "booted_at")); err == nil && booted.Before(e.At) && e.At.Sub(booted) < 7*24*time.Hour {
			e.At = booted
		}
	case kindTransfer, kindDeploy:
		from, to, between := strings.Cut(target, " -> ")
		for _, name := range []string{from, to} {
			// "local" and "fleet" stand for this machine and for all servers.
			if name != "" && name != "local" && name != "fleet" && name != "controller" && !slices.Contains(e.Servers, name) {
				e.Servers = append(e.Servers, name)
			}
		}
		if len(e.Servers) == 1 {
			e.Server, e.Servers = e.Servers[0], nil
		}
		e.Detail = plainDetails(action, details, between, e.Server)
	default:
		if plain, ok := plainChange(action, target, details); ok {
			e.Server, e.Detail = plain.server, plain.detail
		} else if strings.HasPrefix(action, "port.") {
			server, port, _ := strings.Cut(target, "/")
			e.Server, e.Title = server, strings.Replace(e.Title, "a port", "port "+eventText(portTitle(port)), 1)
		} else if strings.HasPrefix(action, "server.") || strings.HasPrefix(action, "firewall.") || strings.HasPrefix(action, "cron.") {
			e.Server = target
			e.Detail = details
		} else {
			e.Detail = strings.TrimSpace(target + " " + details)
		}
	}
	e.Detail = eventText(e.Detail)
	return e, true
}

// taskKinds are the kinds of events of tasks that are more than a command.
var taskKinds = map[string]string{tasks.InstallUpdates: kindDeploy, tasks.Restart: kindReboot}

// describeTask fills in a run of one of fleet's own tasks: what was done, not
// the script that did it. The audit log keeps that.
func describeTask(e *Event, task tasks.Task, details string) {
	e.Task, e.Title = task.ID, task.Done
	if kind := taskKinds[task.ID]; kind != "" {
		e.Kind = kind
	}
	// After the command, whose text could hold the same words.
	outcome := details[strings.Index(details, "command=")+len("command="):]
	if quoted, err := strconv.QuotedPrefix(outcome); err == nil {
		outcome = outcome[len(quoted):]
	}
	if auditField(outcome, "exit_code") != "0" {
		e.Title = task.Failed
		if auditField(outcome, "error") != "" || strings.Contains(outcome, "timed_out=true") {
			e.Detail = "no answer"
		}
	}
}

func (e *Event) on(servers string) {
	e.Servers = strings.Split(servers, ",")
	if len(e.Servers) == 1 {
		e.Server, e.Servers = servers, nil
	}
}

// describePlaybook fills in the end of a run of one of Fleet's own playbooks.
func describePlaybook(e *Event, servers, details string) {
	e.on(servers)
	e.Title = "Ran the playbook "
	if auditField(details, "check") == "true" {
		e.Title = "Tried the playbook "
	}
	e.Title += eventText(auditField(details, "title"))
	switch auditField(details, "state") {
	case "failed":
		e.Detail = "Something went wrong"
	case "canceled":
		e.Detail = "Stopped"
	case "interrupted":
		e.Detail = "Fleet was stopped before it was done"
	}
}

// describeAnsible fills in the end of an Ansible run.
func describeAnsible(e *Event, servers, details string) {
	e.on(servers)
	if auditField(details, "check") == "true" {
		e.Title = "Tried a playbook"
	}
	e.Detail = path.Base(strings.ReplaceAll(auditField(details, "playbook"), `\`, "/"))
	switch auditField(details, "state") {
	case "failed":
		e.Detail += " (failed)"
	case "canceled":
		e.Detail += " (stopped)"
	case "error":
		e.Detail += " (did not run)"
	}
}

var (
	sizeAndHash = regexp.MustCompile(` \((\d+) bytes, sha256=[0-9a-f]{64}\)`)
	switchedOn  = regexp.MustCompile(` (recursive|force|in_place)=true`)
	errorCode   = regexp.MustCompile(`^[a-z]+(_[a-z]+)+: `)
	// systemCall is what comes before the reason in an error of the system.
	systemCall = regexp.MustCompile(`^[a-z]+ .*: (no such file or directory|permission denied|operation not permitted|file exists|directory not empty|is a directory|not a directory|no space left on device|read-only file system)$`)
	// syncedFolders is how the audit log has the two sides of a sync.
	syncedFolders = regexp.MustCompile(`^(.*) \((local->remote|remote->local)\) [^:]+:(.*?)(?: no-delete)?(?: allow-mass-delete)?( dry-run)?$`)
	// caseProbe is a folder that a sync makes for a moment, to find out whether
	// the server tells capital and small letters apart.
	caseProbe = regexp.MustCompile(`[/\\]\.fleet-case-probe-[0-9a-f-]+$`)
)

// plainDetails says in plain words what the audit log has as name=value. Paths
// on the same server, or between it and this computer, need no name before
// them.
func plainDetails(action, details string, between bool, server string) string {
	if between {
		details = strings.TrimSuffix(details, " (web UI)")
	}
	details, reason, failed := strings.Cut(details, " error=")
	switch action {
	case "server.bootstrap":
		details = "signed in as " + auditField(details, "login")
	case "agent.sync":
		synced, failures := auditField(details, "synced"), auditField(details, "failed")
		details = synced + " updated"
		if failures != "0" {
			details += ", " + failures + " failed"
		}
	case "agent.update.failed":
		details, _, _ = strings.Cut(details, " trigger=")
	case "agent.install":
		details = "version " + auditField(details, "version")
	case "template.apply":
		details, _, _ = strings.Cut(details, " services=")
	case "file.sync.stop":
		if m := syncedFolders.FindStringSubmatch(details); m != nil {
			from, to := m[1], m[3]
			if m[2] == "remote->local" {
				from, to = to, from
			}
			if details = from + " -> " + to; m[4] != "" {
				details += " (only looked)"
			}
		}
	default:
		details = sizeAndHash.ReplaceAllStringFunc(details, func(text string) string {
			size, err := strconv.ParseInt(sizeAndHash.FindStringSubmatch(text)[1], 10, 64)
			if err != nil {
				return ""
			}
			return " (" + tasks.Bytes(size) + ")"
		})
		details = switchedOn.ReplaceAllString(details, "")
		details = strings.NewReplacer(" undo=true", " (taken back)", " create=true", " (new)", " resolved=", " -> ").Replace(details)
	}
	if between && server != "" {
		details = strings.TrimPrefix(details, "local:")
		details = strings.TrimPrefix(details, server+":")
		details = strings.Replace(details, " -> local:", " -> ", 1)
		details = strings.Replace(details, " -> "+server+":", " -> ", 1)
	}
	if failed {
		details += ": " + systemCall.ReplaceAllString(errorCode.ReplaceAllString(reason, ""), "$1")
	}
	return details
}

type plainEvent struct{ server, detail string }

// plainChange is plainDetails for changes of settings and servers. ok is false
// for those whose details are plain already.
func plainChange(action, target, details string) (plain plainEvent, ok bool) {
	switch action {
	case "server.add":
		address, mode := auditField(details, "address"), auditField(details, "mode")
		if address == "" || mode == "" {
			return plainEvent{}, false
		}
		if port := auditField(details, "port"); port != "" && port != "0" {
			address = net.JoinHostPort(address, port)
		}
		return plainEvent{target, address + ", " + mode + " connection"}, true
	case "server.remove":
		return plainEvent{server: target}, true
	case "cron.add", "cron.rm":
		return plainEvent{target, auditField(details, "name")}, true
	case "config.set":
		if target == "alerts" {
			from := func(name string) string {
				warning, _, _ := strings.Cut(auditField(details, name), "/")
				return warning
			}
			return plainEvent{detail: "warnings from " + from("cpu") + "% CPU, " + from("memory") + "% memory, " + from("disk") + "% disk"}, true
		}
		return plainEvent{detail: target + " = " + auditField(details, "value")}, true
	case "policy.set", "key.rotate", "key.migrate":
		return plainEvent{}, true
	case "update.apply", "update.rollback":
		return plainEvent{detail: target}, true
	}
	return plainEvent{}, false
}

// eventText makes text of the audit log, some of which comes from servers,
// short and safe to show on one line.
func eventText(s string) string {
	if len(s) > maxEventDetail {
		s = safetext.Bound(s, maxEventDetail) + "…"
	}
	return strings.TrimSpace(safetext.Terminal(s, false))
}

// describeCommand renders the details of an exec.run entry.
func describeCommand(details string) string {
	command := strings.TrimSpace(auditField(details, "command")) // a script ends with a line break
	if command == "" {
		return ""
	}
	if len(command) > maxEventDetail-60 {
		command = safetext.Bound(command, maxEventDetail-60) + "…"
	}
	rest := details[strings.Index(details, "command=")+len("command="):]
	if quoted, err := strconv.QuotedPrefix(rest); err == nil {
		rest = rest[len(quoted):]
	}
	switch {
	case strings.Contains(rest, "timed_out=true"):
		return command + " (timed out)"
	case auditField(rest, "error") != "":
		return command + " (no answer)"
	case auditField(rest, "exit_code") != "":
		return command + " (exit " + auditField(rest, "exit_code") + ")"
	}
	return command
}

// auditField returns the value of name in details of the form
// `name=value other="quoted value"`, or "".
func auditField(details, name string) string {
	for rest := details; rest != ""; {
		rest = strings.TrimLeft(rest, " ")
		key, value, ok := strings.Cut(rest, "=")
		if !ok {
			return ""
		}
		if i := strings.LastIndexByte(key, ' '); i >= 0 {
			key = key[i+1:]
		}
		text := ""
		if quoted, err := strconv.QuotedPrefix(value); err == nil {
			text, _ = strconv.Unquote(quoted)
			rest = value[len(quoted):]
		} else {
			text, rest, _ = strings.Cut(value, " ")
		}
		if key == name {
			return text
		}
	}
	return ""
}

// mergeEvents puts events together that are the same thing on several servers:
// what one operator did to all of them within a minute.
func mergeEvents(events []Event) []Event {
	type key struct{ kind, title, detail, operator string }
	latest := map[key]int{}
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if e.Title == auditEvents["file.copy"].title && isTransferOf(out, e) {
			continue
		}
		k := key{e.Kind, e.Title, e.Detail, e.Operator}
		if i, ok := latest[k]; ok && e.Server != "" && e.At.Sub(out[i].At) <= time.Minute && (out[i].Server != "" || len(out[i].Servers) > 0) {
			if out[i].Server != "" {
				out[i].Servers, out[i].Server = []string{out[i].Server}, ""
			}
			if !slices.Contains(out[i].Servers, e.Server) {
				out[i].Servers = append(out[i].Servers, e.Server)
			}
			continue
		}
		latest[k] = len(out)
		out = append(out, e)
	}
	for i := range out {
		if len(out[i].Servers) == 1 { // the same thing twice on one server
			out[i].Server, out[i].Servers = out[i].Servers[0], nil
		}
	}
	return out
}

// isTransferOf reports whether copied is the one file of an upload or a
// download that has just been listed: both are in the audit log.
func isTransferOf(listed []Event, copied Event) bool {
	for _, e := range slices.Backward(listed) {
		if copied.At.Sub(e.At) > time.Minute {
			return false
		}
		if (e.Title == auditEvents["file.upload"].title || e.Title == auditEvents["file.download"].title) &&
			e.Server == copied.Server && strings.HasPrefix(e.Detail, copied.Detail+" (") {
			return true
		}
	}
	return false
}

// concerns reports whether e happened on server.
func (e Event) concerns(server string) bool {
	return e.Server == server || slices.Contains(e.Servers, server)
}
