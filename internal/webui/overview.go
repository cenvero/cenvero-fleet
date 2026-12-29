// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
)

// The Fleet overview is strictly read-only: it is served from GET endpoints
// that only call core read APIs (ListServers, ListAlerts, the tag store), and
// it deliberately projects server records onto a display-only shape so no
// credential-bearing field (key paths, enrollment secrets, agent login keys)
// is ever serialized to the browser. Error texts and alert messages are free
// text that can quote those paths; pathRedactor shortens them there.

// overviewMetrics leaves out a reading the agent could not take, which is 0 in
// its snapshot; the page shows a dash for it.
type overviewMetrics struct {
	At            time.Time `json:"at,omitzero"`
	CPUPercent    *float64  `json:"cpu_percent,omitempty"`
	MemoryPercent *float64  `json:"memory_percent,omitempty"`
	DiskPercent   *float64  `json:"disk_percent,omitempty"`
	MemoryUsed    uint64    `json:"memory_used_bytes,omitempty"`
	MemoryTotal   uint64    `json:"memory_total_bytes,omitempty"`
	DiskUsed      uint64    `json:"disk_used_bytes,omitempty"`
	DiskTotal     uint64    `json:"disk_total_bytes,omitempty"`
	Load1         float64   `json:"load1,omitempty"`
	UptimeSeconds uint64    `json:"uptime_seconds,omitempty"`
}

func reading(value float64, unavailable bool) *float64 {
	if unavailable {
		return nil
	}
	return &value
}

type overviewAlertCounts struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
}

type overviewServer struct {
	Name         string              `json:"name"`
	Status       string              `json:"status"`
	Reachable    bool                `json:"reachable"`
	Mode         string              `json:"mode"`
	Address      string              `json:"address,omitempty"`
	OS           string              `json:"os,omitempty"`
	System       string              `json:"system,omitempty"`
	Arch         string              `json:"arch,omitempty"`
	Node         string              `json:"node,omitempty"`
	AgentVersion string              `json:"agent_version,omitempty"`
	LastSeen     time.Time           `json:"last_seen,omitzero"`
	LastError    string              `json:"last_error,omitempty"`
	Metrics      *overviewMetrics    `json:"metrics,omitempty"`
	Tags         map[string]string   `json:"tags,omitempty"`
	Alerts       overviewAlertCounts `json:"alerts"`
}

type overviewAlert struct {
	ID          string    `json:"id"`
	Server      string    `json:"server,omitempty"`
	Severity    string    `json:"severity"`
	Code        string    `json:"code,omitempty"`
	Message     string    `json:"message"`
	CreatedAt   time.Time `json:"created_at,omitzero"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
	Occurrences int       `json:"occurrences,omitempty"`
}

type overviewPayload struct {
	GeneratedAt time.Time        `json:"generated_at"`
	Summary     overviewSummary  `json:"summary"`
	Servers     []overviewServer `json:"servers"`
	Alerts      []overviewAlert  `json:"alerts"`
	// AlertLimits are the readings from which a metric is an alert.
	AlertLimits      core.AlertLimits `json:"alert_limits"`
	AlertsRestricted bool             `json:"alerts_restricted,omitempty"`
	TagsRestricted   bool             `json:"tags_restricted,omitempty"`
	// AlertsError and TagsError say why alerts or tags are missing although
	// the operator may see them: the files could not be read.
	AlertsError string `json:"alerts_error,omitempty"`
	TagsError   string `json:"tags_error,omitempty"`
}

type overviewSummary struct {
	Total   int                 `json:"total"`
	Online  int                 `json:"online"`
	Offline int                 `json:"offline"`
	Other   int                 `json:"other"`
	Alerts  overviewAlertCounts `json:"alerts"`
}

// serverStatus mirrors the CLI's `server list` STATUS column.
func serverStatus(server core.ServerRecord) string {
	switch {
	case server.Observed.Reachable:
		return "online"
	case server.Agent.Status == "failed":
		return "install-failed"
	case server.Agent.Status == "reconcile-required":
		return "reconcile-required"
	case !server.Observed.LastSeen.IsZero() || server.Observed.LastError != "":
		return "offline"
	default:
		return "pending"
	}
}

// alertOpen reports whether an alert still needs attention: not acknowledged
// and not currently suppressed.
func alertOpen(a alerts.Alert, now time.Time) bool {
	if a.AcknowledgedAt != nil {
		return false
	}
	if a.SuppressedUntil != nil && a.SuppressedUntil.After(now) {
		return false
	}
	return true
}

// pathRedactor returns a function that shortens the controller's key, config
// and data paths in a text to "…/<last part>". It covers every location the
// path guard protects and the key paths as the server records spell them.
func (s *Server) pathRedactor(servers []core.ServerRecord) func(string) string {
	paths := append([]string(nil), s.pathGuard().roots...)
	for _, srv := range servers {
		paths = append(paths, srv.KeyPath, srv.Agent.LoginKey)
	}
	// At any position the first match wins, so a key goes before the
	// directory it is in.
	sort.SliceStable(paths, func(i, j int) bool { return len(paths[i]) > len(paths[j]) })
	pairs := make([]string, 0, 2*len(paths))
	for _, p := range paths {
		if p == "" {
			continue // a server without a key of its own; "" matches everywhere
		}
		if base := filepath.Base(p); base != p && base != string(filepath.Separator) {
			pairs = append(pairs, p, "…/"+base)
		}
	}
	return strings.NewReplacer(pairs...).Replace
}

// tagsFileError reports why tags.json cannot be used. The tag store answers
// "no tags" for a file it cannot read or decode, which would look like a
// fleet without tags.
func tagsFileError(configDir string) error {
	data, err := fsx.ReadFile(core.TagsPath(configDir))
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(data) == 0) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read tags: %w", err)
	}
	var doc struct {
		Servers map[string]map[string]string `json:"servers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("decode tags: %w", err)
	}
	return nil
}

func (s *Server) buildOverview() (overviewPayload, int, error) {
	// RBAC: the overview is what `fleet server list` + `fleet alerts` + `fleet
	// tag` would show. When the UI was launched under a scoped token, the same
	// read checks apply; the server list is mandatory, the rest degrade.
	if err := s.authorize("server"); err != nil {
		return overviewPayload{}, http.StatusForbidden, err
	}
	servers, err := s.app.ListServers()
	if err != nil {
		return overviewPayload{}, http.StatusBadGateway, err
	}
	redact := s.pathRedactor(servers)
	now := time.Now().UTC()
	out := overviewPayload{GeneratedAt: now, Servers: make([]overviewServer, 0, len(servers)), Alerts: []overviewAlert{}, AlertLimits: s.app.AlertLimits()}

	var tags map[string]map[string]string
	if s.authorize("tag") == nil {
		tags = core.NewTagStore(s.app.ConfigDir).AllTags()
		if err := tagsFileError(s.app.ConfigDir); err != nil {
			out.TagsError = redact(err.Error())
		}
	} else {
		out.TagsRestricted = true
	}

	// The authorizer applies the CLI's whole RBAC check, its backstop for
	// scoped tokens included, so it refuses "alerts" to every token that could
	// not run `fleet alerts` (FND-0016).
	perServer := map[string]*overviewAlertCounts{}
	if s.authorize("alerts") == nil {
		list, err := s.app.ListAlerts("", "")
		if err != nil {
			// One unreadable alert file must not take the servers with it.
			out.AlertsError = redact(err.Error())
		}
		for _, a := range list {
			if !alertOpen(a, now) {
				continue
			}
			out.Alerts = append(out.Alerts, overviewAlert{
				ID: a.ID, Server: a.Server, Severity: string(a.Severity), Code: a.Code, Message: redact(a.Message),
				CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, Occurrences: a.Occurrences,
			})
			c := perServer[a.Server]
			if c == nil {
				c = &overviewAlertCounts{}
				perServer[a.Server] = c
			}
			switch a.Severity {
			case alerts.SeverityCritical:
				c.Critical++
				out.Summary.Alerts.Critical++
			case alerts.SeverityWarning:
				c.Warning++
				out.Summary.Alerts.Warning++
			case alerts.SeverityInfo:
				// Any other severity is listed but not counted, as in the
				// dashboard (core.ComputeAlertStats).
				c.Info++
				out.Summary.Alerts.Info++
			}
		}
	} else {
		out.AlertsRestricted = true
	}

	for _, srv := range servers {
		row := overviewServer{
			Name:         srv.Name,
			Status:       serverStatus(srv),
			Reachable:    srv.Observed.Reachable,
			Mode:         string(srv.Mode),
			Address:      srv.Address,
			OS:           srv.Observed.OS,
			System:       srv.Observed.System,
			Arch:         srv.Observed.Arch,
			Node:         srv.Observed.NodeName,
			AgentVersion: srv.Observed.AgentVersion,
			LastSeen:     srv.Observed.LastSeen,
			LastError:    redact(srv.Observed.LastError),
			Tags:         tags[srv.Name],
		}
		if m := srv.Metrics; !m.Timestamp.IsZero() {
			row.Metrics = &overviewMetrics{
				At:            m.Timestamp,
				CPUPercent:    reading(m.CPUPercent, m.CPUUnavailable),
				MemoryPercent: reading(m.MemoryPercent, m.MemoryUnavailable),
				DiskPercent:   reading(m.DiskPercent, m.DiskUnavailable),
				MemoryUsed:    m.MemoryUsedBytes, MemoryTotal: m.MemoryTotalBytes, DiskUsed: m.DiskUsedBytes, DiskTotal: m.DiskTotalBytes,
				Load1: m.Load1, UptimeSeconds: m.UptimeSeconds,
			}
		}
		if c := perServer[srv.Name]; c != nil {
			row.Alerts = *c
		}
		switch row.Status {
		case "online":
			out.Summary.Online++
		case "offline":
			out.Summary.Offline++
		default:
			out.Summary.Other++
		}
		out.Servers = append(out.Servers, row)
	}
	out.Summary.Total = len(out.Servers)
	return out, http.StatusOK, nil
}

// handleOverview serves the read-only Fleet overview (GET only).
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	payload, status, err := s.buildOverview()
	if err != nil {
		writeJSONStatus(w, status, map[string]string{"error": s.pathRedactor(nil)(err.Error())})
		return
	}
	writeJSON(w, payload)
}

// authorize applies the launching RBAC token (if any) to a read the web UI is
// about to perform on the operator's behalf. Without a token it allows
// everything, exactly like an unscoped CLI invocation.
func (s *Server) authorize(command string) error {
	if s.authorizer == nil {
		return nil
	}
	return s.authorizer(command)
}
