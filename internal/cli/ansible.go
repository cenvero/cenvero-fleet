// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/cenvero/fleet/internal/ansible"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
)

// newAnsibleCommand builds `fleet ansible`: the user's own Ansible, run
// through Fleet's connections.
func newAnsibleCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ansible",
		Short: "Run Ansible playbooks through Fleet's connections",
		Long: "Run existing, unmodified Ansible playbooks on Fleet's servers. Ansible itself is\n" +
			"your own (`fleet ansible doctor` looks for it, `fleet ansible install` sets it\n" +
			"up); Fleet gives it the inventory and carries its commands, so the servers need\n" +
			"no SSH access of their own, and reverse-mode servers work too.\n\n" +
			"A server tag role=web makes the Ansible group role_web, and the tag\n" +
			"ansible_groups=webservers+eu puts a server into the groups webservers and eu.\n" +
			"Variables come from the group_vars and host_vars next to the playbook, and your\n" +
			"ansible.cfg applies.\n\n" +
			"Examples:\n" +
			"  fleet ansible run site.yml --group role=web --check --diff\n" +
			"  fleet ansible run site.yml --all --limit role_web --tags nginx\n" +
			"  fleet ansible show <id>\n\n" +
			"Ansible is a trademark of Red Hat, Inc. Cenvero Fleet is not affiliated with\n" +
			"Red Hat and does not contain Ansible.",
		Args: noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(
		newAnsibleRunCommand(configDir), newAnsibleRunsCommand(configDir), newAnsibleShowCommand(configDir), newAnsibleCancelCommand(configDir),
		newAnsibleInventoryCommand(configDir), newAnsibleListCommand(configDir), newAnsibleFolderCommand(configDir, true), newAnsibleFolderCommand(configDir, false),
		newAnsibleDoctorCommand(configDir), newAnsibleInstallCommand(configDir), newAnsibleUninstallCommand(configDir),
	)
	return cmd
}

// withAnsible runs fn with an engine for the config dir.
func withAnsible(configDir string, fn func(*core.App, *ansible.Engine) error) error {
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()
	engine, err := ansible.New(app, ansible.SourceCLI)
	if err != nil {
		return err
	}
	return fn(app, engine)
}

// ansibleRunFlags are the options of `fleet ansible run`.
type ansibleRunFlags struct {
	req             ansible.Request
	servers         []string
	asJSON          bool
	requireApproval bool
	confirm         bool
	askBecome       bool
	askVault        bool
	verbose         int
}

func newAnsibleRunCommand(configDir *string) *cobra.Command {
	var f ansibleRunFlags
	cmd := &cobra.Command{
		Use:   "run <playbook.yml>",
		Short: "Run a playbook on servers of the fleet",
		Long: "Run an Ansible playbook on servers of the fleet.\n\n" +
			"Say which servers: --servers, --group with a tag expression, or --all. Ansible\n" +
			"sees only these; the playbook's own hosts pattern and --limit choose among them.\n" +
			"Ansible runs in the playbook's project: the nearest folder above the playbook\n" +
			"with an ansible.cfg, else the playbook's own folder.\n\n" +
			"The run as a whole is checked against the command policy, recorded in the audit\n" +
			"log with a checksum of the project folder, and kept (`fleet ansible show`).\n" +
			"With --require-approval it waits until `fleet approve` releases it, and then\n" +
			"runs only if the folder still has the content it had. A scoped token can only\n" +
			"request runs this way, because a playbook can also run things on this computer.\n\n" +
			"Nobody can type during a run: --ask-become-pass and --ask-vault-pass ask before\n" +
			"it starts, and variables of vars_prompt have to be given with -e.\n\n" +
			"The exit status is that of ansible-playbook: 0 for success, 2 when a task\n" +
			"failed, 4 when a server was unreachable. Ctrl-C stops the run, on the servers\n" +
			"as well.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f.req.Playbook = args[0]
			f.req.Servers, f.req.Verbosity = f.servers, f.verbose
			return ansibleRun(cmd, *configDir, f)
		},
	}
	flags := cmd.Flags()
	flags.StringSliceVar(&f.servers, "servers", nil, "run on these servers (comma-separated)")
	flags.StringVar(&f.req.Group, "group", "", "run on the servers matching a tag expression (e.g. role=web,env=prod)")
	flags.BoolVar(&f.req.All, "all", false, "run on all servers")
	flags.BoolVarP(&f.req.Check, "check", "C", false, "change nothing; say what would change")
	flags.BoolVarP(&f.req.Diff, "diff", "D", false, "show the differences in files")
	flags.StringVarP(&f.req.Limit, "limit", "l", "", "limit the run to an Ansible host pattern (e.g. role_web:!web-03)")
	flags.StringSliceVarP(&f.req.Tags, "tags", "t", nil, "only plays and tasks with these tags")
	flags.StringSliceVar(&f.req.SkipTags, "skip-tags", nil, "leave out plays and tasks with these tags")
	flags.StringArrayVarP(&f.req.ExtraVars, "extra-vars", "e", nil, "extra variables: key=value, JSON, or @file (repeatable)")
	flags.BoolVarP(&f.req.Become, "become", "b", false, "run with become (sudo)")
	flags.StringVar(&f.req.BecomeUser, "become-user", "", "become this user (default root)")
	flags.BoolVarP(&f.askBecome, "ask-become-pass", "K", false, "ask for the become password")
	flags.StringVar(&f.req.BecomePasswordSecret, "become-pass-secret", "", "take the become password from this secret of Fleet's store")
	flags.BoolVarP(&f.askVault, "ask-vault-pass", "J", false, "ask for the vault password")
	flags.StringVar(&f.req.VaultPasswordFile, "vault-password-file", "", "vault password file")
	flags.StringVar(&f.req.VaultPasswordSecret, "vault-pass-secret", "", "take the vault password from this secret of Fleet's store")
	flags.IntVarP(&f.req.Forks, "forks", "f", 0, "servers to work on at once (default: Ansible's, 5)")
	flags.StringVar(&f.req.StartAt, "start-at-task", "", "start at the task with this name")
	flags.BoolVar(&f.req.Pipelining, "pipelining", false, "turn on Ansible's pipelining, which is much faster (needs a sudo without requiretty)")
	flags.CountVarP(&f.verbose, "verbose", "v", "more output from Ansible (-vvv for connections)")
	flags.BoolVar(&f.requireApproval, "require-approval", false, "stage the run for approval instead of starting it")
	flags.BoolVar(&f.confirm, "confirm", false, "confirm a run that the cmd-policy marks confirm-required")
	flags.BoolVar(&f.asJSON, "json", false, "print the finished run as JSON")
	return cmd
}

func ansibleRun(cmd *cobra.Command, configDir string, f ansibleRunFlags) error {
	token, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return err
	}
	return withAnsible(configDir, func(app *core.App, engine *ansible.Engine) error {
		origin := core.ApprovalOrigin{Operator: app.Operator()}
		scoped := token != nil && token.IsScoped()
		if token != nil {
			origin.TokenHash = token.Hash
		}
		if scoped {
			if err := scopedAnsibleRequest(cmd, configDir, app, *token, f.req); err != nil {
				return err
			}
		}
		plan, err := engine.Plan(f.req)
		if err != nil {
			return err
		}
		if plan.Confirm != "" && !f.confirm {
			return fmt.Errorf("%s; pass --confirm to run it", plan.Confirm)
		}
		for _, warning := range plan.Warnings {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+displayExact(warning))
		}
		if f.requireApproval || scoped {
			if f.askBecome || f.askVault {
				return errors.New("a run that waits for approval cannot have a typed password; name a secret instead (--become-pass-secret, --vault-pass-secret)")
			}
			run, err := engine.Stage(plan, origin)
			if err != nil {
				return err
			}
			if f.asJSON {
				return writeJSON(cmd, run)
			}
			if scoped {
				fmt.Fprintln(cmd.OutOrStdout(), "A scoped token can only request a run; it needs an operator's approval.")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "staged run %s of %s on %d server(s); release it with: fleet approve %s\n", run.ID, displayExact(run.Name), len(run.Servers), run.ApprovalID)
			return nil
		}
		if f.askBecome {
			if plan.Request.BecomePassword, err = askAnsiblePassword(cmd, "become"); err != nil {
				return err
			}
		}
		if f.askVault {
			if plan.Request.VaultPassword, err = askAnsiblePassword(cmd, "vault"); err != nil {
				return err
			}
		}
		run, err := superviseAnsible(cmd, f.asJSON, func(ctx context.Context, each func(ansible.Event)) (*ansible.ActiveRun, error) {
			return engine.Start(ctx, plan, each)
		})
		if err != nil {
			return err
		}
		return finishAnsible(cmd, engine, run, f.asJSON)
	})
}

// scopedAnsibleRequest checks what enforceToken cannot see: every server the
// run is for, the files it names, and the secrets.
func scopedAnsibleRequest(cmd *cobra.Command, configDir string, app *core.App, token core.Token, req ansible.Request) error {
	deny := func(err error) error {
		core.AuditDeniedAccess(configDir, "token:"+token.Name, fmt.Sprintf("ansible run %q: %s", req.Playbook, err))
		return err
	}
	files := []string{req.Playbook}
	if req.VaultPasswordFile != "" {
		files = append(files, req.VaultPasswordFile)
	}
	for _, vars := range req.ExtraVars {
		if file, ok := strings.CutPrefix(vars, "@"); ok {
			files = append(files, file)
		}
	}
	for _, file := range files {
		if err := refuseScopedProtectedPath(cmd, configDir, app, file, false); err != nil {
			return err
		}
	}
	for _, secret := range []string{req.BecomePasswordSecret, req.VaultPasswordSecret} {
		if secret != "" {
			if err := core.AuthorizeSecret(token, secret); err != nil {
				return deny(err)
			}
		}
	}
	servers, err := ansible.ResolveServers(app, req)
	if err != nil {
		return err
	}
	tags := core.NewTagStore(configDir)
	for _, server := range servers {
		if ok, err := token.ServerInScope(server, tags); err != nil {
			return deny(fmt.Errorf("denied: %w", err))
		} else if !ok {
			return deny(fmt.Errorf("denied: server %q is not in this token's scope", server))
		}
	}
	return nil
}

func askAnsiblePassword(cmd *cobra.Command, what string) (string, error) {
	if !stdinIsTerminal() {
		return "", fmt.Errorf("there is no terminal to ask for the %s password; name a secret of Fleet's store instead (--%s-pass-secret)", what, what)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "%s password: ", strings.ToUpper(what))
	password, err := readTerminalPassword()
	fmt.Fprintln(cmd.ErrOrStderr())
	if err != nil {
		return "", fmt.Errorf("read the %s password: %w", what, err)
	}
	if len(password) == 0 {
		return "", fmt.Errorf("the %s password is empty", what)
	}
	return string(password), nil
}

// superviseAnsible starts a run, prints it as it goes and waits for its end.
// The first Ctrl-C stops the run.
func superviseAnsible(cmd *cobra.Command, quiet bool, start func(context.Context, func(ansible.Event)) (*ansible.ActiveRun, error)) (ansible.Run, error) {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var each func(ansible.Event)
	if !quiet {
		printer := newAnsiblePrinter(cmd.OutOrStdout())
		each = printer.event
	}
	active, err := start(ctx, each)
	if err != nil {
		return ansible.Run{}, err
	}
	defer context.AfterFunc(ctx, func() {
		fmt.Fprintln(cmd.ErrOrStderr(), "stopping the run, on the servers as well ...")
		active.Cancel()
	})()
	return active.Wait(), nil
}

// finishAnsible prints the end of a run and gives fleet the exit status of
// ansible-playbook.
func finishAnsible(cmd *cobra.Command, engine *ansible.Engine, run ansible.Run, asJSON bool) error {
	if asJSON {
		detail, err := engine.Detail(run.ID)
		if err != nil {
			return err
		}
		if err := writeJSON(cmd, detail); err != nil {
			return err
		}
	} else {
		printAnsibleEnd(cmd.OutOrStdout(), run)
	}
	if run.State == ansible.StateSucceeded {
		return nil
	}
	code := 1
	if run.ExitCode != nil && *run.ExitCode > 0 {
		code = *run.ExitCode
	}
	message := fmt.Sprintf("run %s %s", run.ID, run.State)
	if run.Error != "" {
		message += ": " + run.Error
	}
	return exitCodeError{code: code, err: errors.New(message)}
}

// approveAnsibleRun is `fleet approve` for a staged Ansible run.
func approveAnsibleRun(cmd *cobra.Command, configDir string, pending core.Approval, asJSON, yes bool) error {
	return withAnsible(configDir, func(app *core.App, engine *ansible.Engine) error {
		run, err := engine.Get(pending.Ansible.RunID)
		if err != nil {
			return fmt.Errorf("run %s: %w", pending.Ansible.RunID, err)
		}
		notes := cmd.OutOrStdout()
		if asJSON {
			notes = cmd.ErrOrStderr()
		}
		options := slices.Clone(pending.Ansible.Options)
		if run.Diff {
			options = append([]string{"--diff"}, options...)
		}
		mode := "makes changes"
		if pending.Ansible.Check {
			mode = "check mode, changes nothing"
		}
		fmt.Fprintf(notes, "approval %s, an Ansible run requested by %s at %s\n", displayExact(pending.ID), displayExact(pending.RequestedBy), pending.Requested.Local().Format(time.RFC3339))
		fmt.Fprintf(notes, "  playbook: %s\n", displayExact(pending.Ansible.Playbook))
		fmt.Fprintf(notes, "  folder  : %s\n            sha256 %s\n", displayExact(run.Project), displayExact(pending.Ansible.Digest))
		fmt.Fprintf(notes, "  servers : %s\n", displayExact(strings.Join(run.Servers, ", ")))
		fmt.Fprintf(notes, "  mode    : %s\n", mode)
		if len(options) > 0 {
			fmt.Fprintf(notes, "  options : %s\n", displayArgs(options))
		}
		if !yes {
			if !stdinIsTerminal() {
				return fmt.Errorf("refusing to approve %s without confirmation: review the request above and re-run with --yes", pending.ID)
			}
			fmt.Fprint(notes, "Approve and run it now? [y/N]: ")
			if !isYes(transport.ReadLine(bufio.NewReader(cmd.InOrStdin()))) {
				return fmt.Errorf("not approved; %s stays pending", pending.ID)
			}
		}
		done, err := superviseAnsible(cmd, asJSON, func(ctx context.Context, each func(ansible.Event)) (*ansible.ActiveRun, error) {
			return engine.Approve(ctx, run.ID, each)
		})
		if err != nil {
			return err
		}
		return finishAnsible(cmd, engine, done, asJSON)
	})
}

func newAnsibleRunsCommand(configDir *string) *cobra.Command {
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
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				runs, more, err := engine.List(limit, "", "")
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, runs)
				}
				out := cmd.OutOrStdout()
				if len(runs) == 0 {
					fmt.Fprintln(out, "no runs yet")
					return nil
				}
				w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "ID\tSTATE\tPLAYBOOK\tSERVERS\tCHANGED\tFAILED\tTIME\tBY")
				for _, run := range runs {
					name := run.Name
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

func newAnsibleShowCommand(configDir *string) *cobra.Command {
	var asJSON, follow bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show a run: its tasks, their results and the recap",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				detail, err := engine.Detail(args[0])
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, detail)
				}
				out := cmd.OutOrStdout()
				printAnsibleHead(out, detail.Run)
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stop()
				printer := newAnsiblePrinter(out)
				err = engine.Follow(ctx, args[0], 0, func(event ansible.Event) error {
					if !follow && event.Seq > detail.LastSeq {
						return errShown
					}
					printer.event(event)
					if !follow && event.Seq == detail.LastSeq {
						return errShown
					}
					return printer.err
				}, func() error { return nil })
				if err != nil && !errors.Is(err, errShown) {
					return err
				}
				run, err := engine.Get(args[0])
				if err != nil {
					return err
				}
				printAnsibleEnd(out, run)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep showing a run that is still going on")
	return cmd
}

var errShown = errors.New("shown")

func newAnsibleCancelCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Stop a run, on the servers as well, or withdraw one that waits for approval",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				run, err := engine.Cancel(args[0])
				if err != nil {
					return err
				}
				for deadline := time.Now().Add(30 * time.Second); run.State == ansible.StateRunning && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
					if run, err = engine.Get(args[0]); err != nil {
						return err
					}
				}
				if run.State == ansible.StateRunning {
					return fmt.Errorf("run %s was asked to stop but is still going on", run.ID)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "run %s: %s\n", run.ID, run.State)
				return nil
			})
		},
	}
}

func newAnsibleInventoryCommand(configDir *string) *cobra.Command {
	var servers []string
	var group string
	var asJSON, list bool
	cmd := &cobra.Command{
		Use:   "inventory",
		Short: "Show the inventory Ansible gets: servers, groups and variables",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				inv, err := engine.Inventory(ansible.Request{Servers: servers, Group: group, All: len(servers) == 0 && group == ""})
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if list {
					_, err := fmt.Fprintln(out, string(inv.ListJSON()))
					return err
				}
				if asJSON {
					return writeJSON(cmd, inv)
				}
				w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "SERVER\tGROUPS")
				for _, server := range inv.Servers {
					groups := strings.Join(server.Groups, ", ")
					if groups == "" {
						groups = "-"
					}
					fmt.Fprintf(w, "%s\t%s\n", server.Name, groups)
				}
				if err := w.Flush(); err != nil {
					return err
				}
				for _, u := range inv.Unsupported {
					fmt.Fprintf(cmd.ErrOrStderr(), "note: %s cannot run playbooks: %s\n", u.Server, u.Reason)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringSliceVar(&servers, "servers", nil, "only these servers (comma-separated)")
	cmd.Flags().StringVar(&group, "group", "", "only the servers matching a tag expression")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().BoolVar(&list, "list", false, "output in the format of an Ansible inventory program")
	return cmd
}

func newAnsibleListCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the playbooks in the registered folders",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				folders, err := engine.Library()
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd, folders)
				}
				out := cmd.OutOrStdout()
				if len(folders) == 0 {
					fmt.Fprintln(out, "no folders are registered; add one with `fleet ansible add <folder>`")
					return nil
				}
				for _, folder := range folders {
					fmt.Fprintln(out, displayExact(folder.Path))
					if folder.Error != "" {
						fmt.Fprintln(out, "  "+displayExact(folder.Error))
					}
					w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
					for _, playbook := range folder.Playbooks {
						hosts := make([]string, 0, len(playbook.Plays))
						for _, play := range playbook.Plays {
							if play.Hosts != "" && !slices.Contains(hosts, play.Hosts) {
								hosts = append(hosts, play.Hosts)
							}
						}
						last := "never run"
						if playbook.LastRun != nil {
							last = playbook.LastRun.State + " " + playbook.LastRun.CreatedAt.Local().Format("2006-01-02 15:04")
						}
						fmt.Fprintf(w, "  %s\thosts: %s\t%s\n", displayExact(playbook.Name), displayExact(strings.Join(hosts, "; ")), last)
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

func newAnsibleFolderCommand(configDir *string, add bool) *cobra.Command {
	use, short, done := "add <folder>", "Register a folder of playbooks", "added"
	if !add {
		use, short, done = "remove <folder>", "Forget a registered folder (its files stay)", "removed"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				change := engine.RemoveFolder
				if add {
					change = engine.AddFolder
				}
				path, err := change(args[0])
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", done, displayExact(path))
				return nil
			})
		},
	}
}

func newAnsibleDoctorCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check whether playbooks can run here",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAnsible(*configDir, func(_ *core.App, engine *ansible.Engine) error {
				report := engine.Doctor(cmd.Context(), true)
				if asJSON {
					return writeJSON(cmd, report)
				}
				out := cmd.OutOrStdout()
				for _, check := range report.Checks {
					mark := "ok"
					if !check.OK {
						mark = "!!"
					}
					fmt.Fprintf(out, "%s  %-17s %s\n", mark, check.Name, displayExact(check.Detail))
					if check.Hint != "" {
						fmt.Fprintf(out, "    %-17s %s\n", "", displayExact(check.Hint))
					}
				}
				if !report.Ready {
					return errors.New("playbooks cannot run here yet")
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}

func newAnsibleInstallCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Install Ansible for Fleet only, from PyPI",
		Long: "Create a private Python environment under Fleet's config dir and install\n" +
			"ansible-core from PyPI into it, with the versions and checksums this release of\n" +
			"Fleet names, and the collection ansible.posix from Ansible Galaxy, which prints\n" +
			"results in a form Fleet can show task by task. Nothing else on this computer is\n" +
			"changed. Fleet then uses this Ansible instead of one on the PATH, until\n" +
			"`fleet ansible uninstall`.\n\n" +
			"It needs Python 3.11 or later. Ansible is licensed under the GPL and comes from\n" +
			"its own publishers, not from Fleet.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAnsible(*configDir, func(app *core.App, engine *ansible.Engine) error {
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stop()
				found, err := engine.Install(ctx, func(line string) { fmt.Fprintln(cmd.OutOrStdout(), displayExact(line)) })
				if err != nil {
					return err
				}
				_ = app.Audit("ansible.install", found.Path, "version="+found.Version)
				return nil
			})
		},
	}
}

func newAnsibleUninstallCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the Ansible that `fleet ansible install` installed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAnsible(*configDir, func(app *core.App, engine *ansible.Engine) error {
				removed, err := engine.Uninstall()
				if err != nil {
					return err
				}
				if !removed {
					fmt.Fprintln(cmd.OutOrStdout(), "Fleet has no Ansible of its own")
					return nil
				}
				_ = app.Audit("ansible.uninstall", filepath.Join(app.ConfigDir, "data", "ansible"), "")
				fmt.Fprintln(cmd.OutOrStdout(), "removed")
				return nil
			})
		},
	}
}

// --- output ---

// ansiblePrinter prints a run as it happens, in the shape Ansible users know.
type ansiblePrinter struct {
	out  io.Writer
	err  error
	task ansible.Task
	// shown: the current task's heading has been printed. Tasks without any
	// result, such as meta tasks, are not worth a line.
	shown bool
}

func newAnsiblePrinter(out io.Writer) *ansiblePrinter { return &ansiblePrinter{out: out} }

func (p *ansiblePrinter) printf(format string, args ...any) {
	if _, err := fmt.Fprintf(p.out, format, args...); err != nil && p.err == nil {
		p.err = err
	}
}

func (p *ansiblePrinter) event(e ansible.Event) {
	switch {
	case e.Play != nil:
		p.printf("\nPLAY %s\n", e.Play.Name)
	case e.Task != nil:
		p.task, p.shown = *e.Task, false
	case e.Output != nil:
		p.printf("%s\n", indent(e.Output.Text, "  "))
	case e.Result != nil:
		if !p.shown {
			kind := "TASK"
			if p.task.Handler {
				kind = "HANDLER"
			}
			p.printf("\n%s %s\n", kind, p.task.Name)
			p.shown = true
		}
		p.result(*e.Result)
	}
}

func (p *ansiblePrinter) result(r ansible.Result) {
	status := r.Status
	if status == ansible.StatusFailed || status == ansible.StatusUnreachable {
		status = strings.ToUpper(status)
	}
	line := fmt.Sprintf("  %-11s %s", status, r.Server)
	if r.Items > 0 {
		line += fmt.Sprintf(" (%d items)", r.Items)
	}
	p.printf("%s\n", line)
	if r.Diff != "" {
		p.printf("%s\n", indent(r.Diff, "      "))
	}
	if r.Status != ansible.StatusFailed && r.Status != ansible.StatusUnreachable && r.Action != "debug" {
		return
	}
	for _, text := range []string{r.Message, r.Stdout, r.Stderr} {
		if strings.TrimSpace(text) != "" {
			p.printf("%s\n", indent(text, "      "))
		}
	}
}

func indent(text, by string) string {
	return by + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n"+by)
}

func printAnsibleHead(out io.Writer, run ansible.Run) {
	mode := ""
	if run.Check {
		mode = " (check mode)"
	}
	fmt.Fprintf(out, "run %s of %s%s\n", run.ID, displayExact(run.Playbook), mode)
	fmt.Fprintf(out, "requested by %s at %s, %s\n", displayExact(run.RequestedBy), run.CreatedAt.Local().Format(time.RFC3339), run.State)
	if run.ApprovedBy != "" {
		fmt.Fprintf(out, "approved by %s\n", displayExact(run.ApprovedBy))
	}
	if len(run.Options) > 0 {
		fmt.Fprintf(out, "options: %s\n", displayArgs(run.Options))
	}
	if run.Digest != "" {
		fmt.Fprintf(out, "sha256 of the folder: %s\n", run.Digest)
	}
}

func printAnsibleEnd(out io.Writer, run ansible.Run) {
	if len(run.Recap) > 0 {
		fmt.Fprintln(out, "\nRECAP")
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, r := range run.Recap {
			fmt.Fprintf(w, "  %s\tok=%d\tchanged=%d\tunreachable=%d\tfailed=%d\tskipped=%d\trescued=%d\tignored=%d\n",
				displayExact(r.Server), r.OK, r.Changed, r.Unreachable, r.Failed, r.Skipped, r.Rescued, r.Ignored)
		}
		_ = w.Flush()
	}
	if ansible.Finished(run.State) {
		fmt.Fprintf(out, "\n%s in %s; run %s\n", run.State, (time.Duration(run.DurationMS) * time.Millisecond).Round(100*time.Millisecond), run.ID)
	} else {
		fmt.Fprintf(out, "\n%s; run %s\n", run.State, run.ID)
	}
	if run.Error != "" {
		fmt.Fprintln(out, indent(run.Error, "  "))
	}
}
