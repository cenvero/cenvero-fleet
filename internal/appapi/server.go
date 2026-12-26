// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/cenvero/fleet/pkg/proto"
)

const (
	serverEventDays  = 7
	maxServerEvents  = 50
	maxLogLines      = 5000
	maxPendingLines  = 5000
	maxLogLineBytes  = 16 << 10
	logBatchInterval = 100 * time.Millisecond
)

// serviceInfo is a service as the app shows it.
type serviceInfo struct {
	Name        string    `json:"name"`
	LoadState   string    `json:"load_state"`
	ActiveState string    `json:"active_state"`
	SubState    string    `json:"sub_state"`
	Description string    `json:"description"`
	Critical    bool      `json:"critical"`
	Tracked     bool      `json:"tracked"`
	Failed      bool      `json:"failed"`
	LogPath     string    `json:"log_path,omitempty"`
	LastAction  string    `json:"last_action,omitempty"`
	ObservedAt  time.Time `json:"observed_at,omitzero"`
}

// describeServices shows services; tracked are the ones fleet keeps for the
// server.
func describeServices(services, tracked []core.ServiceRecord) []serviceInfo {
	out := make([]serviceInfo, 0, len(services))
	for _, s := range services {
		out = append(out, serviceInfo{
			Name: s.Name, LoadState: s.LoadState, ActiveState: s.ActiveState, SubState: s.SubState, Description: s.Description,
			Critical: s.Critical, LogPath: s.LogPath, LastAction: s.LastAction, ObservedAt: s.ObservedAt, Failed: s.ActiveState == "failed",
			Tracked: slices.ContainsFunc(tracked, func(t core.ServiceRecord) bool { return t.Name == s.Name }),
		})
	}
	return out
}

// serverDetails is the part of a server's record the app may see: no key
// paths and no enrolment secret.
type serverDetails struct {
	Port         int                `json:"port,omitempty"`
	User         string             `json:"user,omitempty"`
	Capabilities []string           `json:"capabilities"`
	OpenPorts    []int              `json:"open_ports"`
	Firewall     core.FirewallState `json:"firewall"`
	LastTemplate string             `json:"last_template,omitempty"`
	AgentManaged bool               `json:"agent_managed"`
	AgentService string             `json:"agent_service,omitempty"`
	AgentError   string             `json:"agent_error,omitempty"`
	CreatedAt    time.Time          `json:"created_at,omitzero"`
	UpdatedAt    time.Time          `json:"updated_at,omitzero"`
}

func (a *API) handleServer(w http.ResponseWriter, r *http.Request) {
	server, ok := a.findServer(w, r.URL.Query().Get("name"))
	if !ok {
		return
	}
	summary, found, err := a.web.ServerSummary(server.Name)
	if err != nil {
		a.failed(w, err)
		return
	}
	if !found { // removed just now
		WriteError(w, http.StatusNotFound, "unknown-server", fmt.Sprintf("there is no server named %q", server.Name), "")
		return
	}
	open, err := a.web.OpenAlerts(server.Name)
	if err != nil {
		a.failed(w, err)
		return
	}
	if open == nil {
		open = []alerts.Alert{}
	}
	events, _, err := a.eventsSince(time.Now().Add(-serverEventDays*24*time.Hour), server.Name)
	if err != nil {
		a.failed(w, err)
		return
	}
	if len(events) > maxServerEvents {
		events = events[len(events)-maxServerEvents:]
	}
	if events == nil {
		events = []Event{}
	}
	out := struct {
		Server   any                    `json:"server"`
		Record   serverDetails          `json:"record"`
		Metrics  *proto.MetricsSnapshot `json:"metrics,omitempty"`
		Services []serviceInfo          `json:"services"`
		Alerts   []alerts.Alert         `json:"alerts"`
		Events   []Event                `json:"events"`
	}{
		Server: summary,
		Record: serverDetails{
			Port: server.Port, User: server.User, Capabilities: nonNil(server.Capabilities), OpenPorts: nonNil(server.OpenPorts),
			Firewall: server.Firewall, LastTemplate: server.LastTemplate, AgentManaged: server.Agent.Managed, AgentService: server.Agent.ServiceName,
			AgentError: a.web.RedactPaths([]core.ServerRecord{server})(server.Agent.LastError),
			CreatedAt:  server.CreatedAt, UpdatedAt: server.UpdatedAt,
		},
		Services: describeServices(server.Services, server.Services),
		Alerts:   open,
		Events:   events,
	}
	if !server.Metrics.Timestamp.IsZero() {
		out.Metrics = &server.Metrics
	}
	writeJSON(w, out)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (a *API) handleServices(w http.ResponseWriter, r *http.Request) {
	server, ok := a.findServer(w, r.URL.Query().Get("server"))
	if !ok {
		return
	}
	answer := map[string]any{"server": server.Name, "live": true}
	services, err := a.app.ListServices(server.Name)
	if err != nil {
		answer["live"] = false
		answer["error"] = a.web.RedactPaths([]core.ServerRecord{server})(err.Error())
		services = server.Services
	}
	answer["services"] = describeServices(services, server.Services)
	writeJSON(w, answer)
}

// serviceActions are the actions of POST /api/app/services.
var serviceActions = map[string]bool{"start": true, "stop": true, "restart": true, "enable": true, "disable": true}

func (a *API) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Server  string `json:"server"`
		Unit    string `json:"unit"`
		Action  string `json:"action"`
		Confirm bool   `json:"confirm"`
	}
	if !ReadJSON(w, r, &req) {
		return
	}
	if !serviceActions[req.Action] {
		badRequest(w, "action must be start, stop, restart, enable or disable")
		return
	}
	if !validUnit(req.Unit) {
		badRequest(w, fmt.Sprintf("%q is not the name of a service", req.Unit))
		return
	}
	server, ok := a.findServer(w, req.Server)
	if !ok || a.refusedByPolicy(w, "systemctl "+req.Action+" "+req.Unit, req.Confirm) {
		return
	}
	if req.Action == "enable" || req.Action == "disable" {
		if err := a.switchService(r.Context(), server.Name, req.Unit, req.Action); err != nil {
			a.failed(w, err)
			return
		}
	} else if err := a.app.ControlService(server.Name, req.Unit, req.Action); err != nil {
		a.failed(w, err)
		return
	}
	a.events.notify(topicOverview, topicInsights, topicHistory)
	answer := map[string]any{"server": server.Name, "action": req.Action}
	if services, err := a.app.ListServices(server.Name); err == nil {
		tracked, _ := a.app.ListTrackedServices(server.Name)
		for _, s := range describeServices(services, tracked) {
			if s.Name == req.Unit || s.Name == req.Unit+".service" {
				answer["service"] = s
				break
			}
		}
	}
	writeJSON(w, answer)
}

// validUnit accepts the names systemd units and Windows services have. None
// can be taken for an option or for more than one word of a command.
func validUnit(unit string) bool {
	if unit == "" || len(unit) > 256 || unit[0] == '-' {
		return false
	}
	for _, r := range unit {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(".-_@:", r):
		default:
			return false
		}
	}
	return true
}

// switchService runs `systemctl enable` or `disable`. Agents have no request of
// their own for them.
func (a *API) switchService(ctx context.Context, server, unit, action string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// validUnit let nothing through that a shell would read differently.
	result, err := a.app.ExecCommandContext(ctx, server, "systemctl "+action+" -- "+unit)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		message := cmp.Or(strings.TrimSpace(result.Stderr), strings.TrimSpace(result.Stdout), fmt.Sprintf("systemctl %s ended with exit code %d", action, result.ExitCode))
		return errors.New(eventText(message))
	}
	return a.app.Audit("service."+action, server+"/"+unit, "")
}

// ---- logs ----

// lineQueue collects log lines for a stream that sends them in batches. When
// the app reads more slowly than the lines come, the oldest go.
type lineQueue struct {
	mu      sync.Mutex
	lines   []string
	dropped int
	wake    chan struct{} // has room for one
	partial []byte
}

func (q *lineQueue) add(line string) {
	line, _ = cutText(line, maxLogLineBytes)
	q.mu.Lock()
	if len(q.lines) >= maxPendingLines {
		drop := maxPendingLines / 10
		q.lines = slices.Delete(q.lines, 0, drop)
		q.dropped += drop
	}
	q.lines = append(q.lines, strings.ToValidUTF8(line, "�"))
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Write takes text in any pieces and queues its complete lines.
func (q *lineQueue) Write(p []byte) (int, error) {
	q.partial = append(q.partial, p...)
	for {
		line, rest, found := strings.Cut(string(q.partial), "\n")
		if !found {
			return len(p), nil
		}
		if line != "-- No entries --" { // what journalctl says of an empty journal
			q.add(strings.TrimSuffix(line, "\r"))
		}
		q.partial = []byte(rest)
	}
}

func (q *lineQueue) take() ([]string, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	lines, dropped := q.lines, q.dropped
	q.lines, q.dropped = nil, 0
	return lines, dropped
}

func (a *API) handleLogStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unit, search, source := q.Get("unit"), q.Get("search"), q.Get("source")
	if !validUnit(unit) {
		badRequest(w, "unit must be the name of a service")
		return
	}
	lines, ok := queryInt(w, r, "lines", 200, 1, maxLogLines)
	if !ok {
		return
	}
	server, ok := a.findServer(w, q.Get("server"))
	if !ok {
		return
	}
	hasFile := slices.ContainsFunc(server.Services, func(s core.ServiceRecord) bool { return s.Name == unit && s.LogPath != "" })
	switch source {
	case "", "auto":
		if source = "journal"; hasFile {
			source = "file"
		}
	case "journal":
	case "file":
		if !hasFile {
			WriteError(w, http.StatusNotFound, "not-found", fmt.Sprintf("fleet knows no log file of %s on %s", unit, server.Name), "Add it with `fleet service add --log`.")
			return
		}
	default:
		badRequest(w, "source must be auto, file or journal")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), webui.MaxSSELifetime)
	defer cancel()
	queue := &lineQueue{wake: make(chan struct{}, 1)}
	ended := make(chan error, 1)
	go func() {
		if source == "file" {
			ended <- a.app.FollowServiceLogs(ctx, server.Name, unit, search, lines, 0, func(line proto.LogLine) error {
				queue.add(line.Text)
				return nil
			})
			return
		}
		if err := a.app.Audit("service.logs.follow", server.Name+"/"+unit, fmt.Sprintf("source=journal search=%q", search)); err != nil {
			ended <- err
			return
		}
		ended <- a.opts.Journal(ctx, a.app, server.Name, unit, search, lines, queue)
	}()

	send, ping := webui.AppSSE(w)
	if !send("source", "", map[string]string{"source": source, "server": server.Name, "unit": unit}) {
		return
	}
	flush := func() bool {
		batch, dropped := queue.take()
		if len(batch) == 0 {
			return true
		}
		return send("lines", "", map[string]any{"lines": batch, "dropped": dropped})
	}
	heartbeat := time.NewTicker(webui.SSEHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case err := <-ended:
			end := map[string]any{}
			if err != nil && ctx.Err() == nil {
				end["error"] = webui.AppError{Code: "failed", Message: a.web.RedactPaths([]core.ServerRecord{server})(err.Error())}
			}
			_ = flush() && send("end", "", end)
			return
		case <-heartbeat.C:
			if !ping() {
				return
			}
		case <-queue.wake:
			// Let a burst gather into one event.
			select {
			case <-r.Context().Done():
				return
			case <-time.After(logBatchInterval):
			}
			if !flush() {
				return
			}
		}
	}
}
