// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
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
}

func describeApproval(approval core.Approval) approvalInfo {
	texts := []string{approval.Server, approval.Command, approval.RequestedBy}
	if e := approval.Exec; e != nil {
		texts = append(texts, e.OnFail, e.Shell, strings.ReplaceAll(e.Script, "\t", " "))
		texts = append(append(append(texts, e.Env...), e.ScriptArgs...), e.Secrets...)
	}
	return approvalInfo{Approval: approval, Unusual: slices.ContainsFunc(texts, func(s string) bool { return safetext.Terminal(s, true) != s })}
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
	case "suppress":
		if req.Minutes < 1 || req.Minutes > maxSuppressMinutes {
			badRequest(w, fmt.Sprintf("minutes must be a number from 1 to %d", maxSuppressMinutes))
			return
		}
		act = func(id string) error { return a.app.SuppressAlert(id, time.Duration(req.Minutes)*time.Minute) }
	case "unsuppress":
		act = a.app.UnsuppressAlert
	default:
		badRequest(w, "action must be ack, suppress or unsuppress")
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

func (a *API) handleUpdateApply(w http.ResponseWriter, _ *http.Request) {
	if manager := core.RuntimeInstallManager(); manager.ManagesController() {
		WriteError(w, http.StatusConflict, "managed", manager.DisplayName()+" installed fleet, so it has to update it", manager.UpgradeCommand())
		return
	}
	run, err := a.web.StartRun([]string{"update", "apply"}, nil)
	switch {
	case errors.Is(err, webui.ErrRunActive):
		WriteError(w, http.StatusConflict, "conflict", "an update is running already", "")
	case err != nil:
		WriteError(w, http.StatusBadGateway, "failed", err.Error(), "")
	default:
		writeJSON(w, map[string]any{"run": run})
	}
}
