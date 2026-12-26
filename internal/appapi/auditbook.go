// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
)

// The audit log as the apps show it: every entry, unlike the timeline, which has
// what happened to the servers only.

const (
	maxLogEntries = 500
	// maxLogScan is how much of the log one request reads at most. The answer
	// says where to go on.
	maxLogScan = 32 << 20
	// maxLogDetail bounds the text of one entry.
	maxLogDetail = 4 << 10
	// maxUseScan is how much of the log is read for how often tokens are used.
	maxUseScan = 256 << 20
)

// LogEntry is an entry of the audit log.
type LogEntry struct {
	// ID is where the entry is, and stays what it is.
	ID  string    `json:"id"`
	At  time.Time `json:"at"`
	Who string    `json:"who,omitempty"`
	// Action says in words what was done, and Code how the log calls it.
	Action string `json:"action"`
	Code   string `json:"code"`
	Kind   string `json:"kind"`
	// Server is where, when it was one, and Target the log's own words for it.
	Server string `json:"server,omitempty"`
	Target string `json:"target,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// logWords are the words for actions that the timeline has none for.
var logWords = map[string]string{ // #nosec G101 -- names of actions and words for them, not credentials
	"approval.approve": "Approved a command", "approval.reject": "Refused a command", "approval.stage": "Asked for an approval",
	"agent.sync": "Updated agents", "audit.reseal": "Accepted the audit log as it is", "automation.set": "Saved a script", "automation.remove": "Deleted a script",
	"backup.remove": "Deleted a backup", "backup.schedule": "Changed when backups are made",
	"cmd-policy.set": "Changed the rules for commands", "config.backup": "Made a backup", "config.export": "Exported the configuration",
	"controller.init": "Set fleet up", "file.chmod": "Changed permissions", "file.mkdir": "Made a folder", "file.compress": "Packed an archive",
	"firewall.lockout.refused": "Kept fleet from being locked out", "firewall.lockout.override": "Skipped the lock-out protection",
	"guard.confirm": "Kept a change", "helper.install": "Taught a program to use fleet", "helper.remove": "Took that back from a program",
	"job.forget": "Forgot a background job", "job.run": "Started a background job", "job.stop": "Stopped a background job",
	"notify.add": "Added a notification", "notify.remove": "Removed a notification", "rbac.denied": "Was refused by the limits of a token",
	"secret.set": "Stored a secret", "secret.rotate": "Made a new value for a secret", "secret.remove": "Deleted a secret",
	"server.enroll_token": "Made a code for a server", "server.enroll_cancel": "Took back the code for a server",
	"server.host_key.pinned": "Learned the identity of a server", "server.host_key.replaced": "Accepted a new identity of a server",
	"server.reconnect": "Connected to a server", "service.logs.follow": "Read a log", "log.read": "Read a log",
	"template.save": "Saved a template", "template.remove": "Deleted a template",
	"tag.set": "Changed tags", "tag.groups": "Changed the groups", "token.create": "Made a token", "token.revoke": "Revoked a token",
	"tunnel.open": "Opened a tunnel", "tunnel.connect": "Connected through a tunnel", "tunnel.close": "Closed a tunnel",
	"update.channel": "Changed the update channel", "webui.command": "Ran a fleet command", "webui.terminal.end": "Closed a terminal",
}

// logKinds are the kinds of actions by the beginning of their names, for those
// that are no events of the timeline.
var logKinds = map[string]string{
	// Who may do what.
	"approval": "access", "auth": "access", "audit": "access", "cmd-policy": "access", "enroll": "access", "key": "access", "policy": "access", "rbac": "access", "secret": "access", "token": "access",
	"exec": kindExec, "guard": kindExec, "job": kindExec, "webui": kindExec, "playbook": kindPlaybook, "ansible": kindPlaybook,
	"file": kindTransfer, "service": kindService, "log": kindService, "agent": kindDeploy, "template": kindDeploy,
}

// describeEntry puts an entry into words. Its detail is as the log has it.
func describeEntry(at int64, entry logs.AuditEntry, known map[string]bool) LogEntry {
	e := LogEntry{ID: entryID(at, entry), At: entry.Timestamp.UTC(), Who: entry.Operator, Code: entry.Action, Target: eventText(entry.Target), Detail: entry.Details}
	action, ending := entry.Action, ""
	event, isEvent := auditEvents[action]
	if logWords[action] == "" && !isEvent {
		for _, end := range [][2]string{{".failed", " (failed)"}, {".start", " (begun)"}, {".attempt", " (begun)"}, {".refused", " (refused)"}} {
			if short, ok := strings.CutSuffix(action, end[0]); ok {
				action, ending = short, end[1]
				event, isEvent = auditEvents[action]
				break
			}
		}
	}
	first, _, _ := strings.Cut(action, ".")
	e.Kind = cmp.Or(logKinds[first], event.kind, kindConfig)
	switch {
	case logWords[action] != "":
		e.Action = logWords[action]
	case isEvent:
		e.Action = event.title
		if shown, ok := describeAudit(entry); ok { // it knows more: "Restarted nginx"
			e.Action, ending = shown.Title, ""
		}
	case action != "":
		words := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(action)
		e.Action = strings.ToUpper(words[:1]) + words[1:]
	}
	e.Action += ending
	for _, name := range entryServers(entry.Target) {
		if known[name] {
			e.Server = name
			break
		}
	}
	return e
}

// entryServers are the parts of a target that can be names of servers:
// "web-01/nginx.service", "web-01 -> web-02", "web-01,web-02".
func entryServers(target string) []string {
	var out []string
	for part := range strings.SplitSeq(strings.ReplaceAll(target, " -> ", ","), ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(part), "/")
		out = append(out, name)
	}
	return out
}

// entryID names an entry by its place, which makes it quick to find, and by its
// hash, which shows whether it still is the same.
func entryID(at int64, entry logs.AuditEntry) string {
	return strconv.FormatInt(at, 10) + "-" + entry.Hash[:min(8, len(entry.Hash))]
}

// logFilter is which entries are asked for.
type logFilter struct {
	server, who, kind string
	words             []string
	before            time.Time
}

func (f logFilter) matches(entry logs.AuditEntry) bool {
	who := strings.ToLower(entry.Operator)
	switch {
	case !f.before.IsZero() && !entry.Timestamp.Before(f.before):
		return false
	case f.server != "" && !slices.Contains(entryServers(entry.Target), f.server):
		return false
	case f.who != "" && who != f.who && strings.TrimSuffix(who, appSuffix) != f.who:
		return false
	}
	return true
}

// says reports whether every word is somewhere in the entry, as it is shown or
// as it is in the log.
func (f logFilter) says(e LogEntry) bool {
	if f.kind != "" && f.kind != e.Kind {
		return false
	}
	text := strings.ToLower(strings.Join([]string{e.Action, e.Code, e.Who, e.Target, e.Detail}, "\n"))
	return !slices.ContainsFunc(f.words, func(word string) bool { return !strings.Contains(text, word) })
}

// readLog returns up to limit entries that begin before the offset end, the
// newest first. next is where to go on, 0 when there are no older ones.
func (a *API) readLog(end int64, limit int, f logFilter) (entries []LogEntry, next int64, err error) {
	servers, err := a.app.ListServers()
	if err != nil {
		return nil, 0, err
	}
	known := make(map[string]bool, len(servers))
	for _, s := range servers {
		known[s.Name] = true
	}
	// Made once, as a search can go through many thousand entries.
	policy, err := core.NewRedactStore(a.app.ConfigDir)
	if err != nil {
		return nil, 0, fmt.Errorf("the audit log is not shown, as the rules for what to hide could not be read: %w", err)
	}
	paths := a.web.RedactPaths(nil)
	entries = []LogEntry{}
	next, err = logs.ScanAuditBack(core.AuditLogPath(a.app.ConfigDir), end, maxLogScan, func(at int64, entry logs.AuditEntry) bool {
		if f.matches(entry) {
			// Looked at again without what is hidden: a search must not tell
			// whether a password is in the log.
			if e := describeEntry(at, entry, known); f.says(e) {
				e.Target = policy.Redact(paths(e.Target))
				if e.Detail, _ = cutText(policy.Redact(paths(e.Detail)), maxLogDetail); f.says(e) {
					entries = append(entries, e)
				}
			}
		}
		return len(entries) < limit
	})
	return entries, next, err
}

func (a *API) handleLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := queryInt(w, r, "limit", 100, 1, maxLogEntries)
	if !ok {
		return
	}
	f := logFilter{server: q.Get("server"), who: strings.ToLower(strings.TrimSpace(q.Get("who"))), kind: q.Get("kind"), words: strings.Fields(strings.ToLower(q.Get("q")))}
	path, end := core.AuditLogPath(a.app.ConfigDir), int64(-1)
	if before := q.Get("before"); before != "" {
		var err error
		if at, timeErr := time.Parse(time.RFC3339Nano, before); timeErr == nil {
			// A time without fractions stands for all of its second.
			if f.before = at; at.Nanosecond() == 0 {
				f.before = at.Add(time.Second)
			}
			end, err = logs.AuditOffset(path, f.before, eventOrderSlack)
		} else {
			place, _, _ := strings.Cut(before, "-")
			if end, err = strconv.ParseInt(place, 10, 64); err != nil || end < 0 {
				badRequest(w, "before must be the id of an entry, or a time")
				return
			}
		}
		if err != nil {
			a.failed(w, err)
			return
		}
	}
	entries, next, err := a.readLog(end, limit, f)
	if errors.Is(err, logs.ErrNoSuchEntry) {
		WriteError(w, http.StatusConflict, "conflict", "the audit log is another one by now, so read it from its end", "")
		return
	}
	if err != nil {
		a.failed(w, err)
		return
	}
	answer := map[string]any{"entries": entries, "more": next > 0}
	if next > 0 {
		answer["next"] = strconv.FormatInt(next, 10)
	}
	writeJSON(w, answer)
}

func (a *API) handleLogVerify(w http.ResponseWriter, _ *http.Request) {
	// Its own, as the check holds the log's lock, for which the entries of
	// others would wait.
	report, err := logs.NewAuditLog(core.AuditLogPath(a.app.ConfigDir)).VerifyReport()
	if err != nil {
		a.failed(w, err)
		return
	}
	problems := make([]string, len(report.Problems))
	for i, problem := range report.Problems {
		problems[i] = a.web.RedactPaths(nil)(problem)
	}
	answer := struct {
		Supported bool `json:"supported"`
		Intact    bool `json:"intact"`
		Entries   int  `json:"entries"`
		// Unchecked are the first ones, from before the log had a chain.
		Unchecked int       `json:"unchecked"`
		Problems  []string  `json:"problems"`
		CheckedAt time.Time `json:"checked_at"`
	}{true, report.Intact, report.Entries, report.Legacy, problems, time.Now().UTC()}
	writeJSON(w, answer)
}

// ---- what tokens did ----

// Use is how often something was used.
type Use struct {
	Count int       `json:"count"`
	Last  time.Time `json:"last,omitzero"`
}

// useBook counts the entries of tokens, so that only what was appended has to
// be read the next time.
type useBook struct {
	mu   sync.Mutex
	scan *logs.AuditScanner
	used map[string][]time.Time // of each operator "token:<name>"
	read bool
}

// How the log names a token that did something, and what an app did.
const (
	tokenOperator = "token:"
	appSuffix     = " (app)"
)

func (b *useBook) add(entry logs.AuditEntry) {
	if name, _ := strings.CutSuffix(entry.Operator, appSuffix); strings.HasPrefix(name, tokenOperator) {
		b.used[name] = append(b.used[name], entry.Timestamp)
	}
}

// of says how often each operator acted from its time in since on.
func (b *useBook) of(since map[string]time.Time) (map[string]Use, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	current := false
	if b.read {
		var err error
		if current, err = b.scan.New(b.add); err != nil {
			b.read = false
			return nil, err
		}
	}
	if !current {
		b.used, b.read = map[string][]time.Time{}, false
		if _, err := b.scan.Back(maxUseScan, func(entry logs.AuditEntry) bool { b.add(entry); return true }); err != nil {
			return nil, err
		}
		b.read = true
	}
	out := map[string]Use{}
	for name, from := range since {
		var use Use
		for _, at := range b.used[name] {
			if at.Before(from) {
				continue
			}
			if use.Count++; at.After(use.Last) {
				use.Last = at
			}
		}
		out[name] = use
	}
	return out, nil
}

// TokenUse says how often the tokens of these names acted since they were made.
func (r *Registrar) TokenUse(made map[string]time.Time) (map[string]Use, error) {
	since := make(map[string]time.Time, len(made))
	for name, at := range made {
		since[tokenOperator+name] = at
	}
	used, err := r.api.uses.of(since)
	out := make(map[string]Use, len(used))
	for name, use := range used {
		out[strings.TrimPrefix(name, tokenOperator)] = use
	}
	return out, err
}

// TokenActivity returns what the token of that name did since it was made, the
// newest first. Another one can have had the name before.
func (r *Registrar) TokenActivity(name string, made time.Time, limit int) ([]LogEntry, error) {
	out := []LogEntry{}
	for end := int64(-1); ; {
		entries, next, err := r.api.readLog(end, limit-len(out), logFilter{who: strings.ToLower(tokenOperator + name)})
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.At.Before(made) {
				return out, nil
			}
			if who, _ := strings.CutSuffix(e.Who, appSuffix); who == tokenOperator+name { // "CI" is not "ci"
				out = append(out, e)
			}
		}
		if len(out) >= limit || next == 0 {
			return out, nil
		}
		end = next
	}
}
