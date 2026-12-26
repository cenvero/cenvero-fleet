// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package api serves Fleet's Ansible support to the app. The endpoints are
// described in docs/ansible-api.md; keep the two in step.
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cenvero/fleet/internal/ansible"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs/runsapi"
)

// Prefix is the path all endpoints are under. The server that Handler is
// registered with has already decided that the caller may use them.
const Prefix = "/api/app/ansible/"

// The topics of the app's event stream that belong to this API.
const (
	TopicRuns    = "ansible.runs"
	TopicLibrary = "ansible.library"
	TopicStatus  = "ansible.status"
)

// Topics lists all of them.
var Topics = []string{TopicRuns, TopicLibrary, TopicStatus}

// API is the handler for everything under Prefix. Close it when the server
// stops: that stops the runs and the installation it started.
type API struct {
	*runsapi.Server
	app    *core.App
	engine *ansible.Engine

	mu      sync.Mutex
	install installState
}

type installState struct {
	State string   `json:"state"`
	Log   []string `json:"log"`
	Error string   `json:"error,omitempty"`
}

// New returns the API for a config dir's app. notify is called with a topic
// whenever what it stands for has changed; it must not block.
func New(app *core.App, notify func(topic string)) (*API, error) {
	engine, err := ansible.New(app, ansible.SourceApp)
	if err != nil {
		return nil, err
	}
	a := &API{app: app, engine: engine, install: installState{State: "idle", Log: []string{}}}
	a.Server = runsapi.New(engine, Prefix, "ansible", notify, explain)
	a.Handle("GET status", a.status)
	a.Handle("POST install", a.startInstall)
	a.Handle("GET library", a.library)
	a.Handle("POST library", a.addFolder)
	a.Handle("POST library/remove", a.removeFolder)
	a.Handle("GET inventory", a.inventory)
	a.Handle("POST check", a.check)
	a.Handle("POST runs", a.start)
	return a, nil
}

// explain names the errors that only Ansible has.
func explain(err error) *runsapi.Error {
	switch {
	case errors.Is(err, ansible.ErrNotInstalled):
		return &runsapi.Error{Status: http.StatusConflict, Code: "not-installed", Message: "Ansible is not installed", Hint: "Fleet can install it for its own use."}
	case errors.Is(err, ansible.ErrUnsupported):
		return &runsapi.Error{Status: http.StatusNotImplemented, Code: "unsupported", Message: err.Error()}
	case errors.Is(err, ansible.ErrInstalling):
		return &runsapi.Error{Status: http.StatusConflict, Code: "conflict", Message: err.Error()}
	}
	return nil
}

// Busy counts the runs started here that are going on, and an installation.
func (a *API) Busy() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.engine.Active()
	if a.install.State == "running" {
		n++
	}
	return n
}

// --- endpoints ---

func (a *API) status(w http.ResponseWriter, r *http.Request) error {
	report := a.engine.Doctor(r.Context(), r.URL.Query().Get("fresh") == "1")
	a.mu.Lock()
	install := a.installLocked()
	a.mu.Unlock()
	runsapi.WriteJSON(w, http.StatusOK, struct {
		ansible.Report
		Install installState `json:"install"`
	}{report, install})
	return nil
}

func (a *API) installLocked() installState {
	copied := a.install
	copied.Log = append([]string{}, a.install.Log...)
	return copied
}

func (a *API) startInstall(w http.ResponseWriter, _ *http.Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.install.State == "running" {
		return ansible.ErrInstalling
	}
	a.install = installState{State: "running", Log: []string{}}
	a.Go(func() {
		_, err := a.engine.Install(a.Context, func(line string) {
			a.mu.Lock()
			a.install.Log = append(a.install.Log, line)
			a.mu.Unlock()
			a.Notify(TopicStatus)
		})
		a.mu.Lock()
		a.install.State = "done"
		if err != nil {
			a.install.State, a.install.Error = "failed", err.Error()
		}
		a.mu.Unlock()
		a.Notify(TopicStatus)
	})
	runsapi.WriteJSON(w, http.StatusAccepted, a.installLocked())
	return nil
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

func (a *API) inventory(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	req := ansible.Request{Group: query.Get("group"), All: query.Get("all") == "1"}
	if servers := query.Get("servers"); servers != "" {
		req.Servers = strings.Split(servers, ",")
	}
	inv, err := a.engine.Inventory(req)
	if err != nil {
		return runsapi.BadRequest("%v", err)
	}
	runsapi.WriteJSON(w, http.StatusOK, inv)
	return nil
}

// runRequest is the body of `POST runs` and `POST check`.
type runRequest struct {
	ansible.Request
	Vars            map[string]any `json:"vars"`
	BecomePassword  string         `json:"become_password"`
	VaultPassword   string         `json:"vault_password"`
	RequireApproval bool           `json:"require_approval"`
	Confirm         bool           `json:"confirm"`
}

func (a *API) plan(r *http.Request) (*ansible.Plan, runRequest, error) {
	var body runRequest
	if err := runsapi.ReadJSON(r, &body); err != nil {
		return nil, body, err
	}
	if !filepath.IsAbs(body.Playbook) {
		return nil, body, runsapi.BadRequest("the playbook must be an absolute path")
	}
	if ok, err := a.engine.InLibrary(body.Playbook); err != nil {
		return nil, body, err
	} else if !ok {
		return nil, body, runsapi.BadRequest("%s is not in a folder of the playbook library", body.Playbook)
	}
	if len(body.Vars) > 0 {
		vars, err := json.Marshal(body.Vars)
		if err != nil {
			return nil, body, runsapi.BadRequest("vars: %v", err)
		}
		body.ExtraVars = append(body.ExtraVars, string(vars))
	}
	body.Request.BecomePassword, body.Request.VaultPassword = body.BecomePassword, body.VaultPassword
	plan, err := a.engine.Plan(body.Request)
	var denied *ansible.DeniedError
	if err != nil && !errors.As(err, &denied) {
		return nil, body, runsapi.BadRequest("%v", err)
	}
	return plan, body, err
}

func (a *API) check(w http.ResponseWriter, r *http.Request) error {
	plan, _, err := a.plan(r)
	if err != nil {
		return err
	}
	runsapi.WriteJSON(w, http.StatusOK, struct {
		Name            string   `json:"name"`
		Project         string   `json:"project"`
		Digest          string   `json:"digest,omitempty"`
		Config          string   `json:"config,omitempty"`
		Servers         []string `json:"servers"`
		ConfirmRequired bool     `json:"confirm_required"`
		ConfirmReason   string   `json:"confirm_reason,omitempty"`
		Warnings        []string `json:"warnings"`
	}{plan.Name, plan.Project, plan.Digest, plan.Config, plan.Servers, plan.Confirm != "", plan.Confirm, plan.Warnings})
	return nil
}

func (a *API) start(w http.ResponseWriter, r *http.Request) error {
	plan, body, err := a.plan(r)
	if err != nil {
		return err
	}
	if plan.Confirm != "" && !body.Confirm {
		return &ansible.ConfirmError{Reason: plan.Confirm}
	}
	if body.RequireApproval {
		run, err := a.engine.Stage(plan, core.ApprovalOrigin{Operator: a.app.Operator()})
		if err != nil {
			return runsapi.BadRequest("%v", err)
		}
		a.Notify(TopicRuns)
		runsapi.WriteJSON(w, http.StatusAccepted, run)
		return nil
	}
	active, err := a.engine.Start(r.Context(), plan, nil)
	if err != nil {
		return err
	}
	a.Started(w, active)
	return nil
}
