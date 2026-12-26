// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/cenvero/fleet/internal/ansible/entry"
	"github.com/cenvero/fleet/internal/core"
)

const (
	// maxActiveRuns bounds the runs of one engine at a time.
	maxActiveRuns = 8
	cancelPoll    = 250 * time.Millisecond
	// leftoverWait is how long the output is read after Ansible has ended.
	leftoverWait = 10 * time.Second
)

// interruptWait is how long Ansible has to stop by itself; tests shorten it.
var interruptWait = 5 * time.Second

// ErrBusy: too many runs at once.
var ErrBusy = fmt.Errorf("%d runs are going on already; wait for one to end", maxActiveRuns)

// ErrClosed: the process that would supervise the run is stopping.
var ErrClosed = errors.New("fleet is stopping; run it again when it is back")

// ActiveRun is a run this process supervises.
type ActiveRun struct {
	ID   string
	done chan struct{}
	stop context.CancelFunc
	log  *eventLog
}

// Cancel stops the run; Wait returns once that is done.
func (a *ActiveRun) Cancel() { a.stop() }

// Wait waits for the run's end.
func (a *ActiveRun) Wait() Run {
	<-a.done
	return a.log.current()
}

// Run returns the run as it is now.
func (a *ActiveRun) Run() Run { return a.log.current() }

type launchOptions struct {
	copied string // run this copy of the project; removed at the end
	each   func(Event)
	ended  func(Run)
}

// Start starts a planned run. each, when set, is given every event as it
// happens. The run goes on when ctx ends; only Cancel stops it.
func (e *Engine) Start(ctx context.Context, p *Plan, each func(Event)) (*ActiveRun, error) {
	clean, err := e.redactor()
	if err != nil {
		return nil, err
	}
	run, err := e.newRun(p, clean)
	if err != nil {
		return nil, err
	}
	if _, err := e.find(ctx, p.Project, false); err != nil {
		return nil, err // before there is a trace of the run
	}
	if err := e.runs.create(run.ID); err != nil {
		return nil, err
	}
	active, err := e.launch(ctx, p, run, launchOptions{each: each})
	if err != nil {
		_ = os.RemoveAll(e.runs.path(run.ID))
	}
	return active, err
}

// launch starts ansible-playbook for a run whose folder exists.
func (e *Engine) launch(ctx context.Context, p *Plan, run Run, opts launchOptions) (_ *ActiveRun, err error) {
	found, err := e.find(ctx, p.Project, false)
	if err != nil {
		return nil, err
	}
	become, err := e.password(p.Request.BecomePassword, p.Request.BecomePasswordSecret)
	if err != nil {
		return nil, err
	}
	vault, err := e.password(p.Request.VaultPassword, p.Request.VaultPasswordSecret)
	if err != nil {
		return nil, err
	}
	clean, err := e.redactor(become, vault)
	if err != nil {
		return nil, err
	}
	// It can be stopped from the moment Close can see it.
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	active := &ActiveRun{ID: run.ID, done: make(chan struct{}), stop: stop}
	e.mu.Lock()
	switch {
	case e.closed:
		err = ErrClosed
	case len(e.active) >= maxActiveRuns:
		err = ErrBusy
	default:
		e.active[run.ID] = active
	}
	e.mu.Unlock()
	if err != nil {
		stop()
		return nil, err
	}

	var undo []func()
	defer func() {
		if err != nil {
			for _, f := range slices.Backward(undo) {
				f()
			}
		}
	}()
	onError := func(f func()) { undo = append(undo, f) }
	onError(func() {
		stop()
		e.forget(run.ID)
		close(active.done)
	})

	release, err := e.runs.own(run.ID)
	if err != nil {
		return nil, err
	}
	onError(release)
	started := time.Now().UTC().Truncate(time.Millisecond)
	run.State, run.StartedAt, run.Ansible = StateRunning, &started, found.Version
	if active.log, err = e.runs.openLog(run, opts.each); err != nil {
		return nil, err
	}
	onError(active.log.close)

	gate, err := openGate(runCtx, filepath.Join(e.dir, "live"), e.fleet, p.inventory, e.stream, func(reason string) {
		_ = e.app.Audit("ansible.refused", run.Name, fmt.Sprintf("run=%s reason=%q", run.ID, reason))
	})
	if err != nil {
		return nil, err
	}
	onError(gate.close)

	// A run that cannot be recorded does not happen: it may change many servers.
	if err := e.app.Audit("ansible.run", strings.Join(run.Servers, ","), runDetails(run)); err != nil {
		return nil, fmt.Errorf("refusing to run %s: could not write the audit log: %w", run.Name, err)
	}

	dir := p.Project
	playbook := p.Request.Playbook
	if opts.copied != "" {
		dir = opts.copied
		playbook = filepath.Join(dir, filepath.FromSlash(p.Name))
	}
	args, err := commandLine(p.Request, p.project, dir, playbook, gate, become, vault)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(found.Path, args...) // #nosec G204 -- the user's ansible-playbook with the options they gave
	cmd.Dir = dir
	cmd.Env = childEnvironment(runEnvironment(found, gate, p.Request))
	detach(cmd)
	stdout, outWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer outWriter.Close()
	onError(func() { _ = stdout.Close() })
	stderr, errWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer errWriter.Close()
	onError(func() { _ = stderr.Close() })
	cmd.Stdout, cmd.Stderr = outWriter, errWriter
	active.log.update(true, func(*Run) {})
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go e.supervise(runCtx, active, cmd, stdout, stderr, found, dir, clean, gate, func() {
		release()
		if opts.copied != "" {
			_ = os.RemoveAll(opts.copied)
		}
		if opts.ended != nil {
			opts.ended(active.log.current())
		}
	})
	return active, nil
}

func (e *Engine) forget(id string) {
	e.mu.Lock()
	delete(e.active, id)
	e.mu.Unlock()
}

// Active counts the runs of this engine that are going on.
func (e *Engine) Active() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.active)
}

// Close stops every run of this engine and waits for them. No more can be
// started then.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	active := slices.Collect(maps.Values(e.active))
	e.mu.Unlock()
	for _, run := range active {
		run.stop()
	}
	for _, run := range active {
		<-run.done
	}
}

// password returns a typed password, or the secret of that name.
func (e *Engine) password(typed, secret string) (string, error) {
	if typed != "" || secret == "" {
		return typed, nil
	}
	value, err := core.NewSecretStore(e.app.ConfigDir).Get(secret)
	if err != nil {
		return "", fmt.Errorf("secret %q: %w", secret, err)
	}
	return value, nil
}

// commandLine builds ansible-playbook's arguments. Passwords go into files in
// the run's private folder, never onto the command line.
func commandLine(req Request, proj project, dir, playbook string, g *gate, become, vault string) ([]string, error) {
	if req.VaultPasswordFile != "" && dir != proj.dir && proj.contains(req.VaultPasswordFile) {
		rel, err := filepath.Rel(proj.dir, req.VaultPasswordFile)
		if err != nil {
			return nil, err
		}
		req.VaultPasswordFile = filepath.Join(dir, rel)
	}
	args := []string{"--inventory", g.program(entry.InventoryName)}
	if req.Check {
		args = append(args, "--check")
	}
	if req.Diff {
		args = append(args, "--diff")
	}
	// Variables given as JSON may hold secrets, and other users can see a
	// command line.
	for i, vars := range req.ExtraVars {
		if text := strings.TrimSpace(vars); strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			path := filepath.Join(g.dir, fmt.Sprintf("vars-%d.json", i))
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				return nil, err
			}
			req.ExtraVars = slices.Clone(req.ExtraVars)
			req.ExtraVars[i] = "@" + path
		}
	}
	args = append(args, req.options()...)
	for _, p := range []struct{ flag, name, password string }{
		{"--become-password-file", becomePasswordFile, become}, {"--vault-password-file", vaultPasswordFile, vault},
	} {
		if p.password == "" {
			continue
		}
		path := filepath.Join(g.dir, p.name)
		if err := os.WriteFile(path, []byte(p.password+"\n"), 0o600); err != nil {
			return nil, err
		}
		args = append(args, p.flag, path)
	}
	return append(args, "--", playbook), nil
}

// runEnvironment is what Fleet sets for ansible-playbook, and nothing else is
// changed: the way to the servers, and an output that can be read.
func runEnvironment(found Installation, g *gate, req Request) map[string]string {
	env := maps.Clone(g.env)
	maps.Copy(env, map[string]string{
		"ANSIBLE_TRANSPORT":           "ssh",
		"ANSIBLE_SSH_EXECUTABLE":      g.program(entry.SSHName),
		"ANSIBLE_SSH_TRANSFER_METHOD": "piped",
		// Fleet signs in with its own key, so a password for ssh that is set
		// somewhere must not make Ansible look for sshpass.
		"ANSIBLE_SSH_PASSWORD_MECHANISM": "disable",
		"ANSIBLE_NOCOLOR":                "1",
		"PYTHONUNBUFFERED":               "1",
	})
	if found.Structured {
		env["ANSIBLE_STDOUT_CALLBACK"] = jsonCallback
		env["ANSIBLE_JSON_INDENT"] = "0"
	} else {
		maps.Copy(env, map[string]string{
			"ANSIBLE_STDOUT_CALLBACK":         "ansible.builtin.default",
			"ANSIBLE_CALLBACK_RESULT_FORMAT":  "json",
			"ANSIBLE_CALLBACK_FORMAT_PRETTY":  "0",
			"ANSIBLE_DISPLAY_OK_HOSTS":        "1",
			"ANSIBLE_DISPLAY_SKIPPED_HOSTS":   "1",
			"ANSIBLE_DISPLAY_FAILED_STDERR":   "0",
			"ANSIBLE_CHECK_MODE_MARKERS":      "0",
			"ANSIBLE_SHOW_PER_HOST_START":     "0",
			"ANSIBLE_DISPLAY_ARGS_TO_STDOUT":  "0",
			"ANSIBLE_CALLBACK_SHOW_TASK_PATH": "0",
		})
	}
	if req.Pipelining {
		env["ANSIBLE_PIPELINING"] = "1"
	}
	if runtime.GOOS == "darwin" && os.Getenv("OBJC_DISABLE_INITIALIZE_FORK_SAFETY") == "" {
		// Ansible's documentation asks for this on macOS, where its worker
		// processes can crash otherwise.
		env["OBJC_DISABLE_INITIALIZE_FORK_SAFETY"] = "YES"
	}
	return env
}

// supervise reads what a run prints until it has ended, and records the end.
func (e *Engine) supervise(ctx context.Context, active *ActiveRun, cmd *exec.Cmd, stdout, stderr *os.File, found Installation, project string, clean func(string) string, g *gate, cleanup func()) {
	defer close(active.done)
	defer e.forget(active.ID)
	defer active.log.close()

	var recap []Recap
	var lastError string
	parse := newParser(project, clean, func(event Event) {
		active.log.add(event)
		if event.Play != nil {
			g.forgetPasswords()
		}
		if event.Task != nil {
			active.log.update(false, func(run *Run) { run.CurrentTask = event.Task.Name })
		}
	}, func(stats []Recap) { recap = stats })

	var output sync.WaitGroup
	output.Add(2)
	var parsing sync.Mutex // the parser is not safe for two readers
	go func() {
		defer output.Done()
		readLines(stdout, func(line []byte) {
			parsing.Lock()
			defer parsing.Unlock()
			if found.Structured {
				parse.jsonLine(line)
			} else {
				parse.textLine(line)
			}
		})
	}()
	go func() {
		defer output.Done()
		readParagraphs(stderr, func(text string) {
			parsing.Lock()
			defer parsing.Unlock()
			if strings.Contains(text, "ERROR") {
				lastError = text
			}
			parse.output("stderr", text)
		})
	}()

	exited := make(chan struct{})
	canceled := make(chan bool, 1)
	go func() { canceled <- e.watchCancel(ctx, active, cmd.Process, g, exited) }()

	waitErr := cmd.Wait()
	close(exited)
	// A process the playbook left behind on this computer may hold the pipes
	// open for good.
	left := time.AfterFunc(leftoverWait, func() { _ = stdout.Close(); _ = stderr.Close() })
	output.Wait()
	left.Stop()
	_ = stdout.Close()
	_ = stderr.Close()
	wasCanceled := <-canceled
	g.close() // waits until nothing runs on the servers any more
	parse.finish()

	ended := time.Now().UTC().Truncate(time.Millisecond)
	code := cmd.ProcessState.ExitCode()
	slices.SortFunc(recap, func(a, b Recap) int { return strings.Compare(a.Server, b.Server) })
	for i := range recap {
		recap[i].settle()
	}
	active.log.update(true, func(run *Run) {
		run.EndedAt, run.DurationMS, run.CurrentTask = &ended, ended.Sub(*run.StartedAt).Milliseconds(), ""
		if recap != nil {
			run.Recap = recap
		}
		if code >= 0 {
			run.ExitCode = &code
		}
		switch {
		case wasCanceled:
			run.State = StateCanceled
		case code == 0:
			run.State = StateSucceeded
		case len(recap) > 0:
			run.State = StateFailed
		default:
			// It never came to a recap: a syntax error, a missing role.
			run.State = StateError
			run.Error = parse.text(lastError, maxMessageBytes)
			if run.Error == "" {
				run.Error = fmt.Sprintf("ansible-playbook ended without a result (%v)", waitErr)
			}
		}
	})
	run := active.log.current()
	for _, r := range recap {
		_ = e.app.Audit("ansible.result", r.Server, fmt.Sprintf("run=%s status=%s ok=%d changed=%d failed=%d skipped=%d unreachable=%d commands=%d",
			run.ID, r.Status, r.OK, r.Changed, r.Failed, r.Skipped, r.Unreachable, g.served(r.Server)))
	}
	details := fmt.Sprintf("run=%s playbook=%q check=%t state=%s duration_ms=%d", run.ID, run.Playbook, run.Check, run.State, run.DurationMS)
	if run.ExitCode != nil {
		details += fmt.Sprintf(" exit_code=%d", *run.ExitCode)
	}
	if run.Error != "" {
		details += fmt.Sprintf(" error=%q", bound(run.Error, 500))
	}
	_ = e.app.Audit("ansible.end", strings.Join(run.Servers, ","), details)
	cleanup()
	e.runs.prune()
}

// watchCancel stops the run when it is asked to, by this process or another
// one, and reports whether it was.
func (e *Engine) watchCancel(ctx context.Context, active *ActiveRun, p *os.Process, g *gate, exited <-chan struct{}) bool {
	ticker := time.NewTicker(cancelPoll)
	defer ticker.Stop()
	for asked := false; !asked; {
		select {
		case <-exited:
			return false
		case <-ctx.Done():
			asked = true
		case <-ticker.C:
			asked = e.runs.cancelRequested(active.ID)
		}
	}
	// What the run has started on this computer. Workers and local tasks are in
	// sessions of their own, so they are listed while their parent is alive.
	tree := descendants(p.Pid)
	interrupt(p)
	ended := func(wait time.Duration) bool {
		select {
		case <-exited:
			return true
		case <-time.After(wait):
			return false
		}
	}
	if !ended(interruptWait) {
		terminate(p)
		g.cancel() // stops the commands on the servers, which it may wait for
		if !ended(interruptWait) {
			_ = p.Kill()
		}
	}
	g.cancel()
	for _, child := range slices.Backward(tree) {
		if running, err := child.IsRunning(); err == nil && running { // checks that the pid is still the same process
			_ = child.Kill()
		}
	}
	return true
}

// descendants lists the processes below pid, parents first.
func descendants(pid int) []*process.Process {
	root, err := process.NewProcess(int32(pid)) // #nosec G115 -- a process id
	if err != nil {
		return nil
	}
	list := []*process.Process{root}
	for i := 0; i < len(list) && len(list) < 10_000; i++ {
		if children, err := list[i].Children(); err == nil {
			list = append(list, children...)
		}
	}
	return list[1:]
}

// readLines calls each with every line of r. One that is too long is left out.
func readLines(r io.Reader, each func([]byte)) {
	reader := bufio.NewReaderSize(r, 256<<10)
	var line []byte
	tooLong := false
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > maxLineBytes {
			tooLong, line = true, nil
		}
		if !tooLong {
			line = append(line, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(line) > 0 {
			each(line)
		}
		line, tooLong = nil, false
		if err != nil {
			return
		}
	}
}

// readParagraphs collects lines that come together, as Ansible's errors and
// warnings are several lines long.
func readParagraphs(r io.Reader, each func(string)) {
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		readLines(r, func(line []byte) { lines <- strings.TrimRight(string(line), "\r\n \t") })
	}()
	var text []string
	flush := func() {
		if joined := strings.Trim(strings.Join(text, "\n"), "\n"); joined != "" {
			each(joined)
		}
		text = nil
	}
	for {
		var pause <-chan time.Time
		if len(text) > 0 {
			pause = time.After(100 * time.Millisecond)
		}
		select {
		case line, ok := <-lines:
			if !ok {
				flush()
				return
			}
			if strings.HasPrefix(line, "[") || len(text) > 200 {
				flush()
			}
			text = append(text, line)
		case <-pause:
			flush()
		}
	}
}
