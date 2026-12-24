// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
)

// FL-001 dead-man's-switch CLI.
//
//	fleet guard <server> --revert-after <dur> [--revert-cmd <undo>] <risky cmd...>
//	fleet confirm <id>
//	fleet revert <id>
//
// `guard` arms a DETACHED, server-side timer that runs the undo command after the
// deadline UNLESS you `fleet confirm <id>` in time, and only then runs the risky
// command. The timer lives entirely on the server, so even if the risky change
// locks you out (or the session dies mid-command), the revert still fires.
// Guard records (id, server, status, revert command) are stored in
// <configDir>/guards.json so confirm/revert can find the server without
// re-typing anything. Change-ids are derived from the server name plus an
// incrementing counter — deterministic and charset-safe. guard, confirm and
// revert each write an audit entry before they run and one with the outcome.

// guardExec is the minimal surface the guard engine needs from *App, so the pure
// flow can be unit-tested with a fake exec function instead of a live App.
type guardExec interface {
	ExecCommand(server, command string) (proto.ExecResult, error)
}

func newGuardCommand(configDir *string) *cobra.Command {
	var revertAfter time.Duration
	var revertCmd string
	cmd := &cobra.Command{
		Use:   "guard <server> <risky command...>",
		Short: "Run a risky command with a dead-man's-switch that auto-reverts unless confirmed",
		Long: "Arm a DETACHED, server-side timer that runs an undo command after a deadline\n" +
			"UNLESS you confirm in time, then run a risky command on the server. The revert is\n" +
			"armed before the risky command starts and the countdown starts then, so even a\n" +
			"change that locks you out (firewall, sshd, network) or kills the session still\n" +
			"reverts automatically. If the change is good, run 'fleet confirm <id>' to cancel\n" +
			"the revert; to undo now, run 'fleet revert <id>'.\n\n" +
			"Examples:\n" +
			"  fleet guard web-01 --revert-after 2m --revert-cmd 'ufw disable' ufw enable\n" +
			"  fleet guard web-01 --revert-after 90s --revert-cmd 'systemctl restart sshd' \\\n" +
			"      'sed -i s/^#Port.*/Port 2200/ /etc/ssh/sshd_config && systemctl restart sshd'",
		Args:         cobra.MinimumNArgs(2),
		SilenceUsage: true, // a remote non-zero exit must not dump usage text
		RunE: func(cmd *cobra.Command, args []string) error {
			server := args[0]
			risky := strings.Join(args[1:], " ")

			secs := int(revertAfter.Round(time.Second).Seconds())
			if secs <= 0 {
				return fmt.Errorf("--revert-after must be a positive duration (e.g. 2m, 90s)")
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			// Resolve the server up front so we fail fast on a bad name and store
			// the canonical name in the guard record.
			record, err := app.GetServer(server)
			if err != nil {
				return err
			}

			store := core.NewGuardStore(*configDir)
			id, err := store.NextGuardID(record.Name)
			if err != nil {
				return err
			}

			revert := strings.TrimSpace(revertCmd)
			storedRevert := revert
			if revert == "" {
				revert = core.DefaultRevertCommand(id)
				storedRevert = "" // keep the record honest: no real undo configured
				fmt.Fprintf(cmd.ErrOrStderr(),
					"warning: no --revert-cmd given; the timer will only log a warning, not undo the change\n")
			}
			// Build the arm command before recording anything, so an invalid
			// revert command fails here and is never reported as a lost session.
			if _, err := core.BuildGuardArmCommand(id, risky, revert, secs); err != nil {
				return err
			}

			// Persist the guard before arming so confirm/revert always have a record,
			// even if the remote exec fails partway.
			if err := store.Put(core.GuardRecord{
				ID:          id,
				Server:      record.Name,
				Status:      core.GuardPending,
				RevertCmd:   storedRevert,
				RiskyCmd:    risky,
				RevertAfter: revertAfter.String(),
			}); err != nil {
				return err
			}

			// Audit before running: the arm can run for a long time or kill the
			// session, and the risky command must be on record either way.
			_ = app.Audit("guard.arm.start", record.Name, fmt.Sprintf("id=%s revert_after=%s command=%q revert_cmd=%q",
				id, revertAfter, redactForAudit(app.ConfigDir, risky), redactForAudit(app.ConfigDir, storedRevert)))
			result, runErr := armGuard(app, record.Name, id, risky, revert, secs)
			_ = app.Audit("guard.arm", record.Name, guardArmAuditDetails(id, result, runErr))
			return reportGuardArm(cmd, *configDir, store, id, record.Name, revertAfter, result, runErr)
		},
	}
	cmd.Flags().DurationVar(&revertAfter, "revert-after", 0, "auto-revert after this duration unless confirmed (e.g. 2m, 90s)")
	cmd.Flags().StringVar(&revertCmd, "revert-cmd", "", "shell command that undoes the risky change (strongly recommended)")
	_ = cmd.MarkFlagRequired("revert-after")
	return cmd
}

func newConfirmCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:          "confirm <id>",
		Short:        "Confirm a guarded change so its dead-man's-switch does not revert",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := core.ValidateGuardID(id); err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			store := core.NewGuardStore(*configDir)
			rec, ok := store.Get(id)
			if !ok {
				return fmt.Errorf("guard %q not found — run 'fleet guard ...' first", id)
			}
			// Only a pending guard can be confirmed: confirming an already
			// confirmed/reverted guard is meaningless and must not silently flip
			// its status.
			if rec.Status != core.GuardPending {
				return fmt.Errorf("guard %q is %s, not pending; nothing to confirm", id, rec.Status)
			}

			_ = app.Audit("guard.confirm.start", rec.Server, "id="+id)
			result, runErr := confirmGuard(app, rec.Server, id)
			_ = app.Audit("guard.confirm", rec.Server, guardStateAuditDetails(id, result, runErr))
			return reportGuardConfirm(cmd, *configDir, store, id, rec.Server, result, runErr)
		},
	}
}

func newRevertCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:          "revert <id>",
		Short:        "Revert a guarded change immediately",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := core.ValidateGuardID(id); err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			store := core.NewGuardStore(*configDir)
			rec, ok := store.Get(id)
			if !ok {
				return fmt.Errorf("guard %q not found — run 'fleet guard ...' first", id)
			}
			// Only a pending guard can be reverted: a confirmed or already-reverted
			// guard must not be flipped to 'reverted' (a confirmed change was kept
			// on purpose; an already-reverted one has been undone).
			if rec.Status != core.GuardPending {
				return fmt.Errorf("guard %q is %s, not pending; nothing to revert", id, rec.Status)
			}

			_ = app.Audit("guard.revert.start", rec.Server, fmt.Sprintf("id=%s revert_cmd=%q", id, redactForAudit(app.ConfigDir, rec.RevertCmd)))
			result, runErr := revertGuard(app, rec.Server, id, rec.RevertCmd)
			_ = app.Audit("guard.revert", rec.Server, guardStateAuditDetails(id, result, runErr))
			return reportGuardRevert(cmd, *configDir, store, id, rec.Server, result, runErr)
		},
	}
}

// armGuard, confirmGuard, and revertGuard are the pure flows: they build the
// remote command and run it through any guardExec (an *App or a fake), so the
// logic is testable without a live controller.

func armGuard(x guardExec, server, id, risky, revert string, secs int) (proto.ExecResult, error) {
	command, err := core.BuildGuardArmCommand(id, risky, revert, secs)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

func confirmGuard(x guardExec, server, id string) (proto.ExecResult, error) {
	command, err := core.BuildGuardConfirmCommand(id)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

func revertGuard(x guardExec, server, id, revertCmd string) (proto.ExecResult, error) {
	command, err := core.BuildGuardRevertCommand(id, revertCmd)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

// guardOutcome renders how a remote guard command ended, for the audit log.
func guardOutcome(result proto.ExecResult, runErr error) string {
	switch {
	case runErr != nil:
		return fmt.Sprintf("error=%q", runErr.Error())
	case result.TimedOut:
		return fmt.Sprintf("exit_code=%d timed_out=true", result.ExitCode)
	default:
		return fmt.Sprintf("exit_code=%d", result.ExitCode)
	}
}

// guardArmAuditDetails records whether the arm armed the revert ("no": the
// risky command did not run; "unknown": no report came back) and how it ended.
func guardArmAuditDetails(id string, result proto.ExecResult, runErr error) string {
	armed := "unknown"
	if method, reported := core.ParseGuardArm(result.Stdout); reported {
		armed = "no"
		if method != "" {
			armed = method
		}
	}
	return fmt.Sprintf("id=%s armed=%s %s", id, armed, guardOutcome(result, runErr))
}

// guardStateAuditDetails records the host state a confirm or revert reported.
func guardStateAuditDetails(id string, result proto.ExecResult, runErr error) string {
	state := core.ParseGuardHostState(result.Stdout)
	if state == "" {
		state = "unreported"
	}
	return fmt.Sprintf("id=%s state=%s %s", id, state, guardOutcome(result, runErr))
}

// printGuardHints tells the operator how to confirm or revert a guard.
func printGuardHints(cmd *cobra.Command, id string) {
	fmt.Fprintf(cmd.OutOrStdout(), "confirm before the deadline:  fleet confirm %s\n", id)
	fmt.Fprintf(cmd.OutOrStdout(), "revert immediately:           fleet revert %s\n", id)
}

// setGuardStatus records what the host reported. A failure to save is shown
// but does not hide the host's answer.
func setGuardStatus(cmd *cobra.Command, store *core.GuardStore, id string, status core.GuardStatus) {
	if err := store.SetStatus(id, status); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not record guard %s as %s: %v\n", id, status, err)
	}
}

// reportGuardArm prints the arm's outcome and returns the command's error. The
// guard id and the confirm/revert hints are printed whenever a revert is, or
// may be, armed, including when the risky command failed.
func reportGuardArm(cmd *cobra.Command, configDir string, store *core.GuardStore, id, server string, revertAfter time.Duration, result proto.ExecResult, runErr error) error {
	if runErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(),
			"guard %s: lost contact with %s while arming; the automatic revert may be armed and the risky command may have run\n", id, server)
		printGuardHints(cmd, id)
		return fmt.Errorf("arm guard %s on %s: %w", id, server, runErr)
	}
	method, reported := core.ParseGuardArm(result.Stdout)
	shown := shownGuardResult(configDir, result)
	printExec(cmd, shown)
	switch {
	case reported && method == "":
		setGuardStatus(cmd, store, id, core.GuardFailed)
		return fmt.Errorf("guard %s was not armed on %s, so the risky command was NOT run: %s", id, server, guardExecMessage(shown))
	case !reported:
		fmt.Fprintf(cmd.ErrOrStderr(),
			"guard %s: %s did not report whether the automatic revert is armed; it may be armed and the risky command may have run\n", id, server)
		printGuardHints(cmd, id)
		return fmt.Errorf("arm guard %s on %s: no report from the host (%s)", id, server, guardExecMessage(shown))
	}
	fmt.Fprintf(cmd.OutOrStdout(),
		"\nguard armed: id=%s server=%s revert-after=%s method=%s\n", id, server, revertAfter, method)
	printGuardHints(cmd, id)
	if result.ExitCode != 0 || result.TimedOut {
		return fmt.Errorf("risky command of guard %s failed on %s (%s); the automatic revert IS armed and runs %s after arming unless you run 'fleet confirm %s'",
			id, server, guardExecMessage(shown), revertAfter, id)
	}
	return nil
}

// reportGuardConfirm prints the confirm's outcome, records it, and returns the
// command's error. A confirm that comes after the revert fired is an error.
func reportGuardConfirm(cmd *cobra.Command, configDir string, store *core.GuardStore, id, server string, result proto.ExecResult, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("confirm guard %s on %s: %w; the automatic revert may still run", id, server, runErr)
	}
	state := core.ParseGuardHostState(result.Stdout)
	shown := shownGuardResult(configDir, result)
	printExec(cmd, shown)
	ok := result.ExitCode == 0 && !result.TimedOut
	switch {
	case ok && state == core.GuardHostConfirmed:
		setGuardStatus(cmd, store, id, core.GuardConfirmed)
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s confirmed on %s; auto-revert cancelled\n", id, server)
		return nil
	case ok && state == core.GuardHostLegacy:
		setGuardStatus(cmd, store, id, core.GuardConfirmed)
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s confirmed on %s; auto-revert cancelled\n", id, server)
		fmt.Fprintf(cmd.ErrOrStderr(),
			"warning: guard %s was armed by an older fleet, which cannot tell whether its revert already ran; check %s\n", id, server)
		return nil
	case state == core.GuardHostFired:
		setGuardStatus(cmd, store, id, core.GuardReverted)
		return fmt.Errorf("too late: the automatic revert of guard %s already ran on %s, so the change was undone; nothing was confirmed", id, server)
	case state == core.GuardHostReverted:
		setGuardStatus(cmd, store, id, core.GuardReverted)
		return fmt.Errorf("guard %s was already reverted on %s; nothing was confirmed", id, server)
	case state == core.GuardHostAborted:
		setGuardStatus(cmd, store, id, core.GuardFailed)
		return fmt.Errorf("guard %s never armed on %s (its risky command never ran); nothing to confirm", id, server)
	}
	return fmt.Errorf("confirm guard %s on %s failed (%s); the automatic revert may still run", id, server, guardExecMessage(shown))
}

// reportGuardRevert prints the revert's outcome, records it, and returns the
// command's error. A revert after the timer fired runs nothing and succeeds.
func reportGuardRevert(cmd *cobra.Command, configDir string, store *core.GuardStore, id, server string, result proto.ExecResult, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("revert guard %s on %s: %w", id, server, runErr)
	}
	state := core.ParseGuardHostState(result.Stdout)
	shown := shownGuardResult(configDir, result)
	printExec(cmd, shown)
	ok := result.ExitCode == 0 && !result.TimedOut
	switch state {
	case core.GuardHostReverting, core.GuardHostLegacy, core.GuardHostUnknown:
		if ok {
			setGuardStatus(cmd, store, id, core.GuardReverted)
			fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s reverted on %s\n", id, server)
			return nil
		}
		if state == core.GuardHostReverting {
			// The host holds the claim now, so neither the timer nor another
			// revert will run the undo again.
			setGuardStatus(cmd, store, id, core.GuardReverted)
			return fmt.Errorf("the undo of guard %s failed on %s (%s); it will not be run again automatically, so check the server by hand",
				id, server, guardExecMessage(shown))
		}
	case core.GuardHostFired:
		setGuardStatus(cmd, store, id, core.GuardReverted)
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s: the automatic revert already ran on %s; the undo was not run again\n", id, server)
		return nil
	case core.GuardHostReverted:
		setGuardStatus(cmd, store, id, core.GuardReverted)
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s was already reverted on %s; the undo was not run again\n", id, server)
		return nil
	case core.GuardHostConfirmed:
		setGuardStatus(cmd, store, id, core.GuardConfirmed)
		return fmt.Errorf("guard %s was confirmed on %s; refusing to revert it", id, server)
	case core.GuardHostAborted:
		setGuardStatus(cmd, store, id, core.GuardFailed)
		return fmt.Errorf("guard %s never armed on %s (its risky command never ran); nothing to revert", id, server)
	}
	return fmt.Errorf("revert guard %s on %s failed (%s)", id, server, guardExecMessage(shown))
}

// shownGuardResult is result as printed: without the marker line the host
// reports its state with, and passed through the redaction policy.
func shownGuardResult(configDir string, result proto.ExecResult) proto.ExecResult {
	result.Stdout = redactOutput(configDir, core.StripGuardMarker(result.Stdout))
	result.Stderr = redactOutput(configDir, result.Stderr)
	return result
}

// guardExecMessage summarizes a remote result for an error: the exit code, a
// timeout, and the first output the command produced.
func guardExecMessage(result proto.ExecResult) string {
	msg := strings.TrimSpace(result.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(result.Stdout)
	}
	status := fmt.Sprintf("exit %d", result.ExitCode)
	if result.TimedOut {
		status += ", timed out"
	}
	if msg == "" {
		return status
	}
	return status + ": " + msg
}

// printExec writes the remote command's stdout/stderr to the command output,
// trimming a single trailing newline so the surrounding messages read cleanly.
func printExec(cmd *cobra.Command, result proto.ExecResult) {
	if out := strings.TrimRight(result.Stdout, "\n"); out != "" {
		fmt.Fprintln(cmd.OutOrStdout(), out)
	}
	if errOut := strings.TrimRight(result.Stderr, "\n"); errOut != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), errOut)
	}
}
