// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package runsapi has the endpoints of the app's API that are the same for
// both kinds of playbooks: docs/ansible-api.md and docs/playbooks-api.md.
package runsapi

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

	"github.com/cenvero/fleet/internal/runs"
)

const (
	maxBody     = 1 << 20
	maxListRuns = 200
	watchPeriod = time.Second
)

// Engine runs one kind of playbooks.
type Engine interface {
	Get(id string) (runs.Run, error)
	Detail(id string) (runs.Detail, error)
	List(limit int, before, playbook string) ([]runs.Run, bool, error)
	Follow(ctx context.Context, id string, after int, each func(runs.Event) error, idle func() error) error
	Cancel(id string) (runs.Run, error)
	Reject(id string) error
	Approve(ctx context.Context, id string, each func(runs.Event)) (*runs.ActiveRun, error)
	Changes() *runs.Changes
	Close()
}

// Handler answers one endpoint, or returns why it could not.
type Handler func(http.ResponseWriter, *http.Request) error

// Server serves the endpoints below a prefix.
type Server struct {
	// Notify is called with a topic whenever what it stands for has changed.
	Notify func(topic string)
	// Context ends when Close is called.
	Context context.Context

	engine                  Engine
	prefix                  string
	topicRuns, topicLibrary string
	explain                 func(error) *Error
	mux                     *http.ServeMux
	routes                  []Route
	cancel                  context.CancelFunc
	work                    sync.WaitGroup
}

// New returns a server with the endpoints both kinds have. Its topics are
// kind+".runs" and kind+".library". explain names the errors only one kind has;
// it returns nil for others.
func New(engine Engine, prefix, kind string, notify func(topic string), explain func(error) *Error) *Server {
	s := &Server{Notify: notify, engine: engine, prefix: prefix, topicRuns: kind + ".runs", topicLibrary: kind + ".library", explain: explain, mux: http.NewServeMux()}
	s.Context, s.cancel = context.WithCancel(context.Background())
	s.Handle("GET runs", s.runs)
	s.Handle("GET run", s.run)
	s.Handle("GET run/stream", s.stream)
	s.Handle("POST run/cancel", s.cancelRun)
	s.Handle("POST run/approve", s.approve)
	s.Handle("POST run/reject", s.reject)
	s.mux.HandleFunc(prefix, func(w http.ResponseWriter, _ *http.Request) {
		s.writeError(w, &Error{Status: http.StatusNotFound, Code: "not-found", Message: "there is no such endpoint"})
	})
	s.Go(s.watch)
	return s
}

// Handle adds an endpoint: a method and a path below the prefix.
func (s *Server) Handle(pattern string, handler Handler) {
	method, path, _ := strings.Cut(pattern, " ")
	s.routes = append(s.routes, Route{Method: method, Path: path})
	s.mux.HandleFunc(method+" "+s.prefix+path, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if err := handler(w, r); err != nil {
			s.writeError(w, err)
		}
	})
}

// Route is one endpoint; Path follows the prefix.
type Route struct{ Method, Path string }

// Routes lists the endpoints, for a server that registers each by itself.
// ServeHTTP answers all of them.
func (s *Server) Routes() []Route { return s.routes }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// Go runs work that Close waits for.
func (s *Server) Go(work func()) { s.work.Go(work) }

// Close stops the runs started here, and waits for them and for all work.
func (s *Server) Close() {
	s.cancel()
	s.engine.Close()
	s.work.Wait()
}

// watch notices what other fleet processes change: runs started, ended or
// decided about in a terminal, and folders registered there.
func (s *Server) watch() {
	changes := s.engine.Changes()
	ticker := time.NewTicker(watchPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-s.Context.Done():
			return
		case <-ticker.C:
		}
		runs, library := changes.Look()
		if runs {
			s.Notify(s.topicRuns)
		}
		if library {
			s.Notify(s.topicLibrary)
		}
	}
}

// --- errors ---

// Error is an error with the status and the code the app decides on.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Step (from 0) and Field say where in a playbook the problem is.
	Step  *int   `json:"step,omitempty"`
	Field string `json:"field,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// BadRequest is a request that is malformed, or names what is not there.
func BadRequest(format string, args ...any) error {
	return &Error{Status: http.StatusBadRequest, Code: "bad-request", Message: fmt.Sprintf(format, args...)}
}

func (s *Server) special(err error) *Error {
	if s.explain == nil {
		return nil
	}
	return s.explain(err)
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	var e *Error
	var confirm *runs.ConfirmError
	var denied *runs.DeniedError
	switch {
	case errors.As(err, &e):
	case s.special(err) != nil:
		e = s.special(err)
	case errors.As(err, &confirm):
		e = &Error{Status: http.StatusConflict, Code: "confirm-required", Message: confirm.Reason, Hint: `Send "confirm": true to run it anyway.`}
	case errors.As(err, &denied):
		e = &Error{Status: http.StatusForbidden, Code: "blocked", Message: denied.Reason}
	case errors.Is(err, runs.ErrNoRun):
		e = &Error{Status: http.StatusNotFound, Code: "not-found", Message: err.Error()}
	case errors.Is(err, runs.ErrClosed):
		e = &Error{Status: http.StatusServiceUnavailable, Code: "stopping", Message: err.Error()}
	case errors.Is(err, runs.ErrBusy):
		e = &Error{Status: http.StatusTooManyRequests, Code: "busy", Message: err.Error()}
	case errors.Is(err, runs.ErrNotStoppable), errors.Is(err, runs.ErrNotAsked):
		e = &Error{Status: http.StatusConflict, Code: "conflict", Message: err.Error()}
	default:
		e = &Error{Status: http.StatusInternalServerError, Code: "internal", Message: err.Error()}
	}
	WriteJSON(w, e.Status, map[string]any{"error": e})
}

// WriteJSON answers with body.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(body)
}

// ReadJSON decodes the body of a request.
func ReadJSON(r *http.Request, into any) error {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		if errors.Is(err, io.EOF) {
			return BadRequest("the request has no body")
		}
		return BadRequest("the request is not valid: %v", err)
	}
	return nil
}

// --- endpoints ---

func (s *Server) runs(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	limit := 50
	if text := query.Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			return BadRequest("limit must be a positive number")
		}
		limit = min(n, maxListRuns)
	}
	list, more, err := s.engine.List(limit, query.Get("before"), query.Get("playbook"))
	if err != nil {
		return err
	}
	WriteJSON(w, http.StatusOK, map[string]any{"runs": list, "more": more})
	return nil
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) error {
	detail, err := s.engine.Detail(r.URL.Query().Get("id"))
	if err != nil {
		return err
	}
	WriteJSON(w, http.StatusOK, detail)
	return nil
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	id := query.Get("id")
	if _, err := s.engine.Get(id); err != nil {
		return err
	}
	after := 0
	for _, text := range []string{query.Get("after"), r.Header.Get("Last-Event-ID")} {
		if text == "" {
			continue
		}
		n, err := strconv.Atoi(text)
		if err != nil || n < 0 {
			return BadRequest("after must be the number of an event")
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
	defer context.AfterFunc(s.Context, cancel)()
	_ = s.engine.Follow(ctx, id, after, func(event runs.Event) error {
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
	if err := ReadJSON(r, &body); err != nil {
		return "", err
	}
	return body.ID, nil
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	run, err := s.engine.Cancel(id)
	if err != nil {
		return err
	}
	s.Notify(s.topicRuns)
	WriteJSON(w, http.StatusAccepted, run)
	return nil
}

// Started answers with a run that has just begun, and notes its end.
func (s *Server) Started(w http.ResponseWriter, active *runs.ActiveRun) {
	s.Notify(s.topicRuns)
	s.Go(func() {
		active.Wait()
		s.Notify(s.topicRuns)
	})
	WriteJSON(w, http.StatusAccepted, active.Run())
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	active, err := s.engine.Approve(r.Context(), id, nil)
	if err != nil {
		return s.conflict(err)
	}
	s.Started(w, active)
	return nil
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request) error {
	id, err := readID(r)
	if err != nil {
		return err
	}
	if err := s.engine.Reject(id); err != nil {
		return s.conflict(err)
	}
	run, err := s.engine.Get(id)
	if err != nil {
		return err
	}
	s.Notify(s.topicRuns)
	WriteJSON(w, http.StatusOK, run)
	return nil
}

// conflict is for a decision that could not be carried out: the errors with a
// code of their own keep it.
func (s *Server) conflict(err error) error {
	for _, known := range []error{runs.ErrNoRun, runs.ErrBusy, runs.ErrClosed} {
		if errors.Is(err, known) {
			return err
		}
	}
	var denied *runs.DeniedError
	var known *Error
	if errors.As(err, &denied) || errors.As(err, &known) || os.IsPermission(err) || s.special(err) != nil {
		return err
	}
	return &Error{Status: http.StatusConflict, Code: "conflict", Message: err.Error()}
}

// ChangeLibrary does change to the folder a request names.
func (s *Server) ChangeLibrary(r *http.Request, change func(string) (string, error)) error {
	var body struct {
		Path string `json:"path"`
	}
	if err := ReadJSON(r, &body); err != nil {
		return err
	}
	if !filepath.IsAbs(body.Path) {
		return BadRequest("the folder must be an absolute path")
	}
	if _, err := change(body.Path); err != nil {
		return BadRequest("%v", err)
	}
	s.Notify(s.topicLibrary)
	return nil
}
