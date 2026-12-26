// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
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

			rec, err := guards.Prepare(app, guards.Request{Server: server, Command: risky, Undo: revertCmd, After: revertAfter})
			if err != nil {
				return err
			}
			if rec.RevertCmd == "" {
				fmt.Fprintf(cmd.ErrOrStderr(),
					"warning: no --revert-cmd given; the timer will only log a warning, not undo the change\n")
			}
			result, runErr := guards.Arm(context.Background(), app, rec, risky)
			return reportGuardArm(cmd, *configDir, core.NewGuardStore(*configDir), rec.ID, rec.Server, revertAfter, result, runErr)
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

			result, runErr := guards.Confirm(context.Background(), app, rec)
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

			result, runErr := guards.Revert(context.Background(), app, rec)
			return reportGuardRevert(cmd, *configDir, store, id, rec.Server, result, runErr)
		},
	}
}

// printGuardHints tells the operator how to confirm or revert a guard.
func printGuardHints(cmd *cobra.Command, id string) {
	fmt.Fprintf(cmd.OutOrStdout(), "confirm before the deadline:  fleet confirm %s\n", id)
	fmt.Fprintf(cmd.OutOrStdout(), "revert immediately:           fleet revert %s\n", id)
}

// setGuardStatus records what the host reported, if that changes anything. A
// failure to save is shown but does not hide the host's answer.
func setGuardStatus(cmd *cobra.Command, store *core.GuardStore, id string, status core.GuardStatus) {
	if status == "" {
		return
	}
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
	shown := guards.Shown(configDir, result)
	printExec(cmd, shown)
	setGuardStatus(cmd, store, id, guards.AfterArm(result))
	switch {
	case reported && method == "":
		return fmt.Errorf("guard %s was not armed on %s, so the risky command was NOT run: %s", id, server, guards.Message(shown))
	case !reported:
		fmt.Fprintf(cmd.ErrOrStderr(),
			"guard %s: %s did not report whether the automatic revert is armed; it may be armed and the risky command may have run\n", id, server)
		printGuardHints(cmd, id)
		return fmt.Errorf("arm guard %s on %s: no report from the host (%s)", id, server, guards.Message(shown))
	}
	fmt.Fprintf(cmd.OutOrStdout(),
		"\nguard armed: id=%s server=%s revert-after=%s method=%s\n", id, server, revertAfter, method)
	printGuardHints(cmd, id)
	if result.ExitCode != 0 || result.TimedOut {
		return fmt.Errorf("risky command of guard %s failed on %s (%s); the automatic revert IS armed and runs %s after arming unless you run 'fleet confirm %s'",
			id, server, guards.Message(shown), revertAfter, id)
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
	shown := guards.Shown(configDir, result)
	printExec(cmd, shown)
	setGuardStatus(cmd, store, id, guards.AfterConfirm(result))
	ok := result.ExitCode == 0 && !result.TimedOut
	switch {
	case ok && state == core.GuardHostConfirmed:
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s confirmed on %s; auto-revert cancelled\n", id, server)
		return nil
	case ok && state == core.GuardHostLegacy:
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s confirmed on %s; auto-revert cancelled\n", id, server)
		fmt.Fprintf(cmd.ErrOrStderr(),
			"warning: guard %s was armed by an older fleet, which cannot tell whether its revert already ran; check %s\n", id, server)
		return nil
	case state == core.GuardHostFired:
		return fmt.Errorf("too late: the automatic revert of guard %s already ran on %s, so the change was undone; nothing was confirmed", id, server)
	case state == core.GuardHostReverted:
		return fmt.Errorf("guard %s was already reverted on %s; nothing was confirmed", id, server)
	case state == core.GuardHostAborted:
		return fmt.Errorf("guard %s never armed on %s (its risky command never ran); nothing to confirm", id, server)
	}
	return fmt.Errorf("confirm guard %s on %s failed (%s); the automatic revert may still run", id, server, guards.Message(shown))
}

// reportGuardRevert prints the revert's outcome, records it, and returns the
// command's error. A revert after the timer fired runs nothing and succeeds.
func reportGuardRevert(cmd *cobra.Command, configDir string, store *core.GuardStore, id, server string, result proto.ExecResult, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("revert guard %s on %s: %w", id, server, runErr)
	}
	state := core.ParseGuardHostState(result.Stdout)
	shown := guards.Shown(configDir, result)
	printExec(cmd, shown)
	setGuardStatus(cmd, store, id, guards.AfterRevert(result))
	ok := result.ExitCode == 0 && !result.TimedOut
	switch state {
	case core.GuardHostReverting, core.GuardHostLegacy, core.GuardHostUnknown:
		if ok {
			fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s reverted on %s\n", id, server)
			return nil
		}
		if state == core.GuardHostReverting {
			// The host holds the claim now, so neither the timer nor another
			// revert will run the undo again.
			return fmt.Errorf("the undo of guard %s failed on %s (%s); it will not be run again automatically, so check the server by hand",
				id, server, guards.Message(shown))
		}
	case core.GuardHostFired:
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s: the automatic revert already ran on %s; the undo was not run again\n", id, server)
		return nil
	case core.GuardHostReverted:
		fmt.Fprintf(cmd.OutOrStdout(), "\nguard %s was already reverted on %s; the undo was not run again\n", id, server)
		return nil
	case core.GuardHostConfirmed:
		return fmt.Errorf("guard %s was confirmed on %s; refusing to revert it", id, server)
	case core.GuardHostAborted:
		return fmt.Errorf("guard %s never armed on %s (its risky command never ran); nothing to revert", id, server)
	}
	return fmt.Errorf("revert guard %s on %s failed (%s)", id, server, guards.Message(shown))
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
