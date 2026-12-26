// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
)

// States of a NowItem.
const (
	NowRunning = "running"
	NowWaiting = "waiting" // for a person
	NowOpen    = "open"
)

// NowItem is something that goes on or waits.
type NowItem struct {
	// ID is the one the feature itself uses.
	ID string `json:"id"`
	// Kind is task, playbook, job, transfer, sync, guard, tunnel, terminal,
	// approval, question, install or command.
	Kind    string   `json:"kind"`
	Title   string   `json:"title"`
	Server  string   `json:"server,omitempty"`
	Servers []string `json:"servers,omitempty"`
	State   string   `json:"state"`
	// Progress is from 0 to 1, when it is known.
	Progress *float64  `json:"progress,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Until    time.Time `json:"until,omitzero"` // when it ends by itself
	Detail   string    `json:"detail,omitempty"`
}

// on says on which servers it is.
func (n NowItem) on(servers ...string) NowItem {
	if len(servers) == 1 {
		n.Server = servers[0]
	} else {
		n.Servers = servers
	}
	return n
}

func share(done, total int64) *float64 {
	if total <= 0 {
		return nil
	}
	p := min(max(float64(done)/float64(total), 0), 1)
	return &p
}

func (a *API) handleNow(w http.ResponseWriter, _ *http.Request) {
	items := []NowItem{}
	for _, list := range append([]func() []NowItem{a.nowTasks, a.nowCommands, a.nowRuns, a.nowTransfers, a.nowTerminals, a.nowApprovals, a.nowInstalls}, a.nowSources...) {
		items = append(items, list()...)
	}
	// The job that installs updates is the task's.
	jobs := a.tasks.jobs()
	items = slices.DeleteFunc(items, func(n NowItem) bool { return n.Kind == "job" && jobs[n.ID] })
	slices.SortStableFunc(items, func(x, y NowItem) int {
		return cmp.Or(y.Started.Compare(x.Started), strings.Compare(x.Kind+x.ID, y.Kind+y.ID))
	})
	writeJSON(w, map[string]any{"items": items})
}

func (a *API) nowTasks() []NowItem {
	var out []NowItem
	for _, run := range a.tasks.list() {
		if run.State != taskRunning {
			continue
		}
		detail, ok := a.tasks.detail(run.ID)
		if !ok {
			continue
		}
		n := NowItem{ID: run.ID, Kind: "task", Title: run.Title, State: NowRunning, Started: run.StartedAt}
		var servers []string
		done := 0.0
		for _, r := range detail.Results {
			servers = append(servers, r.Server)
			switch {
			case r.State != taskPending && r.State != taskRunning:
				done++
			case r.Progress != nil:
				done += *r.Progress
			}
		}
		if len(servers) == 1 {
			n.Detail, n.Progress = detail.Results[0].Summary, detail.Results[0].Progress
		} else {
			done /= float64(len(servers))
			n.Progress = &done
		}
		out = append(out, n.on(servers...))
	}
	return out
}

// jobs are the background jobs the running tasks wait for.
func (h *taskHub) jobs() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]bool{}
	for _, run := range h.runs {
		for _, s := range run.results {
			if s.Job != 0 && !s.ended() {
				out[strconv.Itoa(s.Job)] = true
			}
		}
	}
	return out
}

func (a *API) nowCommands() []NowItem {
	var out []NowItem
	for _, run := range a.execs.list() {
		if run.State != execRunning {
			continue
		}
		detail, ok := a.execs.detail(run.ID)
		if !ok {
			continue
		}
		servers := slices.Clone(detail.Pending)
		for _, r := range detail.Results {
			servers = append(servers, r.Server)
		}
		slices.Sort(servers)
		n := NowItem{ID: run.ID, Kind: "command", Title: eventText(a.redactCommand(run.Command)), State: NowRunning, Started: run.StartedAt}
		if len(servers) > 1 {
			n.Progress = share(int64(len(detail.Results)), int64(len(servers)))
		}
		out = append(out, n.on(servers...))
	}
	return out
}

// newestRuns is how many runs are looked at for one that goes on.
const newestRuns = 40

// nowRuns lists the runs of playbooks, whichever fleet process works on them.
func (a *API) nowRuns() []NowItem {
	var out []NowItem
	for _, kind := range []string{"playbooks", "ansible"} {
		store := runs.Store{Dir: filepath.Join(a.app.ConfigDir, "data", kind, "runs")}
		ids, _ := store.IDs()
		for _, id := range ids[:min(len(ids), newestRuns)] {
			run, err := store.Get(id)
			if err != nil || !runs.Active(run.State) {
				continue // one that waits for an approval is among those
			}
			n := NowItem{ID: run.ID, Kind: "playbook", Title: cmp.Or(run.Title, run.Name), State: NowRunning, Started: run.CreatedAt, Detail: run.CurrentTask}
			if run.StartedAt != nil {
				n.Started = *run.StartedAt
			}
			if q := run.Question; run.State == runs.StateAsking && q != nil {
				n.Kind, n.State, n.Detail = "question", NowWaiting, q.Text
			}
			out = append(out, n.on(run.Servers...))
		}
	}
	return out
}

func (a *API) nowTransfers() []NowItem {
	var out []NowItem
	for _, t := range a.web.Moving() {
		n := NowItem{ID: t.ID, Kind: "transfer", Title: t.Label, State: NowRunning, Started: t.Started, Progress: share(t.Done, t.Total),
			Server: cmp.Or(t.Target, t.Source)}
		if t.Source != "" || t.Target != "" {
			n.Detail = cmp.Or(t.Source, "This computer") + " to " + cmp.Or(t.Target, "this computer")
		}
		out = append(out, n)
	}
	return out
}

func (a *API) nowTerminals() []NowItem {
	var out []NowItem
	for _, t := range a.web.Terminals() {
		out = append(out, NowItem{ID: t.ID, Kind: "terminal", Title: "Terminal", Server: t.Server, State: NowOpen, Started: t.Started})
	}
	return out
}

func (a *API) nowApprovals() []NowItem {
	list, err := core.NewApprovalStore(a.app.ConfigDir).List()
	if err != nil {
		return nil
	}
	var out []NowItem
	for _, approval := range list {
		if approval.Status != core.ApprovalPending || approval.Expired(time.Now()) {
			continue
		}
		n := NowItem{ID: approval.ID, Kind: "approval", Title: eventText(a.redactCommand(approval.Command)), State: NowWaiting, Started: approval.Requested, Until: approval.Expires}
		if run := approval.PlaybookRun(); run != nil {
			servers := make([]string, 0, len(run.Targets))
			for server := range run.Targets {
				servers = append(servers, server)
			}
			slices.Sort(servers)
			n.Title = cmp.Or(run.Title, n.Title)
			n = n.on(servers...)
		} else if n.Server = approval.Server; true {
			if task, ok := approvalTask(approval); ok {
				n.Title = task.Title
			}
		}
		out = append(out, n)
	}
	return out
}

func (a *API) nowInstalls() []NowItem {
	var out []NowItem
	for _, s := range a.adding.active() {
		s.Title, s.Server = "Adding "+s.Detail, s.Detail
		s.Detail = ""
		out = append(out, s)
	}
	for _, s := range a.updating.active() {
		s.Title, s.Detail = "Updating Fleet", ""
		out = append(out, s)
	}
	return out
}

// active lists the pieces of work that go on. Detail is what each works on.
func (h *stageHub) active() []NowItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []NowItem
	for _, s := range h.items {
		if s.end != nil {
			continue
		}
		n := NowItem{ID: s.id, Kind: "install", State: NowRunning, Started: s.started, Detail: s.about}
		if i := len(s.stages) - 1; i >= 0 && s.stages[i].State == taskRunning {
			if last := s.stages[i]; last.Done != nil && last.Total != nil {
				n.Progress = share(int64(*last.Done), int64(*last.Total))
			}
		}
		out = append(out, n)
	}
	return out
}
