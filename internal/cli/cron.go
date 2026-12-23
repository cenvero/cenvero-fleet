// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/spf13/cobra"
)

// newCronCommand builds `fleet cron` for managing scheduled jobs in a server's
// user crontab. Each managed job lives inside a marker-wrapped block so fleet
// can add/list/remove a single job without disturbing other crontab entries.
//
//	fleet cron add <server> --name <n> --schedule '<5-field cron>' --cmd '<command>'
//	fleet cron list <server>
//	fleet cron rm <server> --name <n>
func newCronCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cron",
		Short: "Manage scheduled jobs (cron) on a server",
		Long: "Manage scheduled jobs in a server's user crontab. Fleet wraps each job in\n" +
			"marker comments (# >>> fleet:<name> >>> ... # <<< fleet:<name> <<<) so it can\n" +
			"add, list, and remove a single job without touching hand-written crontab lines.\n\n" +
			"Examples:\n" +
			"  fleet cron add web-01 --name backup --schedule '0 3 * * *' --cmd '/opt/backup.sh'\n" +
			"  fleet cron list web-01\n" +
			"  fleet cron rm web-01 --name backup",
	}
	cmd.AddCommand(newCronAddCommand(configDir))
	cmd.AddCommand(newCronListCommand(configDir))
	cmd.AddCommand(newCronRemoveCommand(configDir))
	return cmd
}

func newCronAddCommand(configDir *string) *cobra.Command {
	var name, schedule, command string
	cmd := &cobra.Command{
		Use:   "add <server>",
		Short: "Add or replace a managed scheduled job on a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name = strings.TrimSpace(name)
			schedule = strings.TrimSpace(schedule)
			command = strings.TrimSpace(command)
			if err := core.ValidateCronName(name); err != nil {
				return err
			}
			if err := core.ValidateCronSchedule(schedule); err != nil {
				return err
			}
			if err := core.ValidateCronCommand(command); err != nil {
				return err
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			// Record the server under its own name, not however it was typed.
			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			current, err := readCrontab(app, server.Name)
			if err != nil {
				return err
			}
			updated, err := core.UpsertManagedCron(current, core.CronJob{
				Name:     name,
				Schedule: schedule,
				Command:  command,
			})
			if err != nil {
				return fmt.Errorf("%s: %w", server.Name, err)
			}
			// Audit before writing: the job runs on every schedule tick from
			// then on, and what was installed must be on record either way.
			_ = app.Audit("cron.add.start", server.Name, fmt.Sprintf("name=%s schedule=%q command=%q", name, schedule, redactForAudit(app.ConfigDir, command)))
			err = writeCrontab(app, *configDir, server.Name, current, updated)
			_ = app.Audit("cron.add", server.Name, cronAuditDetails(app.ConfigDir, name, err))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "scheduled job %q on %s: %s %s\n", name, server.Name, schedule, command)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "unique job name (letters, digits, '.', '_', '-')")
	cmd.Flags().StringVar(&schedule, "schedule", "", "5-field cron schedule, e.g. '0 3 * * *'")
	cmd.Flags().StringVar(&command, "cmd", "", "command to run")
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("schedule")
	_ = cmd.MarkFlagRequired("cmd")
	return cmd
}

func newCronListCommand(configDir *string) *cobra.Command {
	var group string
	cmd := &cobra.Command{
		Use:   "list <server>",
		Short: "List managed scheduled jobs on a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// --group is accepted for forward compatibility; for now an unknown
			// value is treated as the single named server (args[0]).
			_ = group

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			current, err := readCrontab(app, args[0])
			if err != nil {
				return err
			}
			jobs := core.ParseManagedCron(current)
			if len(jobs) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "no managed scheduled jobs on %s\n", args[0])
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(w, "NAME\tSCHEDULE\tCOMMAND"); err != nil {
				return err
			}
			for _, j := range jobs {
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", displayExact(j.Name), displayExact(j.Schedule), displayExact(j.Command)); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&group, "group", "", "server group (accepted; treated as the named server for now)")
	return cmd
}

func newCronRemoveCommand(configDir *string) *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "rm <server>",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove a managed scheduled job from a server",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name = strings.TrimSpace(name)
			if err := core.ValidateCronName(name); err != nil {
				return err
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			current, err := readCrontab(app, server.Name)
			if err != nil {
				return err
			}
			var removed *core.CronJob
			for _, j := range core.ParseManagedCron(current) {
				if j.Name == name {
					removed = &j
					break
				}
			}
			if removed == nil {
				return fmt.Errorf("no managed job named %q on %s", name, server.Name)
			}
			updated, err := core.RemoveManagedCron(current, name)
			if err != nil {
				return fmt.Errorf("%s: %w", server.Name, err)
			}
			_ = app.Audit("cron.rm.start", server.Name, fmt.Sprintf("name=%s schedule=%q command=%q", name, removed.Schedule, redactForAudit(app.ConfigDir, removed.Command)))
			err = writeCrontab(app, *configDir, server.Name, current, updated)
			_ = app.Audit("cron.rm", server.Name, cronAuditDetails(app.ConfigDir, name, err))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed scheduled job %q from %s\n", name, server.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "name of the job to remove")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// readCrontabCommand exits 127 when there is no crontab binary at all. Its
// messages are asked for in English, for noCrontab.
const readCrontabCommand = "command -v crontab >/dev/null 2>&1 || exit 127; LC_ALL=C crontab -l"

// readCrontab returns the server's current user crontab, "" when the user has
// none. Any other failure of `crontab -l` is an error: taken for an empty
// crontab, it made `cron add` replace every existing entry (FND-0595). A
// server without the crontab command is an error too: there is nothing fleet
// could manage.
func readCrontab(app *core.App, server string) (string, error) {
	result, err := app.ExecCommand(server, readCrontabCommand)
	if err != nil {
		return "", err
	}
	switch {
	case result.ExitCode == 0:
		return result.Stdout, nil
	case result.ExitCode == 127:
		return "", fmt.Errorf("crontab is not installed on %s (install cron, e.g. the cron or cronie package)", server)
	case noCrontab(result.Stderr):
		return "", nil
	default:
		msg := strings.TrimSpace(result.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(result.Stdout)
		}
		return "", fmt.Errorf("read crontab on %s failed (exit %d): %s", server, result.ExitCode, safetext.Terminal(msg, false))
	}
}

// noCrontab reports whether a failed `crontab -l` says the user simply has no
// crontab: "no crontab for root" (cronie, Debian's cron, BSD) or BusyBox's
// "can't open 'root': No such file or directory".
func noCrontab(stderr string) bool {
	msg := strings.ToLower(stderr)
	return strings.Contains(msg, "no crontab") ||
		strings.Contains(msg, "can't open") && strings.Contains(msg, "no such file")
}

// cronAuditDetails records how a crontab write for job name ended.
func cronAuditDetails(configDir, name string, err error) string {
	if err != nil {
		return fmt.Sprintf("name=%s failed error=%q", name, redactForAudit(configDir, err.Error()))
	}
	return fmt.Sprintf("name=%s ok", name)
}

// writeCrontab replaces the server's user crontab, read as current, with
// content, unless it changed since. An empty content clears the crontab
// (`crontab -r`); otherwise it is piped via a quoted heredoc so nothing in the
// schedule or command is shell-expanded.
//
// SECURITY: this is the single crontab MUTATION chokepoint for both `cron add`
// and `cron rm`. `cron add` already runs the job command through the cmd-policy
// gate (enforceCommandPolicyForLeaf), but `cron rm` of the last job clears the
// whole crontab (`crontab -r`) with no gate, and the write is a state change
// too. The crontab action itself (`crontab -` or `crontab -r`) goes through the
// SAME cmd-policy deny/confirm gate so a deny pattern (e.g. `crontab -r`,
// `crontab`) can refuse it; cron has no --confirm flag, so a confirm-required
// pattern blocks it (fail-safe). The crontab's content is not matched: it holds
// every other entry on the server, and one of them matching a pattern used to
// block every `cron add` and `cron rm` there.
func writeCrontab(app *core.App, configDir, server, current, content string) error {
	// The agent's reply is text: a byte that is not UTF-8 arrived as U+FFFD,
	// and writing it back would change a line fleet does not own.
	if strings.ContainsRune(current, utf8.RuneError) {
		return fmt.Errorf("the crontab on %s has characters that are not UTF-8; edit it there with `crontab -e`", server)
	}
	action := "crontab -"
	if strings.TrimSpace(content) == "" {
		action = "crontab -r"
	}
	if err := enforceCmdPolicy(configDir, action, false); err != nil {
		return err
	}
	result, err := app.ExecCommand(server, core.CronReplaceCommand(current, content))
	if err != nil {
		return err
	}
	if result.ExitCode == core.CronChangedExit {
		return fmt.Errorf("the crontab on %s changed while fleet was editing it; nothing was written, run the command again", server)
	}
	if result.ExitCode != 0 {
		msg := strings.TrimSpace(result.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(result.Stdout)
		}
		return fmt.Errorf("crontab update on %s failed (exit %d): %s", server, result.ExitCode, msg)
	}
	return nil
}
