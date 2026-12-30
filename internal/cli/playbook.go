// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/playbook"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
)

// newPlaybookCommand builds `fleet playbook`: what there is around `fleet run`.
func newPlaybookCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "playbook",
		Short: "Make, check and list playbooks, and look at their runs",
		Long: "Work with Fleet's own playbooks, which `fleet run` runs. They are files with steps:\n" +
			"commands, packages, services, files, updates, restarts, and questions. They need\n" +
			"nothing installed, neither here nor on a server. See docs/playbooks.md.\n\n" +
			"Examples:\n" +
			"  fleet playbook new \"Update everything\" --from update-all\n" +
			"  fleet playbook check shop.yaml\n" +
			"  fleet run shop.yaml --trial\n" +
			"  fleet playbook runs\n\n" +
			"Ansible playbooks are something else: see `fleet ansible`.",
		Args: noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	opened := func(fn func(*runs.Keeper) error) error {
		return withPlaybooks(*configDir, func(_ *core.App, engine *playbook.Engine) error { return fn(engine.Keeper) })
	}
	cmd.AddCommand(newPlaybookCheckCommand(configDir), newPlaybookNewCommand(configDir), newPlaybookListCommand(configDir),
		newRunsListCommand(opened), newPlaybookShowCommand(configDir), newRunCancelCommand(opened))
	return cmd
}

// withRuns opens the runs of one kind of playbooks for fn.
type withRuns func(fn func(*runs.Keeper) error) error

func newPlaybookCheckCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "check <playbook.yaml>",
		Short: "Check a playbook and the files it names, without running it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			file := findPlaybook(*configDir, args[0])
			pb, err := playbook.Check(file, *configDir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s: %d step(s), no problems found\n", displayExact(pb.Title), len(pb.Steps))
			for i, step := range pb.Steps {
				fmt.Fprintf(out, "  %d. %s: %s\n", i+1, displayExact(step.Name), displayExact(pb.Summary(i)))
			}
			return nil
		},
	}
}

func newPlaybookNewCommand(configDir *string) *cobra.Command {
	var from string
	cmd := &cobra.Command{
		Use:   "new <name>",
		Short: "Make a playbook in Fleet's own folder, from a starter or an empty one",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withPlaybooks(*configDir, func(_ *core.App, engine *playbook.Engine) error {
				file, err := engine.Create(args[0], from)
				if err != nil {
					if from != "" && strings.Contains(err.Error(), "no starter") {
						fmt.Fprintln(cmd.ErrOrStderr(), "The starters are:")
						for _, s := range playbook.Starters() {
							fmt.Fprintf(cmd.ErrOrStderr(), "  %-12s %s\n", s.ID, s.About)
						}
					}
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), file)
				return nil
			})
		},
	}
	var ids []string
	for _, s := range playbook.Starters() {
		ids = append(ids, s.ID)
	}
	cmd.Flags().StringVar(&from, "from", "", "begin with a starter: "+strings.Join(ids, ", "))
	return cmd
}

func newPlaybookListCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the playbooks in Fleet's own folder and the registered ones",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withPlaybooks(*configDir, func(_ *core.App, engine *playbook.Engine) error {
				folders, err := engine.Library()
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, folders)
				}
				out := cmd.OutOrStdout()
				for _, folder := range folders {
					fmt.Fprintln(out, displayExact(folder.Path))
					switch {
					case folder.Error != "":
						fmt.Fprintln(out, "  "+displayExact(folder.Error))
					case len(folder.Playbooks) == 0 && folder.Own:
						fmt.Fprintln(out, "  no playbooks yet; make one with `fleet playbook new`")
					}
					w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
					for _, p := range folder.Playbooks {
						last := "never run"
						if p.LastRun != nil {
							last = p.LastRun.State + " " + p.LastRun.CreatedAt.Local().Format("2006-01-02 15:04")
						}
						if p.Error != "" {
							last = "cannot be run: " + displayExact(p.Error)
						}
						fmt.Fprintf(w, "  %s\t%s\t%d step(s)\t%s\n", displayExact(p.Name), displayExact(p.Title), p.Steps, last)
					}
					if err := w.Flush(); err != nil {
						return err
					}
					if folder.Truncated {
						fmt.Fprintln(out, "  (there are more)")
					}
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}

// newRunsListCommand is `runs` of either kind of playbooks.
func newRunsListCommand(with withRuns) *cobra.Command {
	var asJSON bool
	var limit int
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List past and current runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 {
				return errors.New("--limit must be at least 1")
			}
			return with(func(keeper *runs.Keeper) error {
				list, more, err := keeper.List(limit, "", "")
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, list)
				}
				out := cmd.OutOrStdout()
				if len(list) == 0 {
					fmt.Fprintln(out, "no runs yet")
					return nil
				}
				w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "ID\tSTATE\tPLAYBOOK\tSERVERS\tCHANGED\tFAILED\tTIME\tBY")
				for _, run := range list {
					name := cmp.Or(run.Title, run.Name)
					if run.Check {
						name += " (check)"
					}
					changed, failed := 0, 0
					for _, r := range run.Recap {
						changed += r.Changed
						if r.Failed+r.Unreachable > 0 {
							failed++
						}
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\n", run.ID, run.State, displayExact(name), len(run.Servers), changed, failed,
						(time.Duration(run.DurationMS) * time.Millisecond).Round(100*time.Millisecond), displayExact(run.RequestedBy))
				}
				if err := w.Flush(); err != nil {
					return err
				}
				if more {
					fmt.Fprintf(out, "there are more; see them with --limit\n")
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().IntVar(&limit, "limit", 20, "show at most this many runs")
	return cmd
}

func newPlaybookShowCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show a run: its steps and what came of them on each server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withPlaybooks(*configDir, func(_ *core.App, engine *playbook.Engine) error {
				detail, err := engine.Detail(args[0])
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, detail)
				}
				printPlaybookRun(cmd.OutOrStdout(), detail)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}

func printPlaybookRun(out io.Writer, d runs.Detail) {
	fmt.Fprintf(out, "%s, run %s\n", displayExact(d.Title), d.ID)
	fmt.Fprintf(out, "%s, sha256 %s\n", displayExact(d.Playbook), d.Digest)
	fmt.Fprintf(out, "requested by %s at %s\n", displayExact(d.RequestedBy), d.CreatedAt.Local().Format(time.RFC3339))
	if d.ApprovedBy != "" {
		fmt.Fprintf(out, "approved by %s\n", displayExact(d.ApprovedBy))
	}
	for _, in := range d.Inputs {
		fmt.Fprintf(out, "%s: %s\n", displayExact(in.Label), displayExact(in.Value))
	}
	if d.Check {
		fmt.Fprintln(out, "a trial: nothing was changed")
	}
	for _, play := range d.Plays {
		for _, task := range play.Tasks {
			fmt.Fprintf(out, "\n%d. %s\n", task.ID, displayExact(task.Name))
			for _, r := range task.Results {
				status := r.Status
				if status == runs.StatusFailed || status == runs.StatusUnreachable {
					status = strings.ToUpper(status)
				}
				fmt.Fprintf(out, "  %-11s %s  %s\n", status, displayExact(r.Server), displayExact(r.Message))
				if r.Undo != nil {
					fmt.Fprintf(out, "  %-11s %s  %s\n", "undo", displayExact(r.Server), displayExact(r.Undo.Message))
				}
				for _, text := range []string{r.Diff, r.Stdout, r.Stderr} {
					if strings.TrimSpace(text) != "" {
						fmt.Fprintln(out, indent(text, "      "))
					}
				}
			}
		}
	}
	if d.Question != nil {
		fmt.Fprintf(out, "\nIt waits for an answer: %s\n", displayExact(d.Question.Text))
	}
	printAnsibleEnd(out, d.Run)
}

// newRunCancelCommand is `cancel` of either kind.
func newRunCancelCommand(with withRuns) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Stop a run, on the servers as well, or withdraw one that waits for approval",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return with(func(keeper *runs.Keeper) error {
				run, err := keeper.Cancel(args[0])
				if err != nil {
					return err
				}
				for deadline := time.Now().Add(30 * time.Second); runs.Active(run.State) && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
					if run, err = keeper.Get(args[0]); err != nil {
						return err
					}
				}
				if runs.Active(run.State) {
					return fmt.Errorf("run %s was asked to stop but is still going on", run.ID)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "run %s: %s\n", run.ID, run.State)
				return nil
			})
		},
	}
}

// approvePlaybookRun is `fleet approve` for a staged run of one of Fleet's own
// playbooks.
func approvePlaybookRun(cmd *cobra.Command, configDir string, pending core.Approval, asJSON, yes bool) error {
	return withPlaybooks(configDir, func(app *core.App, engine *playbook.Engine) error {
		asked := pending.Playbook
		run, err := engine.Get(asked.RunID)
		if err != nil {
			return fmt.Errorf("run %s: %w", asked.RunID, err)
		}
		requested, err := engine.Requested(run.ID)
		if err != nil {
			return err
		}
		notes := cmd.OutOrStdout()
		if asJSON {
			notes = cmd.ErrOrStderr()
		}
		mode := "makes changes"
		if asked.Check {
			mode = "a trial, changes nothing"
		}
		fmt.Fprintf(notes, "approval %s, the run of a playbook, requested by %s at %s\n", displayExact(pending.ID), displayExact(pending.RequestedBy), pending.Requested.Local().Format(time.RFC3339))
		fmt.Fprintf(notes, "  playbook: %s (%s)\n            sha256 %s, with the files it names\n", displayExact(asked.Title), displayExact(asked.Playbook), displayExact(asked.Digest))
		fmt.Fprintf(notes, "  servers : %s\n", displayExact(strings.Join(run.Servers, ", ")))
		fmt.Fprintf(notes, "  mode    : %s\n", mode)
		for _, d := range asked.Shown {
			fmt.Fprintf(notes, "  %s: %s\n", displayExact(d.Label), displayExact(d.Value))
		}
		printRequested(notes, requested, run.Name)
		pb, _, err := playbook.Parse([]byte(requested.Playbook))
		if err != nil {
			return err
		}
		in := cmd.InOrStdin()
		if !yes {
			if !stdinIsTerminal() {
				return fmt.Errorf("refusing to approve %s without confirmation: review the request above and re-run with --yes", pending.ID)
			}
			fmt.Fprint(notes, "Approve and run it now? [y/N]: ")
			reader := bufio.NewReader(in)
			if !isYes(transport.ReadLine(reader)) {
				return fmt.Errorf("not approved; %s stays pending", pending.ID)
			}
			cmd.SetIn(reader) // what was typed ahead answers the questions
		}
		return supervisePlaybook(cmd, engine, pb, asJSON, func(ctx context.Context, each func(runs.Event)) (*runs.ActiveRun, error) {
			return engine.Approve(ctx, run.ID, each)
		})
	})
}
