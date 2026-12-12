// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/spf13/cobra"
)

// errAuditNotIntact is returned by `fleet audit verify` (exit status 1) when
// the audit log fails its checks; the problems are printed first.
var errAuditNotIntact = errors.New("the audit log failed its checks")

// newAuditCommand builds `fleet audit verify` and `fleet audit reseal`.
// root.go registers it with root.AddCommand(newAuditCommand(&configDir)).
func newAuditCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Check the controller audit log",
		Long: "The controller audit log (logs/_audit.log) is hash-chained: every entry\n" +
			"carries the hash of the one before it, and a head record next to the log\n" +
			"(logs/_audit.log.head) remembers how many entries it held and the hash of\n" +
			"the last one. `fleet audit verify` checks both, so an edited, reordered,\n" +
			"deleted or truncated entry, stripped hashes or a recomputed chain show up.\n\n" +
			"The log is corruption-evident, not tamper-proof: the chain uses no key, so\n" +
			"someone with write access to the config directory who rewrites the log\n" +
			"AND its head record consistently is not detected.",
	}
	cmd.AddCommand(newAuditVerifyCommand(configDir), newAuditResealCommand(configDir))
	return cmd
}

func newAuditVerifyCommand(configDir *string) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check the audit log's hash chain and head record",
		Long: "Check every entry of the audit log against the hash chain and the log\n" +
			"against its head record. Exits 1 and lists the problems when the log was\n" +
			"edited, reordered, cut short or re-hashed since fleet wrote it.",
		Example: "  fleet audit verify\n  fleet audit verify --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			res, err := app.AuditLog.VerifyReport()
			if err != nil {
				return err
			}
			if asJSON {
				if err := writeJSON(cmd, res); err != nil {
					return err
				}
			} else {
				writeAuditVerifyResult(cmd.OutOrStdout(), app.AuditLog.HeadPath(), res)
			}
			if !res.Intact {
				return errAuditNotIntact
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func newAuditResealCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "reseal",
		Short: "Re-anchor the audit log's head record to the log as it is now",
		Long: "After `fleet audit verify` reported a problem and you have reviewed the\n" +
			"log (or changed it on purpose, for example by restoring an older copy),\n" +
			"reseal records the log as it is now as the reference for later checks and\n" +
			"clears the recorded mismatch. The reseal itself is written to the audit\n" +
			"log with the head record it replaced.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			before, err := app.AuditLog.VerifyReport()
			if err != nil {
				return err
			}
			previous, current, err := app.AuditLog.Reseal()
			if err != nil {
				return err
			}
			details := fmt.Sprintf("entries=%d previous_head=%s", current.Entries, describeAuditHead(previous))
			if !before.Intact {
				details += fmt.Sprintf(" problems=%q", before.Problems)
			}
			if err := app.Audit("audit.reseal", "audit-log", details); err != nil {
				return fmt.Errorf("resealed, but could not record the reseal: %w", err)
			}
			out := cmd.OutOrStdout()
			if before.Intact {
				fmt.Fprintf(out, "The audit log already verified; the head record now covers its %d entries.\n", current.Entries)
			} else {
				fmt.Fprintf(out, "Resealed the audit log at %d entries; these problems are no longer reported:\n", current.Entries)
				for _, p := range before.Problems {
					fmt.Fprintf(out, "  - %s\n", p)
				}
			}
			return nil
		},
	}
}

func describeAuditHead(h *logs.AuditHead) string {
	if h == nil {
		return "none"
	}
	desc := fmt.Sprintf("%d entries/%s", h.Entries, h.Hash)
	if h.Mismatch != nil {
		desc += "/mismatch-recorded"
	}
	return desc
}

func writeAuditVerifyResult(w io.Writer, headPath string, res logs.AuditVerifyResult) {
	fmt.Fprintf(w, "Entries      : %d", res.Entries)
	if res.Legacy > 0 {
		fmt.Fprintf(w, " (%d from before the hash chain, not checked)", res.Legacy)
	}
	fmt.Fprintln(w)
	if res.Head != nil {
		fmt.Fprintf(w, "Head record  : %d entries, last written %s (%s)\n", res.Head.Entries, res.Head.UpdatedAt.Local().Format(time.RFC3339), headPath)
	} else {
		fmt.Fprintf(w, "Head record  : none (%s)\n", headPath)
	}
	if res.Intact {
		fmt.Fprintln(w, "Result       : intact")
		return
	}
	fmt.Fprintln(w, "Result       : NOT INTACT")
	for _, p := range res.Problems {
		fmt.Fprintf(w, "  - %s\n", p)
	}
}
