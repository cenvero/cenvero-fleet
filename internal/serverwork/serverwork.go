// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package serverwork is about what goes on at a server without Fleet: updates
// that are being installed, and a restart. It finds them, follows them and says
// what came of them. The apps' tasks (internal/appapi) and Fleet's own playbooks
// (internal/playbook) use it.
package serverwork

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

// Times are the waiting times, shorter in tests.
type Times struct {
	// Poll is the time between two looks at an installation, at first; it
	// grows to MaxPoll.
	Poll, MaxPoll time.Duration
	// Silence is how long a server on which updates are installed may be out
	// of reach before nobody waits for it any more.
	Silence time.Duration
	// RestartPoll is the time between two looks whether a server is back, and
	// RestartLimit how long it has for it.
	RestartPoll, RestartLimit time.Duration
	// Answer is how long a server has to answer such a look.
	Answer time.Duration
}

// DefaultTimes are the ones for real servers.
var DefaultTimes = Times{
	Poll: time.Second, MaxPoll: 5 * time.Second, Silence: 24 * time.Hour,
	RestartPoll: 3 * time.Second, RestartLimit: 10 * time.Minute, Answer: 20 * time.Second,
}

// NoAnswer is said of a server that cannot be reached.
const NoAnswer = "No answer"

// NoAnswerSince is said of one that has not come back.
const NoAnswerSince = "No answer since the restart"

// Worker looks at servers until its context ends.
type Worker struct {
	Ctx   context.Context
	App   *core.App
	Times Times
	// Clean takes out of a text what must not be shown.
	Clean func(string) string
	// Progress, when set, is told how much of an installation is done, from 0 to
	// 1, when the package manager says it.
	Progress func(float64)
}

// Outcome is what came of something on a server.
type Outcome struct {
	tasks.Result
	// Unknown: nobody waits for it any more, or its outcome was lost. It may
	// still go on.
	Unknown bool
	// Stopped: the worker's context ended first.
	Stopped bool
}

func failed(summary, details string) Outcome {
	return Outcome{Result: tasks.Result{State: tasks.Failed, Summary: summary, Details: tasks.Details(details)}}
}

func lost(summary, details string) Outcome {
	o := failed(summary, details)
	o.Unknown = true
	return o
}

// Pause waits, and returns false when the context ends first.
func (w Worker) Pause(d time.Duration) bool {
	select {
	case <-w.Ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Exec returns the function with which jobs are looked at.
func (w Worker) Exec() core.ExecFunc {
	return func(server, command string) (string, int, error) {
		ctx, cancel := context.WithTimeout(w.Ctx, 6*w.Times.Answer)
		defer cancel()
		r, err := w.App.ExecCommandContext(ctx, server, command)
		return r.Stdout, r.ExitCode, err
	}
}

// WhyNoAnswer says in a few words why a server could not be asked.
func WhyNoAnswer(text string) string {
	lower := strings.ToLower(text)
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(lower, p) })
	}
	switch {
	case has("host key"):
		return "Its identity has changed, so fleet did not connect"
	case has("too old"):
		return "Needs a newer agent"
	case has("unable to authenticate", "unauthorized", "forbidden"):
		return "It did not let fleet in"
	case has("dial", "refused", "timeout", "timed out", "deadline", "unreachable", "no route", "not connected", "eof", "reset by", "broken pipe", "closed", "no such host", "connection"):
		return NoAnswer
	}
	return "The agent reported an error"
}

// Duration writes a time as people say it.
func Duration(d time.Duration) string {
	seconds := max(int(d.Round(time.Second)/time.Second), 1)
	switch {
	case seconds == 1:
		return "1 second"
	case seconds < 120:
		return fmt.Sprintf("%d seconds", seconds)
	}
	return fmt.Sprintf("%d minutes", (seconds+30)/60)
}

// ---- restart ----

// BootID asks a server which start of its system this is.
func (w Worker) BootID(server, goos string) (string, error) {
	ctx, cancel := context.WithTimeout(w.Ctx, w.Times.Answer)
	defer cancel()
	r, err := w.App.ExecCommandContext(ctx, server, tasks.BootID(goos))
	if err != nil {
		return "", err
	}
	id := tasks.ReadBootID(r.Stdout)
	if id == "" {
		return "", errors.New("the server does not say when it was started: " + strings.TrimSpace(r.Stderr))
	}
	return id, nil
}

// AwaitRestart waits until a server runs another start of its system than boot.
// That it answers proves nothing: it does so until it goes down. resumed says
// that the restart was begun by a process that has ended, so that the server
// may be back for long.
func (w Worker) AwaitRestart(server, goos, boot string, began time.Time, resumed bool, details string) Outcome {
	deadline := began.Add(w.Times.RestartLimit)
	if grace := time.Now().Add(w.Times.RestartLimit / 20); resumed && grace.After(deadline) {
		deadline = grace
	}
	answered := false
	for first := true; ; first = false {
		if !first || !resumed {
			if !w.Pause(w.Times.RestartPoll) {
				return Outcome{Stopped: true, Unknown: true}
			}
		}
		now, err := w.BootID(server, goos)
		if answered = err == nil; answered && !tasks.SameBoot(now, boot) {
			if resumed && first {
				return Outcome{Result: tasks.Result{State: tasks.Done, Summary: "Back"}}
			}
			return Outcome{Result: tasks.Result{State: tasks.Done, Summary: "Back after " + Duration(time.Since(began))}}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if answered {
		return failed("It did not restart", details)
	}
	return failed(NoAnswerSince, details)
}

// ---- jobs ----

// InstallingOn returns the background job that installs updates on a server
// right now, whoever started it, or 0.
func (w Worker) InstallingOn(server string) (int, error) {
	jobs, err := w.App.Jobs().List()
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if job.Server == server && job.Task == tasks.InstallUpdates && job.Status == core.JobRunning {
			// What the list says may be old.
			if now, err := w.App.Jobs().Check(w.Exec(), job.ID); err != nil || now.Status == core.JobRunning {
				return job.ID, nil
			}
		}
	}
	return 0, nil
}

// FollowJob waits for the end of a background job of a server and returns what
// it printed. said is given the output of one that still runs, until it returns
// true; offline is called while the server cannot be reached.
func (w Worker) FollowJob(id int, said func(output string) bool, offline func()) (tasks.Output, Outcome) {
	jobs, exec := w.App.Jobs(), w.Exec()
	wait, lastAnswer := w.Times.Poll, time.Now()
	heard := false
	for {
		if !w.Pause(wait) {
			return tasks.Output{}, Outcome{Stopped: true, Unknown: true}
		}
		wait = min(wait*3/2, w.Times.MaxPoll)
		job, err := jobs.Check(exec, id)
		if err == nil && job.Status == core.JobLost {
			return tasks.Output{}, failed("It was broken off before it was finished", job.LostReason)
		}
		if err == nil && job.Status == core.JobStopped {
			return tasks.Output{}, failed("It was stopped by "+job.StoppedBy, "")
		}
		var log core.JobLogChunk
		if err == nil && (job.Status == core.JobDone || !heard) {
			_, log, err = jobs.ReadLog(exec, id, -1)
		}
		if err != nil {
			if _, gone := jobs.Get(id); gone != nil {
				return tasks.Output{}, lost("The installation is not on record any more, so its outcome is not known", gone.Error())
			}
			if time.Since(lastAnswer) > w.Times.Silence {
				return tasks.Output{}, lost("No answer for a day, so the outcome is not known", w.Clean(err.Error()))
			}
			if w.Ctx.Err() == nil {
				offline()
			}
			heard = false
			continue
		}
		lastAnswer = time.Now()
		if job.Status == core.JobDone {
			return tasks.Output{Stdout: log.Output, ExitCode: job.ExitCode}, Outcome{Result: tasks.Result{State: tasks.Done}}
		}
		if !heard {
			heard = said(log.Output)
		}
	}
}

// StopJob ends a background job of a server with everything it started. It
// reports whether that is certain.
func (w Worker) StopJob(ctx context.Context, id int) bool { return w.EndJob(ctx, id) == nil }

// EndJob is StopJob that says why it is not certain.
func (w Worker) EndJob(ctx context.Context, id int) error {
	job, err := w.App.Jobs().Get(id)
	if err != nil {
		return err
	}
	if job.PID <= 1 {
		return errors.New("the process of the job is not known")
	}
	// The number may stand for something else by now, so the nonce is looked for.
	r, err := w.App.ExecCommandContext(ctx, job.Server, fmt.Sprintf(`p=%d
if ps -o args= -p $p 2>/dev/null | grep -q %s || grep -q %s /proc/$p/cmdline 2>/dev/null; then
  kill -TERM -$p; for i in 1 2 3; do sleep 1; kill -0 -$p 2>/dev/null || exit 0; done; kill -KILL -$p
fi`, job.PID, job.Nonce, job.Nonce))
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("the job could not be ended (exit %d): %s", r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	return nil
}

// FollowInstall waits until a job has installed updates and says what came of
// it.
func (w Worker) FollowInstall(id int, goos string, say func(string)) Outcome {
	begun, part, words := false, 0.0, ""
	said := func(output string) bool {
		if begun {
			// The beginning of a long output, which says what is installed, may
			// not be read any more.
			say(words)
		} else {
			begun = sayInstalling(goos, output, func(text string) { words = text; say(text) })
		}
		if w.Progress == nil {
			return begun
		}
		if now, ok := tasks.InstallProgress(output); ok && begun && now > part {
			part = now
			w.Progress(part)
		}
		return false // it is read again
	}
	out, o := w.FollowJob(id, said,
		func() { say("Installing, but there is no connection right now") })
	if o.State != tasks.Done {
		return o
	}
	o.Result = tasks.Read(tasks.InstallUpdates, goos, nil, out)
	o.Details = w.Clean(o.Details)
	return o
}

// sayInstalling says how many updates are being installed, once the output
// tells.
func sayInstalling(goos, output string, say func(string)) bool {
	n, ok := tasks.Installing(goos, output)
	switch {
	case !ok:
		say("Looking for updates to install")
	case n == 0:
		say("Finishing")
	case n == 1:
		say("Installing 1 update")
	default:
		say(fmt.Sprintf("Installing %d updates", n))
	}
	return ok
}

// FollowWindowsInstall follows what the scheduled task of a Windows server
// writes down that installs updates since began.
func (w Worker) FollowWindowsInstall(server string, began time.Time, say func(string)) Outcome {
	const goos = "windows"
	wait, lastAnswer, seen := w.Times.Poll, time.Now(), false
	for {
		if !w.Pause(wait) {
			return Outcome{Stopped: true, Unknown: true}
		}
		wait = min(wait*3/2, w.Times.MaxPoll)
		output, _, err := w.Exec()(server, tasks.WindowsUpdateState())
		if err != nil {
			if time.Since(lastAnswer) > w.Times.Silence {
				return lost("No answer for a day, so the outcome is not known", w.Clean(err.Error()))
			}
			continue
		}
		lastAnswer = time.Now()
		if tasks.OlderInstall(output, time.Since(began)) {
			return failed("The installation could not be started there", w.Clean(output))
		}
		if strings.Contains(output, "fleet:installed=") {
			r := tasks.Read(tasks.InstallUpdates, goos, nil, tasks.Output{Stdout: output})
			r.Details = w.Clean(r.Details)
			return Outcome{Result: r}
		}
		// Twice, as the task may just be starting.
		if !strings.Contains(output, "fleet:running=1") {
			if seen {
				return failed("It was broken off before it was finished", w.Clean(output))
			}
			seen = true
			continue
		}
		seen = false
		sayInstalling(goos, output, say)
	}
}
