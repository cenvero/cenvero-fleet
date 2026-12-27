// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/drift"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/spf13/cobra"
)

// newDriftCommand builds `fleet drift` plus its `capture` subcommand.
//
//	fleet drift capture <server> --paths /etc/ssh/sshd_config,/etc/fstab
//	fleet drift <server>
//
// `capture` records the current content (and sha256) of each path as a baseline
// stored under <configDir>/baselines/<server>.json. `fleet drift <server>`
// re-reads those paths and reports unchanged / CHANGED (with a unified line
// diff) / missing. It exits 1 on drift and 2 when the check could not be done.
func newDriftCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:               "drift <server>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Detect config drift of captured paths against a stored baseline",
		Long: "Compare a server's tracked config files against a previously captured baseline.\n\n" +
			"First capture a baseline of the files you care about:\n\n" +
			"  fleet drift capture web-01 --paths /etc/ssh/sshd_config,/etc/fstab\n\n" +
			"Later, check for drift:\n\n" +
			"  fleet drift web-01\n\n" +
			"Each path is reported as unchanged, CHANGED (with what is different about its\n" +
			"owner, group and permissions, or where a link leads, and a unified line diff),\n" +
			"missing, or unknown: Fleet does not look at a file that somebody could have led\n" +
			"its name to, through a link of theirs or in a folder they can change.\n" +
			"The exit status is 0 when nothing drifted, 1 when something changed or went\n" +
			"missing, and 2 when the check could not be done (the server was not reachable,\n" +
			"or a file is unknown), which is not reported as drift.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			err := runDrift(cmd, *configDir, args[0])
			if err != nil && !errors.Is(err, errDrift) {
				return exitDiffTrouble(cmd, err)
			}
			return err
		},
	}
	cmd.AddCommand(newBaselineCaptureCommand(configDir))
	return cmd
}

// newBaselineCaptureCommand builds `fleet drift capture <server> --paths ...`.
func newBaselineCaptureCommand(configDir *string) *cobra.Command {
	var paths []string
	cmd := &cobra.Command{
		Use:   "capture <server> --paths /etc/ssh/sshd_config,/etc/fstab",
		Short: "Capture the current state of paths as a drift baseline",
		Long: "Record the content of files, their owner, group and permissions, and where the\n" +
			"path leads if it is a link. A link counts only when nobody but root and the\n" +
			"agent's user can have made it or put another in its place; name the file itself\n" +
			"otherwise.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cleaned := cleanPaths(paths)
			if len(cleaned) == 0 {
				return fmt.Errorf("--paths is required (comma-separated absolute paths)")
			}
			// With an older agent a script on the server reads the path; require an
			// ABSOLUTE path so a flag-shaped entry ("-n", "--help") or a relative
			// path can never be captured into a baseline.
			for _, p := range cleaned {
				if isDrivePath(p) {
					return fmt.Errorf("invalid --paths entry %q: drift reads files on servers with a POSIX shell, so paths start with a slash. Git Bash rewrites arguments that start with one: write two (--paths //etc/fstab), or set MSYS_NO_PATHCONV=1 for the command", p)
				}
				if !strings.HasPrefix(p, "/") {
					return fmt.Errorf("invalid --paths entry %q: paths must be absolute (start with '/')", p)
				}
			}
			return runBaselineCapture(cmd, *configDir, args[0], cleaned)
		},
	}
	cmd.Flags().StringSliceVar(&paths, "paths", nil, "comma-separated paths to capture (e.g. /etc/ssh/sshd_config,/etc/fstab)")
	return cmd
}

// cleanPaths trims and drops empty entries from a --paths value.
func cleanPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// runBaselineCapture fetches each path's content and stores a baseline.
func runBaselineCapture(cmd *cobra.Command, configDir, server string, paths []string) error {
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()

	out := cmd.OutOrStdout()
	baseline := core.Baseline{
		Server:     server,
		CapturedAt: time.Now().UTC().Format(time.RFC3339),
		Paths:      make(map[string]core.BaselineEntry, len(paths)),
	}
	for _, path := range paths {
		entry, err := drift.Capture(cmd.Context(), app, server, path)
		if err != nil {
			return fmt.Errorf("capture %s: %w", path, err)
		}
		baseline.Paths[path] = entry
		about := fmt.Sprintf("%d bytes", len(entry.Content))
		if entry.Whole() {
			about += fmt.Sprintf(", %s, %s:%s", entry.Mode, entry.Owner, entry.Group)
		}
		if entry.Link != "" {
			about += ", a link to " + entry.Link
		}
		fmt.Fprintf(out, "captured %s (%s)\n", path, safetext.Terminal(about, false))
	}

	if err := core.NewBaselineStore(configDir).Replace(baseline); err != nil {
		return err
	}
	fmt.Fprintf(out, "baseline saved for %s (%d path(s))\n", server, len(paths))
	return nil
}

// runDrift re-reads the captured paths and reports per-path drift.
func runDrift(cmd *cobra.Command, configDir, server string) error {
	store := core.NewBaselineStore(configDir)
	baseline, ok, err := store.Get(server)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no baseline captured for %q — run 'fleet drift capture %s --paths ...' first", server, server)
	}
	if len(baseline.Paths) == 0 {
		return fmt.Errorf("baseline for %q has no captured paths", server)
	}

	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()

	out := cmd.OutOrStdout()
	drifted, contentOnly := false, 0
	var unchecked error
	for _, path := range baseline.SortedPaths() {
		entry := baseline.Paths[path]
		shown := safetext.Terminal(path, false)
		file, err := drift.Look(cmd.Context(), app, server, path, entry)
		if err != nil {
			// Nothing is known about this file, and asking for the others
			// would most likely only wait for the same failure.
			unchecked = fmt.Errorf("could not check %s on %q: %w", path, server, err)
			break
		}
		if file.State != drift.Missing && !entry.Whole() {
			contentOnly++
		}
		if file.State == drift.Unknown {
			unchecked = fmt.Errorf("could not check %s on %q: %s", path, server, file.Why)
			fmt.Fprintf(out, "unknown  %s (%s)\n", shown, safetext.Terminal(file.Why, false))
			continue
		}
		if file.State == drift.Missing {
			// The server answered that it cannot read the file: drift.
			drifted = true
			fmt.Fprintf(out, "missing  %s (%s)\n", shown, safetext.Terminal(file.Why, false))
			continue
		}
		if file.Partial && file.State == drift.Unchanged {
			fmt.Fprintf(out, "unchanged  %s (as far as this baseline can tell: it covers only part of a large or non-UTF-8 file; run 'fleet drift capture' again)\n", shown)
			continue
		}
		if file.State == drift.Unchanged {
			fmt.Fprintf(out, "unchanged  %s\n", shown)
			continue
		}
		drifted = true
		fmt.Fprintf(out, "CHANGED  %s\n", shown)
		for _, change := range file.Changes {
			fmt.Fprintf(out, "  %s\n", safetext.Terminal(change, false))
		}
		if file.SameContent || !file.Followed() {
			if file.Why != "" {
				fmt.Fprintf(out, "  (%s)\n", safetext.Terminal(file.Why, false))
			}
			continue
		}
		diff := drift.Lines(entry.Content, file.Content)
		for _, line := range diff {
			if writerIsTerminal(out) {
				line = safetext.Terminal(line, false)
			}
			fmt.Fprintf(out, "  %s\n", line)
		}
		if len(diff) == 0 {
			fmt.Fprintln(out, "  (the sha256 differs; the change is in line endings, or in a part of the file that cannot be shown as text)")
		}
	}

	if contentOnly > 0 {
		fmt.Fprintf(out, "\ncaptured without owner and permissions, which are not compared then: %d; run 'fleet drift capture' again\n", contentOnly)
	}
	if drifted {
		// Best-effort notification: a fire failure must not change the drift
		// result the operator sees, so its error is intentionally ignored.
		_ = core.NewNotifyStore(configDir).Fire(core.NotifyEventDrift, fmt.Sprintf("config drift detected on %q", server))
		if unchecked != nil {
			return fmt.Errorf("%w on %q, and the check did not finish: %w", errDrift, server, unchecked)
		}
		return fmt.Errorf("%w on %q", errDrift, server)
	}
	if unchecked != nil {
		return unchecked
	}
	fmt.Fprintf(out, "\nno drift on %q\n", server)
	return nil
}

// errDrift means the files were checked and at least one is not as captured.
var errDrift = errors.New("drift detected")
