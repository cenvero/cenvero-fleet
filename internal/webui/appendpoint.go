// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
)

// The app endpoint. The Mac and Windows apps use the handlers of this package
// through the fleet daemon, over a Unix domain socket that admits only the
// daemon's own user (internal/appsock). There is no session token, ticket or
// Host check there, because the socket already is the authentication.
//
// Whether a request may skip those checks depends on one thing only: the
// connection it came in on. AppConnContext marks the connections that
// appsock's listener accepted, by their type, when net/http takes them over.
// Nothing in a request can set the mark, and the TCP web console's server
// (Server.Serve) does not install AppConnContext at all.

// Topics of change notifications (see Server.OnChange).
const (
	TopicRuns      = "runs"
	TopicTransfers = "transfers"
	TopicTerminals = "terminals"
)

type appConnKey struct{}

// AppConnContext is the http.Server.ConnContext of the app endpoint.
func AppConnContext(ctx context.Context, c net.Conn) context.Context {
	if conn, ok := c.(*appsock.Conn); ok {
		return context.WithValue(ctx, appConnKey{}, conn)
	}
	return ctx
}

// fromAppSocket reports whether r came in over the app endpoint's socket.
func fromAppSocket(r *http.Request) bool {
	_, ok := r.Context().Value(appConnKey{}).(*appsock.Conn)
	return ok
}

// ForApp prepares the server to stand behind the app endpoint: what the app
// starts lives as long as ctx, onChange is called with the topic of whatever
// changed (it must not block), and the audit log names the app.
func (s *Server) ForApp(ctx context.Context, onChange func(topic string)) {
	s.baseCtx, s.onChange, s.forApp = ctx, onChange, true
	if s.app != nil {
		s.operator = s.app.Operator()
	}
}

func (s *Server) changed(topic string) {
	if s.onChange != nil {
		s.onChange(topic)
	}
}

// AppHandler serves the API to the app: the shared endpoints and those that
// mount adds. It refuses every request that did not come in over the socket,
// and every one a browser sent. All errors have the form {"error":{"code",
// "message","hint"}}.
func (s *Server) AppHandler(mount func(mux *http.ServeMux)) http.Handler {
	mux := http.NewServeMux()
	s.apiRoutes(mux)
	if mount != nil {
		mount(mux)
	}
	api := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ew := &appErrorWriter{ResponseWriter: w}
		mux.ServeHTTP(ew, r)
		ew.finish()
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		switch {
		case !fromAppSocket(r):
			WriteAppError(w, http.StatusForbidden, AppError{Code: "forbidden", Message: "this endpoint is served on the app's socket only"})
			return
		case len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Sec-Fetch-Site")) > 0:
			WriteAppError(w, http.StatusForbidden, AppError{Code: "forbidden", Message: "requests from a browser are not accepted here"})
			return
		}
		api.ServeHTTP(w, r)
	})
}

// AppError is the body of an error answer to the app.
type AppError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Step (from 0) and Field say where in a playbook a mistake is.
	Step  *int   `json:"step,omitempty"`
	Field string `json:"field,omitempty"`
	// Conditions say what the user is asked to agree to.
	Conditions []Condition `json:"conditions,omitempty"`
}

// Condition is something to know before a decision, in words. Code says that
// Value is text for a computer.
type Condition struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Code  bool   `json:"code,omitempty"`
}

// WriteAppError answers with an error.
func WriteAppError(w http.ResponseWriter, status int, e AppError) {
	writeJSONStatus(w, status, map[string]AppError{"error": e})
}

// appErrorCodes names an error whose handler gave only a status.
var appErrorCodes = map[int]string{
	http.StatusBadRequest:            "bad-request",
	http.StatusUnauthorized:          "forbidden",
	http.StatusForbidden:             "forbidden",
	http.StatusNotFound:              "not-found",
	http.StatusMethodNotAllowed:      "method-not-allowed",
	http.StatusConflict:              "conflict",
	http.StatusRequestEntityTooLarge: "too-large",
	http.StatusUnsupportedMediaType:  "unsupported",
	http.StatusTooManyRequests:       "busy",
	http.StatusNotImplemented:        "unsupported",
	http.StatusBadGateway:            "failed",
}

// maxAppErrorBytes is how much of a handler's error text is kept.
const maxAppErrorBytes = 64 << 10

// appErrorWriter gives every error answer the one form the app expects. The
// shared handlers answer the browser with plain text or {"error":"text"}.
type appErrorWriter struct {
	http.ResponseWriter
	status int // of an error being held back; 0 = none
	sent   bool
	body   bytes.Buffer
}

func (w *appErrorWriter) WriteHeader(status int) {
	if w.sent || w.status != 0 {
		return
	}
	if status >= 400 {
		w.status = status
		return
	}
	if status >= 200 {
		w.sent = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *appErrorWriter) Write(p []byte) (int, error) {
	if w.status != 0 {
		if room := maxAppErrorBytes - w.body.Len(); room > 0 {
			w.body.Write(p[:min(room, len(p))])
		}
		return len(p), nil
	}
	w.sent = true
	return w.ResponseWriter.Write(p)
}

// Flush passes a stream's flushes on.
func (w *appErrorWriter) Flush() {
	if w.status == 0 {
		w.sent = true
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection's deadlines.
func (w *appErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finish sends the error that was held back, if there was one.
func (w *appErrorWriter) finish() {
	if w.status == 0 {
		return
	}
	var body struct {
		Error json.RawMessage `json:"error"`
		Code  string          `json:"code"`
	}
	e := AppError{}
	if json.Unmarshal(w.body.Bytes(), &body) == nil && len(body.Error) > 0 {
		if json.Unmarshal(body.Error, &e) != nil {
			e = AppError{Code: body.Code}
			_ = json.Unmarshal(body.Error, &e.Message)
		}
	} else {
		e.Message = strings.ToValidUTF8(strings.TrimSpace(w.body.String()), "�")
	}
	if e.Code == "" {
		if e.Code = appErrorCodes[w.status]; e.Code == "" {
			e.Code = "internal"
		}
	}
	if e.Message == "" {
		e.Message = http.StatusText(w.status)
	}
	if w.status == http.StatusForbidden {
		e.Message = strings.ReplaceAll(e.Message, "the web UI", "the app") // see protect.go
	}
	h := w.Header()
	h.Del("Content-Length")
	h.Del("Content-Disposition")
	WriteAppError(w.ResponseWriter, w.status, e)
}

// AppBusy counts what stopping this process would interrupt.
type AppBusy struct {
	Transfers int `json:"transfers"`
	Runs      int `json:"runs"`
	Terminals int `json:"terminals"`
}

// Busy counts the transfers, commands and terminals in progress.
func (s *Server) Busy() AppBusy {
	var b AppBusy
	s.hub.mu.Lock()
	for _, t := range s.hub.items {
		if !t.done {
			b.Transfers++
		}
	}
	s.hub.mu.Unlock()
	if s.console != nil {
		s.console.runs.mu.Lock()
		b.Runs = s.console.runs.running()
		s.console.runs.mu.Unlock()
	}
	if h := s.terminal; h != nil {
		h.mu.Lock()
		b.Terminals = h.reserved
		for _, t := range h.sessions {
			if t.state == "running" {
				b.Terminals++
			}
		}
		h.mu.Unlock()
	}
	return b
}

// AppTransfer is a transfer that goes on, and AppTerminal a terminal that is open.
type AppTransfer struct {
	ID, Kind, Label string
	// Source and Target are servers; "" is this machine.
	Source, Target string
	Done, Total    int64
	Started        time.Time
}

type AppTerminal struct {
	ID, Server string
	Started    time.Time
}

// Moving lists the transfers in progress.
func (s *Server) Moving() []AppTransfer {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	var out []AppTransfer
	for id, t := range s.hub.items {
		if !t.done {
			out = append(out, AppTransfer{ID: id, Kind: t.meta.Kind, Label: t.meta.Label, Source: t.meta.SrcServer, Target: t.meta.DstServer,
				Done: t.upd.BytesDone, Total: t.upd.TotalBytes, Started: t.started})
		}
	}
	return out
}

// Terminals lists the terminals that are open.
func (s *Server) Terminals() []AppTerminal {
	if s.terminal == nil {
		return nil
	}
	s.terminal.mu.Lock()
	defer s.terminal.mu.Unlock()
	var out []AppTerminal
	for _, t := range s.terminal.sessions {
		if t.state == "running" {
			out = append(out, AppTerminal{ID: t.id, Server: t.server, Started: t.started})
		}
	}
	return out
}

// TerminalSupported reports whether this machine can host terminals.
func TerminalSupported() bool { return termSupported }

// StopApp ends the commands and terminals the app started and its transfers,
// all at once, and waits up to grace for them.
func (s *Server) StopApp(grace time.Duration) {
	var wg sync.WaitGroup
	if s.console != nil {
		wg.Go(func() { s.console.runs.cancelAll(grace) })
	}
	if s.terminal != nil {
		wg.Go(func() { s.terminal.closeAll(grace) })
	}
	wg.Go(func() { s.bg.stop(grace) })
	wg.Wait()
}

// ErrRunActive refuses to start a command that is running already.
var ErrRunActive = errors.New("this is running already")

// StartRun starts a command of the catalog, as POST /api/runs does, and
// returns the run as that would. It refuses a second run of the same command.
func (s *Server) StartRun(path, args []string) (run any, err error) {
	if s.console == nil {
		return nil, errors.New(errConsoleOff)
	}
	key := strings.Join(path, " ")
	spec, ok := s.console.byPath[key]
	if !ok || spec.Unavailable != "" {
		return nil, errors.New("fleet " + key + " cannot run from here")
	}
	hub := s.console.runs
	hub.mu.Lock()
	for _, r := range hub.runs {
		if r.state == "running" && strings.Join(r.path, " ") == key {
			hub.mu.Unlock()
			return nil, ErrRunActive
		}
	}
	hub.mu.Unlock()
	started, refused := s.launchRun(hub, spec, runRequest{Path: path, Args: args})
	if refused != nil {
		s.auditRunRefused(spec.Path, refused.reason)
		return nil, refused.err
	}
	s.followRun(hub, spec, started)
	return started.summary, nil
}

// ServerSummary is one server as the overview shows it.
func (s *Server) ServerSummary(name string) (summary any, found bool, err error) {
	overview, _, err := s.buildOverview()
	if err != nil {
		return nil, false, err
	}
	for _, server := range overview.Servers {
		if server.Name == name {
			return server, true, nil
		}
	}
	return nil, false, nil
}

// OpenAlerts returns the alerts that still need attention (neither
// acknowledged nor suppressed), as the overview lists them, of one server or,
// with an empty name, of all.
func (s *Server) OpenAlerts(server string) ([]alerts.Alert, error) {
	list, err := s.app.ListAlerts(server, "")
	if err != nil {
		return nil, errors.New(s.RedactPaths(nil)(err.Error()))
	}
	redact, now := s.RedactPaths(nil), time.Now()
	open := list[:0]
	for _, a := range list {
		if alertOpen(a, now) {
			a.Message = redact(a.Message)
			open = append(open, a)
		}
	}
	return open, nil
}

// RedactPaths returns a function that shortens the paths of the controller's
// keys and configuration in a text, as the overview does.
func (s *Server) RedactPaths(servers []core.ServerRecord) func(string) string {
	return s.pathRedactor(servers)
}

// LocalFolder checks a folder of this computer that something is to be done with
// as a whole, as the file manager does: it is not one of the controller's own,
// and holds none of them.
func (s *Server) LocalFolder(path string) (string, error) { return s.cleanLocalTree(path) }

// LocalPath checks a single file or folder of this computer: it is not one of the
// controller's own.
func (s *Server) LocalPath(path string) (string, error) { return s.cleanLocalWrite(path) }

// LocalBackupPath is LocalPath for what makes, looks into and lists backups of the
// controller, which are among its own files otherwise.
func (s *Server) LocalBackupPath(path string) (string, error) {
	if err := validateLocalMutationPath(path); err != nil {
		return "", err
	}
	clean, err := cleanLocalPath(path)
	if err != nil {
		return "", err
	}
	s.guardMu.Lock()
	g := s.newGuard(false)
	s.guardMu.Unlock()
	if err := g.check(clean); err != nil {
		return "", err
	}
	return clean, nil
}

// IsProtected reports whether an error refuses a path because of what the
// controller keeps there.
func IsProtected(err error) bool { return err != nil && isProtectedErr(err) }

// ServerStatus is the state of a server as the overview names it.
func ServerStatus(server core.ServerRecord) string { return serverStatus(server) }

// AppSSE starts an event stream. send writes one event and flushes it; ping
// keeps an idle stream alive. Both report whether the client is still there.
func AppSSE(w http.ResponseWriter) (send func(event, id string, payload any) bool, ping func() bool) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	extend := boundSSEWrites(w)
	send = func(event, id string, payload any) bool {
		extend()
		return writeSSE(w, event, id, payload) == nil && rc.Flush() == nil
	}
	ping = func() bool {
		extend()
		_, err := w.Write([]byte(": ping\n\n"))
		return err == nil && rc.Flush() == nil
	}
	return send, ping
}

// SSEHeartbeat is how often an idle event stream must be pinged, and
// MaxSSELifetime how long one may last.
const (
	SSEHeartbeat   = sseHeartbeat
	MaxSSELifetime = maxSSELifetime
)
