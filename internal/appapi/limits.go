// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
)

// The alerts one by one, also those somebody has put aside, and from which
// readings on there is one.

type alertItem struct {
	ID       string `json:"id"`
	Server   string `json:"server,omitempty"`
	Severity string `json:"severity"` // warning or critical
	// Metric is cpu, memory, disk or answer.
	Metric string    `json:"metric,omitempty"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last"` // seen
	Count  int       `json:"count"`
	// Seen is when somebody said that they know, and Until when it comes back that
	// was put off.
	Seen  time.Time `json:"seen,omitzero"`
	Until time.Time `json:"until,omitzero"`
}

func (a *API) handleAlertList(w http.ResponseWriter, _ *http.Request) {
	list, err := a.app.ListAlerts("", "")
	if err != nil {
		a.failed(w, err)
		return
	}
	now, out := time.Now(), []alertItem{}
	for _, alert := range list {
		out = append(out, a.alertItem(alert, now))
	}
	slices.SortStableFunc(out, func(x, y alertItem) int {
		rank := func(i alertItem) int {
			switch {
			case !i.Until.IsZero():
				return 3
			case !i.Seen.IsZero():
				return 2
			case i.Severity == string(alerts.SeverityCritical):
				return 0
			}
			return 1
		}
		if d := rank(x) - rank(y); d != 0 {
			return d
		}
		return y.Since.Compare(x.Since)
	})
	writeJSON(w, map[string]any{"alerts": out})
}

func (a *API) alertItem(alert alerts.Alert, now time.Time) alertItem {
	in := alertInsight(alert.Server, alert)
	item := alertItem{ID: alert.ID, Server: alert.Server, Severity: string(alert.Severity), Metric: alertSubject(alert), Title: in.Title, Detail: in.Detail,
		Since: alert.CreatedAt.UTC(), Last: alert.UpdatedAt.UTC(), Count: max(alert.Occurrences, 1)}
	if strings.HasPrefix(alert.Code, "metrics.cpu.") {
		item.Metric = "cpu"
	}
	switch item.Metric {
	case "memory":
		item.Title, item.Detail = "The memory of "+alert.Server+" is nearly full", plainUsage(eventText(alert.Message))
	case "disk":
		item.Title, item.Detail = "The disk of "+alert.Server+" is nearly full", plainUsage(eventText(alert.Message))
	case "cpu":
		item.Title, item.Detail = "The processor of "+alert.Server+" is busy", plainUsage(eventText(alert.Message))
	case "offline":
		item.Metric, item.Title, item.Detail = "answer", alert.Server+" does not answer", ""
	default:
		item.Metric = ""
	}
	if alert.AcknowledgedAt != nil {
		item.Seen = alert.AcknowledgedAt.UTC()
	}
	if alert.SuppressedUntil != nil && alert.SuppressedUntil.After(now) {
		item.Until = alert.SuppressedUntil.UTC()
	}
	return item
}

// alertLimits are all limits, as numbers in percent, and how often a message about
// the same alert comes again.
type alertLimits struct {
	CPU         core.AlertLimit `json:"cpu"`
	Memory      core.AlertLimit `json:"memory"`
	Disk        core.AlertLimit `json:"disk"`
	RepeatHours float64         `json:"repeat_hours"` // 0: only once
}

func limitsOf(cfg core.Config) alertLimits {
	whole := cfg.Alerts.Whole()
	out := alertLimits{CPU: whole.CPU, Memory: whole.Memory, Disk: whole.Disk}
	if again, err := time.ParseDuration(cfg.Runtime.AlertNotifyCooldown); err == nil {
		out.RepeatHours = max(again.Hours(), 0)
	}
	return out
}

func (a *API) handleLimits(w http.ResponseWriter, _ *http.Request) {
	cfg, err := core.LoadConfigShared(core.ConfigPath(a.app.ConfigDir))
	if err != nil {
		a.failed(w, err)
		return
	}
	writeJSON(w, struct {
		alertLimits
		// Usual are Fleet's own.
		Usual alertLimits `json:"usual"`
	}{limitsOf(cfg), limitsOf(core.DefaultConfig(a.app.ConfigDir))})
}

var errLimitsChanged = errors.New("the limits were changed meanwhile")

func (a *API) handleLimitsSave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		alertLimits
		Previous *alertLimits `json:"previous"`
	}
	if !ReadJSON(w, r, &req) {
		return
	}
	limits := core.AlertLimits{CPU: req.CPU, Memory: req.Memory, Disk: req.Disk}
	for _, one := range []core.AlertLimit{req.CPU, req.Memory, req.Disk} {
		if one.Warning == 0 || one.Critical == 0 {
			badRequest(w, "cpu, memory and disk are all required, each with warning and critical")
			return
		}
	}
	if err := limits.Validate(); err != nil {
		badRequest(w, err.Error())
		return
	}
	if !(req.RepeatHours >= 0 && req.RepeatHours <= 24*30) {
		badRequest(w, "repeat_hours must be from 0 to 720")
		return
	}
	_, err := core.ModifyConfig(a.app.ConfigDir, func(cfg *core.Config) error {
		if req.Previous != nil && limitsOf(*cfg) != *req.Previous {
			return errLimitsChanged
		}
		cfg.Alerts = limits
		cfg.Runtime.AlertNotifyCooldown = time.Duration(req.RepeatHours * float64(time.Hour)).Round(time.Second).String()
		return cfg.Validate()
	})
	switch {
	case errors.Is(err, errLimitsChanged):
		WriteError(w, http.StatusConflict, "conflict", "The limits were changed meanwhile, so nothing was saved", "Look at them as they are now.")
		return
	case err != nil:
		a.failed(w, err)
		return
	}
	_ = a.app.Audit("config.set", "alerts", limitsText(req.alertLimits))
	a.events.notify(topicAlerts, topicConfig)
	writeJSON(w, req.alertLimits)
}

func limitsText(l alertLimits) string {
	return fmt.Sprintf("cpu=%g/%g memory=%g/%g disk=%g/%g repeat_hours=%g", l.CPU.Warning, l.CPU.Critical, l.Memory.Warning, l.Memory.Critical, l.Disk.Warning, l.Disk.Critical, l.RepeatHours)
}
