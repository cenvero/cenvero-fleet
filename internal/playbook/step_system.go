// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/pkg/proto"
)

func output(r proto.ExecResult) tasks.Output {
	return tasks.Output{Stdout: r.Stdout, Stderr: r.Stderr, ExitCode: r.ExitCode, TimedOut: r.TimedOut}
}

// problem is a failure whose technical side is what the command printed.
func problem(message string, out tasks.Output) outcome {
	o := failed(message, "")
	o.stdout = tasks.Details(out.Stdout)
	o.stderr = tasks.Details(out.Stderr)
	return o
}

// ---- package ----

func (d *doer) packages() outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	names, state := d.step.list("name"), d.step.text("state")
	does := d.step.does()
	a := d.own(ctx, tasks.PackageVersions(names), "look at "+does)
	if a.err != nil {
		return d.notBegun(a)
	}
	before, listed, why := tasks.ReadPackages(output(a.ExecResult))
	if !listed {
		return problem(why, output(a.ExecResult))
	}
	var there, missing []string
	for _, name := range names {
		if before[name] == "" {
			missing = append(missing, name)
		} else {
			there = append(there, name)
		}
	}
	todo := names
	switch {
	case state == "installed":
		if todo = missing; len(todo) == 0 {
			return ok("Already there: " + versions(names, before))
		}
	case state == "removed":
		if todo = there; len(todo) == 0 {
			return ok("Not installed, so there is nothing to remove")
		}
	}
	if d.trial {
		switch {
		case state == "removed":
			return changed("Would remove " + andList(todo))
		case len(missing) == 0:
			return changed("Would look for a newer version of " + andList(todo))
		}
		return changed("Would install " + andList(missing))
	}
	if id, err := d.worker(ctx).InstallingOn(d.s.name); err == nil && id != 0 {
		return failed("Updates are being installed there right now", "")
	}
	// As a job: a package manager that is killed in the middle leaves the
	// server in disorder.
	out, o := d.job(ctx, core.JobSpec{Server: d.s.name, Name: d.jobName(), Command: tasks.ChangePackages(state, todo), Shown: does}, fmt.Sprintf("does=%q", does), false)
	if o.status != "" {
		return o
	}
	after, listed, why := tasks.ReadPackages(out)
	var added, updated []string
	for _, name := range todo {
		switch {
		case before[name] == "" && after[name] != "":
			added = append(added, name)
		case before[name] != after[name]:
			updated = append(updated, name)
		}
	}
	d.packageUndo(&o, added)
	if o.back == nil && len(updated) > 0 {
		o.noWay = "The version before cannot be brought back"
		if state == "removed" {
			o.noWay = "A package that was removed is not installed again"
		}
	}
	o.stdout = tasks.Details(out.Stdout)
	fail := func(message string) outcome {
		o.status, o.message = runs.StatusFailed, message
		return o
	}
	switch {
	case why != "":
		return fail(why)
	case !listed:
		return fail("It is not known what the package manager did")
	case state == "removed":
		if len(updated) != len(todo) {
			return fail("It is still installed")
		}
		o.status, o.message = runs.StatusChanged, "Removed "+andList(todo)
		return o
	}
	for _, name := range todo {
		if after[name] == "" {
			return fail("The package manager did its work, but there is no package that is called exactly " + name)
		}
	}
	switch {
	case len(added)+len(updated) == 0:
		o.status, o.message = runs.StatusOK, "Up to date: "+versions(todo, after)
	case len(updated) == 0:
		o.status, o.message = runs.StatusChanged, "Installed "+versions(added, after)
	case len(added) == 0:
		o.status, o.message = runs.StatusChanged, "Updated "+versions(updated, after)
	default:
		o.status, o.message = runs.StatusChanged, "Installed "+versions(added, after)+", updated "+versions(updated, after)
	}
	return o
}

// packageUndo removes what a step installed, and only that.
func (d *doer) packageUndo(o *outcome, added []string) {
	if len(added) == 0 {
		return
	}
	o.back = func(ctx context.Context) runs.Undo {
		does := "package " + strings.Join(added, " ") + " removed"
		out, o := d.job(ctx, core.JobSpec{Server: d.s.name, Name: d.jobName() + " (undo)", Command: tasks.ChangePackages("removed", added), Shown: does}, fmt.Sprintf("does=%q undo=true", does), false)
		if o.status != "" {
			return runs.Undo{Status: runs.UndoFailed, Message: "Removing it failed: " + o.message, Detail: o.detail}
		}
		after, listed, why := tasks.ReadPackages(out)
		left := slices.DeleteFunc(slices.Clone(added), func(name string) bool { return after[name] == "" })
		switch {
		case !listed || len(left) > 0:
			if why == "" {
				why = "it is still installed"
			}
			return runs.Undo{Status: runs.UndoFailed, Message: "Removing it failed: " + why, Detail: tasks.Details(out.Stdout)}
		}
		return runs.Undo{Status: runs.Undone, Message: "Removed " + andList(added) + " again; packages it brought along may still be there"}
	}
}

func versions(names []string, known map[string]string) string {
	list := make([]string, len(names))
	for i, name := range names {
		list[i] = name + " " + known[name]
	}
	return andList(list)
}

// notBegun is the outcome when only looking has failed: nothing was done.
func (d *doer) notBegun(a answer) outcome {
	o := a.failure
	if o.unsure && !o.final {
		o.unsure, o.message = false, "The connection was lost before anything was done"
	}
	return o
}

// ---- service ----

// serviceActions are all things the step or its undo may do to the service.
func (s Step) serviceActions() []string {
	var actions []string
	switch s.text("state") {
	case "running":
		actions = []string{"start", "stop"}
	case "stopped":
		actions = []string{"stop", "start"}
	case "restarted":
		actions = []string{"restart", "stop"}
	case "reloaded":
		actions = []string{"reload", "restart", "start", "stop"}
	}
	if _, given := s.toggle("at_boot"); given {
		actions = append(actions, "enable", "disable")
	}
	return actions
}

func (d *doer) service() outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	name, state := d.step.text("name"), d.step.text("state")
	title := strings.TrimSuffix(name, ".service")
	if state == "reloaded" && d.s.goos == "windows" {
		return impossible("Services of Windows cannot read their settings again; let the step restart it")
	}
	a := d.own(ctx, tasks.ServiceState(d.s.goos, name), "look at "+d.step.does())
	if a.err != nil {
		return d.notBegun(a)
	}
	was, why := tasks.ReadService(output(a.ExecResult))
	switch {
	case why != "":
		return problem(why, output(a.ExecResult))
	case !was.Exists && d.trial && d.s.wouldChange:
		return changed("There is no service " + title + " yet; a step before this one may bring it")
	case !was.Exists:
		o := failed("There is no service "+title, "")
		o.final = state != "stopped"
		return o
	}
	var actions, done, would []string
	add := func(action, past, future string) {
		actions, done, would = append(actions, action), append(done, past), append(would, future)
	}
	switch {
	case state == "running" && !was.Running, state == "reloaded" && !was.Running:
		add("start", "started", "start "+title)
	case state == "stopped" && was.Running:
		add("stop", "stopped", "stop "+title)
	case state == "restarted":
		add("restart", "restarted", "restart "+title)
	case state == "reloaded" && was.CanReload:
		add("reload", "told to read its settings again", "let "+title+" read its settings again")
	case state == "reloaded": // it cannot do so while it runs
		add("restart", "restarted", "restart "+title)
	}
	if at, given := d.step.toggle("at_boot"); given && at != was.AtBoot && !was.BootFixed {
		if at {
			add("enable", "set to start with the server", "let "+title+" start with the server")
		} else {
			add("disable", "set not to start with the server", "not let "+title+" start with the server")
		}
	}
	if len(actions) == 0 {
		if state == "stopped" {
			return ok(title + " does not run already")
		} else if state == "running" {
			return ok(title + " runs already")
		}
		return ok("It is so already")
	}
	if d.trial {
		return changed("Would " + andList(would))
	}
	a = d.own(ctx, tasks.ChangeService(d.s.goos, name, actions...), d.step.does()+" ("+strings.Join(actions, " ")+")")
	if a.err != nil {
		return a.failure
	}
	now, why := tasks.ReadService(output(a.ExecResult))
	o := changed(title + " was " + andList(done))
	d.serviceUndo(&o, title, was, now, state)
	switch {
	case why != "":
		o.status, o.message = runs.StatusFailed, title+": "+why
	case state != "" && state != "stopped" && !now.Running:
		o.status, o.message = runs.StatusFailed, title+" was "+done[0]+", but it does not run"
	case state == "stopped" && now.Running:
		o.status, o.message = runs.StatusFailed, title+" still runs"
	}
	if o.status == runs.StatusFailed {
		o.stdout, o.stderr = tasks.Details(a.Stdout), tasks.Details(a.Stderr)
	}
	return o
}

func (d *doer) serviceUndo(o *outcome, title string, was, now tasks.ServiceStatus, state string) {
	var actions, words []string
	switch {
	case was.Running && !now.Running:
		actions, words = append(actions, "start"), append(words, "runs again")
	case !was.Running && now.Running:
		actions, words = append(actions, "stop"), append(words, "does not run any more")
	case was.Running && state == "restarted":
		actions, words, o.repeat = append(actions, "restart"), append(words, "was restarted once more, with what is there now"), true
	case was.Running && state == "reloaded":
		action := "reload"
		if !was.CanReload {
			action = "restart"
		}
		actions, words, o.repeat = append(actions, action), append(words, "read its settings once more"), true
	}
	if was.AtBoot != now.AtBoot && now.Exists {
		if was.AtBoot {
			actions, words = append(actions, "enable"), append(words, "starts with the server again")
		} else {
			actions, words = append(actions, "disable"), append(words, "does not start with the server any more")
		}
	}
	if len(actions) == 0 {
		return
	}
	repeat := o.repeat
	o.back = func(ctx context.Context) runs.Undo {
		ctx, cancel := context.WithTimeout(ctx, d.limit(5*time.Minute))
		defer cancel()
		failed := func(why, detail string) runs.Undo {
			return runs.Undo{Status: runs.UndoFailed, Message: title + " could not be brought back to its state: " + why, Detail: detail}
		}
		if repeat {
			// What undid the steps before may have stopped it.
			a := d.own(ctx, tasks.ServiceState(d.s.goos, d.step.text("name")), "look at "+d.step.does())
			if a.err != nil {
				return failed(a.failure.message, a.err.Error())
			}
			if s, why := tasks.ReadService(output(a.ExecResult)); why == "" && !s.Running {
				return runs.Undo{Status: runs.Undone, Message: title + " does not run any more"}
			}
		}
		a := d.own(ctx, tasks.ChangeService(d.s.goos, d.step.text("name"), actions...), d.step.does()+" ("+strings.Join(actions, " ")+") undo=true")
		if a.err != nil {
			return failed(a.failure.message, a.err.Error())
		}
		s, why := tasks.ReadService(output(a.ExecResult))
		switch {
		case !s.Exists:
			return runs.Undo{Status: runs.UndoNone, Message: "There is no service " + title + " any more"}
		case why != "":
			return failed(why, a.Stdout+a.Stderr)
		case s.Running != was.Running:
			return failed("it does not run", a.Stdout+a.Stderr)
		}
		return runs.Undo{Status: runs.Undone, Message: title + " " + andList(words)}
	}
}

// ---- updates ----

func (d *doer) updates() outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	goos := d.s.goos
	if d.trial {
		command, err := tasks.Command(tasks.CheckUpdates, goos, nil)
		if err != nil {
			return impossible(err.Error())
		}
		a := d.own(ctx, command, "look for updates")
		if a.err != nil {
			return d.notBegun(a)
		}
		r := tasks.Read(tasks.CheckUpdates, goos, nil, output(a.ExecResult))
		found, _ := r.Value.(tasks.Updates)
		switch {
		case r.State != tasks.Done:
			return problem(r.Summary, output(a.ExecResult))
		case found.Count == 0:
			return ok(r.Summary)
		}
		o := changed("Would install " + count(found.Count, "update"))
		o.stdout = strings.Join(found.Names, "\n")
		return o
	}
	w := d.worker(ctx)
	if id, err := w.InstallingOn(d.s.name); err != nil {
		return failed("Fleet could not see whether updates are being installed already", err.Error())
	} else if id != 0 {
		return failed("Updates are being installed there already", "")
	}
	command, err := tasks.Command(tasks.InstallUpdates, goos, nil)
	if err != nil {
		return impossible(err.Error())
	}
	var end serverwork.Outcome
	if goos == "windows" {
		began := time.Now()
		a := d.own(context.WithoutCancel(ctx), command, "updates all")
		if a.err != nil && !a.failure.unsure {
			return a.failure
		}
		if a.err == nil {
			if r := tasks.Read(tasks.InstallUpdates, goos, nil, output(a.ExecResult)); r.State != tasks.Done {
				return problem(r.Summary, output(a.ExecResult))
			}
		}
		end = w.FollowWindowsInstall(d.s.name, began, d.say)
	} else {
		d.r.audit("job.run.start", d.s.name, fmt.Sprintf("task=%q playbook=%q", tasks.InstallUpdates, d.r.p.Playbook.Title))
		launch, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		rec, _, err := d.r.e.app.StartJob(launch, core.JobSpec{Server: d.s.name, Name: "Install updates", Command: command, Task: tasks.InstallUpdates, Run: d.r.active.ID})
		details := fmt.Sprintf("task=%q playbook=%q id=%d", tasks.InstallUpdates, d.r.p.Playbook.Title, rec.ID)
		if err != nil {
			details += fmt.Sprintf(" error=%q", d.r.clean(err.Error()))
		}
		d.r.audit("job.run", d.s.name, details)
		if err != nil && rec.ID == 0 {
			if strings.Contains(err.Error(), "nothing was started") {
				return failed("The installation could not be started there", err.Error())
			}
			return outcome{status: runs.StatusUnreachable, message: serverwork.WhyNoAnswer(err.Error()), detail: err.Error()}
		}
		end = w.FollowInstall(rec.ID, goos, d.say)
	}
	if end.Stopped {
		return outcome{status: runs.StatusFailed, message: "Fleet does not wait any longer, but the updates go on being installed there", unsure: true, final: true}
	}
	done, _ := end.Value.(tasks.Updates)
	o := outcome{status: runs.StatusFailed, message: end.Summary, detail: end.Details, unsure: end.Unknown}
	if done.Count > 0 {
		o.noWay = "Updates cannot be taken back"
	}
	if end.State == tasks.Done {
		o.status, o.detail = runs.StatusOK, ""
		if done.Count > 0 {
			o.status, o.stdout = runs.StatusChanged, strings.Join(done.Names, "\n")
		}
	}
	return o
}

// ---- restart ----

func (d *doer) restart() outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	goos := d.s.goos
	if d.step.text("how") != "always" {
		a := d.own(ctx, tasks.NeedsRestart(goos), "look whether a restart is needed")
		if a.err != nil {
			return d.notBegun(a)
		}
		needed, known := tasks.ReadNeedsRestart(output(a.ExecResult))
		switch {
		case !known:
			return problem("The server does not say whether it needs a restart", output(a.ExecResult))
		case !needed && d.trial && d.s.wouldChange:
			return ok("Not needed now, but the steps before this one may change that")
		case !needed:
			return ok("Not needed")
		}
	}
	if d.trial {
		return changed("Would restart the server")
	}
	w := d.worker(ctx)
	if id, err := w.InstallingOn(d.s.name); err != nil {
		return failed("Fleet could not see whether updates are being installed", err.Error())
	} else if id != 0 {
		return failed("Updates are being installed there right now, so it was not restarted", "")
	}
	boot, err := w.BootID(d.s.name, goos)
	if err != nil {
		return d.notBegun(d.noAnswer(ctx, err))
	}
	command, err := tasks.Command(tasks.Restart, goos, nil)
	if err != nil {
		return impossible(err.Error())
	}
	began := time.Now()
	a := d.own(ctx, command, "restart")
	if a.err != nil && !a.failure.unsure {
		return a.failure
	}
	if a.err == nil {
		if r := tasks.Read(tasks.Restart, goos, nil, output(a.ExecResult)); r.State != tasks.Done && a.Signal == "" {
			return problem(r.Summary, output(a.ExecResult))
		}
	}
	d.say("Restarting")
	if t := d.limit(0); t > 0 {
		w.Times.RestartLimit = t
	}
	end := w.AwaitRestart(d.s.name, goos, boot, began, false, "")
	switch {
	case end.Stopped && d.ctx.Err() == nil:
		return failed("No answer since the restart", "")
	case end.Stopped:
		return outcome{status: runs.StatusFailed, message: "It was told to restart; Fleet does not wait until it is back", unsure: true, final: true}
	case end.State != tasks.Done:
		return failed(end.Summary, end.Details)
	}
	o := changed(end.Summary)
	o.noWay = "A restart cannot be taken back"
	return o
}

// ---- wait ----

func (s Step) waitCommand(goos string) string {
	if address := s.text("url"); address != "" {
		return tasks.AskURL(goos, address)
	}
	port, _ := strconv.Atoi(s.text("port"))
	return tasks.PortInUse(goos, port)
}

func (d *doer) wait() outcome {
	what, there := "the command succeeds", "The command succeeded"
	if port := d.step.text("port"); port != "" {
		what, there = "port "+port+" is in use", "Port "+port+" is in use"
	} else if address := d.step.text("url"); address != "" {
		what, there = address+" answers", address+" answers"
	}
	if d.trial {
		return skipped("Would wait until " + what)
	}
	limit := duration(d.step.text("for"))
	if t := d.limit(0); t > 0 {
		limit = min(limit, t)
	}
	ctx, cancel := context.WithTimeout(d.ctx, limit)
	defer cancel()
	began := time.Now()
	pause := min(time.Second, max(limit/20, 10*time.Millisecond))
	last := "it did not answer"
	var printed proto.ExecResult
	for tries := 0; ; tries++ {
		// One look may take until the end, and one more is allowed to a server
		// that answers slowly.
		look, cancel := context.WithTimeout(d.ctx, max(time.Until(began.Add(limit)), 15*time.Second))
		good, why, r, a := d.look(look)
		cancel()
		if a.failure.final {
			return a.failure
		}
		if good {
			o := ok(there)
			if tries > 0 {
				o.message += ", after " + serverwork.Duration(time.Since(began))
			}
			return o
		}
		if why != "" {
			last = why
		}
		if a.err == nil {
			printed = r
		}
		select {
		case <-ctx.Done():
			if d.ctx.Err() != nil {
				o := d.stopped()
				o.unsure = false
				return o
			}
			o := failed("Waited "+serverwork.Duration(time.Since(began))+", but "+last, "")
			o.stdout, o.stderr = printed.Stdout, printed.Stderr
			return o
		case <-time.After(pause):
		}
		pause = min(pause*3/2, 5*time.Second)
	}
}

// look asks once whether what a step waits for is there. why says what is
// wrong with it.
func (d *doer) look(ctx context.Context) (good bool, why string, r proto.ExecResult, a answer) {
	if command := d.step.text("command"); command != "" {
		a = d.written(ctx, command)
		if a.err != nil {
			return false, "there was no answer: " + a.failure.message, r, a
		}
		return a.ExitCode == 0, "the command still reports an error", a.ExecResult, a
	}
	a = d.own(ctx, d.step.waitCommand(d.s.goos), d.step.does())
	if a.err != nil {
		return false, "there was no answer: " + a.failure.message, r, a
	}
	if port := d.step.text("port"); port != "" {
		return a.ExitCode == 0, "no program uses port " + port, r, a
	}
	status, problem := tasks.ReadStatus(output(a.ExecResult))
	wanted, _ := strconv.Atoi(d.step.text("status"))
	switch {
	case problem != "":
		a.failure = impossible(problem)
		return false, problem, r, a
	case status == 0:
		return false, "nothing answers there", proto.ExecResult{Stderr: a.Stderr}, a
	case wanted == 0 && status < 400, wanted != 0 && status == wanted:
		return true, "", r, a
	}
	return false, fmt.Sprintf("it answers with the status %d", status), r, a
}
