// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

// newRunCommand builds `fleet run <playbook.yaml> [<server>] [--group EXPR]
// [--on-fail rollback] [--dry-run]`.
//
// A playbook is an ordered list of idempotent steps. For each target server,
// every step runs in order: if its `check` exits 0 the step is already
// satisfied and its `apply` is skipped; otherwise `apply` runs. With
// `--on-fail rollback`, a failed step triggers the rollback of each previously
// applied step in reverse order before stopping that server.
//
// Targets are resolved as: an explicit positional <server>, else --group EXPR
// (a tag expression like role=plesk), else the playbook's own `hosts`
// expression. --dry-run prints the resolved plan and runs nothing.
func newRunCommand(configDir *string) *cobra.Command {
	var group string
	var onFail string
	var dryRun bool
	var confirm bool

	cmd := &cobra.Command{
		Use:   "run <playbook.yaml> [<server>]",
		Short: "Run an idempotent playbook against one or more servers",
		Long: "Run a playbook of ordered, idempotent steps against target servers.\n\n" +
			"Each step has an optional `check` (exit 0 means already satisfied — skip),\n" +
			"an `apply` command, and an optional `rollback`. With --on-fail rollback, a\n" +
			"failed step rolls back every previously-applied step in reverse order.\n\n" +
			"Targets: a positional <server>, else --group EXPR (e.g. role=plesk), else the\n" +
			"playbook's own `hosts` expression. Use --dry-run to print the plan only.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			explicit := ""
			if len(args) == 2 {
				explicit = args[1]
			}

			onFailRollback, err := parseOnFail(onFail)
			if err != nil {
				return err
			}

			pb, err := core.LoadPlaybook(args[0])
			if err != nil {
				return err
			}

			// SECURITY (cmd-policy gate for playbooks): exec/`job run`/guard/`cron
			// add` are gated by the cmd-policy deny/confirm list, but `run` executes
			// a sequence of step commands that previously bypassed that gate — an
			// operator could run a denied command through a playbook step. Gate EVERY
			// resolved step command (check/apply/rollback) here, before any step runs:
			// a deny match refuses the whole run; a confirm match requires --confirm.
			// This runs even for --dry-run so the plan a denied playbook would print
			// still reports the refusal. A missing policy allows; a corrupt policy
			// fails closed (via enforceCmdPolicy).
			if err := enforcePlaybookCmdPolicy(*configDir, pb, confirm); err != nil {
				return err
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			servers, err := app.ListServers()
			if err != nil {
				return err
			}
			allNames := make([]string, 0, len(servers))
			for _, s := range servers {
				allNames = append(allNames, s.Name)
			}

			targets, err := core.ResolveTargets(pb, explicit, group, allNames, core.NewTagStore(*configDir))
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if dryRun {
				printPlan(out, pb, targets)
				return nil
			}

			// As for `fleet exec`: no run whose output cannot be redacted.
			if _, err := core.NewRedactStore(*configDir); err != nil {
				return fmt.Errorf("refusing to run: the output-redaction policy could not be loaded (fix or remove %s): %w", core.PolicyPath(*configDir), err)
			}

			// Record the run before any command executes: a playbook may change
			// many servers as root, so one that cannot be audited does not run.
			if err := app.Audit("playbook.run", strings.Join(targets, ","), playbookRunAuditDetails(args[0], pb, onFailRollback)); err != nil {
				return fmt.Errorf("refusing to run playbook %q: could not write the audit log: %w", pb.Name, err)
			}
			result := core.RunPlaybook(playbookExec(app, *configDir, pb.Name), pb, targets, core.RunOptions{
				OnFailRollback: onFailRollback,
				DryRun:         false,
			})
			for _, sr := range result.Servers {
				_ = app.Audit("playbook.result", sr.Server, playbookResultAuditDetails(pb.Name, sr))
			}
			printPlaybookResult(out, result)
			if result.Failed() {
				return fmt.Errorf("playbook %q failed on one or more servers", pb.Name)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&group, "group", "", "target a group by tag expression (e.g. role=plesk,env=prod)")
	cmd.Flags().StringVar(&onFail, "on-fail", "", "behavior on a failed step: rollback (undo applied steps) or empty (stop)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the resolved plan without running anything")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm steps that the cmd-policy marks confirm-required")
	return cmd
}

// enforcePlaybookCmdPolicy gates every command a playbook would run (each step's
// check, apply, and rollback) through the cmd-policy deny/confirm list — the same
// gate `exec`/`job run`/`guard`/`cron add` apply. Without it, `run` let an
// operator execute a cmd-policy-denied command through a playbook step,
// bypassing the deny gate entirely. A deny match refuses the WHOLE run (the
// playbook never starts); a confirm-required match refuses unless confirmed
// (--confirm). A missing policy allows; a corrupt policy fails closed (via
// enforceCmdPolicy, which loads the policy fail-closed).
func enforcePlaybookCmdPolicy(configDir string, pb core.Playbook, confirmed bool) error {
	for _, step := range pb.Steps {
		for _, command := range []string{step.Check, step.Apply, step.Rollback} {
			if strings.TrimSpace(command) == "" {
				continue
			}
			if err := enforceCmdPolicy(configDir, command, confirmed); err != nil {
				return fmt.Errorf("playbook step %q: %w", step.Name, err)
			}
		}
	}
	return nil
}

// parseOnFail interprets the --on-fail flag. Only "rollback" (or empty) is
// accepted today.
func parseOnFail(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return false, nil
	case "rollback":
		return true, nil
	default:
		return false, fmt.Errorf("invalid --on-fail %q: expected \"rollback\"", value)
	}
}

// playbookExec adapts app.ExecCommand to core.ExecFn. A transport error is
// returned as the error; a command that ran but exited non-zero is reported via
// the exit code (err == nil). Every command (check, apply or rollback) is
// audited with its outcome, like `fleet exec`'s exec.run. Its text there and
// the output returned here are passed through the redaction policy.
func playbookExec(app *core.App, configDir, playbook string) core.ExecFn {
	return func(server, command string) (int, string, string, error) {
		res, err := app.ExecCommand(server, command)
		shown := redactForAudit(configDir, command)
		if err != nil {
			_ = app.Audit("playbook.exec", server, fmt.Sprintf("playbook=%q command=%q error=%q", playbook, shown, err.Error()))
			return 0, "", "", err
		}
		stdout, stderr := redactOutput(configDir, res.Stdout), redactOutput(configDir, res.Stderr)
		details := fmt.Sprintf("playbook=%q command=%q exit_code=%d", playbook, shown, res.ExitCode)
		if res.TimedOut {
			details += " timed_out=true"
		}
		_ = app.Audit("playbook.exec", server, details)
		if res.TimedOut {
			// The agent killed it: its exit code says nothing about the command.
			return res.ExitCode, stdout, stderr, errors.New("the command timed out and was stopped")
		}
		return res.ExitCode, stdout, stderr, nil
	}
}

// playbookRunAuditDetails describes a playbook run for the audit log.
func playbookRunAuditDetails(path string, pb core.Playbook, onFailRollback bool) string {
	return fmt.Sprintf("playbook=%q file=%q steps=%d on_fail_rollback=%t", pb.Name, path, len(pb.Steps), onFailRollback)
}

// playbookResultAuditDetails describes one server's playbook outcome for the
// audit log: the overall status and each step's.
func playbookResultAuditDetails(playbook string, sr core.ServerResult) string {
	status := "ok"
	if sr.Failed {
		status = "failed"
	}
	steps := make([]string, 0, len(sr.Steps))
	for _, step := range sr.Steps {
		steps = append(steps, fmt.Sprintf("%s=%s", step.Name, step.Status))
	}
	details := fmt.Sprintf("playbook=%q status=%s steps=%q", playbook, status, strings.Join(steps, ","))
	if sr.Err != "" {
		details += fmt.Sprintf(" error=%q", sr.Err)
	}
	return details
}

// printPlan renders the dry-run plan: every target and the ordered steps.
func printPlan(out interface{ Write([]byte) (int, error) }, pb core.Playbook, targets []string) {
	fmt.Fprintf(out, "Playbook: %s (dry-run)\n", pb.Name)
	fmt.Fprintf(out, "Targets (%d): %s\n", len(targets), strings.Join(targets, ", "))
	fmt.Fprintln(out, "Steps:")
	for i, step := range pb.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, step.Name)
		if strings.TrimSpace(step.Check) != "" {
			fmt.Fprintf(out, "       check:    %s\n", step.Check)
		}
		fmt.Fprintf(out, "       apply:    %s\n", step.Apply)
		if strings.TrimSpace(step.Rollback) != "" {
			fmt.Fprintf(out, "       rollback: %s\n", step.Rollback)
		}
	}
}

// printPlaybookResult renders per-server, per-step outcomes.
func printPlaybookResult(out interface{ Write([]byte) (int, error) }, result core.PlaybookResult) {
	fmt.Fprintf(out, "Playbook: %s\n", result.Playbook)
	for _, sr := range result.Servers {
		status := "ok"
		if sr.Failed {
			status = "FAILED"
		}
		fmt.Fprintf(out, "\n%s [%s]\n", sr.Server, status)
		for _, step := range sr.Steps {
			fmt.Fprintf(out, "  %-16s %s\n", step.Status, step.Name)
			if step.Status == core.StepFailed && strings.TrimSpace(step.Stderr) != "" {
				fmt.Fprintf(out, "                   %s\n", strings.TrimSpace(step.Stderr))
			}
			if step.Detail != "" {
				fmt.Fprintf(out, "                   %s\n", step.Detail)
			}
			// Surface a failed rollback so the operator knows the undo did not
			// cleanly complete; the apply result above is left intact.
			if rb := step.Rollback; rb != nil && (rb.ExitCode != 0 || rb.Detail != "") {
				fmt.Fprintf(out, "                   rollback failed (exit %d)\n", rb.ExitCode)
				if strings.TrimSpace(rb.Stderr) != "" {
					fmt.Fprintf(out, "                   %s\n", strings.TrimSpace(rb.Stderr))
				}
				if rb.Detail != "" {
					fmt.Fprintf(out, "                   %s\n", rb.Detail)
				}
			}
		}
		if sr.Err != "" {
			fmt.Fprintf(out, "  error: %s\n", sr.Err)
		}
	}
}
