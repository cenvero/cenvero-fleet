// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package api serves Fleet's own playbooks to the apps. The endpoints are
// described in docs/playbooks-api.md; keep the two in step.
package api

import (
	"errors"
	"net/http"
	"path/filepath"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/playbook"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/runs/runsapi"
)

// Prefix is the path all endpoints are under. The server they are registered
// with has already decided that the caller may use them.
const Prefix = "/api/app/playbooks/"

// The topics of the app's event stream that belong to this API.
const (
	TopicRuns    = "playbooks.runs"
	TopicLibrary = "playbooks.library"
)

// API is the handler for everything under Prefix. Close it when the server
// stops: that stops the runs it started.
type API struct {
	*runsapi.Server
	app    *core.App
	engine *playbook.Engine
}

// New returns the API for a config dir's app. notify is called with a topic
// whenever what it stands for has changed; it must not block.
func New(app *core.App, notify func(topic string)) *API {
	engine := playbook.New(app, runs.SourceApp)
	engine.Notify = func() { notify(TopicRuns) }
	a := &API{app: app, engine: engine}
	a.Server = runsapi.New(engine, Prefix, "playbooks", notify, explain)
	a.Handle("GET library", a.library)
	a.Handle("POST library", a.addFolder)
	a.Handle("POST library/remove", a.removeFolder)
	a.Handle("GET catalog", a.catalog)
	a.Handle("GET starters", a.starters)
	a.Handle("GET secrets", a.secrets)
	a.Handle("GET playbook", a.open)
	a.Handle("POST playbook", a.save)
	a.Handle("POST playbook/new", a.create)
	a.Handle("POST playbook/remove", a.remove)
	a.Handle("POST playbook/file", a.addFile)
	a.Handle("POST check", a.check)
	a.Handle("POST runs", a.start)
	a.Handle("POST run/answer", a.answer)
	return a
}

// Busy counts the runs started here that are going on.
func (a *API) Busy() int { return a.engine.Active() }

// explain names the errors that only Fleet's own playbooks have.
func explain(err error) *runsapi.Error {
	var problem *playbook.Problem
	switch {
	case errors.As(err, &problem):
		e := &runsapi.Error{Status: http.StatusBadRequest, Code: "bad-playbook", Message: problem.Sentence(), Hint: problem.Hint, Field: problem.Field}
		if problem.Step >= 0 {
			e.Step = &problem.Step
		}
		return e
	case errors.Is(err, playbook.ErrChanged):
		return &runsapi.Error{Status: http.StatusConflict, Code: "changed", Message: err.Error(), Hint: "Read it again and decide which version to keep."}
	case errors.Is(err, playbook.ErrGone):
		return &runsapi.Error{Status: http.StatusNotFound, Code: "not-found", Message: err.Error()}
	case errors.Is(err, playbook.ErrNotInside), errors.Is(err, playbook.ErrNotOwn):
		return &runsapi.Error{Status: http.StatusBadRequest, Code: "bad-request", Message: err.Error()}
	}
	return nil
}

// plainly makes an error that has no code of its own one of the request.
func plainly(err error) error {
	var confirm *runs.ConfirmError
	var denied *runs.DeniedError
	if explain(err) != nil || errors.As(err, &confirm) || errors.As(err, &denied) || errors.Is(err, runs.ErrBusy) || errors.Is(err, runs.ErrClosed) {
		return err
	}
	return runsapi.BadRequest("%v", err)
}

func (a *API) library(w http.ResponseWriter, _ *http.Request) error {
	folders, err := a.engine.Library()
	if err != nil {
		return err
	}
	runsapi.WriteJSON(w, http.StatusOK, map[string]any{"folders": folders})
	return nil
}

func (a *API) addFolder(w http.ResponseWriter, r *http.Request) error {
	if err := a.ChangeLibrary(r, a.engine.AddFolder); err != nil {
		return err
	}
	return a.library(w, r)
}

func (a *API) removeFolder(w http.ResponseWriter, r *http.Request) error {
	if err := a.ChangeLibrary(r, a.engine.RemoveFolder); err != nil {
		return err
	}
	return a.library(w, r)
}

func (a *API) catalog(w http.ResponseWriter, _ *http.Request) error {
	steps, options := playbook.Catalog()
	runsapi.WriteJSON(w, http.StatusOK, map[string]any{"steps": steps, "options": options})
	return nil
}

func (a *API) starters(w http.ResponseWriter, _ *http.Request) error {
	runsapi.WriteJSON(w, http.StatusOK, map[string]any{"starters": playbook.Starters()})
	return nil
}

func (a *API) secrets(w http.ResponseWriter, _ *http.Request) error {
	names, err := a.engine.Secrets()
	if err != nil {
		return err
	}
	runsapi.WriteJSON(w, http.StatusOK, map[string]any{"secrets": names})
	return nil
}

// ---- the editor ----

func (a *API) open(w http.ResponseWriter, r *http.Request) error {
	view, err := a.engine.Open(r.URL.Query().Get("path"))
	if err != nil {
		return plainly(err)
	}
	runsapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

func (a *API) save(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Path     string             `json:"path"`
		Digest   string             `json:"digest"`
		Playbook *playbook.Document `json:"playbook"`
		Text     *string            `json:"text"`
	}
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return err
	}
	if (body.Playbook == nil) == (body.Text == nil) {
		return runsapi.BadRequest("give either the playbook or its text")
	}
	if body.Digest == "" {
		return runsapi.BadRequest("the digest of the file that was read is missing")
	}
	var data []byte
	if body.Text != nil {
		data = []byte(*body.Text)
	} else {
		var err error
		if data, err = playbook.Write(*body.Playbook); err != nil {
			return plainly(err)
		}
	}
	view, err := a.engine.Save(body.Path, body.Digest, data)
	if err != nil {
		return plainly(err)
	}
	a.Notify(TopicLibrary)
	runsapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

func (a *API) create(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Title string `json:"title"`
		From  string `json:"from"`
	}
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return err
	}
	file, err := a.engine.Create(body.Title, body.From)
	if err != nil {
		return plainly(err)
	}
	a.Notify(TopicLibrary)
	view, err := a.engine.Open(file)
	if err != nil {
		return err
	}
	runsapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

func (a *API) remove(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Path string `json:"path"`
	}
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return err
	}
	if err := a.engine.Delete(body.Path); err != nil {
		return plainly(err)
	}
	a.Notify(TopicLibrary)
	return a.library(w, r)
}

func (a *API) addFile(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Path   string `json:"path"`
		Source string `json:"source"`
	}
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return err
	}
	from, err := a.engine.AddFile(body.Path, body.Source)
	if err != nil {
		return plainly(err)
	}
	runsapi.WriteJSON(w, http.StatusOK, map[string]string{"from": from})
	return nil
}

// ---- runs ----

// runRequest is the body of `POST runs` and `POST check`.
type runRequest struct {
	Playbook string            `json:"playbook"`
	Servers  []string          `json:"servers"`
	Group    string            `json:"group"`
	All      bool              `json:"all"`
	Check    bool              `json:"check"`
	Inputs   map[string]string `json:"inputs"`
	OnFail   string            `json:"on_fail"`
	AtOnce   playbook.Text     `json:"at_once"`

	RequireApproval bool `json:"require_approval"`
	Confirm         bool `json:"confirm"`
}

func (a *API) plan(r *http.Request) (*playbook.Plan, runRequest, error) {
	var body runRequest
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return nil, body, err
	}
	if !filepath.IsAbs(body.Playbook) {
		return nil, body, runsapi.BadRequest("the playbook must be an absolute path")
	}
	if inside, err := a.engine.InLibrary(body.Playbook); err != nil {
		return nil, body, err
	} else if !inside {
		return nil, body, runsapi.BadRequest("%s is not in a folder of the playbook library", body.Playbook)
	}
	plan, err := a.engine.Plan(playbook.Request{Playbook: body.Playbook, Servers: body.Servers, Group: body.Group, All: body.All,
		Check: body.Check, Inputs: body.Inputs, OnFail: body.OnFail, AtOnce: string(body.AtOnce), Confirmed: true})
	if err != nil {
		return nil, body, plainly(err)
	}
	return plan, body, nil
}

func (a *API) check(w http.ResponseWriter, r *http.Request) error {
	plan, _, err := a.plan(r)
	if err != nil {
		return err
	}
	runsapi.WriteJSON(w, http.StatusOK, struct {
		Name            string   `json:"name"`
		Title           string   `json:"title"`
		Project         string   `json:"project"`
		Digest          string   `json:"digest"`
		Servers         []string `json:"servers"`
		ConfirmRequired bool     `json:"confirm_required"`
		ConfirmReason   string   `json:"confirm_reason,omitempty"`
		Warnings        []string `json:"warnings"`
	}{plan.Name, plan.Playbook.Title, plan.Project, plan.Digest, plan.Servers, plan.Confirm != "", plan.Confirm, plan.Warnings})
	return nil
}

func (a *API) start(w http.ResponseWriter, r *http.Request) error {
	plan, body, err := a.plan(r)
	if err != nil {
		return err
	}
	if plan.Confirm != "" && !body.Confirm {
		return &runs.ConfirmError{Reason: plan.Confirm}
	}
	if body.RequireApproval {
		run, err := a.engine.Stage(plan, core.ApprovalOrigin{Operator: a.app.Operator()})
		if err != nil {
			return plainly(err)
		}
		a.Notify(TopicRuns)
		runsapi.WriteJSON(w, http.StatusAccepted, run)
		return nil
	}
	active, err := a.engine.Start(r.Context(), plan, nil)
	if err != nil {
		return plainly(err)
	}
	a.Started(w, active)
	return nil
}

func (a *API) answer(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		ID  string `json:"id"`
		Yes *bool  `json:"yes"`
	}
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return err
	}
	if body.Yes == nil {
		return runsapi.BadRequest(`say "yes": true or "yes": false`)
	}
	run, err := a.engine.Answer(body.ID, *body.Yes)
	if err != nil {
		return err
	}
	a.Notify(TopicRuns)
	runsapi.WriteJSON(w, http.StatusOK, run)
	return nil
}
