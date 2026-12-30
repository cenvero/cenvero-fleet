// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package runs keeps the runs of playbooks, Fleet's own (internal/playbook) and
// Ansible's (internal/ansible): what a run and its events look like, where they
// are on disk, how they are followed, stopped and approved, and the list of
// folders playbooks are looked for in.
package runs

import (
	"slices"
	"time"
)

// Sources of a run.
const (
	SourceCLI = "cli"
	SourceApp = "app"
)

// States of a run.
const (
	StateWaiting     = "waiting"     // for approval
	StateRunning     = "running"     //
	StateAsking      = "asking"      // it goes on once a person has answered its Question
	StateSucceeded   = "succeeded"   // no server failed
	StateFailed      = "failed"      // a task failed or a server was unreachable
	StateCanceled    = "canceled"    //
	StateRejected    = "rejected"    // the approval was refused
	StateExpired     = "expired"     // nobody approved it in time
	StateError       = "error"       // Ansible could not run the playbook at all
	StateInterrupted = "interrupted" // the fleet process running it went away
)

// Finished reports whether a run in state will not change any more.
func Finished(state string) bool { return state != StateWaiting && !Active(state) }

// Active reports whether a process is working on a run in state.
func Active(state string) bool { return state == StateRunning || state == StateAsking }

// Statuses of one task on one server.
const (
	StatusOK          = "ok"
	StatusChanged     = "changed"
	StatusFailed      = "failed"
	StatusSkipped     = "skipped"
	StatusUnreachable = "unreachable"
	// StatusRunning: the task has begun there. Only Fleet's own playbooks say
	// so; the result that follows takes its place.
	StatusRunning = "running"
)

// Run is one run without its tasks.
type Run struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Playbook string `json:"playbook"` // absolute
	Name     string `json:"name"`     // relative to the project
	Project  string `json:"project"`  // the folder it ran in
	// Digest is the SHA-256 of the project folder's content, "" with
	// DigestNote saying why when it was too large to compute.
	Digest      string     `json:"digest,omitempty"`
	DigestNote  string     `json:"digest_note,omitempty"`
	Servers     []string   `json:"servers"`
	Check       bool       `json:"check"`
	Diff        bool       `json:"diff"`
	Options     []string   `json:"options"` // the other options, as on the command line, redacted
	RequestedBy string     `json:"requested_by"`
	Source      string     `json:"source"` // "cli" or "app"
	ApprovalID  string     `json:"approval_id,omitempty"`
	ApprovedBy  string     `json:"approved_by,omitempty"`
	Ansible     string     `json:"ansible_version,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	DurationMS  int64      `json:"duration_ms"`
	ExitCode    *int       `json:"exit_code,omitempty"`
	Error       string     `json:"error,omitempty"`
	Recap       []Recap    `json:"recap"`
	// CurrentTask names the task a running run is at.
	CurrentTask string `json:"current_task,omitempty"`
	// Truncated: the run had more output than is kept. The recap is complete.
	Truncated bool `json:"truncated,omitempty"`

	// Only runs of Fleet's own playbooks have these.
	Title    string    `json:"title,omitempty"`
	OnFail   string    `json:"on_fail,omitempty"` // "stop" or "rollback"
	Inputs   []Input   `json:"inputs,omitzero"`
	Question *Question `json:"question,omitempty"` // while State is StateAsking
}

// Input is a value a run was given, as it may be shown.
type Input struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Question is what a run waits for an answer to.
type Question struct {
	ID      int      `json:"id"` // counts the questions of a run, from 1
	Text    string   `json:"text"`
	Servers []string `json:"servers"`
}

// Recap is the outcome on one server.
type Recap struct {
	Server      string `json:"server"`
	Status      string `json:"status"` // ok, changed, failed, unreachable or skipped; "" while running
	OK          int    `json:"ok"`     // includes the changed ones, as in Ansible's recap
	Changed     int    `json:"changed"`
	Failed      int    `json:"failed"`
	Skipped     int    `json:"skipped"`
	Unreachable int    `json:"unreachable"`
	Ignored     int    `json:"ignored"`
	Rescued     int    `json:"rescued"`
}

// Settle derives the status from the counts.
func (r *Recap) Settle() {
	switch {
	case r.Unreachable > 0:
		r.Status = StatusUnreachable
	case r.Failed > 0:
		r.Status = StatusFailed
	case r.Changed > 0:
		r.Status = StatusChanged
	default:
		r.Status = StatusOK
	}
}

// SettleSteps is Settle for Fleet's own playbooks, which also say when nothing
// at all was done on a server, for example because the run ended before.
func (r *Recap) SettleSteps() {
	if r.Settle(); r.Status == StatusOK && r.OK == 0 && r.Skipped > 0 {
		r.Status = StatusSkipped
	}
}

// Event types.
const (
	EventRun    = "run"    // the run changed: Run
	EventPlay   = "play"   // a play began: Play
	EventTask   = "task"   // a task began: Task
	EventResult = "result" // a task ended on a server: Result
	EventOutput = "output" // anything else Ansible printed: Output
)

// Event is one step of a run. Events are numbered from 1 without gaps.
type Event struct {
	Seq    int       `json:"seq"`
	At     time.Time `json:"at"`
	Type   string    `json:"type"`
	Run    *Run      `json:"run,omitempty"`
	Play   *Play     `json:"play,omitempty"`
	Task   *Task     `json:"task,omitempty"`
	Result *Result   `json:"result,omitempty"`
	Output *Output   `json:"output,omitempty"`
}

// Play is one play of a playbook.
type Play struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Task is one task of a play.
type Task struct {
	ID      int    `json:"id"`
	Play    int    `json:"play"`
	Name    string `json:"name"`
	Action  string `json:"action,omitempty"` // the module, once a result has told it
	Path    string `json:"path,omitempty"`   // file:line, relative to the project
	Handler bool   `json:"handler,omitempty"`
}

// Result is the outcome of a task on a server. Its texts are redacted and
// bounded.
type Result struct {
	Task   int    `json:"task"`
	Server string `json:"server"`
	Status string `json:"status"`
	// Ignored: the task failed, but the playbook went on (ignore_errors, or a
	// rescue section).
	Ignored    bool   `json:"ignored,omitempty"`
	Action     string `json:"action,omitempty"`
	Message    string `json:"message,omitempty"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Diff       string `json:"diff,omitempty"`
	Items      int    `json:"items,omitempty"` // of a loop
	Hidden     bool   `json:"hidden,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	// Undo says what became of taking the change back, once that was tried.
	Undo *Undo `json:"undo,omitempty"`
	// Detail is the technical side of a failure for the command line.
	Detail string `json:"-"`
}

// What became of undoing a change.
const (
	Undone     = "undone"
	UndoFailed = "failed"
	UndoNone   = "none" // there is no way back from it
)

// Undo is the outcome of undoing what a task changed on a server.
type Undo struct {
	Status  string `json:"status"`
	Message string `json:"message"`

	// The technical side, for the command line.
	ExitCode int    `json:"-"`
	Stderr   string `json:"-"`
	Detail   string `json:"-"`
}

// Output is text from Ansible that belongs to no task, such as a warning.
type Output struct {
	Stream string `json:"stream"` // stdout or stderr
	Text   string `json:"text"`
}

// Detail is a run with everything that happened in it.
type Detail struct {
	Run
	Plays   []PlayDetail `json:"plays"`
	Output  []Output     `json:"output"`
	LastSeq int          `json:"last_seq"`
	// Requested is what will run, while State is StateWaiting.
	Requested *Requested `json:"requested,omitempty"`
}

// PlayDetail is a play with its tasks.
type PlayDetail struct {
	Play
	Tasks []TaskDetail `json:"tasks"`
}

// TaskDetail is a task with its result on every server so far.
type TaskDetail struct {
	Task
	StartedAt time.Time `json:"started_at"`
	Results   []Result  `json:"results"`
}

// Fold rebuilds a run's detail from its events. With latest set a result takes
// the place of an earlier one for the same task and server, and the recap is
// what the results come to; without it, both are as the program that ran the
// playbook reported them.
func Fold(run Run, events []Event, latest bool) Detail {
	d := Detail{Run: run, Plays: []PlayDetail{}, Output: []Output{}}
	tasks := map[int][2]int{} // task id -> where it is
	for _, e := range events {
		d.LastSeq = e.Seq
		switch {
		case e.Play != nil:
			d.Plays = append(d.Plays, PlayDetail{Play: *e.Play, Tasks: []TaskDetail{}})
		case e.Task != nil && len(d.Plays) > 0:
			play := &d.Plays[len(d.Plays)-1]
			tasks[e.Task.ID] = [2]int{len(d.Plays) - 1, len(play.Tasks)}
			play.Tasks = append(play.Tasks, TaskDetail{Task: *e.Task, StartedAt: e.At, Results: []Result{}})
		case e.Result != nil:
			at, ok := tasks[e.Result.Task]
			if !ok {
				continue
			}
			task := &d.Plays[at[0]].Tasks[at[1]]
			if task.Action == "" {
				task.Action = e.Result.Action
			}
			if latest {
				if i := slices.IndexFunc(task.Results, func(r Result) bool { return r.Server == e.Result.Server }); i >= 0 {
					task.Results[i] = *e.Result
					continue
				}
			}
			task.Results = append(task.Results, *e.Result)
		case e.Output != nil:
			d.Output = append(d.Output, *e.Output)
		}
	}
	if latest {
		if Finished(run.State) {
			for _, r := range d.open() {
				*r = NotFinished(*r)
			}
		}
		d.Recap = d.recap()
	} else {
		markIgnored(&d)
	}
	return d
}

// open returns the results that say that a task is still going on.
func (d *Detail) open() []*Result {
	var open []*Result
	for p := range d.Plays {
		for t := range d.Plays[p].Tasks {
			results := d.Plays[p].Tasks[t].Results
			for i := range results {
				if results[i].Status == StatusRunning {
					open = append(open, &results[i])
				}
			}
		}
	}
	return open
}

// NotFinished is what a task that was going on when its run ended came to.
func NotFinished(r Result) Result {
	r.Status, r.Message = StatusFailed, "Fleet ended before this was done, so its outcome is not known"
	return r
}

// recap counts the results, for every server of the run.
func (d *Detail) recap() []Recap {
	recap := make([]Recap, len(d.Servers))
	at := map[string]*Recap{}
	for i, server := range d.Servers {
		recap[i].Server = server
		at[server] = &recap[i]
	}
	for _, play := range d.Plays {
		for _, task := range play.Tasks {
			for _, r := range task.Results {
				if at[r.Server] != nil {
					at[r.Server].Count(r)
				}
			}
		}
	}
	if Finished(d.State) {
		for i := range recap {
			recap[i].SettleSteps()
		}
	}
	return recap
}

// Count adds a result to the counts.
func (r *Recap) Count(result Result) {
	switch result.Status {
	case StatusOK:
		r.OK++
	case StatusChanged:
		r.OK++
		r.Changed++
	case StatusSkipped:
		r.Skipped++
	case StatusUnreachable:
		r.Unreachable++
	case StatusFailed:
		if result.Ignored {
			r.Ignored++
			r.OK++
		} else {
			r.Failed++
		}
	}
}

// markIgnored finds out which failures the playbook went on after. Ansible
// tells only how many there were on each server; they are the first ones, as a
// failure that counts is a server's last.
func markIgnored(d *Detail) {
	left := map[string]int{}
	for _, r := range d.Recap {
		left[r.Server] = r.Ignored + r.Rescued
	}
	for p := range d.Plays {
		for t := range d.Plays[p].Tasks {
			results := d.Plays[p].Tasks[t].Results
			for i := range results {
				if results[i].Status == StatusFailed && left[results[i].Server] > 0 {
					left[results[i].Server]--
					results[i].Ignored = true
				}
			}
		}
	}
}
