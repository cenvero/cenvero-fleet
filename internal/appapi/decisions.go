// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

const (
	maxListedApprovalRecords = 200
	maxReasonBytes           = 500
	maxAlertIDs              = 200
	maxSuppressMinutes       = 30 * 24 * 60
)

// approvalInfo is an approval as the app shows it. The hash of the token it
// was requested with stays here.
type approvalInfo struct {
	core.Approval
	RequestedToken string `json:"requested_token,omitempty"` // shadows the embedded one; always empty
	// Unusual says that the text holds characters that do not show, or make it
	// look different from what will run.
	Unusual bool `json:"unusual_characters,omitempty"`
	// Task is the task of internal/tasks whose command this is, if it is one.
	Task string `json:"task,omitempty"`
	// Conditions is everything besides the command that decides what happens.
	Conditions []condition `json:"conditions,omitempty"`
}

type condition = webui.Condition

// approvalConditions puts the options of a request into words. Whoever decides
// has to see all of them, so a new option needs a line here. Every variable,
// argument and option is a condition of its own, on one line: joined, one with a
// line break in it would look like several.
func approvalConditions(approval core.Approval) []condition {
	var out []condition
	add := func(label, value string, code bool) {
		if value == "" {
			return
		}
		if safetext.Terminal(strings.ReplaceAll(value, "\t", " "), true) != strings.ReplaceAll(value, "\t", " ") {
			value, code = strconv.Quote(value), true // with what does not show
		}
		out = append(out, condition{Label: label, Value: value, Code: code})
	}
	one := func(label, value string) {
		if value == "" || !onOneLine(value) {
			value = strconv.Quote(value)
		}
		out = append(out, condition{Label: label, Value: value, Code: true})
	}
	if run := approval.PlaybookRun(); run != nil {
		add("Playbook", run.Title, false)
		add("Servers", strings.Join(slices.Sorted(maps.Keys(run.Targets)), ", "), false)
		if run.Check {
			add("Trial run", "Nothing is changed", false)
		}
		if approval.Playbook != nil {
			for _, d := range run.Shown {
				add(d.Label, d.Value, false)
			}
			return out
		}
		for i := 0; i < len(run.Options); i++ {
			if option := run.Options[i]; i+1 < len(run.Options) && slices.Contains(ansibleOptions, option) {
				i++
				one("Option "+option, run.Options[i])
			} else {
				one("Option", option)
			}
		}
		return out
	}
	if e := approval.Exec; e != nil {
		add("The script", e.Script, true)
		for i, arg := range e.ScriptArgs {
			one("Argument "+strconv.Itoa(i+1), arg)
		}
		add("Run by", e.Shell, true)
		if e.Login {
			add("Signs in first", "With the user's own settings on the server", false)
		}
		for _, variable := range e.Env {
			one("Variable", variable)
		}
		for _, spec := range e.Secrets {
			name, from, _ := strings.Cut(spec, "=")
			if stored, ok := strings.CutPrefix(from, "@"); ok {
				add("Secret", name+", from the stored secret "+stored, false)
			} else {
				add("Secret", name, false)
			}
		}
		add("If it fails, this runs", e.OnFail, true)
		if e.Retry > 0 {
			wait := ""
			if e.Backoff != "" {
				wait = ", waiting " + exactDuration(e.Backoff)
			}
			add("If the connection fails", "It is tried up to "+plural(e.Retry, "more time")+wait, false)
		}
		add("Stopped after", exactDuration(e.Timeout), false)
		switch {
		case e.GuardWarn:
			add("Could cut off Fleet", "It runs even then, with a warning", false)
		case e.Guard:
			add("Could cut off Fleet", "It does not run then", false)
		}
		if e.Confirm {
			add("Your rules", "It counts as confirmed", false)
		}
		if e.IdempotencyKey != "" {
			add("Runs only once", "An earlier result for “"+e.IdempotencyKey+"” is used again", false)
		}
	}
	if address, ok := strings.CutPrefix(approval.Target, "direct "); ok {
		add("Address", address, false)
	} else if approval.Target != "" {
		add("Address", "The server connects by itself", false)
	}
	return out
}

// onOneLine reports whether a text shows as what it is, on a line of its own.
func onOneLine(s string) bool { return safetext.Terminal(s, false) == s }

// ansibleOptions are those of a playbook's run that a value follows; see
// ansible.Request.
var ansibleOptions = []string{"--limit", "--tags", "--skip-tags", "-e", "--become-user", "--forks", "--start-at-task", "--vault-password-file", "--become-pass-secret", "--vault-pass-secret"}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}

// exactDuration writes "1m30s" as "1 minute 30 seconds". Unlike plainDuration
// it leaves nothing out.
func exactDuration(text string) string {
	d, err := time.ParseDuration(text)
	if err != nil || d < time.Second || d%time.Second != 0 {
		return text
	}
	var parts []string
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		if n := d / unit.size; n > 0 {
			parts = append(parts, plural(int(n), unit.name))
			d %= unit.size
		}
	}
	return strings.Join(parts, " ")
}

// approvalTask returns the task a request is for. One with options that could
// make its command do something else is for none.
func approvalTask(approval core.Approval) (tasks.Task, bool) {
	if e := approval.Exec; e != nil && (e.Shell != "" || e.Login || e.Script != "" || e.OnFail != "" || len(e.Env)+len(e.Secrets) > 0) {
		return tasks.Task{}, false
	}
	id, _ := tasks.Identify(approval.Command)
	return tasks.Find(id)
}

func describeApproval(approval core.Approval) approvalInfo {
	texts := []string{approval.Server, approval.Command, approval.RequestedBy}
	lines := []string{} // these have no line break either
	if e := approval.Exec; e != nil {
		texts = append(texts, e.OnFail, strings.ReplaceAll(e.Script, "\t", " "))
		lines = append(append(append(lines, e.Shell, e.IdempotencyKey), e.Env...), e.ScriptArgs...)
		lines = append(lines, e.Secrets...)
	}
	if run := approval.PlaybookRun(); run != nil {
		texts = append(texts, run.Title)
		for _, d := range run.Shown {
			texts = append(texts, d.Label, d.Value)
		}
		if approval.Ansible != nil {
			lines = append(lines, run.Options...)
		}
	}
	task, _ := approvalTask(approval)
	unusual := slices.ContainsFunc(texts, func(s string) bool { return safetext.Terminal(s, true) != s }) ||
		slices.ContainsFunc(lines, func(s string) bool { return !onOneLine(s) })
	return approvalInfo{Approval: approval, Task: task.ID, Conditions: approvalConditions(approval), Unusual: unusual}
}

func (a *API) handleApprovals(w http.ResponseWriter, _ *http.Request) {
	list, err := core.NewApprovalStore(a.app.ConfigDir).List()
	if err != nil {
		a.failed(w, err)
		return
	}
	slices.SortStableFunc(list, func(x, y core.Approval) int { return y.Requested.Compare(x.Requested) })
	out := make([]approvalInfo, 0, min(len(list), maxListedApprovalRecords))
	for _, approval := range list[:min(len(list), maxListedApprovalRecords)] {
		out = append(out, describeApproval(approval))
	}
	writeJSON(w, map[string]any{"approvals": out})
}

func (a *API) handleApprovalDecision(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if !ReadJSON(w, r, &req) {
		return
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		badRequest(w, "decision must be approve or reject")
		return
	}
	if len(req.Reason) > maxReasonBytes {
		badRequest(w, fmt.Sprintf("a reason can have at most %d characters", maxReasonBytes))
		return
	}
	store := core.NewApprovalStore(a.app.ConfigDir)
	list, err := store.List()
	if err != nil {
		a.failed(w, err)
		return
	}
	i := slices.IndexFunc(list, func(approval core.Approval) bool { return req.ID != "" && approval.ID == req.ID })
	if i < 0 {
		WriteError(w, http.StatusNotFound, "not-found", "there is no such approval", "")
		return
	}
	approval := list[i]
	if approval.Status != core.ApprovalPending || approval.Expired(time.Now()) {
		status := approval.Status
		if status == core.ApprovalPending {
			status = core.ApprovalExpired
		}
		WriteError(w, http.StatusConflict, "not-pending", "this request is "+status+", so there is nothing to decide", "")
		return
	}
	if req.Decision == "reject" {
		rejected, err := store.Reject(approval.ID)
		if err != nil {
			a.failed(w, err)
			return
		}
		details := fmt.Sprintf("id=%s command=%q", rejected.ID, a.redactCommand(rejected.Command))
		if req.Reason != "" {
			details += fmt.Sprintf(" reason=%q", req.Reason)
		}
		_ = a.app.Audit("approval.reject", rejected.Server, details)
		writeJSON(w, map[string]any{"approval": describeApproval(rejected)})
		return
	}
	if approval.Ansible != nil {
		WriteError(w, http.StatusConflict, "ansible-run", "this request is for an Ansible run",
			"Approve run "+approval.Ansible.RunID+" with POST /api/app/ansible/run/approve.")
		return
	}
	if approval.Playbook != nil {
		WriteError(w, http.StatusConflict, "playbook-run", "this request is for the run of a playbook",
			"Approve run "+approval.Playbook.RunID+" with POST /api/app/playbooks/run/approve.")
		return
	}
	// `fleet approve` checks the request again, records the decision and the
	// outcome, and runs the command through `fleet exec`.
	a.startExec(w, execRequest{Command: approval.Command, approval: approval.ID}, []string{approval.Server}, func(id string) any {
		return map[string]any{"approval": describeApproval(approval), "exec_id": id}
	})
}

func (a *API) handleAlertAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs     []string `json:"ids"`
		Action  string   `json:"action"`
		Minutes int      `json:"minutes"`
	}
	if !ReadJSON(w, r, &req) {
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxAlertIDs {
		badRequest(w, fmt.Sprintf("give 1 to %d alerts", maxAlertIDs))
		return
	}
	var act func(id string) error
	switch req.Action {
	case "ack":
		act = a.app.AckAlert
	case "suppress", "later":
		if req.Minutes < 1 || req.Minutes > maxSuppressMinutes {
			badRequest(w, fmt.Sprintf("minutes must be a number from 1 to %d", maxSuppressMinutes))
			return
		}
		act = func(id string) error { return a.app.SuppressAlert(id, time.Duration(req.Minutes)*time.Minute) }
	case "unsuppress":
		act = a.app.UnsuppressAlert
	default:
		badRequest(w, "action must be ack, later or unsuppress")
		return
	}
	for _, id := range req.IDs {
		err := act(id)
		if errors.Is(err, fs.ErrNotExist) {
			WriteError(w, http.StatusNotFound, "not-found", "there is no such alert any more", "")
			return
		}
		if err != nil {
			a.failed(w, err)
			return
		}
	}
	a.events.notify(topicOverview, topicAlerts, topicInsights)
	writeJSON(w, map[string]string{"status": "ok"})
}

func (a *API) handleUpdates(w http.ResponseWriter, r *http.Request) {
	cfg, err := core.LoadConfigShared(core.ConfigPath(a.app.ConfigDir))
	if err != nil {
		a.failed(w, err)
		return
	}
	if r.URL.Query().Get("check") == "1" {
		core.UpdateAvailable(a.app.ConfigDir, cfg.ManifestURL, cfg.Updates.Channel, cfg.Updates.Policy)
	}
	known := core.ReadKnownUpdate(a.app.ConfigDir)
	manager := core.RuntimeInstallManager()
	out := struct {
		Current   string    `json:"current"`
		Latest    string    `json:"latest,omitempty"`
		Available bool      `json:"available"`
		Channel   string    `json:"channel"`
		Policy    string    `json:"policy"`
		CheckedAt time.Time `json:"checked_at,omitzero"`
		Error     string    `json:"error,omitempty"`
		ManagedBy string    `json:"managed_by"`
		Command   string    `json:"command"`
		CanApply  bool      `json:"can_apply"`
	}{
		Current: version.Version, Latest: known.Latest, Available: known.Available, Channel: cfg.Updates.Channel, Policy: string(cfg.Updates.Policy),
		CheckedAt: known.CheckedAt, Error: known.LastError, Command: manager.UpgradeCommand(), CanApply: !manager.ManagesController(),
	}
	if manager.ManagesController() {
		out.ManagedBy = manager.DisplayName()
	}
	writeJSON(w, out)
}
