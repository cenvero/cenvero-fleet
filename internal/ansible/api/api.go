// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package api serves Fleet's Ansible support to the app. The endpoints are
// described in docs/ansible-api.md; keep the two in step.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/ansible"
	"github.com/cenvero/fleet/internal/core"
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

const (
	maxBody     = 1 << 20
	maxListRuns = 200
	watchPeriod = time.Second
)

// API is the handler for everything under Prefix. Close it when the server
// stops: that stops the runs it started.
type API struct {
	app    *core.App
	engine *ansible.Engine
	mux    *http.ServeMux
	routes []Route
	notify func(topic string)

	mu      sync.Mutex
	install installState
	ctx     context.Context
	cancel  context.CancelFunc
	work    sync.WaitGroup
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
	a := &API{app: app, engine: engine, mux: http.NewServeMux(), notify: notify, install: installState{State: "idle", Log: []string{}}}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	handlers := map[string]func(http.ResponseWriter, *http.Request) error{
		"GET status":          a.status,
		"POST install":        a.startInstall,
		"GET library":         a.library,
		"POST library":        a.addFolder,
		"POST library/remove": a.removeFolder,
		"GET inventory":       a.inventory,
		"POST check":          a.check,
		"POST runs":           a.start,
		"GET runs":            a.runs,
		"GET run":             a.run,
		"GET run/stream":      a.stream,
		"POST run/cancel":     a.cancelRun,
		"POST run/approve":    a.approve,
		"POST run/reject":     a.reject,
	}
	for pattern, handler := range handlers {
		method, path, _ := strings.Cut(pattern, " ")
		a.routes = append(a.routes, Route{Method: method, Path: path})
		a.mux.HandleFunc(method+" "+Prefix+path, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			if err := handler(w, r); err != nil {
				writeError(w, err)
			}
		})
	}
	a.mux.HandleFunc(Prefix, func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, &apiError{status: http.StatusNotFound, Code: "not-found", Message: "there is no such endpoint"})
	})
	a.work.Add(1)
	go func() {
		defer a.work.Done()
		a.watch()
	}()
	return a, nil
}

// Route is one endpoint; Path follows Prefix.
type Route struct{ Method, Path string }

// Routes lists the endpoints, for a server that registers each by itself.
// ServeHTTP answers all of them.
func (a *API) Routes() []Route { return a.routes }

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

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.mux.ServeHTTP(w, r) }

// Close stops the runs and the installation started here, and waits for them.
func (a *API) Close() {
	a.cancel()
	a.engine.Close()
	a.work.Wait()
}

// watch notices what other fleet processes change: runs started, ended or
// decided about in a terminal, and folders registered there.
func (a *API) watch() {
	changes := a.engine.Changes()
	ticker := time.NewTicker(watchPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
		runs, library := changes.Look()
		if runs {
			a.notify(TopicRuns)
		}
		if library {
			a.notify(TopicLibrary)
		}
	}
}

// --- errors ---

type apiError struct {
	status  int
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *apiError) Error() string { return e.Message }

func badRequest(format string, args ...any) error {
	return &apiError{status: http.StatusBadRequest, Code: "bad-request", Message: fmt.Sprintf(format, args...)}
}

func writeError(w http.ResponseWriter, err error) {
	var e *apiError
	var confirm *ansible.ConfirmError
	var denied *ansible.DeniedError
	switch {
	case errors.As(err, &e):
	case errors.As(err, &confirm):
		e = &apiError{status: http.StatusConflict, Code: "confirm-required", Message: confirm.Reason, Hint: `Send "confirm": true to run it anyway.`}
	case errors.As(err, &denied):
		e = &apiError{status: http.StatusForbidden, Code: "blocked", Message: denied.Reason}
	case errors.Is(err, ansible.ErrNoRun):
		e = &apiError{status: http.StatusNotFound, Code: "not-found", Message: err.Error()}
	case errors.Is(err, ansible.ErrNotInstalled):
		e = &apiError{status: http.StatusConflict, Code: "not-installed", Message: "Ansible is not installed", Hint: "Fleet can install it for its own use."}
	case errors.Is(err, ansible.ErrUnsupported):
		e = &apiError{status: http.StatusNotImplemented, Code: "unsupported", Message: err.Error()}
	case errors.Is(err, ansible.ErrClosed):
		e = &apiError{status: http.StatusServiceUnavailable, Code: "stopping", Message: err.Error()}
	case errors.Is(err, ansible.ErrBusy):
		e = &apiError{status: http.StatusTooManyRequests, Code: "busy", Message: err.Error()}
	case errors.Is(err, ansible.ErrInstalling), errors.Is(err, ansible.ErrNotStoppable):
		e = &apiError{status: http.StatusConflict, Code: "conflict", Message: err.Error()}
	default:
		e = &apiError{status: http.StatusInternalServerError, Code: "internal", Message: err.Error()}
	}
	writeJSON(w, e.status, map[string]any{"error": e})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(body)
}

func readJSON(r *http.Request, into any) error {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		if errors.Is(err, io.EOF) {
			return badRequest("the request has no body")
		}
		return badRequest("the request is not valid: %v", err)
	}
	return nil
}

// --- endpoints ---

func (a *API) status(w http.ResponseWriter, r *http.Request) error {
	report := a.engine.Doctor(r.Context(), r.URL.Query().Get("fresh") == "1")
	a.mu.Lock()
	install := a.installLocked()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, struct {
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
	a.work.Add(1)
	go func() {
		defer a.work.Done()
		_, err := a.engine.Install(a.ctx, func(line string) {
			a.mu.Lock()
			a.install.Log = append(a.install.Log, line)
			a.mu.Unlock()
			a.notify(TopicStatus)
		})
		a.mu.Lock()
		a.install.State = "done"
		if err != nil {
			a.install.State, a.install.Error = "failed", err.Error()
		}
		a.mu.Unlock()
		a.notify(TopicStatus)
	}()
	writeJSON(w, http.StatusAccepted, a.installLocked())
	return nil
}

func (a *API) library(w http.ResponseWriter, _ *http.Request) error {
	folders, err := a.engine.Library()
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
	return nil
}

func (a *API) changeLibrary(w http.ResponseWriter, r *http.Request, change func(string) (string, error)) error {
	var body struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if !filepath.IsAbs(body.Path) {
		return badRequest("the folder must be an absolute path")
	}
	if _, err := change(body.Path); err != nil {
		return badRequest("%v", err)
	}
	a.notify(TopicLibrary)
	return a.library(w, r)
}

func (a *API) addFolder(w http.ResponseWriter, r *http.Request) error {
	return a.changeLibrary(w, r, a.engine.AddFolder)
}

func (a *API) removeFolder(w http.ResponseWriter, r *http.Request) error {
	return a.changeLibrary(w, r, a.engine.RemoveFolder)
}

func (a *API) inventory(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	req := ansible.Request{Group: query.Get("group"), All: query.Get("all") == "1"}
	if servers := query.Get("servers"); servers != "" {
		req.Servers = strings.Split(servers, ",")
	}
	inv, err := a.engine.Inventory(req)
	if err != nil {
		return badRequest("%v", err)
	}
	writeJSON(w, http.StatusOK, inv)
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
	if err := readJSON(r, &body); err != nil {
		return nil, body, err
	}
	if !filepath.IsAbs(body.Playbook) {
		return nil, body, badRequest("the playbook must be an absolute path")
	}
	if ok, err := a.engine.InLibrary(body.Playbook); err != nil {
		return nil, body, err
	} else if !ok {
		return nil, body, badRequest("%s is not in a folder of the playbook library", body.Playbook)
	}
	if len(body.Vars) > 0 {
		vars, err := json.Marshal(body.Vars)
		if err != nil {
			return nil, body, badRequest("vars: %v", err)
		}
		body.ExtraVars = append(body.ExtraVars, string(vars))
	}
	body.Request.BecomePassword, body.Request.VaultPassword = body.BecomePassword, body.VaultPassword
	plan, err := a.engine.Plan(body.Request)
	var denied *ansible.DeniedError
	if err != nil && !errors.As(err, &denied) {
		return nil, body, badRequest("%v", err)
	}
	return plan, body, err
}

func (a *API) check(w http.ResponseWriter, r *http.Request) error {
	plan, _, err := a.plan(r)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, struct {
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
			return badRequest("%v", err)
		}
		a.notify(TopicRuns)
		writeJSON(w, http.StatusAccepted, run)
		return nil
	}
	active, err := a.engine.Start(r.Context(), plan, nil)
	if err != nil {
		return err
	}
	a.started(w, active)
	return nil
}

func (a *API) started(w http.ResponseWriter, active *ansible.ActiveRun) {
	a.notify(TopicRuns)
	a.work.Add(1)
	go func() {
		defer a.work.Done()
		active.Wait()
		a.notify(TopicRuns)
	}()
	writeJSON(w, http.StatusAccepted, active.Run())
}

func (a *API) runs(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	limit := 50
	if text := query.Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			return badRequest("limit must be a positive number")
		}
		limit = min(n, maxListRuns)
	}
	runs, more, err := a.engine.List(limit, query.Get("before"), query.Get("playbook"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "more": more})
	return nil
}

func (a *API) run(w http.ResponseWriter, r *http.Request) error {
	detail, err := a.engine.Detail(r.URL.Query().Get("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, detail)
	return nil
}

func (a *API) stream(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	id := query.Get("id")
	if _, err := a.engine.Get(id); err != nil {
		return err
	}
	after := 0
	for _, text := range []string{query.Get("after"), r.Header.Get("Last-Event-ID")} {
		if text == "" {
			continue
		}
		n, err := strconv.Atoi(text)
		if err != nil || n < 0 {
			return badRequest("after must be the number of an event")
		}
		after = n
	}
	control := http.NewResponseController(w)
	_ = control.SetWriteDeadline(time.Time{}) // a run may take hours
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = control.Flush()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	_ = a.engine.Follow(ctx, id, after, func(event ansible.Event) error {
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.Seq, event.Type, data); err != nil {
			return err
		}
		return control.Flush()
	}, func() error {
		if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
			return err
		}
		return control.Flush()
	})
	return nil // the answer has begun; its end says the rest
}

func readID(r *http.Request) (string, error) {
	var body struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &body); err != nil {
		return "", err
	}
	return body.ID, nil
}

func (a *API) cancelRun(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	run, err := a.engine.Cancel(id)
	if err != nil {
		return err
	}
	a.notify(TopicRuns)
	writeJSON(w, http.StatusAccepted, run)
	return nil
}

func (a *API) approve(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	active, err := a.engine.Approve(r.Context(), id, nil)
	if err != nil {
		return conflict(err)
	}
	a.started(w, active)
	return nil
}

func (a *API) reject(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	if err := a.engine.Reject(id); err != nil {
		return conflict(err)
	}
	run, err := a.engine.Get(id)
	if err != nil {
		return err
	}
	a.notify(TopicRuns)
	writeJSON(w, http.StatusOK, run)
	return nil
}

// conflict is for a decision that could not be carried out: the errors with a
// code of their own keep it.
func conflict(err error) error {
	for _, known := range []error{ansible.ErrNoRun, ansible.ErrNotInstalled, ansible.ErrUnsupported, ansible.ErrBusy, ansible.ErrClosed} {
		if errors.Is(err, known) {
			return err
		}
	}
	var denied *ansible.DeniedError
	if errors.As(err, &denied) || os.IsPermission(err) {
		return err
	}
	return &apiError{status: http.StatusConflict, Code: "conflict", Message: err.Error()}
}
