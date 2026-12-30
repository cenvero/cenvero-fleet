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
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
)

// How a task is done on one server. What has a command goes through `fleet
// exec` or `fleet job run`, so the command policy, approvals, redaction and the
// audit log are those of the command line. Services and ports go the way of
// `fleet service` and `fleet fw`.

// taskTimes are the waiting times of tasks, shorter in tests.
type taskTimes serverwork.Times

var defaultTaskTimes = taskTimes(serverwork.DefaultTimes)

// worker follows what goes on at servers without the daemon. ctx of a run does
// not end it, only the daemon does.
func (a *API) worker() serverwork.Worker {
	return serverwork.Worker{Ctx: a.ctx, App: a.app, Times: serverwork.Times(a.times), Clean: a.redactText}
}

// Limits of the commands. An agent ends one after 10 minutes anyway.
var taskLimits = map[string]int{tasks.CheckUpdates: 480, tasks.DiskSpace: 240, tasks.Compare: 60, tasks.Restart: 60}

// noAnswerText is the summary for a server that cannot be reached.
const noAnswerText = serverwork.NoAnswer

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

// taskCommand is a command with which a task is done, and where.
type taskCommand struct {
	System  string   `json:"system"`
	Servers []string `json:"servers"`
	Command string   `json:"command"`
	// Note says how far the command is what really runs.
	Note string `json:"note,omitempty"`
}

// taskCommands returns the commands with which a task is done on servers, for
// the command policy and for people. For what the agent does itself it is the
// command the agent runs. There is none for servers on which the task does not
// exist.
func (a *API) taskCommands(task string, servers []string, params map[string]string) ([]taskCommand, error) {
	records, err := a.app.ListServers()
	if err != nil {
		return nil, err
	}
	about, _ := tasks.Find(task)
	commands := []taskCommand{}
	for _, record := range records {
		goos := systemOf(record)
		if !slices.Contains(servers, record.Name) || !about.On(goos) {
			continue // it says so for that server
		}
		one := taskCommand{System: tasks.SystemTitle(goos), Servers: []string{record.Name}}
		port := portTitle(params["port"])
		if port != params["port"] {
			port += "/tcp"
		}
		const elsewhere = "This is how ufw does it. With another firewall it is that one's command"
		switch {
		case task == tasks.Service:
			one.Command = "systemctl " + params["action"] + " " + params["unit"]
		case task == tasks.OpenPort:
			one.Command, one.Note = "ufw allow "+port, elsewhere
		case task == tasks.ClosePort:
			one.Command, one.Note = "ufw delete allow "+port, elsewhere
		case task == tasks.Compare && params["what"] == "agent":
			return commands, nil // nothing runs, the agent says it
		default:
			if one.Command, err = tasks.Command(task, goos, params); err != nil {
				return nil, err
			}
		}
		if i := slices.IndexFunc(commands, func(c taskCommand) bool { return c.Command == one.Command && c.System == one.System }); i >= 0 {
			commands[i].Servers = append(commands[i].Servers, record.Name)
		} else {
			commands = append(commands, one)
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

// doTask does a task on one server. When the run is to stop on a failure, it
// makes sure that the server is well afterwards.
func (a *API) doTask(ctx context.Context, run *taskRun, s *taskState) taskResult {
	task, _ := tasks.Find(run.summary.Task)
	if !run.req.StopOnFailure {
		return a.doOne(ctx, run, s)
	}
	var before []string
	known := false
	if !task.Reads && !s.found { // after a restart of the daemon nobody knows what was before
		before, known, _ = a.failedServices(ctx, s.Server)
	}
	result := a.doOne(ctx, run, s)
	if a.ctx.Err() != nil {
		return result
	}
	if result.State == tasks.Done && !task.Reads {
		result = a.stillWell(ctx, run, s, result, before, known)
	}
	if result.State == tasks.Failed && result.halt == "" {
		result.halt = "it failed on " + s.Server
		switch result.Summary {
		case serverwork.NoAnswer:
			result.halt = s.Server + " does not answer"
		case serverwork.NoAnswerSince:
			result.halt = s.Server + " did not come back"
		}
	}
	return result
}

// failedServices returns the services of a server that have failed; known is
// false when it does not say. An error means that the server does not answer.
func (a *API) failedServices(ctx context.Context, server string) (units []string, known bool, err error) {
	record, err := a.app.GetServer(server)
	if err != nil {
		return nil, false, err
	}
	command := tasks.FailedServices
	if systemOf(record) != "linux" {
		command = "exit 0" // whether it answers
	}
	ctx, cancel := context.WithTimeout(ctx, a.times.Answer)
	defer cancel()
	r, err := a.app.ExecCommandContext(ctx, server, command)
	if err != nil {
		return nil, false, err
	}
	units, known = tasks.ReadFailedServices(r.Stdout)
	return units, known, nil
}

// stillWell waits until a server answers after a task, and looks whether a
// service has failed that was fine before. result is that of the task.
func (a *API) stillWell(ctx context.Context, run *taskRun, s *taskState, result taskResult, before []string, known bool) taskResult {
	a.announce(run, s)("Looking whether the server is well")
	looks := 0 // how often it had something that does not run; it may be on its way up
	for until := time.Now().Add(a.times.RestartLimit / 5); ; {
		if !a.worker().Pause(a.times.RestartPoll) {
			return result
		}
		now, says, err := a.failedServices(ctx, s.Server)
		switch broken := tasks.NewlyFailed(before, now); {
		case ctx.Err() != nil:
			return result
		case err != nil && time.Now().After(until):
			result.State, result.Summary, result.halt = tasks.Failed, "It did not come back", s.Server+" did not come back"
			result.Details = tasks.Details(a.redactText(err.Error()) + "\n" + result.Details)
			return result
		case err != nil:
		case !known || !says || len(broken) == 0:
			return result
		case looks == 0:
			looks++
		default:
			name := serviceTitle(broken[0])
			result.State, result.Summary, result.halt = tasks.Failed, name+" does not run any more", name+" does not run any more on "+s.Server
			if n := len(broken); n > 1 {
				result.Summary = fmt.Sprintf("%d services do not run any more, such as %s", n, name)
				result.halt = fmt.Sprintf("%d services do not run any more on %s", n, s.Server)
			}
			result.Details = tasks.Details(strings.Join(broken, "\n") + "\n" + result.Details)
			return result
		}
	}
}

// doOne does a task on one server and says what came of it. The hub does not
// use the result when the daemon is stopping.
func (a *API) doOne(ctx context.Context, run *taskRun, s *taskState) taskResult {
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
		return a.doService(s.Server, params["unit"], params["action"], run.req.Confirm)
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
		return failedTask(serverwork.WhyNoAnswer(o.Error), o.Error), true
	}
	r := tasks.Read(task, goos, params, tasks.Output{Stdout: o.Stdout, Stderr: o.Stderr, ExitCode: o.ExitCode, TimedOut: o.Status == execTimeout})
	return fromTask(r), o.Status == execTimeout || o.Signal != ""
}

func fromTask(r tasks.Result) taskResult {
	return taskResult{State: r.State, Summary: r.Summary, Value: r.Value, Details: r.Details}
}

func (a *API) agentVersion(ctx context.Context, server string) taskResult {
	ctx, cancel := context.WithTimeout(ctx, a.times.Answer)
	defer cancel()
	hello, err := a.app.ProbeAgent(ctx, server)
	if err != nil {
		return failedTask(serverwork.WhyNoAnswer(err.Error()), a.redactText(err.Error()))
	}
	return taskResult{State: tasks.Done, Summary: hello.AgentVersion, Value: tasks.Text{Text: hello.AgentVersion}}
}

// redactText is redactCommand for an error, which can also quote the paths of
// the controller's keys.
func (a *API) redactText(text string) string {
	return a.redactCommand(a.web.RedactPaths(nil)(text))
}

// ---- services and ports ----

func (a *API) doService(server, unit, action string, confirmed bool) taskResult {
	name := serviceTitle(unit)
	var refusal *PolicyError
	if err := a.app.ControlService(server, unit, action, confirmed); errors.As(err, &refusal) {
		return refusedTask("The command policy does not allow it", policyWords(refusal))
	} else if err != nil {
		text := a.redactText(err.Error())
		_ = a.app.Audit("service."+action+".failed", server+"/"+unit, fmt.Sprintf("task=%q error=%q", tasks.Service, text))
		switch lower := strings.ToLower(text); {
		case strings.Contains(lower, "not found") || strings.Contains(lower, "not loaded"):
			return failedTask("There is no service "+name, text)
		case strings.Contains(lower, "service_control_failed"):
			return failedTask(tasks.Reason(text, name+" could not be "+past(action)), text)
		}
		return failedTask(serverwork.WhyNoAnswer(text), text)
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
	opts := core.FirewallGuardOptions{Confirmed: run.req.Confirm}
	name := "Port " + portTitle(port)
	var change core.PortChange
	opening := run.summary.Task == tasks.OpenPort
	if opening {
		change, err = a.app.AllowPort(server, spec, opts)
	} else {
		change, err = a.app.ClosePort(server, spec, opts)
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
		return refusedTask("The command policy does not allow it", policyWords(refusal))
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
	if why := serverwork.WhyNoAnswer(text); why == noAnswerText {
		return failedTask(why, text)
	}
	return failedTask("The firewall did not accept it", text)
}

// ---- restart ----

// restartServer restarts a server and waits until it runs a new start of its
// system.
func (a *API) restartServer(run *taskRun, s *taskState, goos string) taskResult {
	began := s.Started
	details := ""
	if !s.found {
		if id, err := a.worker().InstallingOn(s.Server); err != nil {
			return failedTask("Fleet could not see whether updates are being installed", err.Error())
		} else if id != 0 {
			return refusedTask("Updates are being installed there right now", "")
		}
		boot, err := a.worker().BootID(s.Server, goos)
		if err != nil {
			return failedTask(serverwork.WhyNoAnswer(err.Error()), a.redactText(err.Error()))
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
	return a.settle(a.worker().AwaitRestart(s.Server, goos, s.Boot, began, s.found, details))
}

// settle turns the outcome of something that went on without the daemon into a
// result, which the hub does not use when the daemon is stopping.
func (a *API) settle(o serverwork.Outcome) taskResult {
	if o.Stopped {
		return taskResult{State: taskRunning}
	}
	a.events.notify(topicOverview, topicInsights, topicHistory)
	return fromTask(o.Result)
}

// ---- installing updates ----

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
			if id, err := a.worker().InstallingOn(s.Server); err != nil {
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
			return failedTask(serverwork.WhyNoAnswer(problem), problem)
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
	w := a.worker()
	w.Progress = func(part float64) {
		_ = a.tasks.update(run, s, false, func(s *taskState) { s.Progress = &part })
	}
	return a.settle(w.FollowInstall(s.Job, goos, a.announce(run, s)))
}

// announce returns the function that says how far an installation is.
func (a *API) announce(run *taskRun, s *taskState) func(string) {
	return func(summary string) {
		if summary != s.Summary {
			_ = a.tasks.update(run, s, false, func(s *taskState) { s.Summary = summary })
		}
	}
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
	return a.settle(a.worker().FollowWindowsInstall(s.Server, s.Started, a.announce(run, s)))
}
