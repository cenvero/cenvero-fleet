// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

// The Terminal view gives the browser an interactive shell on a managed
// server. It never opens a shell itself: each session is `fleet ssh <server>`
// started by a launcher the CLI installs, under a pseudo-terminal on the
// controller, with the token this UI was launched with. So RBAC, the rule that
// refuses ssh while a command policy is configured, host-key pinning and the
// audit log all behave exactly as when an operator types `fleet ssh` in a
// terminal. The browser only sends keystrokes and window sizes, and receives
// the terminal's output over SSE.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TerminalLauncher builds the `fleet ssh` child for one terminal session. It
// must use exec.CommandContext(ctx, …) so the session can be ended.
type TerminalLauncher func(ctx context.Context, server string) (*exec.Cmd, error)

// TerminalBlockedError is the launcher's refusal because of a rule of the
// controller: Message says why, Hint what somebody can do.
type TerminalBlockedError struct{ Message, Hint string }

func (e *TerminalBlockedError) Error() string { return e.Message + ". " + e.Hint }

// SetTerminal enables the Terminal view.
func (s *Server) SetTerminal(launch TerminalLauncher) {
	if launch == nil {
		s.terminal = nil
		return
	}
	s.terminal = &termHub{
		launch: launch, sessions: map[string]*termSession{},
		idleTimeout: termIdleTimeout, reapEvery: termReapInterval, stop: make(chan struct{}),
	}
}

// errTerminalOff is the answer to every Terminal request while the view is
// off. It is off unless the UI was started with --terminal, because it lets
// whoever holds this UI's session token open shells on the fleet's servers.
const errTerminalOff = "the Terminal view is off in this console. To turn it on, run `fleet console stop`, then `fleet console`; if you move it to the background, answer y to keep Terminal on"

const (
	maxTermSessions = 8
	// maxTermScrollback is how many bytes of the output that was sent are kept for
	// streams that come back, and how many may wait to be sent while somebody
	// watches: beyond that the program waits, as for any terminal that is read
	// slowly, so that nothing is lost.
	maxTermScrollback = 1 << 20
	maxTermChunks     = 20000 // and at most this many chunks of either
	// maxTermUnwatched is how many bytes wait while nobody watches. The program goes
	// on then, and the oldest gives way: a long build must not stop because somebody
	// closed a window. It is more than can be on its way from a shell that has
	// exited (4 MiB with the agent, 2 with the connection, 1 here), so of that
	// nothing is lost.
	maxTermUnwatched   = 8 << 20
	maxTermFrame       = 64 << 10 // bytes of output in one event
	maxTermInputBytes  = 64 << 10
	termDefaultCols    = 120
	termDefaultRows    = 32
	termMaxDimension   = 1000
	maxKeptTermExited  = 20
	termOutputChunkMax = 32 << 10
	// maxTermStreams caps how many output streams may watch one session at
	// once (a few tabs on the same shell), so a client cannot pile up streams.
	maxTermStreams = 4
	// termIdleTimeout is how long a session may run with no browser watching
	// it (a closed tab, a crashed browser) before it is ended, so a forgotten
	// tab does not leave a shell open on a server until the UI exits.
	termIdleTimeout = 15 * time.Minute
	// termReapInterval is how often idle sessions are looked for.
	termReapInterval = 30 * time.Second
	// termStopDelay is how long a session's `fleet ssh` has to end after it is
	// asked to stop (SIGTERM) before it is killed. It uses that time to tell
	// the agent to end the remote shell, so the shell does not wait out the
	// reconnect grace (`fleet ssh` gives the agent at most 1s to answer).
	termStopDelay = 2 * time.Second
)

// termPTY is the controller-side end of a session's pseudo-terminal.
type termPTY interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
	// Wait returns the exit code once the child has ended.
	Wait() (int, error)
}

type termChunk struct {
	seq  uint64
	data []byte
}

type termWatcher struct{ after uint64 }

type termSession struct {
	id       string
	server   string
	started  time.Time
	ended    time.Time
	state    string // running, exited
	exitCode int
	errText  string
	cols     int
	rows     int

	cmd    *exec.Cmd
	pty    termPTY
	cancel context.CancelFunc

	chunks  []termChunk
	bytes   int
	nextSeq uint64
	changed chan struct{}

	// watchers are the output streams that are attached right now, each with the
	// last chunk it has sent; unwatched is when the last one left (or when the
	// session started), and seen what that had sent.
	watchers  map[*termWatcher]struct{}
	unwatched time.Time
	seen      uint64
	// watched: somebody has been here. The first one is on its way, so output waits
	// for that too.
	watched bool
	// taken is the last chunk that any stream has begun to send. It does not change
	// any more, nor do those before it.
	taken uint64

	// endReason is why the web UI ended the session (one of the termEnd
	// values), empty while it did not: then the command ended by itself.
	endReason string
}

// Audit actions of the Terminal view: a session that started, one that was
// refused, and how and when a started one ended.
const (
	auditTermOpened  = "webui.terminal"
	auditTermRefused = "webui.terminal.refused"
	auditTermEnded   = "webui.terminal.end"
)

// Why a session ended, as recorded in its audit entry.
const (
	termEndExited   = "exited"
	termEndClosed   = "closed"
	termEndIdle     = "idle"
	termEndShutdown = "console stopped"
)

// endLocked asks a running session to end and records why, unless something
// else ended it first. The caller holds the hub's mu.
func (t *termSession) endLocked(reason string) {
	if t.endReason == "" {
		t.endReason = reason
	}
	t.cancel()
}

// auditTerminalRefused records an open the server turned down. reason is a fixed
// category; server is whatever the client sent.
func (s *Server) auditTerminalRefused(server, reason string) {
	server = strings.ToValidUTF8(server, "?")
	if len(server) > maxAuditedPathBytes {
		server = strings.ToValidUTF8(server[:maxAuditedPathBytes], "") + "…"
	}
	s.audit(auditTermRefused, server, "reason="+reason)
}

type termHub struct {
	launch   TerminalLauncher
	mu       sync.Mutex
	sessions map[string]*termSession
	order    []string
	wg       sync.WaitGroup
	// reserved counts sessions being started: a slot is taken under mu when
	// the request is accepted, so concurrent opens cannot exceed the limit.
	reserved int

	idleTimeout time.Duration
	reapEvery   time.Duration
	reapOnce    sync.Once
	stop        chan struct{}
	stopOnce    sync.Once
}

type termSummary struct {
	ID       string    `json:"id"`
	Server   string    `json:"server"`
	State    string    `json:"state"`
	ExitCode int       `json:"exit_code"`
	Error    string    `json:"error,omitempty"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
	Cols     int       `json:"cols"`
	Rows     int       `json:"rows"`
}

func (t *termSession) summaryLocked() termSummary {
	return termSummary{ID: t.id, Server: t.server, State: t.state, ExitCode: t.exitCode, Error: t.errText,
		Started: t.started, Ended: t.ended, Cols: t.cols, Rows: t.rows}
}

func (t *termSession) notifyLocked() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// sentLocked returns how many chunks every stream has sent, and their bytes. The
// caller holds the hub's mu.
func (t *termSession) sentLocked() (chunks, bytes int) {
	sent := t.seen
	first := true
	for w := range t.watchers {
		if first || w.after < sent {
			sent, first = w.after, false
		}
	}
	for chunks < len(t.chunks) && t.chunks[chunks].seq <= sent {
		bytes += len(t.chunks[chunks].data)
		chunks++
	}
	return chunks, bytes
}

// appendOutput adds output for the streams. While somebody watches, it waits until
// enough of what was there before has been sent; otherwise the oldest gives way.
// When stop is closed the session ends, and nobody is waited for.
func (h *termHub) appendOutput(t *termSession, p []byte, stop <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var sent, sentBytes int
	for waiting := true; waiting; {
		sent, sentBytes = t.sentLocked()
		if t.watched && len(t.watchers) == 0 || t.bytes-sentBytes < maxTermScrollback && len(t.chunks)-sent < maxTermChunks {
			break
		}
		changed := t.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-stop:
			waiting = false
		}
		h.mu.Lock()
	}
	if last := len(t.chunks) - 1; last >= 0 && t.chunks[last].seq > t.taken && len(t.chunks[last].data)+len(p) <= termOutputChunkMax {
		t.chunks[last].data = append(t.chunks[last].data, p...) // no stream has it yet
	} else {
		t.nextSeq++
		t.chunks = append(t.chunks, termChunk{seq: t.nextSeq, data: append([]byte(nil), p...)})
	}
	t.bytes += len(p)
	for sent > 0 && (sentBytes > maxTermScrollback || sent > maxTermChunks) || t.bytes-sentBytes > maxTermUnwatched {
		n := len(t.chunks[0].data)
		t.bytes -= n
		if sent > 0 {
			sent, sentBytes = sent-1, sentBytes-n
		}
		t.chunks[0] = termChunk{}
		t.chunks = t.chunks[1:]
	}
	t.notifyLocked()
}

func (h *termHub) get(id string) (*termSession, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.sessions[id]
	return t, ok
}

// evictLocked forgets the oldest exited sessions beyond maxKeptTermExited.
func (h *termHub) evictLocked() {
	exited := 0
	for _, id := range h.order {
		if h.sessions[id].state != "running" {
			exited++
		}
	}
	kept := h.order[:0]
	for _, id := range h.order {
		if exited > maxKeptTermExited && h.sessions[id].state != "running" {
			delete(h.sessions, id)
			exited--
			continue
		}
		kept = append(kept, id)
	}
	h.order = kept
}

// startReaper starts, once, the loop that ends sessions nobody has watched
// for idleTimeout. It stops when the hub is closed.
func (h *termHub) startReaper() {
	h.reapOnce.Do(func() {
		go func() {
			tick := time.NewTicker(h.reapEvery)
			defer tick.Stop()
			for {
				select {
				case <-h.stop:
					return
				case now := <-tick.C:
					h.reapIdle(now)
				}
			}
		}()
	})
}

// reapIdle ends running sessions that have had no output stream attached for
// longer than idleTimeout.
func (h *termHub) reapIdle(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.sessions {
		if t.state != "running" || len(t.watchers) > 0 || t.cancel == nil {
			continue
		}
		if now.Sub(t.unwatched) >= h.idleTimeout {
			t.errText = fmt.Sprintf("closed after %s with no browser attached", h.idleTimeout)
			t.endLocked(termEndIdle)
		}
	}
}

// closeAll ends every session (UI shutdown) and waits up to grace.
func (h *termHub) closeAll(grace time.Duration) {
	h.stopOnce.Do(func() { close(h.stop) })
	h.mu.Lock()
	for _, t := range h.sessions {
		if t.state == "running" && t.cancel != nil {
			t.endLocked(termEndShutdown)
		}
	}
	h.mu.Unlock()
	done := make(chan struct{})
	go func() { h.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(grace):
	}
}

func termDimension(v string, def int) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 2 {
		return def
	}
	if n > termMaxDimension {
		return termMaxDimension
	}
	return n
}

// validTerminalServer checks the requested server against the controller's
// server list, so the browser can only name a real server (never a flag or an
// arbitrary string), and rejects modes `fleet ssh` cannot serve.
func (s *Server) validTerminalServer(name string) (string, int, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", http.StatusBadRequest, errors.New("choose a server")
	}
	if s.app == nil {
		return "", http.StatusBadGateway, errors.New("no controller")
	}
	servers, err := s.app.ListServers()
	if err != nil {
		return "", http.StatusBadGateway, err
	}
	for _, srv := range servers {
		if srv.Name != name {
			continue
		}
		if string(srv.Mode) != "direct" {
			return "", http.StatusBadRequest, fmt.Errorf("%s is a %s-mode server; the terminal needs a direct-mode server for now (use Run a command instead)", name, srv.Mode)
		}
		return srv.Name, 0, nil
	}
	return "", http.StatusNotFound, fmt.Errorf("unknown server %q", name)
}

func (s *Server) terminalDisabled(w http.ResponseWriter) bool {
	if s.terminal != nil {
		return false
	}
	writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": errTerminalOff})
	return true
}

// handleTermSessions lists sessions (GET).
func (s *Server) handleTermSessions(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	h := s.terminal
	h.mu.Lock()
	out := make([]termSummary, 0, len(h.order))
	for _, id := range h.order {
		out = append(out, h.sessions[id].summaryLocked())
	}
	h.mu.Unlock()
	writeJSON(w, map[string]any{"sessions": out, "supported": termSupported})
}

// handleTermOpen starts a session (POST ?server=&cols=&rows=).
func (s *Server) handleTermOpen(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	requested := r.URL.Query().Get("server")
	if !termSupported {
		s.auditTerminalRefused(requested, "unsupported controller")
		writeJSONStatus(w, http.StatusNotImplemented, map[string]string{"error": "terminals here need Windows 10 (1809) or later; use fleet ssh in a terminal"})
		return
	}
	server, status, err := s.validTerminalServer(requested)
	if err != nil {
		s.auditTerminalRefused(requested, "server not available")
		writeJSONStatus(w, status, map[string]string{"error": err.Error()})
		return
	}
	cols := termDimension(r.URL.Query().Get("cols"), termDefaultCols)
	rows := termDimension(r.URL.Query().Get("rows"), termDefaultRows)

	h := s.terminal
	// Take a slot under the lock that also counts the running sessions, so
	// concurrent opens cannot together exceed maxTermSessions. The slot is
	// given back on every failure below, and handed to the session on success.
	h.mu.Lock()
	running := h.reserved
	for _, t := range h.sessions {
		if t.state == "running" {
			running++
		}
	}
	if running >= maxTermSessions {
		h.mu.Unlock()
		s.auditTerminalRefused(server, "too many open")
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": fmt.Sprintf("%d terminals are already open; close one first", maxTermSessions)})
		return
	}
	h.reserved++
	h.mu.Unlock()
	reserved := true
	defer func() {
		if reserved {
			h.mu.Lock()
			h.reserved--
			h.mu.Unlock()
		}
	}()

	id, err := randomToken()
	if err != nil {
		s.auditTerminalRefused(server, "internal error")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	id = id[:16]
	base := s.baseCtx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base) // #nosec G118 -- session lifetime outlives the request by design
	cmd, err := h.launch(ctx, server)
	var blocked *TerminalBlockedError
	if errors.As(err, &blocked) {
		cancel()
		s.auditTerminalRefused(server, "command policy")
		if s.forApp {
			WriteAppError(w, http.StatusForbidden, AppError{Code: "blocked", Message: blocked.Message, Hint: blocked.Hint})
		} else {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": blocked.Error(), "code": "blocked"})
		}
		return
	}
	if err != nil {
		cancel()
		s.auditTerminalRefused(server, "launcher refused")
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Every way a session ends (Close, the idle reaper, the UI shutting down)
	// cancels ctx, and startTermPTY then ends the child.
	pty, err := startTermPTY(ctx, cmd, cols, rows)
	if err != nil {
		cancel()
		s.auditTerminalRefused(server, "could not start")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": "could not start the terminal: " + err.Error()})
		return
	}
	now := time.Now().UTC()
	t := &termSession{
		id: id, server: server, started: now, state: "running", cols: cols, rows: rows,
		cmd: cmd, pty: pty, cancel: cancel, changed: make(chan struct{}), watchers: map[*termWatcher]struct{}{}, unwatched: now,
	}
	h.mu.Lock()
	h.reserved-- // the slot now belongs to the session
	reserved = false
	h.sessions[id] = t
	h.order = append(h.order, id)
	h.evictLocked()
	h.wg.Add(1)
	sum := t.summaryLocked()
	h.mu.Unlock()
	h.startReaper()
	s.audit(auditTermOpened, server, "session="+id)
	s.changed(TopicTerminals)

	go func() {
		defer h.wg.Done()
		buf := make([]byte, termOutputChunkMax)
		for {
			n, rerr := pty.Read(buf)
			if n > 0 {
				h.appendOutput(t, buf[:n], ctx.Done())
			}
			if rerr != nil {
				break
			}
		}
		code, werr := pty.Wait()
		_ = pty.Close()
		h.mu.Lock()
		t.state = "exited"
		t.ended = time.Now().UTC()
		t.exitCode = code
		if werr != nil {
			t.errText = werr.Error()
		}
		reason, lasted := t.endReason, t.ended.Sub(t.started)
		if reason == "" {
			reason = termEndExited
			if base.Err() != nil {
				reason = termEndShutdown
			}
		}
		cancel()
		t.notifyLocked()
		h.mu.Unlock()
		s.changed(TopicTerminals)
		s.audit(auditTermEnded, server, fmt.Sprintf("session=%s reason=%q exit=%d duration=%s", id, reason, code, lasted.Round(time.Second)))
	}()
	writeJSON(w, map[string]any{"session": sum})
}

// handleTermInput writes keystrokes (POST body) to a session.
func (s *Server) handleTermInput(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	t, ok := s.terminal.get(r.URL.Query().Get("id"))
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "unknown terminal"})
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTermInputBytes))
	if err != nil {
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "input too large"})
		return
	}
	s.terminal.mu.Lock()
	running := t.state == "running"
	s.terminal.mu.Unlock()
	if !running {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "this terminal has ended"})
		return
	}
	if len(data) > 0 {
		if _, err := t.pty.Write(data); err != nil && !errors.Is(err, os.ErrClosed) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTermResize changes a session's window size (POST ?id=&cols=&rows=).
func (s *Server) handleTermResize(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	t, ok := s.terminal.get(r.URL.Query().Get("id"))
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "unknown terminal"})
		return
	}
	cols := termDimension(r.URL.Query().Get("cols"), 0)
	rows := termDimension(r.URL.Query().Get("rows"), 0)
	if cols == 0 || rows == 0 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "cols and rows are required"})
		return
	}
	s.terminal.mu.Lock()
	running := t.state == "running"
	if running {
		t.cols, t.rows = cols, rows
	}
	s.terminal.mu.Unlock()
	if running {
		_ = t.pty.Resize(cols, rows)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTermClose ends a session (POST ?id=).
func (s *Server) handleTermClose(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	h := s.terminal
	id := r.URL.Query().Get("id")
	t, ok := h.get(id)
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "unknown terminal"})
		return
	}
	h.mu.Lock()
	if t.state == "running" {
		t.endLocked(termEndClosed)
	} else {
		// Closing an ended session forgets it.
		delete(h.sessions, id)
		kept := h.order[:0]
		for _, o := range h.order {
			if o != id {
				kept = append(kept, o)
			}
		}
		h.order = kept
	}
	h.mu.Unlock()
	s.changed(TopicTerminals)
	writeJSON(w, map[string]string{"status": "closed"})
}

// handleTermStream streams a session's output as SSE "data" events (base64,
// since a read can split a multi-byte character or an escape sequence) and a
// final "exit" event.
func (s *Server) handleTermStream(w http.ResponseWriter, r *http.Request) {
	if s.terminalDisabled(w) {
		return
	}
	h := s.terminal
	t, ok := h.get(r.URL.Query().Get("id"))
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "unknown terminal"})
		return
	}
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil && n > after {
			after = n
		}
	}
	// Count this stream as a watcher: a session nobody watches is ended by the
	// idle reaper, and one session takes at most maxTermStreams streams.
	h.mu.Lock()
	if len(t.watchers) >= maxTermStreams {
		h.mu.Unlock()
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": fmt.Sprintf("this terminal already has %d viewers; close one first", maxTermStreams)})
		return
	}
	watcher := &termWatcher{after: after}
	t.watchers[watcher], t.watched = struct{}{}, true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(t.watchers, watcher)
		if len(t.watchers) == 0 {
			t.unwatched, t.seen = time.Now().UTC(), watcher.after
		}
		t.notifyLocked()
		h.mu.Unlock()
	}()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	extend := boundSSEWrites(w)
	// A terminal can stay open for a long time; the stream lives as long as
	// the session, the client or the UI.
	ctx := r.Context()
	heartbeat := time.NewTicker(sseHeartbeat)
	defer heartbeat.Stop()
	for {
		h.mu.Lock()
		var pending []termChunk
		size := 0
		for _, c := range t.chunks {
			if c.seq <= after {
				continue
			}
			if size > 0 && size+len(c.data) > maxTermFrame {
				break // a slow client then gets it piece by piece, each in its time
			}
			pending = append(pending, c)
			size += len(c.data)
			t.taken = max(t.taken, c.seq)
		}
		sum := t.summaryLocked()
		changed := t.changed
		h.mu.Unlock()

		if len(pending) > 0 {
			// Coalesce into one event per flush: fewer, larger frames.
			var b strings.Builder
			last := after
			for _, c := range pending {
				b.Write(c.data)
				last = c.seq
			}
			extend()
			if _, err := fmt.Fprintf(w, "id: %d\nevent: data\ndata: %s\n\n", last, base64.StdEncoding.EncodeToString([]byte(b.String()))); err != nil {
				return
			}
			after = last
			h.mu.Lock()
			watcher.after = after
			t.notifyLocked()
			h.mu.Unlock()
			if rc.Flush() != nil {
				return
			}
			continue // what has come meanwhile, or the end
		}
		if sum.State != "running" {
			extend()
			_ = writeSSE(w, "exit", "", sum)
			_ = rc.Flush()
			return
		}
		extend()
		if rc.Flush() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
			// Let a burst of output gather before the next frame.
			select {
			case <-ctx.Done():
				return
			case <-time.After(8 * time.Millisecond):
			}
		case <-heartbeat.C:
			extend()
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
