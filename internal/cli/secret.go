// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

// newSecretCommand builds `fleet secret` for managing named secrets (FL-004,
// controller-side v1).
//
// Secrets are stored locally in the controller config dir (secrets.json, 0600)
// and never touch the managed servers from this command. Values are write-only
// from the operator's point of view: `set`/`generate`/`rotate` store a value,
// but no command ever prints or returns it. `exec --secret VAR=@name` is the
// only consumer, and it injects values as environment while adding them to the
// output redaction set so they never appear in stdout/stderr/audit/echo.
func newSecretCommand(configDir *string) *cobra.Command {
	secretCmd := &cobra.Command{
		Use:   "secret",
		Short: "Manage named secrets (local, never printed)",
		Long: "Store named secrets in the controller config dir (secrets.json, 0600). Values\n" +
			"are write-only: 'set', 'generate', and 'rotate' store a value but no command\n" +
			"ever prints or returns it; 'list' shows names and creation times only.\n\n" +
			"Use a secret in a command with:\n" +
			"  fleet exec <server> --secret VAR=@name -- <cmd>\n\n" +
			"The value is injected as the VAR environment variable for that command. Exact\n" +
			"copies of it are masked in the output, the audit log and the echoed command;\n" +
			"a command that encodes or splits the value still shows it.",
	}

	secretCmd.AddCommand(newSecretSetCommand(configDir))
	secretCmd.AddCommand(newSecretListCommand(configDir))
	secretCmd.AddCommand(newSecretRotateCommand(configDir))
	secretCmd.AddCommand(newSecretRemoveCommand(configDir))
	return secretCmd
}

func newSecretSetCommand(configDir *string) *cobra.Command {
	var (
		value     string
		valueFile string
		generate  int
	)
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Store a secret typed at a prompt, from a file or stdin, or generated (never echoed)",
		Long: "Store a secret value under <name>. The value comes from exactly one source:\n" +
			"  (nothing)          on a terminal, ask for the value without showing it;\n" +
			"                     otherwise read it from standard input\n" +
			"  --value-file PATH  read the value from a file ('-' is standard input)\n" +
			"  --generate N       generate a random N-char alphanumeric value and store it\n" +
			"  --value V          take the value from the command line, where other users on\n" +
			"                     this machine and your shell history can see it; avoid it\n\n" +
			"One line ending at the end of a file or standard input is removed; everything\n" +
			"else is stored as given. The value is never printed. On --generate, only a\n" +
			"confirmation with the length is printed.",
		Example: "  fleet secret set db-pass                       # asks for the value\n" +
			"  fleet secret set db-pass --value-file ./pw.txt\n" +
			"  pass show db | fleet secret set db-pass --value-file -",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			// Before asking for a value that could not be stored.
			if err := core.ValidateSecretName(name); err != nil {
				return err
			}
			store := core.NewSecretStore(*configDir)

			valueSet, fileSet := cmd.Flags().Changed("value"), cmd.Flags().Changed("value-file")
			sources := 0
			for _, set := range []bool{valueSet, fileSet, generate > 0} {
				if set {
					sources++
				}
			}
			if sources > 1 {
				return fmt.Errorf("pass only one of --value, --value-file or --generate")
			}

			if generate > 0 {
				if err := store.Generate(name, generate); err != nil {
					return err
				}
				auditLocal(*configDir, "secret.set", name, fmt.Sprintf("generated length=%d", generate))
				// Print only the length — never the generated value.
				fmt.Fprintf(cmd.OutOrStdout(), "stored secret %s (%d chars)\n", name, generate)
				return nil
			}

			if valueSet {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: a value given with --value can be seen by other users on this machine while the command runs, and stays in your shell history; leave it out to be asked for the value, or use --value-file")
			} else {
				var err error
				if value, err = readSecretValue(cmd, valueFile); err != nil {
					return err
				}
			}

			if err := store.Set(name, value); err != nil {
				return err
			}
			// Name only: the value never reaches the audit log.
			auditLocal(*configDir, "secret.set", name, "")
			// Confirm without echoing the value.
			fmt.Fprintf(cmd.OutOrStdout(), "stored secret %s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&value, "value", "", "secret value (visible to other local users and in shell history; prefer the prompt or --value-file)")
	cmd.Flags().StringVar(&valueFile, "value-file", "", "read the secret value from this file ('-' for standard input)")
	cmd.Flags().IntVar(&generate, "generate", 0, "generate and store a random N-character alphanumeric value")
	return cmd
}

// readSecretValue reads a secret's value from path, or with "" or "-" from
// standard input. On a terminal it asks, twice, with echo off: the value is
// never shown again, so a typing mistake would go unnoticed.
func readSecretValue(cmd *cobra.Command, path string) (string, error) {
	r := cmd.InOrStdin()
	switch {
	case path != "" && path != "-":
		f, err := os.Open(path) // #nosec G304 -- operator-selected file is the flag's contract
		if err != nil {
			return "", fmt.Errorf("--value-file: %w", err)
		}
		defer f.Close()
		r = f
	case stdinIsTerminal():
		ask := func(prompt string) (string, error) {
			fmt.Fprint(cmd.ErrOrStderr(), prompt)
			data, err := readTerminalPassword()
			fmt.Fprintln(cmd.ErrOrStderr())
			if err != nil {
				return "", fmt.Errorf("read the value without echo: %w (use --value-file)", err)
			}
			return string(data), nil
		}
		value, err := ask("Secret value (not shown): ")
		if err != nil {
			return "", err
		}
		if value == "" {
			return "", fmt.Errorf("no value entered; nothing was stored")
		}
		again, err := ask("Same value again: ")
		if err != nil {
			return "", err
		}
		if again != value {
			return "", fmt.Errorf("the two values differ; nothing was stored")
		}
		return value, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxSecretFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read secret value: %w", err)
	}
	if len(data) > maxSecretFileBytes {
		return "", fmt.Errorf("the secret value is larger than %d bytes", maxSecretFileBytes)
	}
	// Only one line ending goes, so `echo secret | fleet secret set x` is clean
	// and every other byte is kept.
	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if value == "" {
		return "", fmt.Errorf("the secret value is empty; nothing was stored")
	}
	return value, nil
}

func newSecretListCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List secret names and creation times (never values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store := core.NewSecretStore(*configDir)
			metas, err := store.List()
			if err != nil {
				return err
			}
			if len(metas) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no secrets stored")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tCREATED")
			for _, m := range metas {
				created := ""
				if !m.Created.IsZero() {
					created = m.Created.UTC().Format(time.RFC3339)
				}
				fmt.Fprintf(w, "%s\t%s\n", m.Name, created)
			}
			return w.Flush()
		},
	}
}

func newSecretRotateCommand(configDir *string) *cobra.Command {
	var length int
	cmd := &cobra.Command{
		Use:   "rotate <name>",
		Short: "Replace a secret with a freshly generated value (never echoed)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			store := core.NewSecretStore(*configDir)
			if err := store.Rotate(name, length); err != nil {
				return err
			}
			auditLocal(*configDir, "secret.rotate", name, fmt.Sprintf("length=%d", length))
			// Print only the length — never the new value.
			fmt.Fprintf(cmd.OutOrStdout(), "rotated secret %s (%d chars)\n", name, length)
			return nil
		},
	}
	cmd.Flags().IntVar(&length, "length", 40, "length of the new random value")
	return cmd
}

func newSecretRemoveCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Aliases: []string{"remove"},
		Short:   "Remove a secret",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			store := core.NewSecretStore(*configDir)
			if err := store.Remove(name); err != nil {
				return err
			}
			auditLocal(*configDir, "secret.remove", name, "")
			fmt.Fprintf(cmd.OutOrStdout(), "removed secret %s\n", name)
			return nil
		},
	}
}
