// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// newApprovalsCommand builds the approval-workflow commands:
//
//	fleet approvals list             list staged command approvals
//	fleet approvals reject <id>      reject a pending approval
//	fleet approve <id>               approve a pending approval (top-level)
//
// Approvals are staged by `fleet exec --require-approval` (wired by the main
// loop via core.ApprovalStore.Stage) and stored locally in the controller config
// dir (approvals.json); they don't touch the managed servers.
func newApprovalsCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "approvals",
		Short: "List and reject staged command approvals",
		Long: "Manage command-execution approvals. A command run with\n" +
			"`fleet exec --require-approval` is staged as a pending approval instead of\n" +
			"running immediately; an operator then approves or rejects it before its TTL\n" +
			"elapses. Approvals are stored locally (approvals.json) in the config dir.\n\n" +
			"Examples:\n" +
			"  fleet approvals list                 # show all approvals\n" +
			"  fleet approve <id>                   # approve a pending request and run it\n" +
			"  fleet approvals reject <id>          # reject a pending request",
		Args: noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	var asJSON bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List staged command approvals",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store := core.NewApprovalStore(*configDir)
			approvals, err := store.List()
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd, approvals)
			}
			return writeApprovalTable(cmd, approvals)
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{
		Use:   "reject <id>",
		Short: "Reject a pending approval",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := core.NewApprovalStore(*configDir)
			approval, err := store.Reject(args[0])
			if err != nil {
				return err
			}
			if run := approval.PlaybookRun(); run != nil {
				kind := "ansible"
				if approval.Playbook != nil {
					kind = "playbook"
				}
				auditLocal(*configDir, kind+".reject", approval.Server, fmt.Sprintf("run=%s approval=%s playbook=%q", run.RunID, approval.ID, run.Playbook))
				fmt.Fprintf(cmd.OutOrStdout(), "rejected the run of %s\n", displayExact(run.Playbook))
				return nil
			}
			auditLocal(*configDir, "approval.reject", approval.Server,
				fmt.Sprintf("id=%s command=%q", approval.ID, redactForAudit(*configDir, approval.Command)))
			fmt.Fprintf(cmd.OutOrStdout(), "rejected approval %s (%s on %s)\n", displayExact(approval.ID), displayExact(approval.Command), displayExact(approval.Server))
			return nil
		},
	})

	return cmd
}

// newApproveCommand is the top-level `fleet approve <id>` command: it shows the
// full staged request, asks for confirmation, then approves it and releases it —
// the staged command runs on its server right away, with the options it was
// staged with, and the outcome is recorded on the approval (`fleet approvals
// list` shows executed/failed).
func newApproveCommand(configDir *string) *cobra.Command {
	var asJSON, yes bool
	cmd := &cobra.Command{
		Use:   "approve <id>",
		Short: "Review a pending command approval, then approve and run it",
		Long: "Review a command staged with `fleet exec --require-approval`, then approve it and\n" +
			"run it now.\n\n" +
			"The full request is shown first — server, command, every exec option it was\n" +
			"staged with (timeout, retries, --guard, --confirm, --on-fail, secrets by\n" +
			"reference) and who staged it — and you are asked to confirm. Without a\n" +
			"terminal, pass --yes after reviewing the request (`fleet approvals list --json`).\n\n" +
			"The command runs through the normal `fleet exec` path with those options, so\n" +
			"cmd-policy, guard and RBAC checks apply again at run time. An approval runs\n" +
			"at most once; its outcome (executed or failed, with the exit code) is\n" +
			"recorded and shown by `fleet approvals list`. A scoped RBAC token cannot\n" +
			"approve.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			store := core.NewApprovalStore(*configDir)
			pending, err := store.Get(args[0])
			if err != nil {
				return err
			}
			if pending.Status != core.ApprovalPending {
				return fmt.Errorf("approval %q is %s, not pending", pending.ID, pending.Status)
			}
			if pending.Ansible != nil {
				return approveAnsibleRun(cmd, *configDir, pending, asJSON, yes)
			}
			if pending.Playbook != nil {
				return approvePlaybookRun(cmd, *configDir, pending, asJSON, yes)
			}
			// An approval staged by an older fleet was not validated: never hand
			// anything but a plain server name to `fleet exec`.
			if err := core.ValidateApprovalServer(pending.Server); err != nil {
				return fmt.Errorf("refusing to approve %s: %w", pending.ID, err)
			}
			notes := cmd.OutOrStdout()
			if asJSON {
				notes = cmd.ErrOrStderr()
			}
			describeApproval(notes, pending)
			if err := approvalStillValid(*configDir, pending); err != nil {
				return fmt.Errorf("refusing to approve %s: %w; reject it with `fleet approvals reject %s`", pending.ID, err, pending.ID)
			}
			if !yes {
				if !term.IsTerminal(int(os.Stdin.Fd())) {
					return fmt.Errorf("refusing to approve %s without confirmation: review the request above and re-run with --yes", pending.ID)
				}
				fmt.Fprint(notes, "Approve and run it now? [y/N]: ")
				answer := strings.ToLower(strings.TrimSpace(transport.ReadLine(bufio.NewReader(os.Stdin))))
				if answer != "y" && answer != "yes" {
					return fmt.Errorf("not approved; %s stays pending", pending.ID)
				}
			}

			// Again: the review may have taken a while.
			if err := approvalStillValid(*configDir, pending); err != nil {
				return fmt.Errorf("refusing to approve %s: %w; reject it with `fleet approvals reject %s`", pending.ID, err, pending.ID)
			}
			approval, err := store.ApproveBy(pending.ID, core.OperatorName(*configDir, actingOperator))
			if err != nil {
				return err
			}
			// The run itself is audited by the child `fleet exec` (exec.run).
			auditLocal(*configDir, "approval.approve", approval.Server,
				fmt.Sprintf("id=%s command=%q", approval.ID, redactForAudit(*configDir, approval.Command)))
			fmt.Fprintf(notes, "approved approval %s — running it now on %s\n", approval.ID, approval.Server)

			tokenFlag, _ := cmd.Flags().GetString("token")
			exitCode, runErr := runApprovedCommand(cmd, *configDir, tokenFlag, approval, asJSON)
			recorded, recErr := store.RecordResult(approval.ID, exitCode, runErr)
			if recErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not record the outcome of approval %s: %v\n", approval.ID, recErr)
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(), "approval %s: %s (exit %d)\n", recorded.ID, recorded.Status, exitCode)
			}
			if runErr != nil {
				return fmt.Errorf("approved command failed on %s: %w", approval.Server, runErr)
			}
			if exitCode != 0 {
				return fmt.Errorf("approved command failed on %s (exit %d)", approval.Server, exitCode)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the exec result as JSON (like fleet exec --json)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "approve without the interactive confirmation (review the request first)")
	return cmd
}

// approvalStillValid reports why a staged request must not be released any
// more: see core.Approval.RequestStillValid.
func approvalStillValid(configDir string, a core.Approval) error {
	if a.RequestedToken == "" && a.Target == "" {
		return nil // staged by an older fleet: nothing recorded to check
	}
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()
	server, err := app.GetServer(a.Server)
	if err != nil {
		return err
	}
	return a.RequestStillValid(core.NewTokenStore(configDir), server)
}

// describeApproval prints everything the approver is about to release: the
// server, the exact command, every exec option it will run with, and who staged
// it when. Nothing staged is hidden from the approver.
func describeApproval(w io.Writer, a core.Approval) {
	requestedBy := a.RequestedBy
	if requestedBy == "" {
		requestedBy = "unknown"
	}
	// Whoever staged the request chose this text. Control and invisible
	// characters (a carriage return plus "erase line", a bidi override) could
	// make the terminal show a different command than the one that will run,
	// so such text is shown escaped and the approver is told why.
	hidden := hasHiddenRunes(a.ID) || hasHiddenRunes(requestedBy) || hasHiddenRunes(a.Server) || hasHiddenRunes(a.Command)
	fmt.Fprintf(w, "approval %s — staged by %s at %s\n", displayExact(a.ID), displayExact(requestedBy), a.Requested.Local().Format(time.RFC3339))
	fmt.Fprintf(w, "  server : %s\n", displayExact(a.Server))
	fmt.Fprintf(w, "  command: %s\n", displayExact(a.Command))
	if opts := approvalOptionArgs(a.Exec); len(opts) > 0 {
		for _, opt := range opts {
			hidden = hidden || hasHiddenRunes(opt)
		}
		fmt.Fprintf(w, "  options: %s\n", displayArgs(opts))
	} else {
		fmt.Fprintln(w, "  options: (none)")
	}
	if a.Exec != nil && a.Exec.Script != "" {
		fmt.Fprintln(w, "  script :")
		hidden = printLines(w, a.Exec.Script) || hidden
	}
	if hidden {
		fmt.Fprintln(w, "  warning: this request contains control or invisible characters; they are shown escaped (Go syntax) above")
	}
}

// printLines shows a text line by line and reports whether something in it does
// not show; that is escaped. Tabs are ordinary in a script.
func printLines(w io.Writer, text string) (hidden bool) {
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		plain := strings.ReplaceAll(line, "\t", "    ")
		if hasHiddenRunes(plain) {
			hidden, plain = true, displayExact(line)
		}
		fmt.Fprintf(w, "    | %s\n", plain)
	}
	return hidden
}

// printRequested shows what a run that waits for approval will run. name is that of
// the playbook in the copy.
func printRequested(w io.Writer, r *runs.Requested, name string) {
	fmt.Fprintf(w, "  copy    : %s\n            made when it was requested; this is what will run, so read it there\n", displayExact(r.Folder))
	if r.Changed {
		why := "There is something else in the playbook's own folder now"
		if r.ChangedNote != "" {
			why = "The playbook's own folder cannot be compared with it any more (" + safetext.Terminal(r.ChangedNote, false) + ")"
		}
		fmt.Fprintf(w, "  NOTE    : %s. The copy runs, not that.\n", why)
	}
	if n := len(r.Files) + r.More; n > 0 {
		fmt.Fprintf(w, "  files   : %d besides the playbook\n", n)
		for _, f := range r.Files {
			what := humanizeBytes(f.Bytes)
			if f.Link != "" {
				what = "a link to " + displayExact(f.Link)
			}
			fmt.Fprintf(w, "    %s (%s)\n", displayExact(f.Path), what)
		}
		if r.More > 0 {
			fmt.Fprintf(w, "    and %d more, see the copy\n", r.More)
		}
	}
	fmt.Fprintf(w, "  %s:\n", displayExact(name))
	if printLines(w, r.Playbook) {
		fmt.Fprintln(w, "  warning: the playbook contains control or invisible characters; they are shown escaped (Go syntax) above")
	}
}

// runApprovedCommand runs an approved command as a child `fleet exec` process so
// it goes through exactly the same gates as a direct invocation (root pre-run,
// RBAC token enforcement, cmd-policy, guard, redaction, audit). It returns the
// child's exit code, or an error when it could not be started at all. A --token
// given to approve is handed to the child through FLEET_TOKEN, never on its
// argv, where other local users could read it.
func runApprovedCommand(cmd *cobra.Command, configDir, tokenFlag string, approval core.Approval, asJSON bool) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return -1, fmt.Errorf("locate the fleet binary: %w", err)
	}
	child := exec.CommandContext(cmd.Context(), exe, approvedExecArgs(configDir, approval, asJSON)...) // #nosec G204 -- re-invokes this same fleet binary with a fixed argv shape
	child.Env = approvedExecEnv(os.Environ(), tokenFlag)
	if approval.Exec != nil && approval.Exec.Script != "" {
		child.Stdin = strings.NewReader(approval.Exec.Script) // --script -
	}
	// In --json mode `fleet exec` exits 0 for a timeout or an agent/transport
	// error (the failure is in the JSON), so the outcome is read from the JSON
	// result itself; the output still streams to the approver unchanged.
	var jsonOut bytes.Buffer
	child.Stdout = cmd.OutOrStdout()
	if asJSON {
		child.Stdout = io.MultiWriter(cmd.OutOrStdout(), &jsonOut)
	}
	child.Stderr = cmd.ErrOrStderr()
	code := 0
	if err := child.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return -1, err
		}
		code = exitErr.ExitCode()
	}
	if asJSON {
		return approvedJSONOutcome(jsonOut.Bytes(), code)
	}
	return code, nil
}

// approvedJSONOutcome derives the recorded outcome from a single-server
// `fleet exec --json` result: a timeout, an agent/transport error or a policy
// block is a failure even though the child exited 0.
func approvedJSONOutcome(out []byte, childCode int) (int, error) {
	var j execJSON
	if err := json.Unmarshal(bytes.TrimSpace(out), &j); err != nil {
		return childCode, nil // no single JSON result to read: keep the exit status
	}
	switch {
	case j.TimedOut:
		return -1, errors.New("timed out")
	case j.AgentError != "":
		return -1, errors.New(j.AgentError)
	case j.Status == execStatusBlocked:
		return -1, fmt.Errorf("blocked: %s", j.Error)
	case j.ExitCode != 0:
		return j.ExitCode, nil
	}
	return childCode, nil
}

// approvedExecEnv is env with FLEET_TOKEN set to tokenFlag when one was given
// (a --token flag takes precedence over the environment, as in the parent).
func approvedExecEnv(env []string, tokenFlag string) []string {
	tokenFlag = strings.TrimSpace(tokenFlag)
	if tokenFlag == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "FLEET_TOKEN=") {
			out = append(out, kv)
		}
	}
	return append(out, "FLEET_TOKEN="+tokenFlag)
}

// approvedExecArgs builds the `fleet exec` argv that runs an approved command
// with the options it was staged with. The server and the command both come
// after `--`, so neither can ever be parsed as a flag.
func approvedExecArgs(configDir string, approval core.Approval, asJSON bool) []string {
	args := []string{}
	if strings.TrimSpace(configDir) != "" {
		args = append(args, "--config-dir", configDir)
	}
	// --propagate-exit makes the child's exit status the remote command's own
	// exit code (also in --json mode, which otherwise exits 0 on a remote
	// failure), so the recorded outcome is exact.
	args = append(args, "exec", "--propagate-exit")
	if asJSON {
		args = append(args, "--json")
	}
	args = append(args, approvalOptionArgs(approval.Exec)...)
	args = append(args, "--", approval.Server)
	if approval.Exec != nil && approval.Exec.Script != "" {
		return append(args, approval.Exec.ScriptArgs...)
	}
	return append(args, approval.Command)
}

// approvalOptionArgs renders staged exec options as `fleet exec` flags.
func approvalOptionArgs(e *core.ApprovalExec) []string {
	if e == nil {
		return nil
	}
	var args []string
	if e.Timeout != "" {
		args = append(args, "--timeout", e.Timeout)
	}
	if e.Retry > 0 {
		args = append(args, "--retry", strconv.Itoa(e.Retry))
	}
	if e.Backoff != "" {
		args = append(args, "--backoff", e.Backoff)
	}
	if e.Guard {
		args = append(args, "--guard")
	}
	if e.GuardWarn {
		args = append(args, "--guard-warn")
	}
	if e.Confirm {
		args = append(args, "--confirm")
	}
	if e.OnFail != "" {
		args = append(args, "--on-fail", e.OnFail)
	}
	if e.IdempotencyKey != "" {
		args = append(args, "--idempotency-key", e.IdempotencyKey)
	}
	for _, spec := range e.Secrets {
		args = append(args, "--secret", spec)
	}
	if e.Shell != "" {
		args = append(args, "--shell", e.Shell)
	}
	if e.Login {
		args = append(args, "--login")
	}
	for _, spec := range e.Env {
		args = append(args, "--env", spec)
	}
	if e.Script != "" {
		args = append(args, "--script", "-") // see runApprovedCommand
	}
	return args
}

// shellJoin renders args for display, quoting any that need it.
func shellJoin(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " \t\n'\"\\$`;&|<>(){}*?[]#~!") {
			parts[i] = a
		} else {
			parts[i] = shellQuote(a)
		}
	}
	return strings.Join(parts, " ")
}

// stagedApprovalExec captures the exec options a --require-approval request must
// run with once approved. Only flags the operator actually set are recorded, so
// defaults keep following the current fleet version.
func stagedApprovalExec(cmd *cobra.Command, timeout time.Duration, retries int, backoff time.Duration, guard, guardWarn, confirm bool, onFail, idempotencyKey string, secretSpecs []string, input core.ExecInput) (*core.ApprovalExec, error) {
	if len(input.Stdin) > 0 {
		return nil, errors.New("--require-approval can't stage the input of --stdin, which nobody could review; use --script for commands, or upload the data first")
	}
	if len(input.Script) > maxStagedScriptBytes {
		return nil, fmt.Errorf("--require-approval: the script is larger than the %d KiB an approval can hold", maxStagedScriptBytes>>10)
	}
	e := &core.ApprovalExec{
		Shell:          input.Shell,
		Login:          input.Login,
		Script:         string(input.Script),
		ScriptArgs:     input.ScriptArgs,
		Retry:          retries,
		Guard:          guard,
		GuardWarn:      guardWarn,
		Confirm:        confirm,
		OnFail:         onFail,
		IdempotencyKey: idempotencyKey,
		Secrets:        append([]string(nil), secretSpecs...),
	}
	if timeout > 0 {
		e.Timeout = timeout.String()
	}
	if cmd.Flags().Changed("backoff") {
		e.Backoff = backoff.String()
	}
	for _, name := range slices.Sorted(maps.Keys(input.Env)) {
		e.Env = append(e.Env, name+"="+input.Env[name])
	}
	return e, nil
}

// maxStagedScriptBytes bounds a script kept in the approval queue.
const maxStagedScriptBytes = 256 << 10

// writeApprovalTable renders approvals as a sorted table.
func writeApprovalTable(cmd *cobra.Command, approvals []core.Approval) error {
	out := cmd.OutOrStdout()
	if len(approvals) == 0 {
		fmt.Fprintln(out, "no approvals")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tSERVER\tSTATUS\tEXPIRES\tOPTIONS\tCOMMAND"); err != nil {
		return err
	}
	for _, a := range approvals {
		expires := "-"
		if !a.Expires.IsZero() {
			expires = a.Expires.Local().Format(time.RFC3339)
		}
		options := "-"
		if opts := approvalOptionArgs(a.Exec); len(opts) > 0 {
			options = displayArgs(opts)
		}
		if run := a.PlaybookRun(); run != nil && len(run.Options) > 0 {
			options = displayArgs(run.Options)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", displayExact(a.ID), displayExact(a.Server), displayExact(string(a.Status)), expires, options, displayExact(a.Command)); err != nil {
			return err
		}
	}
	return w.Flush()
}
