// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

const (
	// agentLimit is after how long an agent ends any command.
	agentLimit = 10 * time.Minute
	// agentTells is said of a server whose agent would show secrets to others.
	agentTells = "Needs a newer agent: this one could not keep the secrets to itself"
	// answerGrace is how much longer the answer to a command may take.
	answerGrace = 30 * time.Second
)

// outcome is what came of a step on a server.
type outcome struct {
	status  string
	message string // one plain sentence
	stdout  string
	stderr  string
	exit    *int
	diff    string
	detail  string // the technical side of a failure
	// back takes back what was changed, also when the step failed after it had
	// changed something. noWay says why that is not possible.
	back  func(context.Context) runs.Undo
	noWay string
	// repeat: what the step did is done once more after everything before it
	// was undone, instead of taken back: a service that read its settings has
	// to read them again.
	repeat bool
	// unsure: nobody knows whether it was done.
	unsure bool
	// final: trying again makes no sense.
	final bool
}

func ok(message string) outcome      { return outcome{status: runs.StatusOK, message: message} }
func changed(message string) outcome { return outcome{status: runs.StatusChanged, message: message} }
func skipped(message string) outcome { return outcome{status: runs.StatusSkipped, message: message} }
func failed(message, detail string) outcome {
	return outcome{status: runs.StatusFailed, message: message, detail: detail}
}

// impossible is a failure that would come again.
func impossible(message string) outcome {
	return outcome{status: runs.StatusFailed, message: message, final: true}
}

// doer does one step on one server.
type doer struct {
	r     *running
	s     *server
	step  Step // filled in
	index int
	ctx   context.Context
	trial bool
	// began is when the step began, retries included.
	began time.Time
}

func (d *doer) do() outcome {
	kind, _ := kindOf(d.step.Kind)
	if !slices.Contains(kind.Systems, d.s.goos) {
		return impossible("Fleet cannot do this on " + tasks.SystemTitle(d.s.goos))
	}
	switch d.step.Kind {
	case KindCommand:
		return d.command()
	case KindPackage:
		return d.packages()
	case KindService:
		return d.service()
	case KindFile:
		return d.file()
	case KindUpdates:
		return d.updates()
	case KindRestart:
		return d.restart()
	case KindWait:
		return d.wait()
	}
	return impossible("Fleet does not know this kind of step")
}

// does names what a step comes down to in one line, for the command policy and
// the audit log.
func (s Step) does() string {
	switch s.Kind {
	case KindPackage:
		return "package " + strings.Join(s.list("name"), " ") + " " + s.text("state")
	case KindService:
		line := "service " + s.text("name") + " " + s.text("state")
		if at, given := s.toggle("at_boot"); given {
			line += " at_boot=" + strconv.FormatBool(at)
		}
		return strings.Join(strings.Fields(line), " ")
	case KindFile:
		line := "file " + s.text("to")
		for _, id := range []string{"mode", "owner", "group"} {
			if v := s.text(id); v != "" {
				line += " " + id + "=" + v
			}
		}
		return line
	case KindUpdates:
		return "updates all"
	case KindRestart:
		return "restart " + s.text("how")
	case KindWait:
		return "wait " + cmp.Or(s.text("url"), "port "+s.text("port"))
	}
	return s.Kind
}

// judged is everything the command policy has to see of a filled in step.
func (s Step) judged(t *target) []string {
	var out []string
	command := func(texts ...string) {
		for _, text := range texts {
			if text != "" {
				out = append(out, text, t.expanded(text))
			}
		}
	}
	systems := []string{t.goos}
	if t.goos == "" {
		kind, _ := kindOf(s.Kind)
		systems = kind.Systems
	}
	switch s.Kind {
	case KindCommand:
		command(s.text("check"), s.text("apply"), s.text("rollback"))
		return out
	case KindAsk:
		return nil
	case KindPackage:
		names := s.list("name")
		out = append(out, tasks.PackageVersions(names), tasks.ChangePackages(s.text("state"), names))
		if s.text("state") != "removed" {
			out = append(out, tasks.ChangePackages("removed", names), "package "+strings.Join(names, " ")+" removed")
		}
	case KindService:
		for _, goos := range systems {
			out = append(out, tasks.ServiceState(goos, s.text("name")), tasks.ChangeService(goos, s.text("name"), s.serviceActions()...))
		}
		for _, action := range s.serviceActions() {
			out = append(out, "systemctl "+action+" "+s.text("name"))
		}
	case KindFile:
		if mode := s.text("mode"); mode != "" {
			out = append(out, "chmod -- "+mode+" "+s.text("to"))
		}
		if s.text("owner")+s.text("group") != "" {
			out = append(out, tasks.SetOwner(s.text("owner"), s.text("group"), s.text("to")))
		}
	case KindUpdates:
		for _, goos := range systems {
			if text, err := tasks.Command(tasks.InstallUpdates, goos, nil); err == nil {
				out = append(out, text)
			}
		}
	case KindRestart:
		for _, goos := range systems {
			if text, err := tasks.Command(tasks.Restart, goos, nil); err == nil {
				out = append(out, text, tasks.NeedsRestart(goos))
			}
		}
	case KindWait:
		if text := s.text("command"); text != "" {
			command(text)
			return out
		}
		for _, goos := range systems {
			out = append(out, s.waitCommand(goos))
		}
	}
	return append(out, s.does())
}

// ---- running a command ----

// limit is how long one attempt of the step may take.
func (d *doer) limit(otherwise time.Duration) time.Duration {
	if text := d.step.option("timeout"); text != "" {
		return duration(text)
	}
	return otherwise
}

// answer is what came of a command, or why there is no answer.
type answer struct {
	proto.ExecResult
	err error
	// failure is the outcome when there is no answer.
	failure outcome
}

// own runs one of Fleet's own scripts. does is how the audit log has it.
func (d *doer) own(ctx context.Context, command, does string) answer {
	return d.exec(ctx, command, nil, fmt.Sprintf("does=%q", does))
}

// written runs a command of the playbook, with the inputs as variables.
func (d *doer) written(ctx context.Context, command string) answer {
	if why := d.windowsDanger(command); why != "" {
		return answer{err: errors.New(why), failure: impossible(why)}
	}
	env := d.s.variables(command)
	maps.Copy(env, d.r.secrets)
	if len(d.r.secrets) > 0 {
		if hidden, err := d.r.e.app.HidesVariables(ctx, d.s.name); err != nil {
			return d.noAnswer(ctx, transport.NotSent(err))
		} else if !hidden {
			return answer{err: errors.New("the agent is too old to take secrets apart from the command"), failure: impossible(agentTells)}
		}
	}
	return d.exec(ctx, command, env, fmt.Sprintf("command=%q", d.r.clean(command)))
}

// cmdSyntax are the characters cmd.exe takes for more than text.
var cmdSyntax = regexp.MustCompile("[&|<>^\"%\r\n]")

// windowsDanger says why a command must not run on a Windows server: cmd.exe
// puts the values of %variables% into the command before it reads it.
func (d *doer) windowsDanger(command string) string {
	if d.s.goos != "windows" {
		return ""
	}
	env := d.s.variables(command)
	maps.Copy(env, d.r.secrets)
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if cmdSyntax.MatchString(env[name]) && regexp.MustCompile(`(?i)%`+regexp.QuoteMeta(name)+`[%:]`).MatchString(command) {
			return "The value of " + name + " has characters Windows would take for a part of the command; use $env:" + name + " in PowerShell instead"
		}
	}
	return ""
}

// exec runs a command and writes it to the audit log. ctx may have a deadline.
func (d *doer) exec(ctx context.Context, command string, env map[string]string, what string) answer {
	bounded := ctx
	if deadline, given := ctx.Deadline(); !given || time.Until(deadline) > agentLimit+answerGrace {
		// Without a deadline, an old agent could not be asked to stop.
		var cancel context.CancelFunc
		bounded, cancel = context.WithTimeout(ctx, agentLimit+answerGrace)
		defer cancel()
	}
	started := time.Now()
	r, _, err := d.r.e.app.ExecCommandInputContext(bounded, d.s.name, command, core.ExecInput{Env: env})
	details := fmt.Sprintf("playbook=%q %s", d.r.p.Playbook.Title, what)
	switch {
	case err != nil:
		details += fmt.Sprintf(" error=%q", d.r.clean(err.Error()))
	default:
		details += fmt.Sprintf(" exit_code=%d", r.ExitCode)
		if r.TimedOut {
			details += " timed_out=true"
		}
	}
	d.r.audit("playbook.exec", d.s.name, details)
	a := answer{ExecResult: r, err: err}
	switch {
	case err != nil:
		if a = d.noAnswer(bounded, err); errors.Is(err, context.DeadlineExceeded) && !transport.RequestNotSent(err) && d.r.ctx.Err() == nil {
			took := serverwork.Duration(time.Since(started))
			a.failure.message, a.failure.unsure = "It took longer than "+took+" and was told to stop, but it is not known whether it did", true
			if transport.SessionUsableAfterError(err) { // the agent said so
				a.failure.message, a.failure.unsure = "Stopped, because it took longer than "+took, false
			}
		}
		return a
	case r.TimedOut || bounded.Err() != nil && r.ExitCode != 0:
		if ctx.Err() == context.Canceled {
			a.err, a.failure = context.Canceled, d.stopped()
			break
		}
		// The agent killed it: its exit code says nothing about the command.
		a.err = errors.New("the command timed out and was stopped")
		a.failure = failed("Stopped, because it took longer than "+serverwork.Duration(time.Since(started)), a.err.Error())
	}
	a.failure.stdout, a.failure.stderr = r.Stdout, r.Stderr
	return a
}

// noAnswer turns an error of the connection into an outcome that says no more
// than is known.
func (d *doer) noAnswer(ctx context.Context, err error) answer {
	a := answer{err: err}
	var refused *core.AgentRefusedError
	var tooOld *core.AgentTooOldError
	switch why := serverwork.WhyNoAnswer(err.Error()); {
	case d.r.ctx.Err() != nil && ctx.Err() != nil:
		a.failure = d.stopped()
		return a
	case errors.As(err, &tooOld):
		a.failure = impossible("Needs a newer agent")
	case transport.RequestNotSent(err):
		a.failure = outcome{status: runs.StatusUnreachable, message: why}
	case errors.As(err, &refused):
		a.failure = failed("The agent reported an error", "")
	case errors.Is(err, context.DeadlineExceeded):
		a.failure = failed("No answer in time, so it is not known whether this was done", "")
		a.failure.unsure = true
	case why == serverwork.NoAnswer:
		a.failure = failed("The connection was lost, so it is not known whether this was done", "")
		a.failure.unsure = true
	default:
		a.failure = failed(why, "")
		a.failure.unsure = true
	}
	a.failure.detail = err.Error()
	return a
}

func (d *doer) stopped() outcome {
	return outcome{status: runs.StatusFailed, message: "Stopped before it was finished", final: true, unsure: true}
}

// attempt is the context of one attempt.
func (d *doer) attempt() (context.Context, context.CancelFunc) {
	return context.WithTimeout(d.ctx, d.limit(24*time.Hour))
}

// reported adds what a command printed.
func (o outcome) reported(r proto.ExecResult) outcome {
	code := r.ExitCode
	o.stdout, o.stderr, o.exit = r.Stdout, r.Stderr, &code
	return o
}

// lastLine is the last line a command printed as an error, where programs say
// what is wrong.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 300 {
		return ""
	}
	if strings.HasSuffix(line, ".") && !strings.HasSuffix(line, "..") { // as all messages
		line = line[:len(line)-1]
	}
	return line
}

// ---- command ----

func (d *doer) command() outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	check, apply, rollback := d.step.text("check"), d.step.text("apply"), d.step.text("rollback")
	if check != "" {
		a := d.written(ctx, check)
		if a.err != nil {
			// The check is there to keep it from being done a second time.
			o := a.failure
			if o.status != runs.StatusUnreachable && !o.final {
				o.message = "It could not be found out whether this is done already, so it was not done"
			}
			o.detail = fmt.Sprintf("the check could not be run, so the step was not applied: %v", a.err)
			o.unsure = false
			return o
		}
		if a.ExitCode == 0 {
			return ok("Already done").reported(a.ExecResult)
		}
	}
	if d.trial {
		if check != "" {
			return changed("Would run its command, as it is not done yet")
		}
		return changed("Would run its command")
	}
	o := d.apply(ctx, apply)
	if o.status != runs.StatusChanged {
		return o
	}
	if rollback == "" {
		o.noWay = "The step has no command to undo it"
		return o
	}
	o.back = func(ctx context.Context) runs.Undo {
		ctx, cancel := context.WithTimeout(ctx, d.limit(agentLimit))
		defer cancel()
		a := d.written(ctx, rollback)
		u := runs.Undo{Status: runs.Undone, Message: "Undone", ExitCode: a.ExitCode, Stderr: a.Stderr}
		switch {
		case a.err != nil:
			u.Status, u.Message, u.Detail = runs.UndoFailed, "Undoing it failed: "+a.failure.message, a.err.Error()
		case a.ExitCode != 0:
			u.Status, u.Message = runs.UndoFailed, "Undoing it failed: "+cmp.Or(lastLine(a.Stderr), "the command reported an error")
		}
		return u
	}
	return o
}

// apply runs the command of a step. One that may take longer than an agent
// lets a command run becomes a background job of the server.
func (d *doer) apply(ctx context.Context, command string) outcome {
	var o outcome
	if d.limit(0) > agentLimit {
		if d.s.goos == "windows" {
			return impossible("On Windows a command can take at most 10 minutes")
		}
		if o = d.long(ctx, command); o.exit == nil {
			return o
		}
	} else {
		a := d.written(ctx, command)
		if a.err != nil {
			o = a.failure
			if a.TimedOut {
				code := a.ExitCode
				o.exit = &code
			}
			return o
		}
		o = outcome{}.reported(a.ExecResult)
	}
	if *o.exit == 0 {
		o.status, o.message = runs.StatusChanged, "Done"
		return o
	}
	o.status, o.message = runs.StatusFailed, "The command reported an error"
	if line := lastLine(o.stderr); line != "" {
		o.message += ": " + line
	}
	return o
}

func (d *doer) long(ctx context.Context, command string) outcome {
	env := d.s.variables(command)
	maps.Copy(env, d.r.secrets)
	if len(d.r.secrets) > 0 {
		if hidden, err := d.r.e.app.HidesVariables(ctx, d.s.name); err != nil || !hidden {
			return impossible(agentTells)
		}
	}
	spec := core.JobSpec{Server: d.s.name, Name: d.jobName(), Command: "umask 022\n" + command, Shown: command, Input: core.ExecInput{Env: env}}
	for _, in := range d.r.p.Playbook.Inputs {
		if in.Secret != "" {
			spec.Secrets = append(spec.Secrets, in.Name+"=@"+in.Secret)
		}
	}
	out, o := d.job(ctx, spec, fmt.Sprintf("command=%q", d.r.clean(command)), true)
	if o.status != "" {
		return o
	}
	return outcome{}.reported(proto.ExecResult{Stdout: out.Stdout, ExitCode: out.ExitCode})
}

func (d *doer) jobName() string { return shortName(d.r.p.Playbook.Title + ": " + d.step.Name) }

// job runs a command as a background job of the server, which goes on when the
// connection or Fleet ends, and waits for it. The outcome has a status only
// when there is no result. With stop, the job is ended when the step is
// stopped or takes too long; without, it goes on, and that is said.
func (d *doer) job(ctx context.Context, spec core.JobSpec, what string, stop bool) (tasks.Output, outcome) {
	spec.Run = d.r.active.ID
	d.r.audit("job.run.start", d.s.name, fmt.Sprintf("playbook=%q name=%q %s", d.r.p.Playbook.Title, spec.Name, what))
	launch, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	rec, _, err := d.r.e.app.StartJob(launch, spec)
	details := fmt.Sprintf("playbook=%q id=%d %s", d.r.p.Playbook.Title, rec.ID, what)
	if err != nil {
		details += fmt.Sprintf(" error=%q", d.r.clean(err.Error()))
	}
	d.r.audit("job.run", d.s.name, details)
	if err != nil && rec.ID == 0 {
		if strings.Contains(err.Error(), "nothing was started") {
			return tasks.Output{}, failed("It could not be started there", err.Error())
		}
		return tasks.Output{}, d.noAnswer(launch, transport.NotSent(err)).failure
	}
	// When the answer to the launch was lost, following it finds out.
	w := d.worker(ctx)
	out, end := w.FollowJob(rec.ID, func(string) bool { return true }, func() { d.say("There is no connection right now") })
	if end.State == tasks.Done && !end.Stopped {
		return out, outcome{}
	}
	if !end.Stopped {
		o := failed(end.Summary, end.Details)
		o.unsure = end.Unknown
		return tasks.Output{}, o
	}
	message := "Stopped before it was finished"
	if ctx.Err() == context.DeadlineExceeded && d.ctx.Err() == nil {
		message = "Stopped, because it took longer than " + serverwork.Duration(d.limit(0))
	}
	if !stop {
		return tasks.Output{}, outcome{status: runs.StatusFailed, message: "Fleet does not wait any longer, but the server goes on with it", unsure: true, final: true}
	}
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if !w.StopJob(after, rec.ID) {
		message = "It was told to stop, but it is not known whether it did"
	}
	return tasks.Output{}, outcome{status: runs.StatusFailed, message: message, unsure: true, final: d.ctx.Err() != nil}
}

func (d *doer) worker(ctx context.Context) serverwork.Worker {
	return serverwork.Worker{Ctx: ctx, App: d.r.e.app, Times: d.r.e.times, Clean: d.r.clean}
}

// say changes the sentence of a step that is going on.
func (d *doer) say(message string) { d.r.note(d.s, d.index, message) }
