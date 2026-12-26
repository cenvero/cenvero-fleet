// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/spf13/cobra"
)

// appExec adapts App.ExecCommand to the core.ExecFunc shape the job engine uses.
func appExec(app *core.App) core.ExecFunc {
	return appExecContext(context.Background(), app)
}

// appExecContext is appExec with calls that end when ctx is cancelled.
func appExecContext(ctx context.Context, app *core.App) core.ExecFunc {
	return func(server, command string) (string, int, error) {
		res, err := app.ExecCommandContext(ctx, server, command)
		if err != nil {
			return "", 0, err
		}
		return res.Stdout, res.ExitCode, nil
	}
}

// minJobPoll is the shortest --poll interval: every poll is a command on the
// server. A variable so tests can go faster.
var minJobPoll = 500 * time.Millisecond

func validJobPoll(poll time.Duration) error {
	if poll < minJobPoll {
		return fmt.Errorf("--poll %s is too short: every poll runs a command on the server; use %s or more, for example --poll 2s", poll, minJobPoll)
	}
	return nil
}

// parseJobID parses a job id argument into an int.
func parseJobID(arg string) (int, error) {
	id, err := strconv.Atoi(strings.TrimSpace(arg))
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid job id %q", arg)
	}
	return id, nil
}

// newJobCommand returns the `fleet job` parent (run/status/wait/logs).
func newJobCommand(configDir *string) *cobra.Command {
	jobCmd := &cobra.Command{
		Use:   "job",
		Short: "Run and track detached background jobs on a server",
		Long: `Background jobs run a shell command in a detached process on a server and
capture its output to a logfile, so the command keeps running even if the
controller disconnects.

  fleet job run <server> <command>   start a job; prints its id
  fleet job status <id>              show a job's state (running/done/lost + exit)
  fleet job wait <id> [--timeout d]  block until the job finishes
  fleet job logs <id> [--follow]     print (or follow) the job's output
  fleet jobs                         list all tracked jobs

Fleet's background helper keeps checking running jobs, so ` + "`fleet jobs`" + ` shows
them as done without anyone asking. A job that can never report back — its
server was removed, its log file is gone, or (on Linux and macOS servers) no
process runs it any more because the server rebooted or the job was killed —
is marked lost.`,
	}

	jobCmd.AddCommand(newJobRunCommand(configDir))
	jobCmd.AddCommand(newJobStatusCommand(configDir))
	jobCmd.AddCommand(newJobWaitCommand(configDir))
	jobCmd.AddCommand(newJobLogsCommand(configDir))
	return jobCmd
}

// newJobsListCommand returns the top-level `fleet jobs` list command.
func newJobsListCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "jobs",
		Short: "List tracked background jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// `fleet jobs` only reads the local jobs.json store, so it must not
			// open the app (which requires an initialized host); it is in the
			// pre-init allowlist and needs no server/SSH connection.
			store := core.NewJobStore(*configDir)
			jobs, err := store.List()
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd, jobs)
			}
			return writeJobsTable(cmd, jobs)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON instead of a table")
	return cmd
}

func newJobRunCommand(configDir *string) *cobra.Command {
	var asJSON, confirm bool
	var name string
	var secretSpecs []string
	var remote remoteInputFlags
	cmd := &cobra.Command{
		Use:   "run <server> <command>",
		Short: "Start a detached background job on a server",
		Long: `Start a background job: a command that keeps running on the server when fleet
or the connection ends. It runs like a command of ` + "`fleet exec`" + `, by /bin/sh as the
agent's user, and reads no input.

  --shell bash        run it with this shell instead of /bin/sh
  --login             run it in a login shell, so the user's profile is read
  --script FILE       run this local script instead of a command ('-' = standard
                      input); its arguments follow the server. The copy on the
                      server is deleted when the job ends
  --env NAME=VALUE    set an environment variable
  --secret VAR=@name  inject a stored secret as an environment variable. It is not
                      on a command line or in fleet's job list, and ` + "`fleet job logs`" + `
                      hides exact copies of its present value (best effort). The
                      log file on the server, which only the agent's user can
                      read, is not changed
  These need an agent of this release or later (--env and --secret do not), and
  stand before the command.

Examples:
  fleet job run web-01 'apt-get -y upgrade'
  fleet job run web-01 --name backup --secret PGPASSWORD=@db 'pg_dump -h db app > /backup/app.sql'
  fleet job run web-01 --script ./migrate.sh -- --from v1`,
		Args: func(cmd *cobra.Command, args []string) error {
			if remote.script != "" {
				return cobra.MinimumNArgs(1)(cmd, args)
			}
			return cobra.MinimumNArgs(2)(cmd, args)
		},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			main, err := remote.resolve(cmd, *configDir, app, args[1:], false)
			if err != nil {
				return err
			}
			// `job run` executes an arbitrary operator-supplied command on a server,
			// so it MUST pass the same cmd-policy deny/confirm gate that `exec` does;
			// otherwise it was a complete bypass of the policy.
			if err := main.checkPolicy(*configDir, confirm); err != nil {
				return err
			}
			secrets, err := jobSecrets(cmd, *configDir, secretSpecs, main.input.Env)
			if err != nil {
				return err
			}
			// Record the server under its own name, not however it was typed.
			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			// The launcher and every status probe are POSIX shell; a Windows
			// agent runs commands through cmd.exe, where they cannot work.
			if strings.EqualFold(server.Observed.OS, "windows") {
				return fmt.Errorf("background jobs are not supported on Windows servers (%s): use `fleet exec`", server.Name)
			}
			// Audit before launching: the job runs detached for as long as it
			// takes, and what was started must be on record either way.
			spec := core.JobSpec{
				Server: server.Name, Name: name, Command: main.command, Shown: envDisplayPrefix(main.input.Env, secrets) + main.display, Input: main.input,
			}
			spec.Task, _ = tasks.Identify(spec.Shown)
			task := taskLabel(spec.Shown)
			if len(secrets) > 0 {
				env := maps.Clone(main.input.Env)
				if env == nil {
					env = map[string]string{}
				}
				for _, sec := range secrets {
					env[sec.name] = sec.value
					spec.Secrets = append(spec.Secrets, sec.display)
				}
				spec.Input.Env = env
			}
			_ = app.Audit("job.run.start", server.Name, task+fmt.Sprintf("name=%q command=%q", strings.TrimSpace(name), redactForAudit(app.ConfigDir, spec.Shown)))
			rec, delivery, err := app.StartJob(context.Background(), spec)
			if err != nil {
				// Defence in depth: never let a value slip out via an error.
				if msg := redactSecretValues(err.Error(), secrets); msg != err.Error() {
					err = redactedError{msg: msg, err: err}
				}
			}
			if len(secrets) > 0 && delivery == core.ExecEnvShellExport {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the agent on %s is too old to take secrets separately, so their values were part of the launch command there, where other local users could see them for a moment; update it with `fleet update apply --server %s`\n", server.Name, server.Name)
			}
			_ = app.Audit("job.run", server.Name, task+jobRunAuditDetails(app.ConfigDir, rec, err))
			if err != nil {
				if rec.ID != 0 {
					// The launch may have run, so the job stays recorded
					// for the helper to settle.
					ensureHelper(cmd, *configDir, "")
				}
				return err
			}
			// The background helper tracks the job from here; make sure one is
			// up (the pre-run check may have raced a helper that was exiting
			// after an upgrade). Under a token this does nothing, as ever.
			ensureHelper(cmd, *configDir, "")
			if asJSON {
				return writeJSON(cmd, rec)
			}
			label := ""
			if rec.Name != "" {
				label = " \"" + rec.Name + "\""
			}
			fmt.Fprintf(cmd.OutOrStdout(), "started job %d%s on %s (log: %s)\n", rec.ID, label, rec.Server, rec.Logfile)
			fmt.Fprintf(cmd.OutOrStdout(), "track it with: fleet job status %d\n", rec.ID)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the job record as JSON")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm a command flagged confirm-required by cmd-policy")
	cmd.Flags().StringVar(&name, "name", "", "optional label for the job (shown in 'fleet jobs')")
	cmd.Flags().StringArrayVar(&secretSpecs, "secret", nil, "inject a stored secret as an env var: VAR=@name (repeatable); `fleet job logs` hides its value")
	remote.register(cmd, false)
	return cmd
}

// jobSecrets resolves the --secret options of a job. Only stored secrets are
// taken: a literal value could not be hidden when the log is shown later, as
// fleet does not keep it.
func jobSecrets(cmd *cobra.Command, configDir string, specs []string, env map[string]string) ([]resolvedSecret, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	// A scoped token may use only the secrets it was given (see `exec`).
	token, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return nil, err
	}
	store := core.NewSecretStore(configDir)
	secrets := make([]resolvedSecret, 0, len(specs))
	for _, spec := range specs {
		if name, value, _ := strings.Cut(spec, "="); !strings.HasPrefix(value, "@") {
			return nil, fmt.Errorf("--secret %s: a job takes stored secrets only, as VAR=@name; store it with `fleet secret set`", name)
		}
		sec, err := parseSecretSpec(spec, store, token)
		if err != nil {
			return nil, err
		}
		if _, twice := env[sec.name]; twice {
			return nil, fmt.Errorf("%s is set by both --env and --secret", sec.name)
		}
		secrets = append(secrets, sec)
	}
	return secrets, nil
}

// jobLogSecrets returns the values to hide in the log of a job, as the stored
// secrets it was given are now, and the names of those that are gone.
func jobLogSecrets(configDir string, rec core.JobRecord) (secrets []resolvedSecret, gone []string, err error) {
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
		secrets = append(secrets, resolvedSecret{value: value})
	}
	return secrets, gone, nil
}

func newJobStatusCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:          "status <id>",
		Short:        "Show a job's status (detects completion + exit code)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			rec, err := app.Jobs().Check(appExec(app), id)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd, rec)
			}
			if err := writeJobsTable(cmd, []core.JobRecord{rec}); err != nil {
				return err
			}
			if rec.Status == core.JobLost {
				fmt.Fprintf(cmd.OutOrStdout(), "\njob %d was lost: %s\n", rec.ID, rec.LostReason)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the job record as JSON")
	return cmd
}

// The exit statuses of `job wait` besides 0 (the job succeeded) and 1 (it
// exited non-zero). 124 is what timeout(1) uses.
const (
	jobWaitLost     = 2
	jobWaitFailed   = 3
	jobWaitTimedOut = 124
)

type jobWaitJSON struct {
	core.JobRecord
	WaitTimedOut bool `json:"wait_timed_out,omitempty"`
}

func newJobWaitCommand(configDir *string) *cobra.Command {
	var timeout, poll time.Duration
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "wait <id>",
		Short: "Block until a job finishes, then report its exit code",
		Long: "Block until a background job finishes, then report its exit code.\n\n" +
			"Exit status:\n" +
			"  0    the job succeeded\n" +
			"  1    the job exited non-zero\n" +
			"  2    the job was lost: it can never report back (see `fleet job --help`)\n" +
			"  3    the job could not be waited for, e.g. no such job, or its server can't be reached\n" +
			"  124  --timeout passed and the job is still running; wait again later\n\n" +
			"So `fleet job wait <id> && next-step` gates on the job. --json prints the job\n" +
			"record, with \"wait_timed_out\": true when --timeout passed.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseJobID(args[0])
			if err != nil {
				return exitCodeError{code: jobWaitFailed, err: err}
			}
			app, err := openApp(*configDir)
			if err != nil {
				return exitCodeError{code: jobWaitFailed, err: err}
			}
			defer app.Close()
			if err := validJobPoll(poll); err != nil {
				return exitCodeError{code: jobWaitFailed, err: err}
			}
			rec, err := app.Jobs().Wait(appExec(app), id, timeout, poll, nil)
			timedOut := errors.Is(err, core.ErrJobWaitTimeout)
			if err != nil && !timedOut {
				return exitCodeError{code: jobWaitFailed, err: err}
			}
			if asJSON {
				if err := writeJSON(cmd, jobWaitJSON{JobRecord: rec, WaitTimedOut: timedOut}); err != nil {
					return err
				}
			}
			if timedOut {
				return exitCodeError{code: jobWaitTimedOut, err: err}
			}
			if asJSON {
				// The record says it all.
			} else if rec.Status == core.JobDone {
				fmt.Fprintf(cmd.OutOrStdout(), "job %d done (exit %d)\n", rec.ID, rec.ExitCode)
			}
			if rec.Status == core.JobLost {
				return exitCodeError{code: jobWaitLost, err: fmt.Errorf("job %d on %s was lost: %s", rec.ID, rec.Server, rec.LostReason)}
			}
			if rec.ExitCode != 0 {
				return fmt.Errorf("job %d on %s failed with exit code %d", rec.ID, rec.Server, rec.ExitCode)
			}
			return nil
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "give up after this duration (0 = wait forever)")
	cmd.Flags().DurationVar(&poll, "poll", 2*time.Second, "interval between status checks, with a unit (at least 500ms)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output the final job record as JSON")
	return cmd
}

func newJobLogsCommand(configDir *string) *cobra.Command {
	var follow bool
	var poll time.Duration
	cmd := &cobra.Command{
		Use:   "logs <id>",
		Short: "Print (or follow) a job's captured output",
		Long: "Print a job's captured output, or with --follow stream it until the job ends or\n" +
			"you press Ctrl-C (the job itself keeps running).\n\n" +
			"The output goes through the patterns set with `fleet policy`, like that of\n" +
			"`fleet exec`. While any are set, --follow shows a line once it is complete.\n" +
			"Exact copies of the secrets given with `job run --secret` are hidden too, by the\n" +
			"value they have now: after a secret has been changed, an old log can show its\n" +
			"former value.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			if err := validJobPoll(poll); err != nil {
				return err
			}
			// Like exec: no output without the redaction the operator set.
			redactor, err := core.NewRedactStore(*configDir)
			if err != nil {
				return fmt.Errorf("refusing to print the output: the output-redaction policy could not be loaded (fix or remove %s): %w", core.PolicyPath(*configDir), err)
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			ctx := cmd.Context()
			if follow {
				var stop context.CancelFunc
				ctx, stop = signal.NotifyContext(ctx, os.Interrupt)
				defer stop()
				// The first Ctrl-C ends the follow; a second one ends the
				// process, whatever it is waiting for.
				context.AfterFunc(ctx, stop)
			}
			store := app.Jobs()
			job, err := store.Get(id)
			if err != nil {
				return err
			}
			secrets, gone, err := jobLogSecrets(*configDir, job)
			if err != nil {
				return fmt.Errorf("refusing to print the output: the secrets the job was given could not be read, so they can't be hidden in it: %w", err)
			}
			if len(gone) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: this job was given secrets that are no longer stored (%s), so their values can't be hidden here\n", strings.Join(gone, ", "))
			}
			exec := appExecContext(ctx, app)
			out := &redactedLog{out: cmd.OutOrStdout(), store: redactor, secrets: secrets}
			// The log is read by byte offset, so following it continues
			// exactly where the last read stopped, however large it grows.
			// The first read shows at most its last 4 MiB, and says so.
			offset := int64(-1)
			read := func() (core.JobRecord, core.JobLogChunk, error) {
				first := offset < 0
				rec, chunk, err := store.ReadLog(exec, id, offset)
				if err != nil {
					return rec, chunk, err
				}
				if first && chunk.Start > 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "(the log is %d bytes; earlier output is left out, showing its last %d)\n", chunk.Size, chunk.Size-chunk.Start)
				}
				if chunk.Output != "" {
					out.write(chunk.Output)
				}
				offset = chunk.Next
				return rec, chunk, nil
			}
			if !follow {
				_, _, err := read()
				out.end()
				return err
			}

			for {
				before := offset
				rec, chunk, err := read()
				if ctx.Err() != nil {
					out.end()
					return nil // Ctrl-C: any error is the call it cut short
				}
				if err != nil {
					out.end()
					return err
				}
				if chunk.More && chunk.Next != before && ctx.Err() == nil {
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
					// Print what the job wrote before it ended, which may
					// have come after the last read.
					for {
						before := offset
						_, chunk, err := read()
						if err != nil || !chunk.More || chunk.Next == before {
							break
						}
					}
				}
				switch rec.Status {
				case core.JobDone:
					out.end()
					fmt.Fprintf(cmd.OutOrStdout(), "-- job %d done (exit %d) --\n", rec.ID, rec.ExitCode)
					return nil
				case core.JobLost:
					out.end()
					fmt.Fprintf(cmd.OutOrStdout(), "-- job %d lost: %s --\n", rec.ID, rec.LostReason)
					return nil
				}
				select {
				case <-ctx.Done():
					out.end()
					return nil
				case <-time.After(poll):
				}
			}
		},
	}
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new output until the job finishes")
	cmd.Flags().DurationVar(&poll, "poll", 2*time.Second, "interval between log reads when following, with a unit (at least 500ms)")
	return cmd
}

// maxHeldLogLine bounds the unfinished line redactedLog keeps back.
const maxHeldLogLine = 64 << 10

// redactedLog prints a job's output through the operator's redaction
// patterns. The output arrives in pieces, so while patterns are set an
// unfinished last line waits for its end: a secret cut in two by a read
// would match no pattern.
type redactedLog struct {
	out     io.Writer
	store   *core.RedactStore
	secrets []resolvedSecret // whose values are hidden too
	held    string
	midLine bool // what was printed does not end in a newline
}

func (l *redactedLog) write(s string) {
	if len(l.store.Patterns()) == 0 && !l.store.DefaultsEnabled() && len(l.secrets) == 0 {
		l.print(s)
		return
	}
	s = l.held + s
	end := strings.LastIndexByte(s, '\n') + 1
	if len(s)-end > maxHeldLogLine {
		end = len(s)
	}
	l.held = s[end:]
	l.print(s[:end])
}

// end prints what was held back and finishes an unfinished line.
func (l *redactedLog) end() {
	held := l.held
	l.held = ""
	l.print(held)
	if l.midLine {
		fmt.Fprintln(l.out)
		l.midLine = false
	}
}

func (l *redactedLog) print(s string) {
	if s == "" {
		return
	}
	s = l.store.Redact(redactSecretValues(s, l.secrets))
	fmt.Fprint(l.out, s)
	l.midLine = !strings.HasSuffix(s, "\n")
}

// jobRunAuditDetails records how a `job run` launch ended: the job's id and
// log when it started (or may have), and the error, redacted like the
// command, when it did not.
func jobRunAuditDetails(configDir string, rec core.JobRecord, err error) string {
	switch {
	case err == nil:
		return fmt.Sprintf("id=%d started log=%s", rec.ID, rec.Logfile)
	case rec.ID != 0:
		return fmt.Sprintf("id=%d may_have_started log=%s error=%q", rec.ID, rec.Logfile, redactForAudit(configDir, err.Error()))
	default:
		return fmt.Sprintf("not_started error=%q", redactForAudit(configDir, err.Error()))
	}
}

// writeJobsTable renders job records as an aligned table.
func writeJobsTable(cmd *cobra.Command, jobs []core.JobRecord) error {
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tNAME\tSERVER\tSTATUS\tEXIT\tSTARTED\tCOMMAND"); err != nil {
		return err
	}
	for _, j := range jobs {
		exit := "-"
		if j.Status == core.JobDone {
			exit = strconv.Itoa(j.ExitCode)
		}
		name := j.Name
		if name == "" {
			name = "-"
		}
		started := j.Started.Local().Format("2006-01-02 15:04:05")
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			j.ID, name, j.Server, j.Status, exit, started, truncateCommand(j.Command)); err != nil {
			return err
		}
	}
	return w.Flush()
}

// truncateCommand shortens long commands for single-line table display.
func truncateCommand(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	const max = 60
	if len(s) > max {
		return s[:max-1] + "…"
	}
	return s
}
