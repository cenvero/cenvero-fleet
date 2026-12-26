// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"net/http"

	"github.com/cenvero/fleet/internal/webui"
)

// Stages is work of several steps that an extension does and the apps show like
// the update of fleet. One piece runs at a time.
type Stages struct{ hub *stageHub }

// Stage is the piece that runs.
type Stage struct{ s *staged }

// NewStages returns it for an extension, which has to call Wait when it closes.
// changed is called when a piece begins or ends.
func (r *Registrar) NewStages(changed func()) *Stages {
	return &Stages{newStageHub(r.api.ctx, changed)}
}

// Start begins do in the background and answers with its id, or with busy when
// one runs already. do returns nil when all went well, and otherwise what to
// tell the user, and the technical text.
func (p *Stages) Start(w http.ResponseWriter, about, busy string, do func(ctx context.Context, s Stage) (problem *webui.AppError, details string)) {
	id, err := p.hub.start(1, about, func(ctx context.Context, s *staged) stagesEnd {
		problem, details := do(ctx, Stage{s})
		return stagesEnd{OK: problem == nil, Error: problem, Details: details}
	})
	p.hub.answer(w, id, err, busy)
}

// Get and Stream answer requests for the state of a piece, with ?id=.
func (p *Stages) Get(w http.ResponseWriter, r *http.Request)    { p.hub.handleGet(w, r) }
func (p *Stages) Stream(w http.ResponseWriter, r *http.Request) { p.hub.handleStream(w, r) }

// Running counts what a restart of the daemon would interrupt.
func (p *Stages) Running() int { return p.hub.running() }

// Now lists what runs, under a title.
func (p *Stages) Now(title string) []NowItem {
	items := p.hub.active()
	for i := range items {
		items[i].Title, items[i].Detail = title, ""
	}
	return items
}

// Wait returns once nothing runs any more. The daemon is stopping.
func (p *Stages) Wait() { p.hub.wait() }

// Begin ends the step that was going on, with the words of ended or its own when
// that is "", and begins the next.
func (s Stage) Begin(ended, name, summary string) { s.s.begin(ended, name, summary) }

// Count says how much of the present step is done.
func (s Stage) Count(done, total int) {
	s.s.set(func(last *stageInfo) { last.Done, last.Total = &done, &total })
}

// Say changes the words of the present step.
func (s Stage) Say(summary string) { s.s.set(func(last *stageInfo) { last.Summary = summary }) }
