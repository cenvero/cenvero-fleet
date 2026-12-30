// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/safetext"
)

const (
	// maxAtOnce bounds the servers of a group that are worked on at a time.
	maxAtOnce = 64
	// What is kept of a result.
	maxMessage = 600
	maxOutput  = 32 << 10
	maxDiff    = 32 << 10

	answerPoll = 250 * time.Millisecond
	// showEvery is how often the recap of a run that goes on is told at most.
	showEvery = time.Second
)

// running is a run this process is working on.
type running struct {
	e       *Engine
	p       *Plan
	ctx     context.Context // ends when the run is to stop
	active  *runs.ActiveRun
	log     *runs.EventLog
	secrets map[string]string // by the name of the input
	clean   func(string) string
	servers []*server

	mu      sync.Mutex
	changed bool // since the recap was told
	kept    int  // files in the run's folder

	question int
	// ended says why the run stops before its end, which is not a failure.
	ended string
}

// server is a server of a run.
type server struct {
	*target
	// The rest belongs to whoever works on the server at the moment.
	results []runs.Result // of each step
	changes map[string]bool
	undo    []undoable
	failed  bool
	// wouldChange: in a trial, a step before would have changed something.
	wouldChange bool
}

type undoable struct {
	index  int
	back   func(context.Context) runs.Undo
	noWay  string
	repeat bool
}

// Start starts a planned run. each, when set, is given every event as it
// happens. The run goes on when ctx ends; only Cancel stops it.
func (e *Engine) Start(ctx context.Context, p *Plan, each func(runs.Event)) (*runs.ActiveRun, error) {
	secrets, clean, err := e.open(p)
	if err != nil {
		return nil, err
	}
	run, err := e.newRun(p, clean, false)
	if err != nil {
		return nil, err
	}
	if err := e.Runs.Create(run.ID); err != nil {
		return nil, err
	}
	active, err := e.launch(ctx, p, run, secrets, clean, each, nil)
	if err != nil {
		_ = os.RemoveAll(e.Runs.Path(run.ID))
	}
	return active, err
}

// open reads the secrets of a run and returns the function that masks them.
func (e *Engine) open(p *Plan) (map[string]string, func(string) string, error) {
	secrets, err := e.secrets(p.Playbook)
	if err != nil {
		return nil, nil, err
	}
	var masked []string
	for _, value := range secrets {
		masked = append(masked, value, strings.TrimSpace(value))
	}
	clean, err := runs.Redactor(e.app.ConfigDir, core.SecretParts(masked)...)
	return secrets, clean, err
}

// launch begins to work on a run whose folder exists. ended, when set, is given
// the run before anybody hears that it is over.
func (e *Engine) launch(ctx context.Context, p *Plan, run runs.Run, secrets map[string]string, clean func(string) string, each func(runs.Event), ended func(runs.Run)) (*runs.ActiveRun, error) {
	active, runCtx, err := e.Begin(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	release, err := e.Runs.Own(run.ID)
	if err != nil {
		active.End()
		return nil, err
	}
	started := time.Now().UTC().Truncate(time.Millisecond)
	run.State, run.StartedAt = runs.StateRunning, &started
	state := ""
	log, err := e.Runs.OpenLog(run, func(event runs.Event) {
		if each != nil {
			each(event)
		}
		if event.Run != nil && event.Run.State != state {
			if state != "" && e.Notify != nil {
				e.Notify()
			}
			state = event.Run.State
		}
	})
	if err == nil {
		active.Log = log
		// A run that cannot be recorded does not happen: it may change many
		// servers.
		if err = e.app.Audit("playbook.run", strings.Join(run.Servers, ","), fmt.Sprintf("playbook=%q file=%q steps=%d on_fail_rollback=%t %s",
			clean(p.Playbook.Title), run.Playbook, len(p.Playbook.Steps), run.OnFail == OnFailRollback, runs.Details(run))); err != nil {
			err = fmt.Errorf("refusing to run playbook %q: could not write the audit log: %w", p.Playbook.Title, err)
		}
	}
	if err != nil {
		if log != nil {
			log.Close()
		}
		release()
		active.End()
		return nil, err
	}
	r := &running{e: e, p: p, ctx: runCtx, active: active, log: log, secrets: secrets, clean: clean}
	for _, t := range p.targets {
		r.servers = append(r.servers, &server{target: t, results: make([]runs.Result, len(p.Playbook.Steps)), changes: map[string]bool{}})
	}
	r.log.Update(true, func(*runs.Run) {})
	r.log.Add(runs.Event{Type: runs.EventPlay, Play: &runs.Play{ID: 1, Name: run.Title}})
	for i, step := range p.Playbook.Steps {
		r.log.Add(runs.Event{Type: runs.EventTask, Task: &runs.Task{ID: i + 1, Play: 1, Name: r.text(shortName(step.Name), maxMessage), Action: step.Kind}})
	}
	go func() {
		defer active.End()
		defer log.Close()
		r.work()
		if ended != nil {
			ended(log.Current())
		}
		release()
		e.Runs.Prune()
	}()
	return active, nil
}

func (r *running) audit(action, target, details string) { _ = r.e.app.Audit(action, target, details) }

// text makes a text fit to keep and show: masked, without control characters
// that would do something to a terminal, and bounded.
func (r *running) text(s string, limit int) string {
	if s == "" {
		return ""
	}
	// Masked first, as a cut could hide the pattern of a secret, but not in
	// full: this may be the content of a file.
	if len(s) > 8*limit {
		s = s[:4*limit] + "\n…\n" + s[len(s)-4*limit:]
	}
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n")
	s = safetext.Terminal(r.clean(s), true)
	if len(s) <= limit {
		return s
	}
	// The end is where the errors are.
	head := safetext.Bound(s, limit/4)
	return head + "\n…\n" + strings.ToValidUTF8(s[len(s)-(limit-limit/4):], "")
}

// ---- the run ----

func (r *running) work() {
	stopWatching := make(chan struct{})
	var watching sync.WaitGroup
	watching.Go(func() { r.watch(stopWatching) })
	defer func() { _ = os.RemoveAll(r.e.Runs.Path(r.active.ID, "former")) }()

	groups := r.groups()
	rollout := r.p.Playbook.Rollout
	failures := 0
	for i, group := range groups {
		if i > 0 && !r.p.Request.Check && rollout.Pause != "" {
			r.pause(duration(rollout.Pause))
		}
		if r.over() {
			r.leave(group, r.whyOver())
			continue
		}
		r.group(group)
		bad := 0
		for _, s := range group {
			if s.failed {
				bad++
			}
		}
		failures += bad
		if r.over() || i == len(groups)-1 || r.p.Request.Check {
			continue
		}
		if i == 0 && rollout.First > 0 && bad > 0 || rollout.StopAfter > 0 && failures >= rollout.StopAfter {
			for _, rest := range groups[i+1:] {
				r.leave(rest, "Not begun, because it failed on "+count(failures, "server")+" before")
			}
			break
		}
	}
	close(stopWatching)
	watching.Wait()
	r.finish()
}

// groups is Plan.groups with what the run knows of the servers.
func (r *running) groups() [][]*server {
	byName := map[string]*server{}
	for _, s := range r.servers {
		byName[s.name] = s
	}
	var groups [][]*server
	for _, targets := range r.p.groups() {
		group := make([]*server, len(targets))
		for i, t := range targets {
			group[i] = byName[t.name]
		}
		groups = append(groups, group)
	}
	return groups
}

// over reports whether the run is to end now.
func (r *running) over() bool { return r.ctx.Err() != nil || r.ended != "" }

func (r *running) whyOver() string {
	if r.ended != "" {
		return "Not begun, because " + r.ended
	}
	return "Not begun, because the run was stopped"
}

func (r *running) pause(d time.Duration) {
	select {
	case <-r.ctx.Done():
	case <-time.After(d):
	}
}

// leave marks everything as not done on servers that are not begun.
func (r *running) leave(group []*server, why string) {
	for _, s := range group {
		r.skipFrom(s, 0, why)
	}
}

func (r *running) skipFrom(s *server, from int, why string) {
	for i := from; i < len(r.p.Playbook.Steps); i++ {
		if s.results[i].Status == "" {
			r.report(s, i, skipped(why), time.Now())
		}
	}
}

func (r *running) rollback() bool { return !r.p.Request.Check && r.p.Playbook.OnFail == OnFailRollback }

// group does the steps on the servers of a group: on all of them side by side,
// until a step asks. When one fails and what was done is to be undone, the
// others stop, and then it is undone on all of them.
func (r *running) group(group []*server) {
	core.ForEachLimit(len(group), maxAtOnce, func(i int) { r.prepare(group[i]) })
	steps := r.p.Playbook.Steps
	var mu sync.Mutex
	broken := "" // the server that failed first
	for from := 0; from < len(steps); {
		to := from
		for to < len(steps) && steps[to].Kind != KindAsk {
			to++
		}
		core.ForEachLimit(len(group), maxAtOnce, func(n int) {
			s := group[n]
			for i := from; i < to && !s.failed; i++ {
				mu.Lock()
				other := broken
				mu.Unlock()
				if r.ctx.Err() != nil || other != "" && r.rollback() {
					return
				}
				if r.step(s, i) {
					continue
				}
				mu.Lock()
				s.failed = true
				if broken == "" {
					broken = s.name
				}
				mu.Unlock()
			}
		})
		if r.over() || broken != "" && r.rollback() {
			break
		}
		if to < len(steps) {
			if r.ask(group, to); r.over() {
				break
			}
		}
		from = to + 1
	}
	for _, s := range group {
		why := "Not done, because a step before it failed"
		switch {
		case r.ended != "":
			why = "Not done, because " + r.ended
		case r.ctx.Err() != nil:
			why = "Not done, because the run was stopped"
		case !s.failed:
			why = "Not done, because it failed on " + broken
		}
		r.skipFrom(s, 0, why)
	}
	// Somebody who stops a run does not want it to go on doing things.
	if r.rollback() && r.ctx.Err() == nil && (broken != "" || r.ended != "") {
		core.ForEachLimit(len(group), maxAtOnce, func(i int) { r.undo(group[i]) })
	}
}

// prepare finds out the system of a server that never said. Commands do not
// need to know it.
func (r *running) prepare(s *server) {
	if s.goos == "" && slices.ContainsFunc(r.p.Playbook.Steps, func(step Step) bool {
		return step.Kind != KindCommand && step.Kind != KindAsk || len(step.optionList("systems")) > 0
	}) {
		if record, err := r.e.app.GetServer(s.name); err == nil {
			known := []core.ServerRecord{record}
			r.e.app.WithKnownOS(known)
			s.goos = strings.ToLower(strings.TrimSpace(known[0].Observed.OS))
		}
	}
	if s.goos == "" {
		s.goos = "linux"
	}
}

// step does a step on a server and reports whether the server goes on.
func (r *running) step(s *server, i int) bool {
	step := r.p.Playbook.Steps[i]
	began := time.Now()
	if why := s.leftOut(step); why != "" {
		r.report(s, i, skipped(why), began)
		return true
	}
	if names := step.optionList("if_changed"); len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool { return s.changes[name] }) {
		why := "Not needed, because nothing changed before it"
		if r.p.Request.Check {
			why = "Would not be needed"
		}
		r.report(s, i, skipped(why), began)
		return true
	}
	filled, _, err := s.fillIn(step)
	if err != nil {
		r.report(s, i, impossible(err.Error()), began)
		return false
	}
	r.report(s, i, outcome{status: runs.StatusRunning}, began)
	r.log.Update(false, func(run *runs.Run) { run.CurrentTask = r.text(shortName(step.Name), maxMessage) })
	d := &doer{r: r, s: s, step: filled, index: i, ctx: r.ctx, trial: r.p.Request.Check, began: began}
	o := d.do()
	times, wait := step.retry()
	guarded := step.Kind != KindCommand || step.text("check") != ""
	for n := 1; n <= times && !d.trial && !o.final && (o.status == runs.StatusFailed || o.status == runs.StatusUnreachable); n++ {
		// What may have been done is not done twice, unless the step notices.
		if o.unsure && !guarded {
			break
		}
		d.say(fmt.Sprintf("%s; trying again (%d of %d)", o.message, n, times))
		if r.pause(wait); r.ctx.Err() != nil {
			break
		}
		before := o
		o = d.do().after(before)
	}
	if o.status == runs.StatusChanged {
		s.changes[step.Name], s.wouldChange = true, true
	}
	if o.back != nil || o.noWay != "" {
		s.undo = append(s.undo, undoable{index: i, back: o.back, noWay: o.noWay, repeat: o.repeat})
	}
	good := o.status != runs.StatusFailed && o.status != runs.StatusUnreachable
	ignored := !good && o.status == runs.StatusFailed && step.optionOn("ignore_failure") && r.ctx.Err() == nil
	r.reportAs(s, i, o, began, ignored)
	return good || ignored
}

// after is the outcome of another attempt: what the ones before it changed
// has to be undone as well.
func (o outcome) after(before outcome) outcome {
	switch now := o.back; {
	case before.back == nil:
		return o
	case now == nil:
		o.back, o.repeat = before.back, before.repeat
	default:
		o.back = func(ctx context.Context) runs.Undo {
			if undo := now(ctx); undo.Status == runs.UndoFailed {
				return undo
			}
			return before.back(ctx)
		}
	}
	if o.status == runs.StatusOK {
		o.status = runs.StatusChanged
	}
	return o
}

// undo takes back what the steps changed on a server, the last one first.
func (r *running) undo(s *server) {
	var again []undoable
	do := func(u undoable) {
		result := s.results[u.index]
		undo := runs.Undo{Status: runs.UndoNone, Message: u.noWay}
		switch {
		case r.ctx.Err() != nil:
			undo = runs.Undo{Status: runs.UndoFailed, Message: "Not undone, because the run was stopped"}
		case u.back != nil:
			undo = u.back(r.ctx)
			if r.ctx.Err() != nil && undo.Status == runs.UndoFailed {
				undo.Message = "Stopped while it was being undone"
			}
		}
		undo.Message, undo.Stderr, undo.Detail = r.text(undo.Message, maxMessage), r.text(undo.Stderr, maxOutput), r.text(undo.Detail, maxOutput)
		result.Undo = &undo
		r.record(s, u.index, result)
		r.audit("playbook.undo", s.name, fmt.Sprintf("playbook=%q step=%q status=%s run=%s", r.clean(r.p.Playbook.Title), r.clean(r.p.Playbook.Steps[u.index].Name), undo.Status, r.active.ID))
	}
	for _, u := range slices.Backward(s.undo) {
		if u.repeat {
			again = append(again, u)
			continue
		}
		do(u)
	}
	for _, u := range slices.Backward(again) { // in their own order
		do(u)
	}
}

// ask stops the run until a person has answered the question of a step for
// the servers of the group.
func (r *running) ask(group []*server, i int) {
	step := r.p.Playbook.Steps[i]
	began := time.Now()
	var asked []*server
	var names []string
	text := ""
	for _, s := range group {
		if s.failed {
			continue
		}
		if r.p.Request.Check {
			question := r.p.Playbook.show(step.text("question"))
			if filled, _, err := s.fillIn(step); err == nil {
				question = filled.text("question")
			}
			r.report(s, i, skipped("Would ask: "+question), began)
			continue
		}
		why := s.leftOut(step)
		if changed := step.optionList("if_changed"); why == "" && len(changed) > 0 && !slices.ContainsFunc(changed, func(name string) bool { return s.changes[name] }) {
			why = "Not needed, because nothing changed before it"
		}
		if why != "" {
			r.report(s, i, skipped(why), began)
			continue
		}
		filled, _, err := s.fillIn(step)
		if err != nil {
			r.report(s, i, impossible(err.Error()), began)
			s.failed = true
			continue
		}
		if text == "" {
			text = filled.text("question")
		}
		asked, names = append(asked, s), append(names, s.name)
	}
	if len(asked) == 0 {
		return
	}
	finish := func(o outcome) {
		for _, s := range asked {
			r.report(s, i, o, began)
		}
	}
	if r.p.Request.Yes {
		finish(ok("Answered yes in advance"))
		return
	}
	for _, s := range asked {
		r.report(s, i, outcome{status: runs.StatusRunning, message: "Waits for an answer"}, began)
	}
	r.question++
	question := &runs.Question{ID: r.question, Text: r.text(text, maxMessage), Servers: names}
	r.log.Update(true, func(run *runs.Run) {
		run.State, run.Question, run.Recap = runs.StateAsking, question, r.recap()
	})
	limit := r.e.answerLimit
	if t := step.option("timeout"); t != "" {
		limit = min(limit, duration(t))
	}
	answer, given := r.await(question.ID, limit)
	r.log.Update(true, func(run *runs.Run) { run.State, run.Question = runs.StateRunning, nil })
	switch {
	case given && answer.Yes:
		finish(ok("Answered yes by " + answer.By))
	case given:
		finish(skipped("Answered no by " + answer.By))
		r.ended = "the answer to “" + question.Text + "” was no"
	case r.ctx.Err() != nil:
		finish(skipped("Not answered, because the run was stopped"))
	default:
		finish(skipped("Nobody answered in time, which counts as no"))
		r.ended = "nobody answered “" + question.Text + "” in time"
	}
}

func (r *running) await(question int, limit time.Duration) (runs.Answer, bool) {
	deadline := time.Now().Add(limit)
	ticker := time.NewTicker(answerPoll)
	defer ticker.Stop()
	for {
		if answer, ok := r.e.Runs.ReadAnswer(r.active.ID, question); ok {
			return answer, true
		}
		select {
		case <-r.ctx.Done():
			return runs.Answer{}, false
		case <-ticker.C:
			if time.Now().After(deadline) {
				return runs.Answer{}, false
			}
		}
	}
}

// Answer answers the question a run asks at the moment, whichever fleet
// process runs it.
func (e *Engine) Answer(id string, yes bool) (runs.Run, error) {
	run, err := e.Get(id)
	if err != nil {
		return runs.Run{}, err
	}
	if run.State != runs.StateAsking || run.Question == nil {
		return runs.Run{}, runs.ErrNotAsked
	}
	if err := e.Runs.WriteAnswer(id, run.Question.ID, runs.Answer{Yes: yes, By: e.app.Operator()}); err != nil {
		return runs.Run{}, err
	}
	_ = e.app.Audit("playbook.answer", strings.Join(run.Question.Servers, ","), fmt.Sprintf("run=%s question=%q yes=%t", id, run.Question.Text, yes))
	// The answer to this is the run as it goes on.
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		now, err := e.Get(id)
		if err != nil {
			return runs.Run{}, err
		}
		if now.Question == nil || now.Question.ID != run.Question.ID {
			return now, nil
		}
	}
	return run, nil
}

// ---- results ----

func (r *running) report(s *server, i int, o outcome, began time.Time) {
	r.reportAs(s, i, o, began, false)
}

func (r *running) reportAs(s *server, i int, o outcome, began time.Time, ignored bool) {
	result := runs.Result{
		Task: i + 1, Server: s.name, Status: o.status, Ignored: ignored, Action: r.p.Playbook.Steps[i].Kind,
		Message: r.text(o.message, maxMessage), Stdout: r.text(o.stdout, maxOutput), Stderr: r.text(o.stderr, maxOutput),
		ExitCode: o.exit, Diff: r.text(o.diff, maxDiff), Detail: r.text(o.detail, maxOutput),
	}
	if result.Stderr == "" {
		result.Stderr = result.Detail
	}
	if o.status != runs.StatusRunning {
		result.DurationMS = time.Since(began).Milliseconds()
	}
	r.record(s, i, result)
}

func (r *running) record(s *server, i int, result runs.Result) {
	r.mu.Lock()
	s.results[i], r.changed = result, true
	r.mu.Unlock()
	r.log.Add(runs.Event{Type: runs.EventResult, Result: &result})
}

// note changes the sentence of a step that is going on.
func (r *running) note(s *server, i int, message string) {
	r.mu.Lock()
	result := s.results[i]
	r.mu.Unlock()
	if message = r.text(message, maxMessage); result.Status != runs.StatusRunning || result.Message == message {
		return
	}
	result.Message = message
	r.record(s, i, result)
}

// recap counts what the servers came to so far.
func (r *running) recap() []runs.Recap {
	r.mu.Lock()
	defer r.mu.Unlock()
	recap := make([]runs.Recap, len(r.servers))
	for i, s := range r.servers {
		recap[i].Server = s.name
		for _, result := range s.results {
			recap[i].Count(result)
		}
	}
	r.changed = false
	return recap
}

// watch tells the recap now and then, and stops the run when any fleet process
// asked for that.
func (r *running) watch(done <-chan struct{}) {
	ticker := time.NewTicker(answerPoll)
	defer ticker.Stop()
	// The recap of many servers is long.
	every := max(showEvery, time.Duration(len(r.servers))*20*time.Millisecond)
	told := time.Now()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		if r.ctx.Err() == nil && r.e.Runs.CancelRequested(r.active.ID) {
			r.active.Cancel()
		}
		r.mu.Lock()
		changed := r.changed
		r.mu.Unlock()
		if changed && time.Since(told) >= every {
			recap := r.recap()
			r.log.Update(true, func(run *runs.Run) { run.Recap = recap })
			told = time.Now()
		}
	}
}

func (r *running) finish() {
	recap := r.recap()
	bad := false
	for i, s := range r.servers {
		recap[i].SettleSteps()
		if recap[i].Status == runs.StatusFailed || recap[i].Status == runs.StatusUnreachable {
			bad = true
		}
		r.audit("playbook.result", s.name, r.resultDetails(s))
	}
	ended := time.Now().UTC().Truncate(time.Millisecond)
	r.log.Update(true, func(run *runs.Run) {
		run.EndedAt, run.DurationMS, run.CurrentTask, run.Question = &ended, ended.Sub(*run.StartedAt).Milliseconds(), "", nil
		run.Recap = recap
		switch {
		case r.ctx.Err() != nil && r.e.Closing():
			run.State, run.Error = runs.StateInterrupted, "fleet was stopped while it ran"
		case r.ctx.Err() != nil:
			run.State = runs.StateCanceled
		case r.ended != "":
			run.State, run.Error = runs.StateCanceled, r.ended
		case bad:
			run.State = runs.StateFailed
		default:
			run.State = runs.StateSucceeded
		}
	})
	run := r.log.Current()
	details := fmt.Sprintf("run=%s playbook=%q title=%q check=%t state=%s duration_ms=%d", run.ID, run.Playbook, run.Title, run.Check, run.State, run.DurationMS)
	if run.Error != "" {
		details += fmt.Sprintf(" error=%q", run.Error)
	}
	r.audit("playbook.end", strings.Join(run.Servers, ","), details)
}

// statusNames are the names the audit log and the command line have always had
// for what came of a step.
var statusNames = map[string]string{runs.StatusOK: "satisfied", runs.StatusChanged: "applied", runs.StatusSkipped: "skipped", runs.StatusFailed: "failed", runs.StatusUnreachable: "failed"}

// StatusName is the name of what came of a step for the command line.
func StatusName(result runs.Result) string {
	if result.Undo != nil && result.Status != runs.StatusFailed {
		if result.Undo.Status == runs.UndoNone {
			return "rollback-skipped"
		}
		return "rolledback"
	}
	return statusNames[result.Status]
}

func (r *running) resultDetails(s *server) string {
	status, why := "ok", ""
	names := make([]string, 0, len(s.results))
	for i, result := range s.results {
		name := r.clean(r.p.Playbook.Steps[i].Name)
		names = append(names, name+"="+StatusName(result))
		if StatusName(result) == "failed" && !result.Ignored && why == "" {
			status, why = "failed", fmt.Sprintf("step %q failed", name)
		}
	}
	details := fmt.Sprintf("playbook=%q status=%s steps=%q", r.clean(r.p.Playbook.Title), status, strings.Join(names, ","))
	if why != "" {
		details += fmt.Sprintf(" error=%q", why)
	}
	return details + " run=" + r.active.ID
}

// ---- former files ----

func (r *running) keepFile(data []byte) (string, error) {
	dir := r.e.Runs.Path(r.active.ID, "former")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	r.mu.Lock()
	r.kept++
	name := fmt.Sprintf("%d", r.kept)
	r.mu.Unlock()
	file, err := os.OpenFile(r.e.Runs.Path(r.active.ID, "former", name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	return name, cmp.Or(err, file.Close())
}

func (r *running) keptFile(name string) ([]byte, error) {
	if name == "" {
		return nil, errors.New("the former file was not kept")
	}
	return os.ReadFile(r.e.Runs.Path(r.active.ID, "former", name))
}

// ---- approval ----

// keep copies the playbook, and the files it names, into dir.
func (p *Plan) keep(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files := map[string][]byte{p.Name: []byte(p.text)}
	for name, data := range p.files {
		if text, twice := files[name]; twice && !bytes.Equal(text, data) {
			return fmt.Errorf("%s was changed while it was read; try again", name)
		}
		files[name] = data
	}
	for name, data := range files {
		name = filepath.FromSlash(name)
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("keep a copy of %s: %w", name, err)
		}
		_, err = file.Write(data)
		if err := cmp.Or(err, file.Close()); err != nil {
			return fmt.Errorf("keep a copy of %s: %w", name, err)
		}
	}
	return nil
}

// Stage records a run that waits for approval. Its content is copied now, and the
// approval is for that copy, and for the servers' tags.
func (e *Engine) Stage(p *Plan, origin core.ApprovalOrigin) (runs.Run, error) {
	clean, err := runs.Redactor(e.app.ConfigDir)
	if err != nil {
		return runs.Run{}, err
	}
	run, err := e.newRun(p, clean, true)
	if err != nil {
		return runs.Run{}, err
	}
	request := p.Request
	request.Servers, request.Group, request.All = p.Servers, "", false
	request.Inputs = p.values // with the defaults of now
	data, err := json.Marshal(request)
	if err != nil {
		return runs.Run{}, err
	}
	return e.Keeper.Stage(run, func(run *runs.Run, dir string, store *core.ApprovalStore, targets map[string]string) (string, error) {
		if err := p.keep(dir); err != nil {
			return "", fmt.Errorf("the run cannot be approved: %w", err)
		}
		return store.StagePlaybook(core.ApprovalRun{
			RunID: run.ID, Playbook: run.Playbook, Title: run.Title, Digest: p.covered(), Targets: targets, Check: run.Check, Options: run.Options, Shown: p.shown(*run, clean), Request: data,
		}, core.DefaultApprovalTTL, origin)
	})
}

// shown is everything besides the content of the playbook that decides what a
// run does, for whoever has to approve it.
//
// Nothing is left out or cut. Characters that do not show are as they are: those
// who show the request mark them.
func (p *Plan) shown(run runs.Run, clean func(string) string) []core.ApprovalDetail {
	shown := []core.ApprovalDetail{}
	add := func(label, value string) { shown = append(shown, core.ApprovalDetail{Label: label, Value: value}) }
	for _, in := range p.Playbook.Inputs {
		value := cmp.Or(clean(p.values[in.Name]), "(empty)")
		if in.Secret != "" {
			value = "from " + in.Secret
		}
		add(clean(in.Label), value)
	}
	if run.Check {
		return shown
	}
	for _, tag := range p.tagsUsed() {
		add("Tag "+tag, p.tagValues(tag))
	}
	add("If a step fails", map[string]string{OnFailStop: "It stops there", OnFailRollback: "What was done is undone"}[run.OnFail])
	groups := p.groups()
	if len(run.Servers) > 1 {
		sizes := make([]string, 0, len(groups))
		for _, g := range groups[:min(len(groups), 5)] {
			sizes = append(sizes, fmt.Sprint(len(g)))
		}
		// After the first group all are of one size, but for what is left at the end.
		if len(groups) > 5 {
			sizes = []string{fmt.Sprint(len(groups[0])), fmt.Sprintf("%d at a time", len(groups[1]))}
		}
		add("Servers at once", strings.Join(sizes, ", then "))
	}
	if p.Request.Yes {
		add("Its questions", "Are answered yes in advance")
	}
	return shown
}

// covered is the SHA-256 over everything an approval is for: the content, and
// the tags of the servers, which can be part of a command or leave out a step.
func (p *Plan) covered() string {
	sum := sha256.New()
	add := func(text string) { fmt.Fprintf(sum, "%d:%s", len(text), text) }
	add(p.Digest)
	for _, t := range p.targets {
		add(t.name)
		fmt.Fprintf(sum, "%d;", len(t.tags))
		for _, key := range slices.Sorted(maps.Keys(t.tags)) {
			add(key)
			add(t.tags[key])
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// tagsUsed are the tags that change what the playbook does.
func (p *Plan) tagsUsed() []string {
	used := map[string]bool{}
	for _, t := range p.targets {
		for key := range t.tags {
			used[key] = used[key] || p.uses(key)
		}
	}
	maps.DeleteFunc(used, func(_ string, uses bool) bool { return !uses })
	return slices.Sorted(maps.Keys(used))
}

func (p *Plan) uses(tag string) bool {
	names := []string{tagPrefix + tag, tagPrefix + notInNames.ReplaceAllString(tag, "_")}
	in := func(text string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(text, name) })
	}
	for _, content := range p.files {
		if in(string(content)) {
			return true
		}
	}
	return in(p.text) || slices.ContainsFunc(p.Playbook.Steps, func(step Step) bool {
		return slices.ContainsFunc(strings.Split(step.option("when"), ","), func(condition string) bool {
			key, _, _ := strings.Cut(condition, "=")
			return strings.TrimSpace(key) == tag
		})
	})
}

// tagValues says which of the servers have which value: "prod on web-01, web-02".
func (p *Plan) tagValues(tag string) string {
	servers := map[string][]string{}
	for _, t := range p.targets {
		if value, ok := t.tags[tag]; ok {
			servers[value] = append(servers[value], t.name)
		}
	}
	parts := make([]string, 0, len(servers))
	for _, value := range slices.Sorted(maps.Keys(servers)) {
		parts = append(parts, value+" on "+strings.Join(servers[value], ", "))
	}
	return strings.Join(parts, "; ")
}

// Detail is the Keeper's, and for a run that waits also what will run.
func (e *Engine) Detail(id string) (runs.Detail, error) {
	d, err := e.Keeper.Detail(id)
	if err != nil || d.State != runs.StateWaiting {
		return d, err
	}
	if d.Requested, err = e.Requested(id); errors.Is(err, runs.ErrNoCopy) {
		err = nil // approving it says so
	}
	return d, err
}

// Requested says what a run that waits for approval will run.
func (e *Engine) Requested(id string) (*runs.Requested, error) {
	run, err := e.Get(id)
	if err != nil {
		return nil, err
	}
	dir, err := e.Copy(id)
	if err != nil {
		return nil, err
	}
	r, err := e.Keeper.Requested(dir, run.Name)
	if err != nil {
		return nil, err
	}
	now := ""
	pb, data, err := Load(run.Playbook)
	if err == nil {
		var files map[string][]byte
		if files, err = pb.readFiles(run.Playbook, e.app.ConfigDir); err == nil {
			now = digest(data, files)
		}
	}
	if r.Changed = now != run.Digest; err != nil {
		r.ChangedNote = err.Error()
	}
	return r, nil
}

// Approve releases a waiting run and starts it: the copy that was made when it was
// requested, whatever became of the playbook since.
func (e *Engine) Approve(ctx context.Context, id string, each func(runs.Event)) (*runs.ActiveRun, error) {
	run, asked, err := e.Waiting(id)
	if err != nil {
		return nil, err
	}
	dir, err := e.Copy(id)
	if err != nil {
		return nil, err
	}
	var req Request
	if err := json.Unmarshal(asked.Request, &req); err != nil {
		return nil, fmt.Errorf("read the staged run: %w", err)
	}
	req.Playbook = filepath.Join(dir, run.Name)
	// The policy may have changed since; a confirmation is part of approving.
	p, err := e.plan(req, "")
	if err != nil {
		return nil, err
	}
	p.Request.Playbook, p.Project = run.Playbook, run.Project
	switch covered := p.covered() == asked.Digest; {
	case !covered && p.Digest == run.Digest:
		return nil, fmt.Errorf("the tags of its servers have changed since the run of %s was requested, so the request is no longer valid; reject it and request the run again", p.Name)
	case !covered:
		return nil, fmt.Errorf("the copy of %s that was made for the request has changed since, so the request is no longer valid; reject it and request the run again", p.Name)
	}
	secrets, clean, err := e.open(p)
	if err != nil {
		return nil, err
	}
	if run, err = e.Keeper.Approve(run); err != nil {
		return nil, err
	}
	e.Forget(run.ID) // the plan has all of it
	active, err := e.launch(ctx, p, run, secrets, clean, each, func(final runs.Run) { e.Outcome(final, nil) })
	if err != nil {
		e.Outcome(run, err)
	}
	return active, err
}
