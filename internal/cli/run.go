// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/playbook"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/spf13/cobra"
)

// runFlags are the options of `fleet run`.
type runFlags struct {
	req             playbook.Request
	set             []string
	onFail          string
	dryRun          bool
	confirm         bool
	requireApproval bool
	asJSON          bool
}

// newRunCommand builds `fleet run <playbook.yaml> [<server>]`, which runs one
// of Fleet's own playbooks. Everything about them is in internal/playbook; the
// apps use the same engine.
func newRunCommand(configDir *string) *cobra.Command {
	var f runFlags
	cmd := &cobra.Command{
		Use:   "run <playbook.yaml> [<server>]",
		Short: "Run an idempotent playbook against one or more servers",
		Long: "Run a playbook of ordered, idempotent steps against target servers.\n\n" +
			"A step runs a command (`apply`, with an optional `check`, exit 0 meaning already\n" +
			"satisfied, and an optional `rollback`), or puts a package, a service or a file\n" +
			"into a state, installs updates, restarts the server, waits, or asks. With\n" +
			"--on-fail rollback, a failed step undoes what the steps before it changed, in\n" +
			"reverse order. docs/playbooks.md describes the file; `fleet playbook new` makes\n" +
			"one to begin with.\n\n" +
			"Targets: a positional <server>, else --group EXPR (e.g. role=plesk) or --all, else\n" +
			"the playbook's own `hosts` expression. A playbook in Fleet's own folder can be\n" +
			"named without its path.\n\n" +
			"--dry-run prints the plan and asks no server anything. --trial asks the servers\n" +
			"what the playbook would change, and changes nothing. With --require-approval the\n" +
			"run waits until `fleet approve` releases it.\n\n" +
			"Ctrl-C stops the run, on the servers as well. Updates and packages that are being\n" +
			"installed at that moment go on.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			f.req.Playbook = args[0]
			f.req.Servers = nil
			if len(args) == 2 {
				f.req.Servers, f.req.Group = []string{args[1]}, ""
			}
			return playbookRun(cmd, *configDir, f)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&f.req.Group, "group", "", "target a group by tag expression (e.g. role=plesk,env=prod)")
	flags.BoolVar(&f.req.All, "all", false, "target all servers")
	flags.StringArrayVar(&f.set, "set", nil, "give an input of the playbook a value: NAME=VALUE (repeatable)")
	flags.StringVar(&f.onFail, "on-fail", "", "behavior on a failed step: rollback (undo applied steps) or stop (default: what the playbook says, else stop)")
	flags.StringVar(&f.req.AtOnce, "at-once", "", "work on this many servers at a time, or on a share of them (e.g. 5 or 25%)")
	flags.BoolVar(&f.req.Check, "trial", false, "change nothing; ask the servers what would change")
	flags.BoolVar(&f.dryRun, "dry-run", false, "print the resolved plan without running anything")
	flags.BoolVar(&f.req.Yes, "yes", false, "answer every question of the playbook with yes")
	flags.BoolVar(&f.confirm, "confirm", false, "confirm steps that the cmd-policy marks confirm-required")
	flags.BoolVar(&f.requireApproval, "require-approval", false, "stage the run for approval instead of starting it")
	flags.BoolVar(&f.asJSON, "json", false, "print what happens as JSON, one event a line")
	return cmd
}

func playbookRun(cmd *cobra.Command, configDir string, f runFlags) error {
	onFail, err := parseOnFail(f.onFail)
	if err != nil {
		return err
	}
	f.req.OnFail = onFail
	if f.req.Inputs, err = parseInputs(f.set); err != nil {
		return err
	}
	f.req.Playbook = findPlaybook(configDir, f.req.Playbook)
	return withPlaybooks(configDir, func(app *core.App, engine *playbook.Engine) error {
		// The web console may not read every file of this computer.
		if err := refuseProtectedPlaybook(cmd, configDir, app, f.req.Playbook); err != nil {
			return err
		}
		// Every command of every step is held against the command policy here,
		// before any of them runs and also for a plan that is only printed.
		f.req.Confirmed = f.confirm
		plan, err := engine.Plan(f.req)
		if err == nil && plan.Confirm != "" && !f.confirm {
			err = &runs.ConfirmError{Reason: plan.Confirm}
		}
		var confirm *runs.ConfirmError
		if errors.As(err, &confirm) {
			return fmt.Errorf("%s — pass --confirm to run it", confirm.Reason)
		}
		if err != nil {
			return err
		}
		if f.dryRun {
			printPlan(cmd.OutOrStdout(), plan)
			return nil
		}
		for _, warning := range plan.Warnings {
			if !strings.HasPrefix(warning, "it stops and asks") {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+displayExact(warning))
			}
		}
		if f.requireApproval {
			token, err := currentVerifiedToken(cmd, configDir)
			if err != nil {
				return err
			}
			origin := core.ApprovalOrigin{Operator: app.Operator()}
			if token != nil {
				origin.TokenHash = token.Hash
			}
			run, err := engine.Stage(plan, origin)
			if err != nil {
				return err
			}
			if f.asJSON {
				return writeJSON(cmd, run)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "staged run %s of %s on %d server(s); release it with: fleet approve %s\n", run.ID, displayExact(run.Title), len(run.Servers), run.ApprovalID)
			return nil
		}
		if err := canAsk(plan); err != nil {
			return err
		}
		return supervisePlaybook(cmd, engine, plan.Playbook, f.asJSON, func(ctx context.Context, each func(runs.Event)) (*runs.ActiveRun, error) {
			return engine.Start(ctx, plan, each)
		})
	})
}

// withPlaybooks runs fn with an engine for the config dir.
func withPlaybooks(configDir string, fn func(*core.App, *playbook.Engine) error) error {
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()
	return fn(app, playbook.New(app, runs.SourceCLI))
}

// findPlaybook looks for a playbook that is named without a folder and is not
// here in the folder Fleet keeps its own in.
func findPlaybook(configDir, name string) string {
	if strings.ContainsAny(name, `/\`) || configDir == "" {
		return name
	}
	if _, err := os.Stat(name); err == nil {
		return name
	}
	for _, file := range []string{name, name + ".yaml", name + ".yml"} {
		file = filepath.Join(playbook.OwnFolder(configDir), file)
		if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
			return file
		}
	}
	return name
}

// refuseProtectedPlaybook applies refuseScopedProtectedPath to a playbook and
// the files it names. Those in Fleet's own folder for playbooks are meant to be
// used.
func refuseProtectedPlaybook(cmd *cobra.Command, configDir string, app *core.App, file string) error {
	check := func(path string) error {
		if runs.Within(playbook.OwnFolder(app.ConfigDir), path) {
			return nil
		}
		return refuseScopedProtectedPath(cmd, configDir, app, path)
	}
	if err := check(file); err != nil {
		return err
	}
	pb, _, err := playbook.Load(file)
	if err != nil {
		return err
	}
	if names := pb.SecretNames(); len(names) > 0 && webConsoleRun() {
		return fmt.Errorf("this playbook uses a stored secret (%s), which a command could print, and stored secrets never reach the browser. Run it in a terminal or in the app", names[0])
	}
	for _, from := range pb.Files() {
		if err := check(filepath.Join(filepath.Dir(file), filepath.FromSlash(from))); err != nil {
			return err
		}
	}
	return nil
}

func parseInputs(set []string) (map[string]string, error) {
	inputs := map[string]string{}
	for _, text := range set {
		name, value, ok := strings.Cut(text, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("invalid --set %q: expected NAME=VALUE", text)
		}
		if _, twice := inputs[name]; twice {
			return nil, fmt.Errorf("--set gives %s twice", name)
		}
		inputs[name] = value
	}
	return inputs, nil
}

// parseOnFail interprets the --on-fail flag. "" leaves it to the playbook.
func parseOnFail(value string) (string, error) {
	switch value = strings.ToLower(strings.TrimSpace(value)); value {
	case "", playbook.OnFailStop, playbook.OnFailRollback:
		return value, nil
	}
	return "", fmt.Errorf("invalid --on-fail %q: expected \"rollback\" or \"stop\"", value)
}

// canAsk refuses a run that would stop for an answer nobody here can give.
func canAsk(plan *playbook.Plan) error {
	if plan.Asks() && !stdinIsTerminal() {
		return fmt.Errorf("the playbook %q asks before it goes on, and there is no terminal to answer at; pass --yes to answer yes in advance", plan.Playbook.Title)
	}
	return nil
}

// supervisePlaybook starts a run, answers its questions with those of the
// person at the terminal, waits for its end and prints what came of it. The
// first Ctrl-C stops the run.
func supervisePlaybook(cmd *cobra.Command, engine *playbook.Engine, pb playbook.Playbook, asJSON bool, start func(context.Context, func(runs.Event)) (*runs.ActiveRun, error)) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	w := &runWatcher{cmd: cmd, engine: engine, pb: pb, asJSON: asJSON, progress: !asJSON && writerIsTerminal(cmd.ErrOrStderr()), results: map[string][]runs.Result{}}
	active, err := start(ctx, w.event)
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() {
		fmt.Fprintln(cmd.ErrOrStderr(), "stopping the run, on the servers as well ...")
		active.Cancel()
	})()
	run := active.Wait()
	w.done()
	if !asJSON {
		printPlaybookResult(cmd.OutOrStdout(), run, pb, w.results)
	}
	switch run.State {
	case runs.StateSucceeded:
		return nil
	case runs.StateFailed:
		return fmt.Errorf("playbook %q failed on one or more servers", pb.Title)
	}
	if run.Error != "" {
		return fmt.Errorf("playbook %q was stopped: %s", pb.Title, run.Error)
	}
	return fmt.Errorf("playbook %q was stopped", pb.Title)
}

// runWatcher is told what happens in a run.
type runWatcher struct {
	cmd      *cobra.Command
	engine   *playbook.Engine
	pb       playbook.Playbook
	asJSON   bool
	progress bool

	mu       sync.Mutex
	results  map[string][]runs.Result // the latest of each step, by server
	lines    <-chan string            // what is typed at the terminal
	question int                      // the one that is asked, 0 for none
	answered chan struct{}            // closed when it is not any more
}

func (w *runWatcher) event(e runs.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asJSON {
		if data, err := json.Marshal(e); err == nil {
			fmt.Fprintln(w.cmd.OutOrStdout(), string(escapeHiddenJSON(data)))
		}
	}
	switch {
	case e.Run != nil:
		w.ask(e.Run)
	case e.Result != nil:
		steps := w.results[e.Result.Server]
		if steps == nil {
			steps = make([]runs.Result, len(w.pb.Steps))
			w.results[e.Result.Server] = steps
		}
		steps[e.Result.Task-1] = *e.Result
		if w.progress && e.Result.Status != runs.StatusRunning && e.Result.Status != runs.StatusSkipped {
			text := e.Result.Message
			if u := e.Result.Undo; u != nil {
				text = "undo: " + u.Message
			}
			fmt.Fprintf(w.cmd.ErrOrStderr(), "%s  %s: %s\n", e.Result.Server, displayExact(w.pb.Steps[e.Result.Task-1].Name), displayExact(text))
		}
	}
}

// ask puts a question of the run to the person at the terminal. Somebody else
// may answer it meanwhile, in an app for example.
func (w *runWatcher) ask(run *runs.Run) {
	if run.Question != nil && run.Question.ID == w.question {
		return
	}
	if w.answered != nil {
		close(w.answered)
		w.answered, w.question = nil, 0
	}
	if run.Question == nil {
		return
	}
	if !stdinIsTerminal() {
		w.question = run.Question.ID
		fmt.Fprintf(w.cmd.ErrOrStderr(), "the playbook asks: %s\nthere is no terminal here, so it waits until somebody answers in the app\n", displayExact(run.Question.Text))
		return
	}
	if w.lines == nil {
		w.lines = readLines(w.cmd.InOrStdin())
	}
	w.question, w.answered = run.Question.ID, make(chan struct{})
	question, id, answered, lines := *run.Question, run.ID, w.answered, w.lines
	go func() {
		out := w.cmd.ErrOrStderr()
		fmt.Fprintf(out, "\n%s\n(%s) Go on? [y/n]: ", displayExact(question.Text), strings.Join(question.Servers, ", "))
		for {
			select {
			case <-answered:
				fmt.Fprintln(out, "(answered)")
				return
			case line, open := <-lines:
				if !open {
					return // the run goes on waiting, for an app
				}
				answer := strings.ToLower(strings.TrimSpace(line))
				if !isYes(answer) && answer != "n" && answer != "no" {
					fmt.Fprint(out, "Please answer y or n: ")
					continue
				}
				if _, err := w.engine.Answer(id, isYes(answer)); err != nil && !errors.Is(err, runs.ErrNotAsked) {
					fmt.Fprintln(out, err)
				}
				return
			}
		}
	}()
}

func (w *runWatcher) done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.answered != nil {
		close(w.answered)
		w.answered = nil
	}
}

// printPlan renders the dry-run plan: every target and the ordered steps.
func printPlan(out io.Writer, plan *playbook.Plan) {
	out, pb := plainText(out), plan.Playbook // which can be from anywhere
	fmt.Fprintf(out, "Playbook: %s (dry-run)\n", pb.Title)
	fmt.Fprintf(out, "Targets (%d): %s\n", len(plan.Servers), strings.Join(plan.Servers, ", "))
	fmt.Fprintln(out, "Steps:")
	for i, step := range pb.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, step.Name)
		if step.Kind != playbook.KindCommand {
			fmt.Fprintf(out, "       %s\n", pb.Summary(i))
			continue
		}
		for _, field := range []struct{ id, label string }{{"check", "check:    "}, {"apply", "apply:    "}, {"rollback", "rollback: "}} {
			if text, _ := step.Fields[field.id].(string); text != "" {
				fmt.Fprintf(out, "       %s%s\n", field.label, text)
			}
		}
	}
}

// printPlaybookResult renders per-server, per-step outcomes.
func printPlaybookResult(out io.Writer, run runs.Run, pb playbook.Playbook, results map[string][]runs.Result) {
	out = plainText(out)
	line := func(text string) { fmt.Fprintf(out, "                   %s\n", text) }
	mode := ""
	if run.Check {
		mode = " (trial, nothing was changed)"
	}
	fmt.Fprintf(out, "Playbook: %s%s\n", pb.Title, mode)
	for _, r := range run.Recap {
		status := map[string]string{runs.StatusFailed: "FAILED", runs.StatusUnreachable: "FAILED", runs.StatusSkipped: "not done"}[r.Status]
		if status == "" {
			status = "ok"
		}
		fmt.Fprintf(out, "\n%s [%s]\n", r.Server, status)
		failed := ""
		for i, step := range results[r.Server] {
			name := playbook.StatusName(step)
			if name == "" {
				continue
			}
			if run.Check && step.Status == runs.StatusChanged {
				name = "would change"
			}
			failure := step.Status == runs.StatusFailed || step.Status == runs.StatusUnreachable
			if failure && !step.Ignored && failed == "" {
				failed = pb.Steps[i].Name
			}
			// A command says what came of it by itself.
			told := pb.Steps[i].Kind == playbook.KindCommand && !run.Check && (len(pb.Steps[i].Options) == 0 || step.Status == runs.StatusChanged || step.Status == runs.StatusOK)
			if told || step.Message == "" {
				fmt.Fprintf(out, "  %-16s %s\n", name, pb.Steps[i].Name)
			} else {
				fmt.Fprintf(out, "  %-16s %s: %s\n", name, pb.Steps[i].Name, step.Message)
			}
			if run.Check && step.Diff != "" {
				fmt.Fprintln(out, indent(step.Diff, "                   "))
			}
			if failure && step.Stderr != step.Detail && strings.TrimSpace(step.Stderr) != "" {
				line(strings.TrimSpace(step.Stderr))
			}
			if step.Detail != "" {
				line(step.Detail)
			}
			// Surface a failed undo so the operator knows it did not cleanly
			// complete; the result above is left intact.
			if u := step.Undo; u != nil && u.Status == runs.UndoFailed {
				line(fmt.Sprintf("rollback failed (exit %d)", u.ExitCode))
				if pb.Steps[i].Kind != playbook.KindCommand {
					line(u.Message)
				}
				if strings.TrimSpace(u.Stderr) != "" {
					line(strings.TrimSpace(u.Stderr))
				}
				if u.Detail != "" {
					line(u.Detail)
				}
			}
		}
		if failed != "" {
			fmt.Fprintf(out, "  error: step %q failed\n", failed)
		}
	}
	if slices.Contains([]string{runs.StateSucceeded, runs.StateFailed}, run.State) {
		return
	}
	fmt.Fprintf(out, "\nThe run was stopped.\n")
}
