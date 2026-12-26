// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

const agentsBusy = "agents are being updated already"

// agentInfo is the agent of a server.
type agentInfo struct {
	Server  string `json:"server"`
	Version string `json:"version,omitempty"`
	// State is current, old, newer, waiting (the new one is there, but somebody has
	// to start it again) or unknown.
	State   string    `json:"state"`
	Offline bool      `json:"offline,omitempty"`
	Seen    time.Time `json:"seen,omitzero"`
}

func agentOf(server core.ServerRecord, waiting map[string]string) agentInfo {
	info := agentInfo{Server: server.Name, State: "current", Offline: webui.ServerStatus(server) == "offline", Seen: server.Observed.LastSeen.UTC()}
	if server.Observed.LastSeen.IsZero() {
		info.Seen = time.Time{}
	}
	have, known := version.NormalizeSemVer(server.Observed.AgentVersion)
	want, release := version.NormalizeSemVer(version.Version)
	if info.Version = have; !known {
		info.Version = server.Observed.AgentVersion
	}
	switch _, delivered := waiting[server.Name]; {
	case delivered:
		info.State = "waiting"
	case !known || !release:
		info.State = "unknown"
	case core.OlderVersion(have, want):
		info.State = "old"
	case core.OlderVersion(want, have):
		info.State = "newer"
	}
	return info
}

func agentsFeature() appapi.Extension {
	var work *appapi.Stages
	return appapi.Extension{
		Feature: "agents",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			work = r.NewStages(func() { r.Notify("agents", "now") })
			// Records are written with every reading, so only those that come and go
			// count; a new version comes with the state of the rounds.
			r.WatchNames("agents", core.ServersPath(app.ConfigDir))
			r.Watch("agents", core.AgentSyncStatePath(app.ConfigDir), core.ConfigPath(app.ConfigDir))
			r.ShowNow(func() []appapi.NowItem { return work.Now("Updating agents") })
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				servers, err := app.ListServers()
				if err != nil {
					r.Failed(w, err)
					return
				}
				waiting := core.ReadAgentSyncState(app.ConfigDir).Pending
				out := make([]agentInfo, len(servers))
				for i, server := range servers {
					out[i] = agentOf(server, waiting)
				}
				appapi.WriteJSON(w, map[string]any{"version": version.Canonical(version.Version), "agents": out})
			})
			r.Handle(http.MethodGet, "/auto", func(w http.ResponseWriter, _ *http.Request) { agentsAuto(r, w) })
			r.Handle(http.MethodPost, "/auto", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Enabled *bool `json:"enabled"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if body.Enabled == nil {
					badRequest(w, "enabled must be true or false")
					return
				}
				if err := core.SetAgentAutoSync(app.ConfigDir, *body.Enabled); err != nil {
					r.Failed(w, err)
					return
				}
				_ = app.Audit("config.set", "agent-auto-sync", map[bool]string{true: `value="on"`, false: `value="off"`}[*body.Enabled])
				r.Notify("agents", "config")
				agentsAuto(r, w)
			})
			r.Handle(http.MethodGet, "/update", work.Get)
			r.Handle(http.MethodGet, "/stream", work.Stream)
			r.Handle(http.MethodPost, "/update", func(w http.ResponseWriter, req *http.Request) { updateAgents(r, work, w, req) })
			return nil
		},
		Busy: func() int { return work.Running() },
		Close: func() {
			if work != nil {
				work.Wait()
			}
		},
	}
}

// agentsAuto says how agents are kept up to date by themselves.
func agentsAuto(r *appapi.Registrar, w http.ResponseWriter) {
	cfg, err := core.LoadConfigShared(core.ConfigPath(r.App().ConfigDir))
	if err != nil {
		r.Failed(w, err)
		return
	}
	status := core.ReadAgentAutoSyncStatus(r.App().ConfigDir, cfg)
	type last struct {
		At       time.Time `json:"at"`
		Updated  int       `json:"updated"`
		Current  int       `json:"current"`
		Failed   int       `json:"failed"`
		Left     int       `json:"left"` // left alone
		FailedOn []string  `json:"failed_on"`
		Error    string    `json:"error,omitempty"`
	}
	out := struct {
		Enabled bool `json:"enabled"`
		// Updates: a round updates agents. Otherwise it only looks, and Why says why.
		Updates bool      `json:"updates"`
		Why     string    `json:"why,omitempty"`
		Running bool      `json:"running"`
		Next    time.Time `json:"next,omitzero"`
		Last    *last     `json:"last,omitempty"`
	}{Enabled: status.Enabled, Updates: status.Enabled && status.AutoUpdates && status.Supported, Running: status.Running}
	switch {
	case !status.Supported:
		out.Why = "This is a development build"
	case !status.Enabled:
	case !status.AutoUpdates:
		out.Why = "Fleet is set to only tell about new versions"
	}
	if status.Enabled && status.Supported {
		out.Next = status.NextDueAt
	}
	if s := status.State; !s.LastFinishedAt.IsZero() {
		out.Last = &last{At: s.LastFinishedAt, Updated: s.LastSynced, Current: s.LastUpToDate, Failed: s.LastFailed, Left: s.LastSkipped, FailedOn: orEmpty(s.LastFailedNames), Error: r.Redact(s.LastError)}
	}
	appapi.WriteJSON(w, out)
}

// updateAgents brings agents to this version, one after the other unless somebody
// wants more at once.
func updateAgents(r *appapi.Registrar, work *appapi.Stages, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Servers   []string `json:"servers"`
		All       bool     `json:"all"`
		AtOnce    int      `json:"at_once"`
		Confirmed bool     `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	if body.AtOnce < 0 || body.AtOnce > 8 {
		badRequest(w, "at_once must be from 1 to 8")
		return
	}
	if _, release := version.NormalizeSemVer(version.Version); !release {
		unsupported(w, "this is a development build, for which there are no agents to download")
		return
	}
	servers := body.Servers
	if body.All == (len(servers) > 0) {
		badRequest(w, "give either servers or all")
		return
	}
	if body.All {
		var err error
		if servers, err = serverNames(r); err != nil {
			r.Failed(w, err)
			return
		}
	} else {
		found := false
		if servers, found = r.Targets(w, servers, ""); !found {
			return
		}
		body.Servers = servers // each once
	}
	if len(servers) == 0 {
		badRequest(w, "there are no servers yet")
		return
	}
	if !body.Confirmed {
		appapi.WriteQuestion(w, "Every agent starts again with the new version. What runs on the servers is not touched",
			[]webui.Condition{{Label: "Servers", Value: strings.Join(servers, ", ")}, {Label: "New version", Value: version.Canonical(version.Version)}})
		return
	}
	work.Start(w, "agents", agentsBusy, func(ctx context.Context, s appapi.Stage) (*webui.AppError, string) {
		s.Begin("", "agents", "Looking which agents are old")
		result, err := r.App().UpdateAgentsCarefully(ctx, body.Servers, body.AtOnce, func(done, total int, next []string) {
			if len(next) > 0 {
				s.Say("Updating " + strings.Join(next, ", "))
			}
			s.Count(done, total)
		})
		return agentsEnd(r, s, result, err)
	})
}

// agentsEnd is what the user is told in the end; nil when all is well.
func agentsEnd(r *appapi.Registrar, s appapi.Stage, u core.CarefulUpdate, err error) (*webui.AppError, string) {
	var details []string
	for _, part := range []struct {
		title   string
		servers []string
	}{{"Updated", u.Updated}, {"Up to date already", u.Current}, {"Have to be started again by hand", u.Waiting}, {"Did not answer", u.Unreached}, {"Failed", u.Failed}, {"Left alone", u.Left}} {
		if len(part.servers) > 0 {
			details = append(details, part.title+": "+strings.Join(slices.Sorted(slices.Values(part.servers)), ", "))
		}
	}
	if u.Err != nil {
		details = append(details, r.Redact(u.Err.Error()))
	}
	text := tasks.Details(strings.Join(details, "\n"))
	switch {
	case errors.Is(err, core.ErrAgentSyncBusy):
		return &webui.AppError{Code: "conflict", Message: "Another fleet process is updating agents right now", Hint: "Try again when it has ended."}, ""
	case err != nil:
		return &webui.AppError{Code: "failed", Message: "The agents could not be updated"}, tasks.Details(r.Redact(err.Error()))
	case len(u.Failed) > 0:
		message := "The agent of " + u.Failed[0] + " could not be updated"
		if len(u.Left) > 0 {
			message += ", so " + count(len(u.Left), "other server") + " were left alone"
			if len(u.Left) == 1 {
				message = "The agent of " + u.Failed[0] + " could not be updated, so 1 other server was left alone"
			}
		}
		return &webui.AppError{Code: "partial", Message: message, Hint: "Look at that server first."}, text
	case len(u.Unreached) > 0:
		return &webui.AppError{Code: "partial", Message: count(len(u.Unreached), "server") + " did not answer and kept the old agent", Hint: "Fleet can try again when they are back."}, text
	case len(u.Waiting) > 0:
		return &webui.AppError{Code: "partial", Message: count(len(u.Waiting), "agent") + " must be started again by hand", Hint: "Restart the server, or the agent on it."}, text
	case len(u.Updated) == 0:
		s.Say("All agents are up to date already")
	default:
		s.Say(count(len(u.Updated), "agent") + " updated")
	}
	return nil, text
}
