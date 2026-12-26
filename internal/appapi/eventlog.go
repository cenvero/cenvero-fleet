// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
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

	"file.sync.stop":      {kindDeploy, "Synced a folder"},
	"template.apply":      {kindDeploy, "Applied a template"},
	"server.bootstrap":    {kindDeploy, "Installed the agent"},
	"agent.install":       {kindDeploy, "Installed the agent"},
	"agent.sync":          {kindDeploy, "Updated the agent"},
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
	switch known.kind {
	case kindExec:
		e.Server = target
		e.Detail = describeCommand(details)
	case kindPlaybook:
		e.Server = target
		e.Detail = auditField(details, "playbook")
		if status := auditField(details, "status"); status != "" {
			e.Detail += " (" + status + ")"
		}
	case kindService:
		var unit string
		e.Server, unit, _ = strings.Cut(target, "/")
		e.Detail = unit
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
		if between {
			details = strings.TrimSuffix(details, " (web UI)")
		}
		e.Detail = details
	default:
		if strings.HasPrefix(action, "server.") || strings.HasPrefix(action, "firewall.") || strings.HasPrefix(action, "port.") || strings.HasPrefix(action, "cron.") {
			e.Server = target
			e.Detail = details
		} else {
			e.Detail = strings.TrimSpace(target + " " + details)
		}
	}
	e.Detail = eventText(e.Detail)
	return e, true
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
	command := auditField(details, "command")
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

// concerns reports whether e happened on server.
func (e Event) concerns(server string) bool {
	return e.Server == server || slices.Contains(e.Servers, server)
}
