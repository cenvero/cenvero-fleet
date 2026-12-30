// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/webui"
)

// Tasks: what the apps show as buttons and results instead of commands.
// internal/tasks knows how each is done, taskrun.go does it on one server, and
// this file keeps the runs. They are written to disk, so a run that was going
// on when the daemon ended is found again.

const (
	maxRunningTasks = 8  // runs at once
	maxKeptTasks    = 50 // runs that are remembered
	// taskSaveInterval is how often a run is written while results come in.
	// What must not be lost is written at once.
	taskSaveInterval = 2 * time.Second
)

// States of a run on one server. tasks.Done, Failed and Refused are three more.
const (
	taskPending   = "pending"
	taskRunning   = "running"
	taskApproval  = "approval"
	taskCancelled = "cancelled"
)

// taskResult is a run on one server.
type taskResult struct {
	Server string `json:"server"`
	State  string `json:"state"`
	// Summary is one short sentence for a person, Details the technical text.
	Summary string `json:"summary"`
	// Progress is from 0 to 1 while it runs, when it is really known.
	Progress   *float64 `json:"progress,omitempty"`
	Value      any      `json:"value"`
	Details    string   `json:"details"`
	ApprovalID string   `json:"approval_id,omitempty"`

	// halt is why no other server should get its turn.
	halt string
}

// taskState is what is kept for one server.
type taskState struct {
	taskResult
	// Seq is the number of the last change, for streams.
	Seq     int       `json:"seq"`
	Started time.Time `json:"started,omitzero"`
	// Job is the background job that installs the updates.
	Job int `json:"job,omitempty"`
	// Boot identifies the start of the system before it was told to restart.
	Boot string `json:"boot,omitempty"`
	// Launched says that a Windows server was told to install its updates.
	Launched bool `json:"launched,omitempty"`
	// found is set for one that is taken up again after the daemon restarted.
	found bool
	// reserved is set for one of these that holds its server in alone already.
	reserved bool
}

// goesOn reports whether what runs there does not need the daemon: it is
// followed again after a restart.
func (s *taskState) goesOn(task string) bool {
	return s.State == taskRunning && (task == tasks.InstallUpdates || (task == tasks.Restart && s.Boot != ""))
}

func (s *taskState) ended() bool { return s.State != taskPending && s.State != taskRunning }

type taskSummary struct {
	ID        string            `json:"id"`
	Task      string            `json:"task"`
	Title     string            `json:"title"`
	Params    map[string]string `json:"params"`
	State     string            `json:"state"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   time.Time         `json:"ended_at,omitzero"`
	Total     int               `json:"total"`
	Counts    map[string]int    `json:"counts"`
}

type taskDetail struct {
	taskSummary
	Results []taskResult `json:"results"`
}

// taskRun is one run. The hub's mu guards it.
type taskRun struct {
	summary taskSummary
	results []*taskState
	req     taskOptions
	seq     int
	changed chan struct{}
	cancel  context.CancelFunc
	saved   time.Time
	// halted is why the servers that have not begun are left alone.
	halted string
}

type taskOptions struct {
	// params are the parameters as internal/tasks checked them. The summary
	// has them as they were sent.
	Params map[string]string `json:"checked_params"`
	// Confirm says that the user agreed to it.
	Confirm         bool `json:"confirm"`
	RequireApproval bool `json:"require_approval,omitempty"`
	// AtOnce is how many servers are worked on at a time; 0 is as many as fleet
	// does. StopOnFailure leaves the rest alone once one is not as it should be.
	AtOnce        int  `json:"at_once,omitempty"`
	StopOnFailure bool `json:"stop_on_failure,omitempty"`
}

// taskFile is a run on disk.
type taskFile struct {
	Run     taskSummary  `json:"run"`
	Options taskOptions  `json:"options"`
	Results []*taskState `json:"results"`
	Seq     int          `json:"seq"`
}

func (r *taskRun) summaryNow() taskSummary {
	s := r.summary
	s.Counts = map[string]int{}
	for _, result := range r.results {
		s.Counts[result.State]++
	}
	return s
}

func (r *taskRun) touch(s *taskState) {
	r.seq++
	s.Seq = r.seq
	close(r.changed)
	r.changed = make(chan struct{})
}

type taskHub struct {
	ctx context.Context
	dir string
	// do does the task on one server. ctx ends when the run is cancelled.
	do       func(ctx context.Context, run *taskRun, state *taskState) taskResult
	onChange func()

	mu    sync.Mutex
	runs  map[string]*taskRun
	order []string // oldest first
	// alone has the servers on which updates are installed or that are being
	// restarted, which excludes a second of either.
	alone map[string]bool
	wg    sync.WaitGroup
}

func newTaskHub(ctx context.Context, dir string, do func(context.Context, *taskRun, *taskState) taskResult, onChange func()) *taskHub {
	return &taskHub{ctx: ctx, dir: dir, do: do, onChange: onChange, runs: map[string]*taskRun{}, alone: map[string]bool{}}
}

var errTasksBusy = fmt.Errorf("%d tasks are running already; wait for one to finish or cancel it", maxRunningTasks)

func (h *taskHub) start(summary taskSummary, req taskOptions, servers []string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return "", errors.New("the fleet daemon is stopping")
	}
	running := 0
	for _, r := range h.runs {
		if r.summary.State == taskRunning {
			running++
		}
	}
	if running >= maxRunningTasks {
		return "", errTasksBusy
	}
	summary.ID, summary.State = hex.EncodeToString(raw[:]), taskRunning
	summary.StartedAt, summary.Total = time.Now().UTC(), len(servers)
	run := &taskRun{summary: summary, req: req, changed: make(chan struct{})}
	for _, server := range servers {
		run.seq++
		run.results = append(run.results, &taskState{taskResult: taskResult{Server: server, State: taskPending}, Seq: run.seq})
	}
	// Without a record of it, an installation could not be found again.
	if err := h.save(run); err != nil {
		return "", fmt.Errorf("the task was not started, because it could not be recorded: %w", err)
	}
	h.runs[summary.ID] = run
	h.order = append(h.order, summary.ID)
	h.evict()
	h.begin(run)
	h.onChange()
	return summary.ID, nil
}

// begin works on what is pending or goes on in run. The caller holds mu.
func (h *taskHub) begin(run *taskRun) {
	ctx, cancel := context.WithCancel(h.ctx)
	run.cancel = cancel
	limit := execParallel
	if run.req.AtOnce > 0 {
		limit = min(limit, run.req.AtOnce)
	}
	h.wg.Go(func() {
		defer cancel()
		core.ForEachLimit(len(run.results), limit, func(i int) { h.work(ctx, run, run.results[i]) })
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.ctx.Err() == nil {
			h.finish(run)
			h.evict()
		}
		h.trySave(run) // what goes on without the daemon stays "running"
		h.onChange()
	})
}

// needsServerAlone reports whether a task excludes others like it on a server.
func needsServerAlone(task string) bool { return task == tasks.InstallUpdates || task == tasks.Restart }

func (h *taskHub) work(ctx context.Context, run *taskRun, s *taskState) {
	h.mu.Lock()
	if s.ended() || h.ctx.Err() != nil {
		h.mu.Unlock()
		return
	}
	if s.State == taskPending && run.halted != "" {
		s.State, s.Summary = taskCancelled, run.halted
		run.touch(s)
		h.mu.Unlock()
		return
	}
	exclusive := needsServerAlone(run.summary.Task)
	if exclusive && h.alone[s.Server] && !s.reserved {
		s.State, s.Summary = tasks.Refused, "Updates are being installed or a restart is under way there"
		run.touch(s)
		h.mu.Unlock()
		return
	}
	if exclusive {
		h.alone[s.Server] = true
	}
	if s.State == taskPending {
		s.State, s.Started = taskRunning, time.Now().UTC()
		s.Summary = runningSummary(run.summary.Task)
		run.touch(s)
		h.trySave(run)
	}
	h.mu.Unlock()

	result := h.do(ctx, run, s)

	h.mu.Lock()
	defer h.mu.Unlock()
	if exclusive {
		delete(h.alone, s.Server)
	}
	if h.ctx.Err() != nil {
		return // the daemon ends; see load
	}
	result.Server = s.Server
	s.taskResult = result
	run.touch(s)
	if result.halt != "" && run.halted == "" {
		run.halted = "Not started, because " + result.halt
		for _, other := range run.results {
			if other.State == taskPending {
				other.State, other.Summary = taskCancelled, run.halted
				run.touch(other)
			}
		}
		h.trySave(run)
	}
	if time.Since(run.saved) >= taskSaveInterval {
		h.trySave(run)
	}
}

func runningSummary(task string) string {
	switch task {
	case tasks.CheckUpdates:
		return "Looking for updates"
	case tasks.InstallUpdates:
		return "Looking for updates to install"
	case tasks.Restart:
		return "Restarting"
	case tasks.DiskSpace:
		return "Counting"
	case tasks.Compare:
		return "Asking"
	}
	return "Working"
}

// update changes a state that is running. With durable, it is on disk before
// this returns, or an error says why not.
func (h *taskHub) update(run *taskRun, s *taskState, durable bool, change func(*taskState)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(s)
	run.touch(s)
	if !durable {
		return nil
	}
	return h.save(run)
}

func (h *taskHub) finish(run *taskRun) {
	run.summary.State = execDone
	if slices.ContainsFunc(run.results, func(s *taskState) bool { return s.State == taskCancelled }) {
		run.summary.State = taskCancelled
	}
	run.summary.EndedAt = time.Now().UTC()
	close(run.changed)
	run.changed = make(chan struct{})
}

func (h *taskHub) wait() { h.wg.Wait() }

// interruptible counts the runs a restart of the daemon would interrupt.
func (h *taskHub) interruptible() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.runs {
		if slices.ContainsFunc(r.results, func(s *taskState) bool { return !s.ended() && !s.goesOn(r.summary.Task) }) {
			n++
		}
	}
	return n
}

func (h *taskHub) detail(id string) (taskDetail, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	run, ok := h.runs[id]
	if !ok {
		return taskDetail{}, false
	}
	d := taskDetail{taskSummary: run.summaryNow(), Results: make([]taskResult, len(run.results))}
	for i, s := range run.results {
		d.Results[i] = s.taskResult
	}
	return d, true
}

func (h *taskHub) list() []taskSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]taskSummary, 0, len(h.order))
	for _, id := range slices.Backward(h.order) {
		out = append(out, h.runs[id].summaryNow())
	}
	return out
}

// installed returns what the installation of updates by that background job
// came to, or "".
func (h *taskHub) installed(job int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, run := range h.runs {
		for _, s := range run.results {
			if s.Job == job && s.ended() {
				return s.Summary
			}
		}
	}
	return ""
}

var (
	errTaskOver      = errors.New("this task has already finished")
	errTaskUnstopped = errors.New("this cannot be stopped safely any more: it has begun on every server")
)

// stop cancels a run: servers that have not begun are left alone, and what can
// be stopped is.
func (h *taskHub) stop(id string) (found bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	run, ok := h.runs[id]
	if !ok {
		return false, nil
	}
	if run.summary.State != taskRunning {
		return true, errTaskOver
	}
	stoppable := !slices.Contains([]string{tasks.InstallUpdates, tasks.Restart, tasks.Service, tasks.OpenPort, tasks.ClosePort}, run.summary.Task)
	for _, s := range run.results {
		if s.State == taskPending {
			s.State, s.Summary = taskCancelled, "Not started"
			run.touch(s)
			stoppable = true
		}
	}
	if !stoppable {
		return true, errTaskUnstopped
	}
	run.cancel()
	h.trySave(run)
	return true, nil
}

// after returns the results that changed after number seq, in the order in
// which they did, the number of the last change, the run, and a channel that
// is closed on the next change.
func (h *taskHub) after(id string, seq int) (changes []taskState, summary taskSummary, changed <-chan struct{}, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	run, ok := h.runs[id]
	if !ok {
		return nil, taskSummary{}, nil, false
	}
	if seq > run.seq {
		seq = 0 // the last changes were not on disk when the daemon ended
	}
	for _, s := range run.results {
		if s.Seq > seq {
			changes = append(changes, *s)
		}
	}
	slices.SortFunc(changes, func(a, b taskState) int { return cmp.Compare(a.Seq, b.Seq) })
	return changes, run.summaryNow(), run.changed, true
}

// ---- on disk ----

func (h *taskHub) path(id string) string { return filepath.Join(h.dir, id+".json") }

func (h *taskHub) save(run *taskRun) error {
	data, err := json.Marshal(taskFile{Run: run.summary, Options: run.req, Results: run.results, Seq: run.seq})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(h.dir, ".task-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := fsx.Replace(tmp.Name(), h.path(run.summary.ID)); err != nil {
		return err
	}
	run.saved = time.Now()
	return nil
}

func (h *taskHub) trySave(run *taskRun) {
	if err := h.save(run); err != nil {
		logEndpoint("a task could not be recorded: %v", err)
	}
}

// evict forgets the oldest finished runs beyond maxKeptTasks.
func (h *taskHub) evict() {
	extra := len(h.order) - maxKeptTasks
	h.order = slices.DeleteFunc(h.order, func(id string) bool {
		if extra <= 0 || h.runs[id].summary.State == taskRunning {
			return false
		}
		extra--
		delete(h.runs, id)
		_ = os.Remove(h.path(id))
		return true
	})
}

// load reads the runs of earlier daemons. What goes on without the daemon is
// followed again; what depended on it has an unknown outcome.
func (h *taskHub) load() {
	h.mu.Lock()
	defer h.mu.Unlock()
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logEndpoint("the tasks of before could not be read: %v", err)
		}
		return
	}
	for _, entry := range entries {
		id, isRun := strings.CutSuffix(entry.Name(), ".json")
		if !isRun {
			continue
		}
		var file taskFile
		data, err := fsx.ReadFile(h.path(id))
		if err == nil {
			err = json.Unmarshal(data, &file)
		}
		if err == nil && (file.Run.ID != id || slices.Contains(file.Results, nil)) {
			err = errors.New("it is not a task")
		}
		if err != nil {
			logEndpoint("the task %s could not be read: %v", id, err)
			continue
		}
		h.runs[id] = &taskRun{summary: file.Run, req: file.Options, results: file.Results, seq: file.Seq, changed: make(chan struct{})}
		h.order = append(h.order, id)
	}
	slices.SortFunc(h.order, func(a, b string) int { return h.runs[a].summary.StartedAt.Compare(h.runs[b].summary.StartedAt) })
	for _, id := range h.order {
		run := h.runs[id]
		if run.summary.State != taskRunning {
			continue
		}
		goesOn := false
		for _, s := range run.results {
			switch {
			case s.ended():
			case s.goesOn(run.summary.Task):
				s.found, goesOn = true, true
				// Before anybody can ask for another one there.
				if needsServerAlone(run.summary.Task) && !h.alone[s.Server] {
					h.alone[s.Server], s.reserved = true, true
				}
			case s.State == taskPending:
				s.State, s.Summary = taskCancelled, "Not started, because fleet was stopped before"
				run.touch(s)
			default:
				s.State, s.Summary = tasks.Failed, "Fleet was stopped before it knew the outcome"
				run.touch(s)
			}
		}
		if goesOn {
			h.begin(run)
		} else {
			h.finish(run)
			h.trySave(run)
		}
	}
	h.evict()
}

// ---- handlers ----

func (a *API) handleTaskCatalog(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"tasks": tasks.Catalog()})
}

// taskRequest is what a task is started with.
type taskRequest struct {
	Task            string            `json:"task"`
	Servers         []string          `json:"servers"`
	Expr            string            `json:"expr"`
	All             bool              `json:"all"`
	Params          map[string]string `json:"params"`
	Confirm         bool              `json:"confirm"`
	RequireApproval bool              `json:"require_approval"`
	AtOnce          int               `json:"at_once"`
	StopOnFailure   bool              `json:"stop_on_failure"`
}

// readTask reads a request for a task and what it would run. When something is
// wrong with it, it answers and returns false.
func (a *API) readTask(w http.ResponseWriter, r *http.Request) (req taskRequest, task tasks.Task, params map[string]string, servers []string, commands []taskCommand, ok bool) {
	if !ReadJSON(w, r, &req) {
		return
	}
	task, found := tasks.Find(req.Task)
	if !found {
		badRequest(w, fmt.Sprintf("there is no task %q", req.Task))
		return
	}
	params, err := task.CheckParams(req.Params)
	switch {
	case err != nil:
		badRequest(w, err.Error())
		return
	case req.AtOnce < 0:
		badRequest(w, "at_once must be a number of servers, or 0 for all")
		return
	case req.RequireApproval && !stageable(task.ID, params):
		badRequest(w, "this task cannot wait for an approval")
		return
	case req.RequireApproval && req.StopOnFailure:
		badRequest(w, "what waits for an approval cannot stop on a failure")
		return
	}
	if servers, ok = a.execTargets(w, execRequest{Servers: req.Servers, Expr: req.Expr, All: req.All}); !ok {
		return
	}
	if commands, err = a.taskCommands(task.ID, servers, params); err != nil {
		a.failed(w, err)
		return req, task, params, servers, nil, false
	}
	return req, task, params, servers, commands, true
}

// handleTaskPreview says what a task would run. It asks no server and starts
// nothing.
func (a *API) handleTaskPreview(w http.ResponseWriter, r *http.Request) {
	_, _, _, _, commands, ok := a.readTask(w, r)
	if !ok {
		return
	}
	for i := range commands {
		commands[i].Command = a.redactText(commands[i].Command)
	}
	writeJSON(w, map[string]any{"commands": commands})
}

func (a *API) handleTaskStart(w http.ResponseWriter, r *http.Request) {
	req, task, params, servers, commands, ok := a.readTask(w, r)
	if !ok {
		return
	}
	question := ""
	for _, one := range commands {
		command := one.Command
		var refusal *PolicyError
		if err := a.opts.Policy(a.app.ConfigDir, command); err == nil {
			continue
		} else if !errors.As(err, &refusal) || !refusal.Confirm {
			a.refusedByPolicy(w, command, req.Confirm)
			return
		}
		question = policyWords(refusal)
	}
	if question = strings.TrimSpace(task.Confirm + " " + question); question != "" && !req.Confirm {
		WriteError(w, http.StatusConflict, "confirm-required", question, "")
		return
	}
	if req.Params == nil {
		req.Params = map[string]string{}
	}
	id, err := a.tasks.start(taskSummary{Task: task.ID, Title: taskTitle(task, params), Params: req.Params},
		taskOptions{Params: params, Confirm: req.Confirm, RequireApproval: req.RequireApproval, AtOnce: req.AtOnce, StopOnFailure: req.StopOnFailure}, servers)
	switch {
	case errors.Is(err, errTasksBusy):
		WriteError(w, http.StatusTooManyRequests, "busy", err.Error(), "")
	case err != nil:
		WriteError(w, http.StatusInternalServerError, "internal", err.Error(), "")
	default:
		writeJSON(w, map[string]string{"id": id})
	}
}

// taskTitle names a run by what it does.
func taskTitle(task tasks.Task, params map[string]string) string {
	switch task.ID {
	case tasks.Service:
		return strings.ToUpper(params["action"][:1]) + params["action"][1:] + " " + serviceTitle(params["unit"])
	case tasks.OpenPort:
		return "Open port " + portTitle(params["port"])
	case tasks.ClosePort:
		return "Close port " + portTitle(params["port"])
	}
	return task.Title
}

func serviceTitle(unit string) string { return strings.TrimSuffix(unit, ".service") }

// portTitle leaves out that a port is a TCP port, as most are.
func portTitle(port string) string { return strings.TrimSuffix(port, "/tcp") }

func unknownTask(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "not-found", "this task is not known any more", "")
}

func (a *API) handleTaskGet(w http.ResponseWriter, r *http.Request) {
	detail, ok := a.tasks.detail(r.URL.Query().Get("id"))
	if !ok {
		unknownTask(w)
		return
	}
	writeJSON(w, detail)
}

func (a *API) handleTaskRuns(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"runs": a.tasks.list()})
}

func (a *API) handleTaskCancel(w http.ResponseWriter, r *http.Request) {
	switch found, err := a.tasks.stop(r.URL.Query().Get("id")); {
	case !found:
		unknownTask(w)
	case err != nil:
		WriteError(w, http.StatusConflict, "conflict", err.Error(), "")
	default:
		writeJSON(w, map[string]string{"status": "cancelling"})
	}
}

// streamAfter is the number of the last event a client has.
func streamAfter(r *http.Request) int {
	after := 0
	for _, v := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if n, err := strconv.Atoi(v); err == nil {
			after = max(after, n)
		}
	}
	return after
}

func (a *API) handleTaskStream(w http.ResponseWriter, r *http.Request) {
	id, sent := r.URL.Query().Get("id"), streamAfter(r)
	if _, _, _, ok := a.tasks.after(id, sent); !ok {
		unknownTask(w)
		return
	}
	send, ping := webui.AppSSE(w)
	heartbeat := time.NewTicker(webui.SSEHeartbeat)
	defer heartbeat.Stop()
	for {
		changes, summary, changed, ok := a.tasks.after(id, sent)
		if !ok {
			return
		}
		for _, s := range changes {
			sent = s.Seq
			if !send("result", strconv.Itoa(s.Seq), s.taskResult) {
				return
			}
		}
		if summary.State != taskRunning {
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
