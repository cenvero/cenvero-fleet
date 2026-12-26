// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package jobs starts, follows and stops background jobs, for `fleet job` and for
// the apps. What a job is on its server, and where the jobs are recorded, is in
// core/jobs.go.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
)

// ErrWindows: the launcher and every status probe are POSIX shell; a Windows
// agent runs commands through cmd.exe, where they cannot work.
var ErrWindows = errors.New("background jobs are not supported on Windows servers")

// Secret is a stored secret a job is given as a variable.
type Secret struct {
	Name  string // of the variable
	Value string // never shown
	Shown string // "VAR=@name"
}

// Exec runs the commands of the job engine on servers; they end with ctx.
func Exec(ctx context.Context, app *core.App) core.ExecFunc {
	return func(server, command string) (string, int, error) {
		res, err := app.ExecCommandContext(ctx, server, command)
		if err != nil {
			return "", 0, err
		}
		return res.Stdout, res.ExitCode, nil
	}
}

// Start launches a job. The caller has checked its command against the command
// policy. A record comes with an error, too, when the job may have started.
func Start(ctx context.Context, app *core.App, spec core.JobSpec, secrets []Secret) (core.JobRecord, core.ExecEnvDelivery, error) {
	// Record the server under its own name, not however it was typed.
	server, err := app.GetServer(spec.Server)
	if err != nil {
		return core.JobRecord{}, core.ExecEnvNone, err
	}
	if strings.EqualFold(server.Observed.OS, "windows") {
		return core.JobRecord{}, core.ExecEnvNone, fmt.Errorf("%w (%s): use `fleet exec`", ErrWindows, server.Name)
	}
	spec.Server = server.Name
	if spec.Shown == "" {
		spec.Shown = spec.Command
	}
	label := ""
	if spec.Task, _ = tasks.Identify(spec.Shown); spec.Task != "" {
		label = fmt.Sprintf("task=%q ", spec.Task)
	}
	values := make([]string, 0, len(secrets))
	if len(secrets) > 0 {
		env := maps.Clone(spec.Input.Env)
		if env == nil {
			env = map[string]string{}
		}
		for _, s := range secrets {
			env[s.Name] = s.Value
			spec.Secrets = append(spec.Secrets, s.Shown)
			values = append(values, s.Value)
		}
		spec.Input.Env = env
	}
	// Audit before launching: the job runs detached for as long as it takes,
	// and what was started must be on record either way.
	_ = app.Audit("job.run.start", server.Name, label+fmt.Sprintf("name=%q command=%q", strings.TrimSpace(spec.Name), core.RedactForAudit(app.ConfigDir, spec.Shown)))
	rec, delivery, err := app.StartJob(ctx, spec)
	if err != nil {
		// Defence in depth: never let a value slip out via an error.
		if msg := core.MaskValues(err.Error(), values); msg != err.Error() {
			err = maskedError{msg: msg, err: err}
		}
	}
	_ = app.Audit("job.run", server.Name, label+startDetails(app.ConfigDir, rec, err))
	return rec, delivery, err
}

// maskedError is an error whose text quoted a secret.
type maskedError struct {
	msg string
	err error
}

func (e maskedError) Error() string { return e.msg }

// Unwrap keeps the kind of the error; its text must not be printed.
func (e maskedError) Unwrap() error { return e.err }

// startDetails records how a launch ended: the job's id and log when it started
// (or may have), and the error, redacted like the command, when it did not.
func startDetails(configDir string, rec core.JobRecord, err error) string {
	switch {
	case err == nil:
		return fmt.Sprintf("id=%d started log=%s", rec.ID, rec.Logfile)
	case rec.ID != 0:
		return fmt.Sprintf("id=%d may_have_started log=%s error=%q", rec.ID, rec.Logfile, core.RedactForAudit(configDir, err.Error()))
	default:
		return fmt.Sprintf("not_started error=%q", core.RedactForAudit(configDir, err.Error()))
	}
}

// ---- the output ----

// LogSecrets returns the values to hide in the log of a job, as the stored
// secrets it was given are now, and the names of those that are gone.
func LogSecrets(configDir string, rec core.JobRecord) (values, gone []string, err error) {
	store := core.NewSecretStore(configDir)
	metas, err := store.List()
	if len(rec.Secrets) == 0 || err != nil {
		return nil, nil, err
	}
	for _, ref := range rec.Secrets {
		_, name, _ := strings.Cut(ref, "=@")
		if !slices.ContainsFunc(metas, func(m core.SecretMeta) bool { return m.Name == name }) {
			gone = append(gone, name)
			continue
		}
		value, err := store.Get(name)
		if err != nil {
			return nil, nil, err
		}
		values = append(values, value)
	}
	return values, gone, nil
}

// MaxHeldLine bounds the unfinished line a Mask keeps back.
const MaxHeldLine = 64 << 10

// Mask passes a job's output through the operator's redaction patterns and hides
// secrets. The output arrives in pieces, so while there is anything to hide an
// unfinished last line waits for its end: a secret cut in two by a read would
// match no pattern.
type Mask struct {
	store  *core.RedactStore
	values []string
	held   string
}

// NewMask hides values and what the patterns of store match.
func NewMask(store *core.RedactStore, values []string) *Mask {
	return &Mask{store: store, values: values}
}

// Add takes the next piece of output and returns what can be shown now.
func (m *Mask) Add(s string) string {
	if len(m.store.Patterns()) == 0 && !m.store.DefaultsEnabled() && len(m.values) == 0 {
		return s
	}
	s = m.held + s
	end := strings.LastIndexByte(s, '\n') + 1
	if len(s)-end > MaxHeldLine {
		end = len(s)
	}
	m.held = s[end:]
	return m.show(s[:end])
}

// Chunk is Add for a piece of a job's log. Its last line does not wait for the
// next one when it is known to be whole.
func (m *Mask) Chunk(chunk core.JobLogChunk) string {
	text := m.Add(chunk.Output)
	if chunk.WholeLine {
		text += m.Rest()
	}
	return text
}

// Rest returns what was held back, once there is no more output.
func (m *Mask) Rest() string {
	held := m.held
	m.held = ""
	return m.show(held)
}

// Held is how many bytes of the log are held back. A byte that is not UTF-8
// arrives as U+FFFD, which has three.
func (m *Mask) Held() int64 {
	return int64(len(m.held) - 2*strings.Count(m.held, "\uFFFD"))
}

func (m *Mask) show(s string) string {
	return m.store.Redact(core.MaskValues(s, m.values))
}

// Follow reads the log of a job from offset from (-1 for its end) until the job
// is over, and calls each with every piece. After a read that failed it goes on
// if trouble, when set, returns true. poll is the time between two reads.
func Follow(ctx context.Context, store *core.JobStore, exec core.ExecFunc, id int, from int64, poll time.Duration,
	each func(chunk core.JobLogChunk) error, trouble func(error) bool) (core.JobRecord, error) {
	offset := from
	var refused error
	read := func() (core.JobRecord, core.JobLogChunk, error) {
		rec, chunk, err := store.ReadLog(exec, id, offset)
		if err != nil {
			return rec, chunk, err
		}
		if refused = each(chunk); refused != nil {
			return rec, chunk, refused
		}
		offset = chunk.Next
		return rec, chunk, nil
	}
	pause := func() bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(poll):
			return true
		}
	}
	for {
		before := offset
		rec, chunk, err := read()
		if ctx.Err() != nil {
			return rec, ctx.Err() // any error is the call it cut short
		}
		if err != nil {
			if refused == nil && trouble != nil && trouble(err) && pause() {
				continue
			}
			return rec, err
		}
		if chunk.More && chunk.Next != before {
			continue // more is already there: read on without waiting
		}
		if rec.Status == core.JobRunning {
			// A read only spots a finish; the cheap probe also spots a
			// job that can never finish, so following one doesn't hang.
			if checked, cerr := store.Check(exec, id); cerr == nil {
				rec = checked
			}
		}
		if rec.Status != core.JobRunning {
			// What the job wrote before it ended may have come after the
			// last read.
			for {
				before := offset
				_, chunk, err := read()
				if err != nil || !chunk.More || chunk.Next == before {
					return rec, refused
				}
			}
		}
		if !pause() {
			return rec, ctx.Err()
		}
	}
}

// ---- the end ----

var (
	// ErrOver: the job has ended by itself.
	ErrOver = errors.New("the job is over already")
	// ErrUpdates: a package manager that is stopped halfway leaves a server that
	// needs repair.
	ErrUpdates = errors.New("this installs updates, and stopping that halfway could break the server")
	// ErrUnknownProcess: a job of a fleet that did not record it.
	ErrUnknownProcess = errors.New("fleet does not know the process of this job, so it cannot stop it")
)

// Stop ends a job with everything it started, and nothing else on the server, and
// records that a person did. A job that turns out to have ended by itself is
// returned as it ended.
func Stop(ctx context.Context, app *core.App, id int) (core.JobRecord, error) {
	store := app.Jobs()
	rec, err := store.Get(id)
	switch {
	case err != nil:
		return rec, err
	case rec.Status != core.JobRunning:
		return rec, ErrOver
	case rec.Task == tasks.InstallUpdates:
		return rec, ErrUpdates
	case rec.PID <= 1:
		return rec, ErrUnknownProcess
	}
	_ = app.Audit("job.stop.start", rec.Server, fmt.Sprintf("id=%d", id))
	began := time.Now()
	err = serverwork.Worker{Ctx: ctx, App: app}.EndJob(ctx, id)
	details := fmt.Sprintf("id=%d", id)
	if err != nil {
		details += fmt.Sprintf(" error=%q", core.RedactForAudit(app.ConfigDir, err.Error()))
	}
	_ = app.Audit("job.stop", rec.Server, details)
	if err != nil {
		return rec, err
	}
	// It may have ended by itself in the meantime. An end by a signal was ours.
	if checked, err := store.Check(Exec(ctx, app), id); err == nil && checked.Status == core.JobDone && checked.ExitCode <= 128 {
		return checked, nil
	}
	return store.Stopped(id, app.Operator(), began)
}
