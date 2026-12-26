// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package ansible runs the user's own, unmodified Ansible through Fleet.
//
// Fleet contains no Ansible code. ansible-playbook is a program of the user,
// started as a separate process, and only its documented interfaces for other
// programs are used: the ssh connection's ssh_executable option, which names a
// program with ssh's command line (package entry), an inventory executable that
// prints JSON, environment variables, and a stdout callback that ships with
// Ansible's own collections and prints JSON lines.
//
// The run is what policy, token scope and approval are decided for: the code
// Ansible generates for each task cannot be judged command by command. A run
// has an id, and the ssh program serves only commands of a live run, on that
// run's servers (see ticket.go).
package ansible

import (
	"encoding/json"
	"time"
)

// Request is what `fleet ansible run` and the app ask for.
type Request struct {
	Playbook string `json:"playbook"`
	// The targets: named servers, the servers matching a tag expression, or
	// all of them. Exactly one is given.
	Servers []string `json:"servers,omitempty"`
	Group   string   `json:"group,omitempty"`
	All     bool     `json:"all,omitempty"`

	Check     bool     `json:"check,omitempty"`
	Diff      bool     `json:"diff,omitempty"`
	Limit     string   `json:"limit,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	SkipTags  []string `json:"skip_tags,omitempty"`
	ExtraVars []string `json:"extra_vars,omitempty"` // as after -e: k=v, JSON or @file

	Become     bool   `json:"become,omitempty"`
	BecomeUser string `json:"become_user,omitempty"`
	Forks      int    `json:"forks,omitempty"`
	Verbosity  int    `json:"verbosity,omitempty"`
	StartAt    string `json:"start_at_task,omitempty"`
	Pipelining bool   `json:"pipelining,omitempty"`

	// The passwords are never stored. The *Secret fields name values in
	// Fleet's secret store instead, and are what an approval can hold.
	BecomePassword       string `json:"-"`
	VaultPassword        string `json:"-"`
	BecomePasswordSecret string `json:"become_password_secret,omitempty"`
	VaultPasswordSecret  string `json:"vault_password_secret,omitempty"`
	VaultPasswordFile    string `json:"vault_password_file,omitempty"`
}

// States of a run.
const (
	StateWaiting     = "waiting"     // for approval
	StateRunning     = "running"     //
	StateSucceeded   = "succeeded"   // no server failed
	StateFailed      = "failed"      // a task failed or a server was unreachable
	StateCanceled    = "canceled"    //
	StateRejected    = "rejected"    // the approval was refused
	StateExpired     = "expired"     // nobody approved it in time
	StateError       = "error"       // Ansible could not run the playbook at all
	StateInterrupted = "interrupted" // the fleet process running it went away
)

// Finished reports whether a run in state will not change any more.
func Finished(state string) bool { return state != StateWaiting && state != StateRunning }

// Statuses of one task on one server.
const (
	StatusOK          = "ok"
	StatusChanged     = "changed"
	StatusFailed      = "failed"
	StatusSkipped     = "skipped"
	StatusUnreachable = "unreachable"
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
}

// Recap is the outcome on one server.
type Recap struct {
	Server      string `json:"server"`
	Status      string `json:"status"` // ok, changed, failed or unreachable; "" while running
	OK          int    `json:"ok"`     // includes the changed ones, as in Ansible's recap
	Changed     int    `json:"changed"`
	Failed      int    `json:"failed"`
	Skipped     int    `json:"skipped"`
	Unreachable int    `json:"unreachable"`
	Ignored     int    `json:"ignored"`
	Rescued     int    `json:"rescued"`
}

func (r *Recap) settle() {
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

// fold rebuilds a run's detail from its events.
func fold(run Run, events []Event) Detail {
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
			task.Results = append(task.Results, *e.Result)
		case e.Output != nil:
			d.Output = append(d.Output, *e.Output)
		}
	}
	markIgnored(&d)
	return d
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

// mustJSON is for values that cannot fail to encode.
func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
