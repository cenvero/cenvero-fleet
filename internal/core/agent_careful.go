// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/version"
)

// CarefulUpdate is what came of an update of agents a few at a time.
type CarefulUpdate struct {
	Updated []string
	Current []string // they had this version already
	// Waiting have the new agent, which runs only once somebody starts it again.
	Waiting []string
	// Unreached did not answer, so nothing was done there.
	Unreached []string
	// Failed is the server at which it was stopped, with Err, and Left are those
	// that were left alone because of it.
	Failed []string
	Err    error
	Left   []string
}

// UpdateAgentsCarefully brings the agents of servers, or of all when none is
// named, to this Fleet's version, atOnce at a time. The next ones follow only
// when those before are back with the new version. progress is told how many are
// done, and which are next.
func (a *App) UpdateAgentsCarefully(ctx context.Context, names []string, atOnce int, progress func(done, total int, next []string)) (out CarefulUpdate, err error) {
	release, err := a.LockAgentRollout(ctx, false, nil)
	if err != nil {
		return out, err
	}
	defer release()
	targets, unreadable, err := a.updateTargets(names)
	if err != nil {
		return out, err
	}
	started, want := time.Now().UTC(), version.Canonical(version.Version)
	total := FleetSyncAgentResult{ControllerVersion: want}
	defer func() {
		total.AlreadyUpToDate = len(out.Current)
		a.recordAgentSync(AgentSyncOptions{Trigger: "manual"}, names, started, total, agentSyncRunInfo{target: want}, out.Err)
	}()
	queue := slices.DeleteFunc(targets, func(s ServerRecord) bool {
		// One that is newer is left alone as well.
		if have := version.Canonical(s.Observed.AgentVersion); have == "" || isNewerVersion(want, have) {
			return false
		}
		out.Current = append(out.Current, s.Name)
		return true
	})
	all := len(queue)
	for len(queue) > 0 && out.Err == nil && ctx.Err() == nil {
		batch := queue[:min(max(atOnce, 1), len(queue))]
		queue = queue[len(batch):]
		next := make([]string, len(batch))
		for i, s := range batch {
			next[i] = s.Name
		}
		progress(all-len(queue)-len(batch), all, next)
		result := a.syncAgentRecords(ctx, batch, nil, want, agentUpdateRun{}, nil)
		for i := range result.Agents {
			r := &result.Agents[i]
			record := batch[slices.IndexFunc(batch, func(s ServerRecord) bool { return s.Name == r.Server })]
			if r.Error == "" && r.Updated && r.RestartHandled {
				if err := a.waitForAgentVersion(ctx, r.Server, r.AgentVersion); err != nil && ctx.Err() == nil {
					a.markCanaryFailed(record, r, err)
				}
			}
			switch {
			case r.NotSent:
				out.Unreached = append(out.Unreached, r.Server)
			case r.Error != "":
				out.Failed, out.Err = append(out.Failed, r.Server), errors.New(strings.TrimPrefix(r.Error, "canary: "))
			case r.ActivationPending:
				out.Waiting = append(out.Waiting, r.Server)
			case r.AlreadySynced:
				out.Current = append(out.Current, r.Server)
			default:
				out.Updated = append(out.Updated, r.Server)
			}
			if r.Error == "" {
				total.Synced++
			} else {
				total.Failed++
			}
			total.Agents = append(total.Agents, *r)
		}
		out.Left = append(out.Left, result.NotStarted...)
	}
	for _, s := range queue {
		out.Left = append(out.Left, s.Name)
	}
	total.NotStarted = out.Left
	// These have no agent to try it with, so they stop nothing.
	for _, bad := range unreadable {
		out.Failed, out.Err = append(out.Failed, bad.Name), cmp.Or(out.Err, errors.New(bad.Error()))
		total.Failed++
		total.Agents = append(total.Agents, SyncAgentResult{Server: bad.Name, Error: bad.Error()})
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	progress(all-len(out.Left), all, nil)
	return out, nil
}
