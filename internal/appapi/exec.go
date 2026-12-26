// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
)

// Commands on several servers. Each server gets a `fleet exec` of its own, so
// the command policy, approvals, redaction and the audit log are those of the
// command line; this file runs them side by side and puts equal answers
// together.

const (
	execParallel   = 8 // servers at once, per command
	maxRunningExec = 8 // commands at once
	maxKeptExec    = 50
	// maxKeptExecBytes bounds the output kept over all commands; the oldest
	// finished ones go first.
	maxKeptExecBytes = 64 << 20
	// maxExecOutputBytes is how much of each of stdout and stderr is kept per
	// group.
	maxExecOutputBytes = 256 << 10
	// maxExecReplyBytes bounds what one child may print. An agent sends at
	// most a few MiB.
	maxExecReplyBytes   = 32 << 20
	maxExecCommandBytes = 16 << 10
	maxExecTimeout      = 24 * time.Hour
	// execStopDelay is how long a cancelled child has to end by itself.
	execStopDelay = 3 * time.Second
)

// Outcomes of a command on one server.
const (
	execOK        = "ok"
	execFailed    = "failed"
	execTimeout   = "timeout"
	execError     = "error"
	execBlocked   = "blocked"
	execStaged    = "staged"
	execCancelled = "cancelled"
)

// States of a command as a whole.
const (
	execRunning = "running"
	execDone    = "done"
)

type execRequest struct {
	Servers         []string `json:"servers"`
	Expr            string   `json:"expr"`
	All             bool     `json:"all"`
	Command         string   `json:"command"`
	Shell           string   `json:"shell"`
	Login           bool     `json:"login"`
	TimeoutS        int      `json:"timeout_s"`
	Confirm         bool     `json:"confirm"`
	RequireApproval bool     `json:"require_approval"`
	// Secrets are given to the command as variables: "VARIABLE=@name of a stored
	// secret".
	Secrets []string `json:"secrets"`
	// Script runs a stored script in the place of Command.
	Script string `json:"script"`

	// approval is the staged request this releases instead of running Command
	// itself.
	approval string
}

// execOutcome is what a server answered.
type execOutcome struct {
	Status     string
	ExitCode   int
	Signal     string
	Stdout     string
	Stderr     string
	Error      string
	ApprovalID string
}

type execGroup struct {
	ID        int      `json:"id"`
	Servers   []string `json:"servers"`
	Status    string   `json:"status"`
	ExitCode  int      `json:"exit_code"`
	Signal    string   `json:"signal,omitempty"`
	Stdout    string   `json:"stdout"`
	Stderr    string   `json:"stderr"`
	Error     string   `json:"error,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

type execResult struct {
	Server     string `json:"server"`
	Group      int    `json:"group"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	ApprovalID string `json:"approval_id,omitempty"`
}

type execSummary struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	// Script is the stored script it is from.
	Script    string         `json:"script,omitempty"`
	State     string         `json:"state"`
	StartedAt time.Time      `json:"started_at"`
	EndedAt   time.Time      `json:"ended_at,omitzero"`
	Total     int            `json:"total"`
	Counts    map[string]int `json:"counts"`
}

type execDetail struct {
	execSummary
	Groups  []execGroup  `json:"groups"`
	Results []execResult `json:"results"`
	Pending []string     `json:"pending"`
}

// execEvent is one step of a command, for its stream: either a new group or a
// server's result.
type execEvent struct {
	group  *execGroup // as it was when it appeared, with one server
	result *execResult
}

// execJob is one command. The hub's mu guards it.
type execJob struct {
	summary execSummary
	servers []string
	req     execRequest
	cancel  context.CancelFunc
	groups  []*execGroup
	byKey   map[[sha256.Size]byte]*execGroup
	results []execResult
	events  []execEvent
	bytes   int
	changed chan struct{}
}

func (j *execJob) wakeLocked() {
	close(j.changed)
	j.changed = make(chan struct{})
}

func (j *execJob) summaryLocked() execSummary {
	s := j.summary
	s.Counts = make(map[string]int, len(j.summary.Counts))
	for status, n := range j.summary.Counts {
		s.Counts[status] = n
	}
	return s
}

func (j *execJob) detailLocked() execDetail {
	d := execDetail{execSummary: j.summaryLocked(), Groups: make([]execGroup, 0, len(j.groups)), Results: slices.Clone(j.results), Pending: []string{}}
	if d.Results == nil {
		d.Results = []execResult{}
	}
	for _, g := range j.groups {
		copied := *g
		copied.Servers = slices.Clone(g.Servers)
		d.Groups = append(d.Groups, copied)
	}
	finished := make(map[string]bool, len(j.results))
	for _, r := range j.results {
		finished[r.Server] = true
	}
	for _, server := range j.servers {
		if !finished[server] {
			d.Pending = append(d.Pending, server)
		}
	}
	return d
}

// addLocked records what server answered and puts it into the group of those
// that answered the same.
func (j *execJob) addLocked(server string, o execOutcome, took time.Duration) {
	key := o.key()
	group := j.byKey[key]
	if group == nil {
		stdout, cutOut := cutText(o.Stdout, maxExecOutputBytes)
		stderr, cutErr := cutText(o.Stderr, maxExecOutputBytes)
		group = &execGroup{ID: len(j.groups) + 1, Status: o.Status, ExitCode: o.ExitCode, Signal: o.Signal,
			Stdout: stdout, Stderr: stderr, Error: o.Error, Truncated: cutOut || cutErr}
		j.groups = append(j.groups, group)
		j.byKey[key] = group
		j.bytes += len(stdout) + len(stderr) + len(o.Error)
		first := *group
		first.Servers = []string{server}
		j.events = append(j.events, execEvent{group: &first})
	}
	group.Servers = append(group.Servers, server)
	result := execResult{Server: server, Group: group.ID, Status: o.Status, ExitCode: o.ExitCode, DurationMs: took.Milliseconds(), ApprovalID: o.ApprovalID}
	j.results = append(j.results, result)
	j.events = append(j.events, execEvent{result: &result})
	j.summary.Counts[o.Status]++
	j.wakeLocked()
}

// key is the same for equal answers. It covers all of the output, also what is
// not kept.
func (o execOutcome) key() [sha256.Size]byte {
	text := strings.Join([]string{o.Status, strconv.Itoa(o.ExitCode), o.Signal, o.Error, o.Stdout, o.Stderr}, "\x00")
	return sha256.Sum256([]byte(strings.ReplaceAll(text, "\r\n", "\n"))) // Windows ends its lines differently
}

// cutText returns the first max bytes of s, without half a character at the
// end, and whether anything was left out.
func cutText(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	return strings.ToValidUTF8(s[:max], ""), true
}

// execHub runs commands and keeps the last ones.
type execHub struct {
	ctx context.Context
	// run runs the command of req on one server.
	run      func(ctx context.Context, server string, req execRequest) execOutcome
	onChange func()

	mu    sync.Mutex
	jobs  map[string]*execJob
	order []string // oldest first
	wg    sync.WaitGroup
}

func newExecHub(ctx context.Context, run func(context.Context, string, execRequest) execOutcome, onChange func()) *execHub {
	return &execHub{ctx: ctx, run: run, onChange: onChange, jobs: map[string]*execJob{}}
}

var errExecBusy = fmt.Errorf("%d commands are running already; wait for one to finish or cancel it", maxRunningExec)

func (h *execHub) runningLocked() int {
	n := 0
	for _, j := range h.jobs {
		if j.summary.State == execRunning {
			n++
		}
	}
	return n
}

func (h *execHub) running() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runningLocked()
}

// wait returns once nothing runs any more. The hub's context has ended.
func (h *execHub) wait() { h.wg.Wait() }

// start runs req on servers and returns the command's id. command is what is
// shown for it.
func (h *execHub) start(req execRequest, servers []string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return "", errors.New("the fleet daemon is stopping")
	}
	if h.runningLocked() >= maxRunningExec {
		return "", errExecBusy
	}
	ctx, cancel := context.WithCancel(h.ctx)
	job := &execJob{
		summary: execSummary{ID: id, Command: req.Command, Script: req.Script, State: execRunning, StartedAt: time.Now().UTC(), Total: len(servers), Counts: map[string]int{}},
		servers: servers, req: req, cancel: cancel, byKey: map[[sha256.Size]byte]*execGroup{}, changed: make(chan struct{}),
	}
	h.jobs[id] = job
	h.order = append(h.order, id)
	h.evictLocked()
	h.wg.Go(func() { h.work(ctx, job) })
	h.onChange()
	return id, nil
}

func (h *execHub) work(ctx context.Context, job *execJob) {
	defer job.cancel()
	core.ForEachLimit(len(job.servers), execParallel, func(i int) {
		started := time.Now()
		outcome := execOutcome{Status: execCancelled}
		if ctx.Err() == nil {
			outcome = h.run(ctx, job.servers[i], job.req)
			if ctx.Err() != nil && outcome.Status == execError {
				outcome = execOutcome{Status: execCancelled} // it failed because it was stopped
			}
		}
		h.mu.Lock()
		job.addLocked(job.servers[i], outcome, time.Since(started))
		h.mu.Unlock()
	})
	h.mu.Lock()
	job.summary.State = execDone
	if job.summary.Counts[execCancelled] > 0 {
		job.summary.State = execCancelled
	}
	job.summary.EndedAt = time.Now().UTC()
	job.wakeLocked()
	h.evictLocked()
	h.mu.Unlock()
	h.onChange()
}

// evictLocked forgets the oldest finished commands beyond maxKeptExec and
// maxKeptExecBytes.
func (h *execHub) evictLocked() {
	count, size := len(h.order), 0
	for _, j := range h.jobs {
		size += j.bytes
	}
	h.order = slices.DeleteFunc(h.order, func(id string) bool {
		j := h.jobs[id]
		if j.summary.State == execRunning || (count <= maxKeptExec && size <= maxKeptExecBytes) {
			return false
		}
		count, size = count-1, size-j.bytes
		delete(h.jobs, id)
		return true
	})
}

func (h *execHub) detail(id string) (execDetail, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j, ok := h.jobs[id]
	if !ok {
		return execDetail{}, false
	}
	return j.detailLocked(), true
}

func (h *execHub) list() []execSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]execSummary, 0, len(h.order))
	for _, id := range slices.Backward(h.order) {
		out = append(out, h.jobs[id].summaryLocked())
	}
	return out
}

// stop cancels a command. found and running say whether there was one to
// cancel.
func (h *execHub) stop(id string) (found, running bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j, ok := h.jobs[id]
	if !ok {
		return false, false
	}
	if j.summary.State != execRunning {
		return true, false
	}
	j.cancel()
	return true, true
}

// after returns the events of a command from number n on, its summary, and a
// channel that is closed on the next change.
func (h *execHub) after(id string, n int) (events []execEvent, summary execSummary, changed <-chan struct{}, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j, ok := h.jobs[id]
	if !ok {
		return nil, execSummary{}, nil, false
	}
	return slices.Clone(j.events[min(n, len(j.events)):]), j.summaryLocked(), j.changed, true
}

// ---- one server ----

// limitedBuffer keeps the first limit bytes written to it.
type limitedBuffer struct {
	bytes.Buffer
	limit int
	full  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); len(p) > room {
		b.full = true
		b.Buffer.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// execArgs is the command line of the `fleet exec` for one server. The server
// and the command come after "--", so neither is taken for an option.
func execArgs(server string, req execRequest) []string {
	if req.approval != "" {
		return []string{"approve", "--yes", "--json", "--", req.approval}
	}
	args := []string{"exec", "--json"}
	if req.TimeoutS > 0 {
		args = append(args, "--timeout", (time.Duration(req.TimeoutS) * time.Second).String())
	}
	if req.Shell != "" {
		args = append(args, "--shell", req.Shell)
	}
	if req.Login {
		args = append(args, "--login")
	}
	if req.Confirm {
		args = append(args, "--confirm")
	}
	if req.RequireApproval {
		args = append(args, "--require-approval")
	}
	for _, secret := range req.Secrets {
		args = append(args, "--secret", secret)
	}
	return append(args, "--", server, req.Command)
}

var execSecret = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=@[^\s=]+$`)

// scriptCommand is the command that runs a stored script. ok is false when a
// shell cannot run it.
func scriptCommand(text string) (command string, ok bool) {
	first, _, _ := strings.Cut(text, "\n")
	program, isScript := strings.CutPrefix(strings.TrimSpace(first), "#!")
	fields := strings.Fields(program)
	if !isScript || len(fields) == 0 {
		return text, true
	}
	name := path.Base(fields[0])
	if name == "env" && len(fields) > 1 {
		name = path.Base(fields[len(fields)-1])
	}
	switch name {
	case "sh", "dash", "ash":
		return text, true
	case "bash":
		return "bash -c " + core.ShellQuote(text), true
	}
	return "", false
}

// runExecTarget runs a command on one server in a fleet process of its own.
func (a *API) runExecTarget(ctx context.Context, server string, req execRequest) execOutcome {
	cmd, err := a.opts.Command(ctx, execArgs(server, req))
	if err != nil {
		return execOutcome{Status: execError, Error: err.Error()}
	}
	stdout, stderr := &limitedBuffer{limit: maxExecReplyBytes}, &limitedBuffer{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if runtime.GOOS != "windows" {
		// An interrupt lets it tell the agent to stop the command.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	}
	cmd.WaitDelay = execStopDelay
	runErr := cmd.Run()
	if stdout.full {
		return execOutcome{Status: execError, Error: fmt.Sprintf("the answer is larger than %d MiB", maxExecReplyBytes>>20)}
	}
	return readExecReply(stdout.Bytes(), stderr.String(), runErr)
}

// readExecReply reads what `fleet exec --json` printed. Without the JSON the
// process failed before it got to the server, and says why on stderr.
func readExecReply(stdout []byte, stderr string, runErr error) execOutcome {
	var reply struct {
		Server     string `json:"server"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		ExitCode   int    `json:"exit_code"`
		Signal     string `json:"signal"`
		TimedOut   bool   `json:"timed_out"`
		AgentError string `json:"agent_error"`
		Status     string `json:"status"`
		Error      string `json:"error"`
		ApprovalID string `json:"approval_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &reply); err != nil || reply.Server == "" {
		message := strings.TrimPrefix(strings.TrimSpace(strings.ToValidUTF8(stderr, "�")), "Error: ")
		if message == "" && runErr != nil {
			message = runErr.Error()
		}
		if message == "" {
			message = "fleet exec gave no result"
		}
		return execOutcome{Status: execError, Error: message}
	}
	o := execOutcome{ExitCode: reply.ExitCode, Signal: reply.Signal, Stdout: reply.Stdout, Stderr: reply.Stderr, Error: reply.Error, ApprovalID: reply.ApprovalID}
	switch {
	case reply.Status == "blocked":
		o.Status = execBlocked
	case reply.Status == "staged":
		o.Status = execStaged
	case reply.TimedOut:
		o.Status, o.Error = execTimeout, reply.AgentError
	case reply.AgentError != "":
		o.Status, o.Error = execError, reply.AgentError
	case reply.ExitCode != 0:
		o.Status = execFailed
	default:
		o.Status = execOK
	}
	return o
}

// ---- handlers ----

func (a *API) handleExecStart(w http.ResponseWriter, r *http.Request) {
	var req execRequest
	if !ReadJSON(w, r, &req) {
		return
	}
	a.runCommand(w, req)
}

// runCommand checks a request for a command and starts it.
func (a *API) runCommand(w http.ResponseWriter, req execRequest) {
	if req.Script != "" {
		if req.Command != "" || req.Shell != "" {
			badRequest(w, "give either a command or a script")
			return
		}
		script, err := core.ReadAutomation(a.app.ConfigDir, req.Script)
		if err != nil {
			WriteError(w, http.StatusNotFound, "not-found", "there is no such script any more", "")
			return
		}
		command, ok := scriptCommand(script.Text)
		if !ok {
			WriteError(w, http.StatusNotImplemented, "unsupported", "only scripts for sh and bash can be run on servers", "")
			return
		}
		req.Command = command
	}
	for _, secret := range req.Secrets {
		if !execSecret.MatchString(secret) {
			badRequest(w, "a secret is given as VARIABLE=@name of a stored one") // the text may be a value
			return
		}
	}
	switch {
	case strings.TrimSpace(req.Command) == "":
		badRequest(w, "a command is required")
		return
	case len(req.Command) > maxExecCommandBytes && req.Script != "":
		WriteError(w, http.StatusRequestEntityTooLarge, "too-large", fmt.Sprintf("a script can have at most %d KiB to be run like this", maxExecCommandBytes>>10), "Upload it as a file and run that.")
		return
	case len(req.Command) > maxExecCommandBytes:
		WriteError(w, http.StatusRequestEntityTooLarge, "too-large", fmt.Sprintf("a command can have at most %d KiB", maxExecCommandBytes>>10), "Upload a script and run that.")
		return
	case strings.ContainsRune(req.Command+req.Shell, 0):
		badRequest(w, "the command contains a NUL byte")
		return
	case req.TimeoutS < 0 || req.TimeoutS > int(maxExecTimeout/time.Second):
		badRequest(w, fmt.Sprintf("timeout_s must be between 1 and %d", int(maxExecTimeout/time.Second)))
		return
	}
	servers, ok := a.execTargets(w, req)
	if !ok || a.refusedByPolicy(w, req.Command, req.Confirm) {
		return
	}
	a.startExec(w, req, servers, func(id string) any {
		return map[string]any{"id": id, "servers": servers}
	})
}

// startExec starts a command and answers with answer(id).
func (a *API) startExec(w http.ResponseWriter, req execRequest, servers []string, answer func(id string) any) {
	id, err := a.execs.start(req, servers)
	switch {
	case errors.Is(err, errExecBusy):
		WriteError(w, http.StatusTooManyRequests, "busy", err.Error(), "")
	case err != nil:
		WriteError(w, http.StatusInternalServerError, "internal", err.Error(), "")
	default:
		writeJSON(w, answer(id))
	}
}

// execTargets returns the servers a request means. When there are none it
// answers the request itself.
func (a *API) execTargets(w http.ResponseWriter, req execRequest) ([]string, bool) {
	given := 0
	for _, set := range []bool{len(req.Servers) > 0, req.Expr != "", req.All} {
		if set {
			given++
		}
	}
	if given != 1 {
		badRequest(w, "give exactly one of servers, expr and all")
		return nil, false
	}
	records, err := a.app.ListServers()
	if err != nil {
		a.failed(w, err)
		return nil, false
	}
	names := make([]string, len(records))
	for i, record := range records {
		names[i] = record.Name
	}
	switch {
	case req.Expr != "":
		matched, err := core.NewTagStore(a.app.ConfigDir).ServersMatching(req.Expr, names)
		if err != nil {
			badRequest(w, err.Error())
			return nil, false
		}
		if len(matched) == 0 {
			badRequest(w, fmt.Sprintf("no server has the tags %q", req.Expr))
			return nil, false
		}
		return matched, true
	case req.All:
		if len(names) == 0 {
			badRequest(w, "there are no servers yet")
			return nil, false
		}
		return names, true
	}
	var wanted []string
	for _, name := range req.Servers {
		if !slices.Contains(names, name) {
			WriteError(w, http.StatusBadRequest, "unknown-server", fmt.Sprintf("there is no server named %q", name), "")
			return nil, false
		}
		if !slices.Contains(wanted, name) {
			wanted = append(wanted, name)
		}
	}
	return wanted, true
}

func (a *API) handleExecGet(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, map[string]any{"execs": a.execs.list()})
		return
	}
	detail, ok := a.execs.detail(id)
	if !ok {
		unknownExec(w)
		return
	}
	writeJSON(w, detail)
}

func unknownExec(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "not-found", "this command is not known any more", "")
}

func (a *API) handleExecCancel(w http.ResponseWriter, r *http.Request) {
	switch found, running := a.execs.stop(r.URL.Query().Get("id")); {
	case !found:
		unknownExec(w)
	case !running:
		WriteError(w, http.StatusConflict, "conflict", "this command has already finished", "")
	default:
		writeJSON(w, map[string]string{"status": "cancelling"})
	}
}

func (a *API) handleExecStream(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sent := 0
	for _, v := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if n, err := strconv.Atoi(v); err == nil {
			sent = max(sent, n)
		}
	}
	if _, _, _, ok := a.execs.after(id, sent); !ok {
		unknownExec(w)
		return
	}
	send, ping := webui.AppSSE(w)
	heartbeat := time.NewTicker(webui.SSEHeartbeat)
	defer heartbeat.Stop()
	for {
		events, summary, changed, ok := a.execs.after(id, sent)
		if !ok {
			return
		}
		for _, event := range events {
			sent++
			name, payload := "result", any(event.result)
			if event.group != nil {
				name, payload = "group", event.group
			}
			if !send(name, strconv.Itoa(sent), payload) {
				return
			}
		}
		if summary.State != execRunning {
			send("done", "", summary)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-heartbeat.C:
			if !ping() {
				return
			}
		}
	}
}
