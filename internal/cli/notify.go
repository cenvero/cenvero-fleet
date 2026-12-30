// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/spf13/cobra"
)

// shownNotifyURL is a target's URL as commands print it: the scheme and host.
// The rest of a webhook URL is the credential for posting to it.
func shownNotifyURL(raw string) string {
	return safetext.Terminal(core.RedactNotifyURL(raw), false)
}

// hideNotifyURL shortens raw, a URL given on the command line, where err
// quotes it.
func hideNotifyURL(err error, raw string) error {
	msg := err.Error()
	for _, s := range []string{raw, strings.TrimSpace(raw)} {
		msg = strings.ReplaceAll(msg, strconv.Quote(s), strconv.Quote(shownNotifyURL(s)))
	}
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// newNotifyCommand builds `fleet notify` for managing notification targets
// (Slack incoming webhooks and generic webhooks) persisted in notify.json.
//
//	fleet notify add <slack|webhook> <url> --on offline,job-failed,destructive
//	fleet notify list
//	fleet notify rm <index|url>
//	fleet notify test [--event offline]
func newNotifyCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notify",
		Short: "Manage notification targets (Slack / webhooks) for fleet events",
		Long: "Configure where Cenvero Fleet sends event notifications. Targets are stored\n" +
			"locally in the controller config dir (notify.json); they don't touch the\n" +
			"managed servers.\n\n" +
			"A webhook URL lets anyone who has it post to the channel, so commands show\n" +
			"only its scheme and host. 'fleet notify list --show-urls' prints it in full.\n\n" +
			"A target has a kind (slack or webhook), a URL, and the events it subscribes to.\n" +
			"Known events: " + strings.Join(core.NotifyEvents, ", ") + ".\n\n" +
			"Examples:\n" +
			"  fleet notify add slack https://hooks.slack.com/services/XXX --on offline,job-failed\n" +
			"  fleet notify add webhook https://example.com/hook --on destructive,drift\n" +
			"  fleet notify add webhook https://example.com/hook --on alert --signing-secret-file ./hook-secret\n" +
			"  fleet notify list\n" +
			"  fleet notify rm 0\n" +
			"  fleet notify test --event offline",
	}
	cmd.AddCommand(newNotifyAddCommand(configDir))
	cmd.AddCommand(newNotifyListCommand(configDir))
	cmd.AddCommand(newNotifyRemoveCommand(configDir))
	cmd.AddCommand(newNotifyTestCommand(configDir))
	return cmd
}

func newNotifyAddCommand(configDir *string) *cobra.Command {
	var on string
	var allowInternal bool
	var secretFile string
	cmd := &cobra.Command{
		Use:   "add <slack|webhook> <url>",
		Short: "Add a notification target",
		Long: "Add a Slack incoming-webhook or generic-webhook target subscribed to one or\n" +
			"more events (comma-separated via --on). Adding a target whose kind+url already\n" +
			"exists replaces its settings (a signing secret is kept unless a new one is given).\n\n" +
			"With --signing-secret-file, every delivery to a webhook target is signed:\n" +
			"the " + core.NotifySignatureHeader + " header is \"sha256=\" and the hex HMAC-SHA256, keyed with the\n" +
			"secret, of the " + core.NotifyTimestampHeader + " header (Unix seconds), a \".\" and the request body.\n" +
			"A receiver should also refuse a timestamp more than a few minutes old. The secret\n" +
			"is kept in notify.json, readable only by you, and is never printed.\n\n" +
			"Known events: " + strings.Join(core.NotifyEvents, ", ") + ".",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			events := splitEvents(on)
			if len(events) == 0 {
				return fmt.Errorf("--on is required: a comma-separated list of events (%s)", strings.Join(core.NotifyEvents, ", "))
			}
			secret, err := readNotifySecret(cmd, *configDir, secretFile)
			if err != nil {
				return err
			}
			store := core.NewNotifyStore(*configDir)
			target := core.NotifyTarget{
				Kind:          core.NotifyKind(args[0]),
				URL:           args[1],
				Events:        events,
				AllowInternal: allowInternal,
				Secret:        secret,
			}
			if err := store.Add(target); err != nil {
				return hideNotifyURL(err, args[1])
			}
			kind := strings.ToLower(strings.TrimSpace(args[0]))
			auditLocal(*configDir, "notify.add", kind, fmt.Sprintf("url=%q events=%q allow_internal=%t signed=%t",
				shownNotifyURL(args[1]), strings.Join(events, ","), allowInternal, secret != ""))
			fmt.Fprintf(cmd.OutOrStdout(), "added %s target %s (events: %s)\n",
				kind, shownNotifyURL(args[1]), strings.Join(events, ", "))
			return nil
		},
	}
	cmd.Flags().StringVar(&on, "on", "", "comma-separated events to subscribe to ("+strings.Join(core.NotifyEvents, ", ")+")")
	cmd.Flags().BoolVar(&allowInternal, "allow-internal", false, "allow delivery to loopback/private/link-local addresses (e.g. a webhook on the controller's LAN); cloud metadata endpoints stay blocked")
	cmd.Flags().StringVar(&secretFile, "signing-secret-file", "", "sign deliveries to this webhook with the secret in this file ('-' = standard input; at least 16 characters)")
	return cmd
}

// readNotifySecret reads the --signing-secret-file value ("" when the flag is
// not given). It takes a file or standard input, never the value itself, which
// other local users could see on the command line.
func readNotifySecret(cmd *cobra.Command, configDir, path string) (string, error) {
	if !cmd.Flags().Changed("signing-secret-file") {
		return "", nil
	}
	var limits *localLimits
	if path != "-" {
		app, err := openApp(configDir)
		if err != nil {
			return "", err
		}
		defer app.Close()
		if limits, err = limitsOf(cmd, configDir, app); err != nil {
			return "", err
		}
		if err := limits.checkPath(path, localUse{}); err != nil {
			return "", err
		}
	}
	secrets, err := readSecretFiles([]string{"SIGNING_SECRET=" + path}, cmd.InOrStdin(), limits)
	if err != nil {
		return "", fmt.Errorf("--signing-secret-file: %w", err)
	}
	return secrets[0].value, nil
}

func newNotifyListCommand(configDir *string) *cobra.Command {
	var showURLs bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List configured notification targets",
		Long: "List the notification targets. The number in the first column is what\n" +
			"'fleet notify rm' takes. URLs are shortened to scheme and host, because the rest\n" +
			"is a credential; --show-urls prints them in full.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store := core.NewNotifyStore(*configDir)
			targets, err := store.List()
			if err != nil {
				return err
			}
			if len(targets) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no notification targets configured")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(w, "#\tKIND\tURL\tEVENTS\tINTERNAL\tSIGNED"); err != nil {
				return err
			}
			for i, t := range targets {
				internal := "blocked"
				if t.AllowInternal {
					internal = "allowed"
				}
				signed := "no"
				if t.Secret != "" {
					signed = "yes"
				}
				shown := shownNotifyURL(t.URL)
				if showURLs {
					shown = safetext.Terminal(t.URL, false)
				}
				if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", i, t.Kind, shown, strings.Join(t.Events, ","), internal, signed); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&showURLs, "show-urls", false, "print the full webhook URLs, which let anyone who has them post to the target")
	return cmd
}

func newNotifyRemoveCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:     "rm <index|url>",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove a notification target by index or exact url",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := core.NewNotifyStore(*configDir)
			removed, err := store.Remove(args[0])
			if err != nil {
				if strings.Contains(args[0], "/") {
					return hideNotifyURL(err, args[0])
				}
				return err
			}
			shown := shownNotifyURL(removed.URL)
			auditLocal(*configDir, "notify.remove", string(removed.Kind), fmt.Sprintf("url=%q events=%q", shown, strings.Join(removed.Events, ",")))
			fmt.Fprintf(cmd.OutOrStdout(), "removed %s target %s (events: %s)\n", removed.Kind, shown, strings.Join(removed.Events, ", "))
			return nil
		},
	}
}

func newNotifyTestCommand(configDir *string) *cobra.Command {
	var event string
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Send a test notification to matching targets",
		Long: "Send a test message to every target subscribed to --event (default 'offline').\n" +
			"Use this to confirm a webhook or Slack URL is reachable and accepted.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			event = strings.ToLower(strings.TrimSpace(event))
			if !core.ValidNotifyEvent(event) {
				return fmt.Errorf("invalid --event %q (want one of %s)", event, strings.Join(core.NotifyEvents, ", "))
			}
			store := core.NewNotifyStore(*configDir)
			targets, err := store.List()
			if err != nil {
				return err
			}
			message := fmt.Sprintf("Cenvero Fleet test notification (event=%s)", event)
			sent, failed := 0, 0
			for _, t := range targets {
				if !t.Subscribed(event) {
					continue
				}
				if sendErr := store.Send(t, event, message); sendErr != nil {
					failed++
					fmt.Fprintf(cmd.ErrOrStderr(), "  FAIL %s %s: %s\n", t.Kind, shownNotifyURL(t.URL), safetext.Terminal(sendErr.Error(), false))
					continue
				}
				sent++
				fmt.Fprintf(cmd.OutOrStdout(), "  OK   %s %s\n", t.Kind, shownNotifyURL(t.URL))
			}
			if sent == 0 && failed == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "no targets subscribed to %q\n", event)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "test complete: %d sent, %d failed\n", sent, failed)
			if failed > 0 {
				return fmt.Errorf("%d of %d test notifications failed", failed, sent+failed)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&event, "event", core.NotifyEventOffline, "event to test ("+strings.Join(core.NotifyEvents, ", ")+")")
	return cmd
}

// splitEvents splits a comma-separated event list, trimming and dropping blanks.
func splitEvents(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
