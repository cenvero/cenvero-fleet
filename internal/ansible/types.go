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

	"github.com/cenvero/fleet/internal/runs"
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

// Runs, their events and where they are kept are those of internal/runs, which
// Fleet's own playbooks use too.
type (
	Run          = runs.Run
	Recap        = runs.Recap
	Event        = runs.Event
	Play         = runs.Play
	Task         = runs.Task
	Result       = runs.Result
	Output       = runs.Output
	Detail       = runs.Detail
	PlayDetail   = runs.PlayDetail
	TaskDetail   = runs.TaskDetail
	ActiveRun    = runs.ActiveRun
	ConfirmError = runs.ConfirmError
	DeniedError  = runs.DeniedError
	LastRun      = runs.LastRun
)

// States of a run.
const (
	StateWaiting     = runs.StateWaiting
	StateRunning     = runs.StateRunning
	StateSucceeded   = runs.StateSucceeded
	StateFailed      = runs.StateFailed
	StateCanceled    = runs.StateCanceled
	StateRejected    = runs.StateRejected
	StateExpired     = runs.StateExpired
	StateError       = runs.StateError
	StateInterrupted = runs.StateInterrupted
)

// Statuses of one task on one server.
const (
	StatusOK          = runs.StatusOK
	StatusChanged     = runs.StatusChanged
	StatusFailed      = runs.StatusFailed
	StatusSkipped     = runs.StatusSkipped
	StatusUnreachable = runs.StatusUnreachable
)

// Event types.
const (
	EventRun    = runs.EventRun
	EventPlay   = runs.EventPlay
	EventTask   = runs.EventTask
	EventResult = runs.EventResult
	EventOutput = runs.EventOutput
)

// Sources of a run.
const (
	SourceCLI = runs.SourceCLI
	SourceApp = runs.SourceApp
)

var (
	ErrNoRun        = runs.ErrNoRun
	ErrBusy         = runs.ErrBusy
	ErrClosed       = runs.ErrClosed
	ErrNotStoppable = runs.ErrNotStoppable
)

// Finished reports whether a run in state will not change any more.
func Finished(state string) bool { return runs.Finished(state) }

// mustJSON is for values that cannot fail to encode.
func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
