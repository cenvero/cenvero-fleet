// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

// How a task is done on one server. What has a command goes through `fleet
// exec` or `fleet job run`, so the command policy, approvals, redaction and the
// audit log are those of the command line. Services and ports go the way of
// `fleet service` and `fleet fw`.

// taskTimes are the waiting times of tasks, shorter in tests.
type taskTimes struct {
	// poll is the time between two looks at an installation, at first; it
	// grows to maxPoll.
	poll, maxPoll time.Duration
	// silence is how long a server on which updates are installed may be out
	// of reach before nobody waits for it any more.
	silence time.Duration
	// restartPoll is the time between two looks whether a server is back, and
	// restartLimit how long it has for it.
	restartPoll, restartLimit time.Duration
	// answer is how long a server has to answer such a look.
	answer time.Duration
}

var defaultTaskTimes = taskTimes{
	poll: time.Second, maxPoll: 5 * time.Second, silence: 24 * time.Hour,
	restartPoll: 3 * time.Second, restartLimit: 10 * time.Minute, answer: 20 * time.Second,
}

// Limits of the commands. An agent ends one after 10 minutes anyway.
var taskLimits = map[string]int{tasks.CheckUpdates: 480, tasks.DiskSpace: 240, tasks.Compare: 60, tasks.Restart: 60}

// noAnswerText is the summary for a server that cannot be reached.
const noAnswerText = "No answer"

// stageable reports whether a task can wait for an approval: one that is done
// with a single `fleet exec`.
func stageable(task string, params map[string]string) bool {
	switch task {
	case tasks.CheckUpdates, tasks.DiskSpace, tasks.Restart:
		return true
	case tasks.Compare:
		return params["what"] != "agent"
	}
	return false
}

// taskCommands returns the commands with which a task is done on servers, for
// the command policy. For what the agent does itself it is the command the
// agent runs.
func (a *API) taskCommands(task string, servers []string, params map[string]string) ([]string, error) {
	port := portTitle(params["port"])
	if port != params["port"] {
		port += "/tcp"
	}
	switch task {
	case tasks.Service:
		return []string{"systemctl " + params["action"] + " " + params["unit"]}, nil
	case tasks.OpenPort:
		return []string{"ufw allow " + port}, nil
	case tasks.ClosePort:
		return []string{"ufw delete allow " + port}, nil
	case tasks.Compare:
		if params["what"] == "agent" {
			return nil, nil
		}
	}
	records, err := a.app.ListServers()
	if err != nil {
		return nil, err
	}
	var commands []string
	for _, record := range records {
		if !slices.Contains(servers, record.Name) {
			continue
		}
		var impossible *tasks.NotPossibleError
		command, err := tasks.Command(task, systemOf(record), params)
		if errors.As(err, &impossible) {
			continue // it says so for that server
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(commands, command) {
			commands = append(commands, command)
		}
	}
	return commands, nil
}

// systemOf is the GOOS of a server. One that never answered is taken for Linux.
func systemOf(record core.ServerRecord) string {
	if goos := strings.ToLower(strings.TrimSpace(record.Observed.OS)); goos != "" {
		return goos
	}
	return "linux"
}

func failedTask(summary, details string) taskResult {
	return taskResult{State: tasks.Failed, Summary: summary, Details: tasks.Details(details)}
}

func refusedTask(summary, details string) taskResult {
	return taskResult{State: tasks.Refused, Summary: summary, Details: tasks.Details(details)}
}

// doTask does a task on one server and says what came of it. The hub does not
// use the result when the daemon is stopping.
func (a *API) doTask(ctx context.Context, run *taskRun, s *taskState) taskResult {
	record, err := a.app.GetServer(s.Server)
	if err != nil {
		return failedTask("This server is not in the fleet any more", err.Error())
	}
	known := []core.ServerRecord{record}
	a.app.WithKnownOS(known)
	goos := systemOf(known[0])
	task, _ := tasks.Find(run.summary.Task)
	if !task.On(goos) {
		return refusedTask((&tasks.NotPossibleError{System: goos}).Error(), "")
	}
	params := run.req.Params
	switch task.ID {
	case tasks.Service:
		return a.doService(s.Server, params["unit"], params["action"])
	case tasks.OpenPort, tasks.ClosePort:
		return a.doPort(run, s.Server, params["port"])
	case tasks.Compare:
		if params["what"] == "agent" {
			return a.agentVersion(ctx, s.Server)
		}
	case tasks.InstallUpdates:
		return a.installUpdates(run, s, goos)
	case tasks.Restart:
		return a.restartServer(run, s, goos)
	}
	result, _ := a.execTask(ctx, run, s.Server, goos)
	return result
}

// execTask runs a task's command through `fleet exec`. unsure says that the
// command may have run although nobody knows what came of it.
func (a *API) execTask(ctx context.Context, run *taskRun, server, goos string) (result taskResult, unsure bool) {
	task, params := run.summary.Task, run.req.Params
	command, err := tasks.Command(task, goos, params)
	if err != nil {
		return refusedTask(err.Error(), ""), false
	}
	o := a.execs.run(ctx, server, execRequest{Command: command, TimeoutS: taskLimits[task], Confirm: run.req.Confirm, RequireApproval: run.req.RequireApproval})
	switch o.Status {
	case execBlocked:
		return refusedTask("The command policy does not allow it", o.Error), false
	case execStaged:
		return taskResult{State: taskApproval, Summary: "Waits for an approval", ApprovalID: o.ApprovalID}, false
	case execError:
		if ctx.Err() != nil {
			return taskResult{State: taskCancelled, Summary: "Stopped"}, true
		}
		return failedTask(whyNoAnswer(o.Error), o.Error), true
	}
	r := tasks.Read(task, goos, params, tasks.Output{Stdout: o.Stdout, Stderr: o.Stderr, ExitCode: o.ExitCode, TimedOut: o.Status == execTimeout})
	return fromTask(r), o.Status == execTimeout || o.Signal != ""
}

func fromTask(r tasks.Result) taskResult {
	return taskResult{State: r.State, Summary: r.Summary, Value: r.Value, Details: r.Details}
}

// whyNoAnswer says in a few words why a server could not be asked.
func whyNoAnswer(text string) string {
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
		return noAnswerText
	}
	return "The agent reported an error"
}

func (a *API) agentVersion(ctx context.Context, server string) taskResult {
	ctx, cancel := context.WithTimeout(ctx, a.times.answer)
	defer cancel()
	hello, err := a.app.ProbeAgent(ctx, server)
	if err != nil {
		return failedTask(whyNoAnswer(err.Error()), a.redactText(err.Error()))
	}
	return taskResult{State: tasks.Done, Summary: hello.AgentVersion, Value: tasks.Text{Text: hello.AgentVersion}}
}

// redactText is redactCommand for an error, which can also quote the paths of
// the controller's keys.
func (a *API) redactText(text string) string {
	return a.redactCommand(a.web.RedactPaths(nil)(text))
}

// ---- services and ports ----

func (a *API) doService(server, unit, action string) taskResult {
	name := serviceTitle(unit)
	if err := a.app.ControlService(server, unit, action); err != nil {
		text := a.redactText(err.Error())
		_ = a.app.Audit("service."+action+".failed", server+"/"+unit, fmt.Sprintf("task=%q error=%q", tasks.Service, text))
		switch lower := strings.ToLower(text); {
		case strings.Contains(lower, "not found") || strings.Contains(lower, "not loaded"):
			return failedTask("There is no service "+name, text)
		case strings.Contains(lower, "service_control_failed"):
			return failedTask(tasks.Reason(text, name+" could not be "+past(action)), text)
		}
		return failedTask(whyNoAnswer(text), text)
	}
	a.events.notify(topicOverview, topicInsights, topicHistory)
	state := ""
	if tracked, err := a.app.ListTrackedServices(server); err == nil {
		for _, s := range tracked {
			if s.Name == unit || s.Name == unit+".service" {
				state = s.ActiveState
			}
		}
	}
	if action != "stop" && (state == "failed" || state == "inactive") {
		return failedTask(name+" was "+past(action)+", but does not run", "")
	}
	return taskResult{State: tasks.Done, Summary: name + " was " + past(action)}
}

func past(action string) string {
	switch action {
	case "stop":
		return "stopped"
	case "start":
		return "started"
	}
	return "restarted"
}

func (a *API) doPort(run *taskRun, server, port string) taskResult {
	spec, err := core.ParsePortSpec(port)
	if err != nil {
		return failedTask("This is not a port", err.Error())
	}
	var refusal *PolicyError
	allowed := func(command string) error {
		err := a.opts.Policy(a.app.ConfigDir, command)
		if errors.As(err, &refusal) && refusal.Confirm && run.req.Confirm {
			return nil
		}
		return err
	}
	name := "Port " + portTitle(port)
	var change core.PortChange
	opening := run.summary.Task == tasks.OpenPort
	if opening {
		change, err = a.app.AllowPort(server, spec, allowed)
	} else {
		change, err = a.app.ClosePort(server, spec, allowed)
	}
	var lockout *core.AgentLockoutError
	var still *core.PortStillOpenError
	switch {
	case err == nil:
		a.events.notify(topicOverview, topicHistory)
		switch {
		case opening && change.Active:
			return taskResult{State: tasks.Done, Summary: name + " is open"}
		case opening:
			return taskResult{State: tasks.Done, Summary: name + " is allowed; the firewall is switched off, so all ports are open"}
		}
		return taskResult{State: tasks.Done, Summary: name + " is closed"}
	case errors.As(err, &refusal):
		return refusedTask("The command policy does not allow it", err.Error())
	case errors.As(err, &lockout):
		return refusedTask("Fleet needs this port to reach the server", err.Error())
	case errors.Is(err, core.ErrNoFirewall) && opening:
		return taskResult{State: tasks.Done, Summary: "There is no firewall, so nothing blocks this port", Details: err.Error()}
	case errors.Is(err, core.ErrNoFirewall):
		return failedTask("There is no firewall that could close it", err.Error())
	case errors.Is(err, core.ErrFirewallAcceptsAll):
		return failedTask("The firewall lets everything in, so one port cannot be closed", err.Error())
	case errors.As(err, &still) || strings.Contains(err.Error(), "still open"):
		return failedTask("Still open: another rule opens it too", a.redactText(err.Error()))
	}
	text := a.redactText(err.Error())
	if reason := tasks.Reason(text, ""); reason != "" {
		return failedTask(reason, text)
	}
	if why := whyNoAnswer(text); why == noAnswerText {
		return failedTask(why, text)
	}
	return failedTask("The firewall did not accept it", text)
}

// ---- restart ----

// bootID asks a server which start of its system this is.
func (a *API) bootID(server, goos string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, a.times.answer)
	defer cancel()
	r, err := a.app.ExecCommandContext(ctx, server, tasks.BootID(goos))
	if err != nil {
		return "", err
	}
	id := tasks.ReadBootID(r.Stdout)
	if id == "" {
		return "", errors.New("the server does not say when it was started: " + strings.TrimSpace(r.Stderr))
	}
	return id, nil
}

// restartServer restarts a server and waits until it runs a new start of its
// system. That it answers proves nothing: it does so until it goes down.
func (a *API) restartServer(run *taskRun, s *taskState, goos string) taskResult {
	began := s.Started
	details := ""
	if !s.found {
		if id, err := a.installingOn(s.Server); err != nil {
			return failedTask("Fleet could not see whether updates are being installed", err.Error())
		} else if id != 0 {
			return refusedTask("Updates are being installed there right now", "")
		}
		boot, err := a.bootID(s.Server, goos)
		if err != nil {
			return failedTask(whyNoAnswer(err.Error()), a.redactText(err.Error()))
		}
		if !run.req.RequireApproval {
			began = time.Now().UTC()
			// First on disk, then on the server: a daemon that ends in between
			// must know that it may have happened.
			if err := a.tasks.update(run, s, true, func(s *taskState) { s.Boot, s.Started = boot, began }); err != nil {
				return failedTask("Not restarted, because it could not be recorded", err.Error())
			}
		}
		result, unsure := a.execTask(a.ctx, run, s.Server, goos)
		if result.State != tasks.Done && !unsure {
			return result
		}
		details = result.Details
	}
	deadline := began.Add(a.times.restartLimit)
	if s.found {
		deadline = laterOf(deadline, time.Now().Add(a.times.restartLimit/20))
	}
	answered := false
	for first := true; ; first = false {
		if !first || !s.found {
			if !a.pause(a.times.restartPoll) {
				return taskResult{State: taskRunning}
			}
		}
		boot, err := a.bootID(s.Server, goos)
		if answered = err == nil; answered && !tasks.SameBoot(boot, s.Boot) {
			a.events.notify(topicOverview, topicInsights, topicHistory)
			if s.found && first {
				return taskResult{State: tasks.Done, Summary: "Back"} // it may have been for long
			}
			return taskResult{State: tasks.Done, Summary: "Back after " + plainDuration(time.Since(began))}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if answered {
		return failedTask("It did not restart", details)
	}
	return failedTask("No answer since the restart", details)
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// pause waits, and returns false when the daemon stops.
func (a *API) pause(d time.Duration) bool {
	select {
	case <-a.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func plainDuration(d time.Duration) string {
	seconds := max(int(d.Round(time.Second)/time.Second), 1)
	switch {
	case seconds == 1:
		return "1 second"
	case seconds < 120:
		return fmt.Sprintf("%d seconds", seconds)
	}
	return fmt.Sprintf("%d minutes", (seconds+30)/60)
}

// ---- installing updates ----

// installingOn returns the background job that installs updates on a server
// right now, whoever started it, or 0.
func (a *API) installingOn(server string) (int, error) {
	jobs, err := a.app.Jobs().List()
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if job.Server == server && job.Task == tasks.InstallUpdates && job.Status == core.JobRunning {
			// What the list says may be old.
			if now, err := a.app.Jobs().Check(a.jobExec(), job.ID); err != nil || now.Status == core.JobRunning {
				return job.ID, nil
			}
		}
	}
	return 0, nil
}

func (a *API) jobExec() core.ExecFunc {
	return func(server, command string) (string, int, error) {
		ctx, cancel := context.WithTimeout(a.ctx, 6*a.times.answer)
		defer cancel()
		r, err := a.app.ExecCommandContext(ctx, server, command)
		return r.Stdout, r.ExitCode, err
	}
}

// installUpdates installs updates as a background job of the server, which
// neither the daemon nor the agent nor the connection can end. ctx of the run
// is not used: once it has begun, it is not stopped.
func (a *API) installUpdates(run *taskRun, s *taskState, goos string) taskResult {
	if goos == "windows" {
		return a.installOnWindows(run, s)
	}
	if s.Job == 0 {
		problem := ""
		if !s.found {
			if id, err := a.installingOn(s.Server); err != nil {
				return failedTask("Fleet could not see whether updates are being installed already", err.Error())
			} else if id != 0 {
				return refusedTask("Updates are being installed there already", "")
			}
			var refused bool
			if problem, refused = a.startInstalling(run, s.Server, goos); refused {
				return refusedTask("The command policy does not allow it", problem)
			}
		}
		// The job is on record before the server is asked to start it, so
		// this finds it also when the answer got lost.
		id, err := a.installJob(s)
		switch {
		case err != nil:
			return failedTask("Fleet could not see whether the installation runs", err.Error())
		case id == 0 && s.found:
			return taskResult{State: taskCancelled, Summary: "Not started, because fleet was stopped before"}
		case id == 0 && strings.Contains(problem, "nothing was started"):
			return failedTask("The installation could not be started there", problem)
		case id == 0:
			return failedTask(whyNoAnswer(problem), problem)
		}
		if err := a.tasks.update(run, s, true, func(s *taskState) { s.Job = id }); err != nil {
			logEndpoint("a task could not be recorded: %v", err) // installJob finds it again
		}
	}
	return a.followInstall(run, s, goos)
}

// startInstalling runs `fleet job run`. problem is what it complained about.
func (a *API) startInstalling(run *taskRun, server, goos string) (problem string, refused bool) {
	command, err := tasks.Command(tasks.InstallUpdates, goos, nil)
	if err != nil {
		return err.Error(), false
	}
	args := []string{"job", "run", "--json", "--name", run.summary.Title}
	if run.req.Confirm {
		args = append(args, "--confirm")
	}
	cmd, err := a.opts.Command(a.ctx, append(args, "--", server, command))
	if err != nil {
		return err.Error(), false
	}
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stderr = stderr
	if runtime.GOOS != "windows" {
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	}
	cmd.WaitDelay = execStopDelay
	if err := cmd.Run(); err != nil {
		problem = strings.TrimPrefix(strings.TrimSpace(strings.ToValidUTF8(stderr.String(), "�")), "Error: ")
		if problem == "" {
			problem = err.Error()
		}
	}
	return a.redactText(problem), strings.Contains(problem, "cmd-policy") || strings.Contains(problem, "command policy")
}

// installJob returns the newest job that installs updates on the server and
// was recorded after this run began there, or 0.
func (a *API) installJob(s *taskState) (int, error) {
	jobs, err := a.app.Jobs().List() // newest first
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if job.Server == s.Server && job.Task == tasks.InstallUpdates && !job.Started.Before(s.Started) {
			return job.ID, nil
		}
	}
	return 0, nil
}

func (a *API) followInstall(run *taskRun, s *taskState, goos string) taskResult {
	jobs, exec := a.app.Jobs(), a.jobExec()
	wait, lastAnswer := a.times.poll, time.Now()
	announced := false
	for {
		if !a.pause(wait) {
			return taskResult{State: taskRunning}
		}
		wait = min(wait*3/2, a.times.maxPoll)
		job, err := jobs.Check(exec, s.Job)
		if err == nil && job.Status == core.JobLost {
			a.notifyInstalled()
			return failedTask("It was broken off before it was finished", job.LostReason)
		}
		var log core.JobLogChunk
		if err == nil && (job.Status == core.JobDone || !announced) {
			_, log, err = jobs.ReadLog(exec, s.Job, -1)
		}
		if err != nil {
			if _, gone := jobs.Get(s.Job); gone != nil {
				return failedTask("The installation is not on record any more, so its outcome is not known", gone.Error())
			}
			if time.Since(lastAnswer) > a.times.silence {
				return failedTask("No answer for a day, so the outcome is not known", a.redactText(err.Error()))
			}
			_ = a.tasks.update(run, s, false, func(s *taskState) {
				s.Summary = "Installing, but there is no connection right now"
			})
			announced = false
			continue
		}
		lastAnswer = time.Now()
		if job.Status == core.JobDone {
			r := fromTask(tasks.Read(tasks.InstallUpdates, goos, nil, tasks.Output{Stdout: log.Output, ExitCode: job.ExitCode}))
			r.Details = a.redactCommand(r.Details)
			a.notifyInstalled()
			return r
		}
		if !announced {
			announced = a.announceInstall(run, s, goos, log.Output)
		}
	}
}

func (a *API) notifyInstalled() { a.events.notify(topicOverview, topicInsights, topicHistory) }

// announceInstall says how many updates are being installed, once the output
// tells.
func (a *API) announceInstall(run *taskRun, s *taskState, goos, output string) bool {
	n, ok := tasks.Installing(goos, output)
	summary := "Looking for updates to install"
	if ok {
		summary = fmt.Sprintf("Installing %d updates", n)
		switch n {
		case 0:
			summary = "Finishing"
		case 1:
			summary = "Installing 1 update"
		}
	}
	if summary != s.Summary {
		_ = a.tasks.update(run, s, false, func(s *taskState) { s.Summary = summary })
	}
	return ok
}

// installOnWindows has the updates installed by a scheduled task of the server
// and follows what that writes down.
func (a *API) installOnWindows(run *taskRun, s *taskState) taskResult {
	const goos = "windows"
	if !s.Launched && !s.found {
		if err := a.tasks.update(run, s, true, func(s *taskState) { s.Launched = true }); err != nil {
			return failedTask("Not started, because it could not be recorded", err.Error())
		}
		result, unsure := a.execTask(a.ctx, run, s.Server, goos)
		if !unsure && result.State != tasks.Done {
			return result
		}
	}
	wait, lastAnswer, seen := a.times.poll, time.Now(), false
	for {
		if !a.pause(wait) {
			return taskResult{State: taskRunning}
		}
		wait = min(wait*3/2, a.times.maxPoll)
		output, _, err := a.jobExec()(s.Server, tasks.WindowsUpdateState())
		if err != nil {
			if time.Since(lastAnswer) > a.times.silence {
				return failedTask("No answer for a day, so the outcome is not known", a.redactText(err.Error()))
			}
			continue
		}
		lastAnswer = time.Now()
		if tasks.OlderInstall(output, time.Since(s.Started)) {
			return failedTask("The installation could not be started there", a.redactCommand(output))
		}
		if strings.Contains(output, "fleet:installed=") {
			r := fromTask(tasks.Read(tasks.InstallUpdates, goos, nil, tasks.Output{Stdout: output}))
			r.Details = a.redactCommand(r.Details)
			a.notifyInstalled()
			return r
		}
		// Twice, as the task may just be starting.
		if !strings.Contains(output, "fleet:running=1") {
			if seen {
				return failedTask("It was broken off before it was finished", a.redactCommand(output))
			}
			seen = true
			continue
		}
		seen = false
		a.announceInstall(run, s, goos, output)
	}
}
