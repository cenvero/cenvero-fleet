// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/spf13/cobra"
)

func newSyncCommand(configDir *string) *cobra.Command {
	var interval time.Duration
	var noDelete, allowMassDelete, dryRun bool
	var parallel int
	var from string
	cmd := &cobra.Command{
		Use:               "sync <server> <local-dir> <remote-dir>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Live mirror a directory between local and a server (writer → replica)",
		Long: "Keep a local directory and a server directory mirrored, live, until you stop\n" +
			"it with Ctrl-C.\n\n" +
			"One side is the writer (the source of truth) and the other is a read-only\n" +
			"replica. Choose the writer with --from:\n" +
			"  --from local   (default) the local directory is the writer; it is pushed to\n" +
			"                 the server, which becomes the replica.\n" +
			"  --from remote  the server directory is the writer; it is pulled down and the\n" +
			"                 local directory becomes the replica.\n\n" +
			"The writer is copied to the replica once, then re-scanned on an interval:\n" +
			"files that are new or differ overwrite the replica, and — by default — replica\n" +
			"files that do not exist on the writer are deleted, so the replica becomes an\n" +
			"exact mirror. Pass --no-delete to never delete anything on the replica: its\n" +
			"extra files are kept (the ones that differ are still overwritten), and a path\n" +
			"that is a file on one side and a directory on the other is reported and skipped.\n\n" +
			"Safety rails: a pass deletes nothing when the writer is empty, or when it\n" +
			"would delete more than 100 entries, or more than half of the replica (once 10\n" +
			"or more entries are involved). Those deletions are held back and reported;\n" +
			"pass --allow-mass-delete to allow them. --dry-run makes one pass that lists\n" +
			"what would be copied and deleted, changes nothing, and exits.\n\n" +
			"Sync skips .git metadata on both sides and does not follow symlinks (they\n" +
			"are reported and left alone).\n\n" +
			"Examples:\n" +
			"  fleet sync web-01 ./site /var/www/site\n" +
			"  fleet sync web-01 ./site /var/www/site --dry-run\n" +
			"  fleet sync web-01 ./site /var/www/site --no-delete\n" +
			"  fleet sync web-01 ./backup /srv/data --from remote",
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			direction, err := parseSyncDirection(from)
			if err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			server, localDir, remoteDir := args[0], args[1], args[2]
			limits, err := limitsOf(cmd, *configDir, app)
			if err != nil {
				return err
			}
			// Asked again before every change: a mirror goes on for long.
			mayGoOn := func() error {
				return limits.checkPath(localDir, localUse{tree: true, write: direction == core.SyncFromRemote})
			}
			if err := mayGoOn(); err != nil {
				return err
			}
			if remoteDir, err = remotePathArg(app, server, remoteDir); err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			// The pass in progress stops at the next file boundary; restore
			// the default handler so a second Ctrl-C ends the process at once.
			go func() {
				<-ctx.Done()
				stop()
			}()

			// A mirror nobody watches any more (`fleet sync ... | head`) stops.
			out := &closedStdoutWriter{Writer: cmd.OutOrStdout(), stop: stop}

			fmt.Fprintf(out, "Live sync  %s\n", core.SyncSummary(server, localDir, remoteDir, direction))
			mode := "mirror (replica extras are deleted)"
			if noDelete {
				mode = "no-delete (nothing on the replica is deleted)"
			}
			if allowMassDelete && !noDelete {
				mode += " · mass deletes allowed"
			}
			if dryRun {
				fmt.Fprintf(out, "%s · dry run: one pass, nothing is changed\n\n", mode)
			} else {
				fmt.Fprintf(out, "%s · scan every %s · press Ctrl-C to stop\n\n", mode, interval)
			}

			printer := newSyncPrinter(out, direction)
			err = app.SyncDir(ctx, server, localDir, remoteDir, core.SyncOptions{
				Interval:        interval,
				NoDelete:        noDelete,
				AllowMassDelete: allowMassDelete,
				DryRun:          dryRun,
				Parallel:        parallel,
				From:            direction,
				BeforeChange:    mayGoOn,
				Local:           limits.access(),
			}, printer.event)
			if out.err != nil {
				return out.err
			}
			if dryRun && err == nil {
				fmt.Fprintf(out, "\ndry run — %d to copy, %d to delete; nothing was changed\n", printer.copied, printer.deleted)
				return nil
			}
			if errors.Is(err, context.Canceled) {
				fmt.Fprintf(out, "\nsync stopped — %d copied, %d deleted\n", printer.copied, printer.deleted)
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&from, "from", "local", "which side is the writer: local (push) or remote (pull)")
	cmd.Flags().DurationVar(&interval, "interval", core.DefaultSyncInterval, "how often to re-scan the writer for changes")
	cmd.Flags().BoolVar(&noDelete, "no-delete", false, "never delete on the replica: keep its extra files and skip file/directory conflicts (default mirrors exactly)")
	cmd.Flags().BoolVar(&allowMassDelete, "allow-mass-delete", false, "allow a pass to delete everything, or more than 100 entries or half of the replica")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "make one pass that lists what would be copied and deleted, change nothing, and exit")
	cmd.Flags().IntVar(&parallel, "parallel", 0, "parallel streams per file (0 = server/global default)")
	return cmd
}

// syncPrinter renders sync events for the terminal. Paths and messages come
// from the server or from file names, so every one is neutralised first.
type syncPrinter struct {
	out             io.Writer
	arrow           string
	copied, deleted int
}

func newSyncPrinter(out io.Writer, direction core.SyncDirection) *syncPrinter {
	arrow := "↑"
	if direction == core.SyncFromRemote {
		arrow = "↓"
	}
	return &syncPrinter{out: out, arrow: arrow}
}

func (p *syncPrinter) event(e core.SyncEvent) {
	path := safetext.Terminal(e.Path, false)
	message := safetext.Terminal(e.Message, false)
	suffix := ""
	if e.DryRun {
		suffix = "  (dry run)"
	}
	switch e.Kind {
	case core.SyncReady:
		fmt.Fprintln(p.out, "✓ initial mirror complete — watching for changes…")
	case core.SyncCopy:
		p.copied++
		fmt.Fprintf(p.out, "%s %s%s\n", p.arrow, path, suffix)
	case core.SyncDelete:
		p.deleted++
		fmt.Fprintf(p.out, "✗ %s%s\n", path, suffix)
	case core.SyncSkip:
		fmt.Fprintf(p.out, "- %s: %s\n", path, message)
	case core.SyncHeld:
		fmt.Fprintf(p.out, "! %s\n", message)
	case core.SyncNotice:
		fmt.Fprintf(p.out, "· %s\n", message)
	case core.SyncError:
		errText := ""
		if e.Err != nil {
			errText = safetext.Terminal(e.Err.Error(), false)
		}
		if e.Path != "" {
			fmt.Fprintf(p.out, "! %s: %s\n", path, errText)
		} else {
			fmt.Fprintf(p.out, "! %s\n", errText)
		}
	}
}

func parseSyncDirection(v string) (core.SyncDirection, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "local", "push", "up":
		return core.SyncFromLocal, nil
	case "remote", "pull", "down", "server":
		return core.SyncFromRemote, nil
	default:
		return "", fmt.Errorf("invalid --from %q: use 'local' or 'remote'", v)
	}
}
