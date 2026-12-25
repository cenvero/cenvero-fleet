// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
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
			"Each path is reported as unchanged, CHANGED (with a unified line diff), or missing.\n" +
			"The exit status is 0 when nothing drifted, 1 when something changed or went\n" +
			"missing, and 2 when the check could not be done (the server was not reachable,\n" +
			"say), which is not reported as drift.",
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
		Short: "Capture the current content of paths as a drift baseline",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cleaned := cleanPaths(paths)
			if len(cleaned) == 0 {
				return fmt.Errorf("--paths is required (comma-separated absolute paths)")
			}
			// Each path is read with `cat -- <path>` on the server; require an
			// ABSOLUTE path so a flag-shaped entry ("-n", "--help") or a relative
			// path can never be captured into a baseline (defense in depth alongside
			// the `--` end-of-options guard in readRemoteFile).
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
		content, sum, err := readRemoteFile(app, server, path)
		if err != nil {
			return fmt.Errorf("capture %s: %w", path, err)
		}
		baseline.Paths[path] = core.BaselineEntry{
			SHA256:  sum,
			Content: content,
		}
		fmt.Fprintf(out, "captured %s (%d bytes)\n", path, len(content))
	}

	store := core.NewBaselineStore(configDir)
	if err := store.Save(baseline); err != nil {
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
	drifted := false
	var unchecked error
	for _, path := range baseline.SortedPaths() {
		entry := baseline.Paths[path]
		shown := safetext.Terminal(path, false)
		current, sum, err := readRemoteFile(app, server, path)
		var refused *remoteReadError
		if errors.As(err, &refused) {
			// The server answered that it cannot read the file: drift.
			drifted = true
			fmt.Fprintf(out, "missing  %s (%s)\n", shown, safetext.Terminal(refused.Error(), false))
			continue
		}
		if err != nil {
			// Nothing is known about this file, and asking for the others
			// would most likely only wait for the same failure.
			unchecked = fmt.Errorf("could not check %s on %q: %w", path, server, err)
			break
		}
		if sum == entry.SHA256 {
			fmt.Fprintf(out, "unchanged  %s\n", shown)
			continue
		}
		if current == entry.Content && !exactRemoteText(current) && core.HashContent(entry.Content) == entry.SHA256 {
			// An older fleet hashed the text it received, not the file.
			fmt.Fprintf(out, "unchanged  %s (as far as this baseline can tell: it covers only part of a large or non-UTF-8 file; run 'fleet drift capture' again)\n", shown)
			continue
		}
		drifted = true
		fmt.Fprintf(out, "CHANGED  %s\n", shown)
		diff := unifiedLineDiff(entry.Content, current)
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

// remoteReadError is the server's answer that it cannot read a file, as
// opposed to a server that could not be asked.
type remoteReadError struct{ msg string }

func (e *remoteReadError) Error() string { return e.msg }

// readRemoteFile fetches the content of a path on a server via `cat`, and the
// sha256 of the file. The path is single-quote shell-escaped so spaces or
// metacharacters are safe, AND it is passed after a `--` end-of-options marker
// so a flag-shaped path (e.g. "--help", "-n") cannot be parsed by `cat` as an
// OPTION — shell-quoting prevents word splitting, not option parsing, so the
// `--` guard is what actually contains it. A file `cat` cannot read is a
// *remoteReadError.
func readRemoteFile(app *core.App, server, path string) (content, sum string, err error) {
	res, err := execRemoteRead(app, server, "cat -- "+shellQuote(path))
	if err != nil {
		return "", "", err
	}
	if exactRemoteText(res.Stdout) {
		return res.Stdout, core.HashContent(res.Stdout), nil
	}
	sum, err = remoteSHA256(app, server, path)
	return res.Stdout, sum, err
}

// An agent returns at most maxExecText of a command's output, and at most
// that much for the whole encoded reply. It marks the cut with cutExecText.
const (
	maxExecText = 16 << 20
	cutExecText = "[output truncated: exceeded 16 MiB limit]"
)

// exactRemoteText reports whether text, received as a command's output, is
// certain to be what the server's file holds: not cut, and without the U+FFFD
// that stands for each byte that is not UTF-8.
func exactRemoteText(text string) bool {
	return len(text) < maxExecText && !strings.HasSuffix(text, cutExecText) && !strings.ContainsRune(text, utf8.RuneError)
}

// remoteSHA256 has the server hash the file at path. The path is a redirect,
// not an argument, so no tool can take it for an option or escape it.
func remoteSHA256(app *core.App, server, path string) (string, error) {
	res, err := execRemoteRead(app, server, "f="+shellQuote(path)+"; "+
		`if command -v sha256sum >/dev/null 2>&1; then sha256sum < "$f"; `+
		`elif command -v shasum >/dev/null 2>&1; then shasum -a 256 < "$f"; `+
		`elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 -r < "$f"; `+
		`else exit 127; fi`)
	if err != nil {
		return "", err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(res.Stdout), " ")
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != sha256.Size {
		return "", fmt.Errorf("the server's sha256 tool gave an unexpected answer: %.80q", res.Stdout)
	}
	return strings.ToLower(sum), nil
}

// execRemoteRead runs a command that reads a file. A command that ran and
// failed is a *remoteReadError; every other error says nothing about the file.
func execRemoteRead(app *core.App, server, command string) (proto.ExecResult, error) {
	res, err := app.ExecCommand(server, command)
	switch {
	case err != nil:
		return res, err
	case res.TimedOut:
		return res, errors.New("the server took too long to read it")
	case res.ExitCode == 0:
		return res, nil
	}
	msg := strings.TrimSpace(res.Stderr)
	switch {
	case res.ExitCode == 126 || res.ExitCode == 127:
		// The shell found no tool to read the file with.
		if msg == "" {
			msg = "it needs sha256sum, shasum or openssl to hash a file that is large or not UTF-8 text"
		}
		return res, fmt.Errorf("the server cannot run the command: %s", msg)
	case res.ExitCode < 0 || res.ExitCode > 128:
		return res, fmt.Errorf("the command was stopped (exit code %d)", res.ExitCode)
	case msg == "":
		msg = fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return res, &remoteReadError{msg: msg}
}

// unifiedLineDiff returns a simple unified-style line diff between old and new.
// Common leading/trailing lines are elided; the differing region is shown with
// '-' (baseline) and '+' (current) prefixes. It is intentionally small (an LCS
// is overkill for config-file drift); equal files produce no lines.
func unifiedLineDiff(oldText, newText string) []string {
	oldLines := splitLines(oldText)
	newLines := splitLines(newText)

	// Trim the common prefix.
	start := 0
	for start < len(oldLines) && start < len(newLines) && oldLines[start] == newLines[start] {
		start++
	}
	// Trim the common suffix (not past the prefix).
	endOld, endNew := len(oldLines), len(newLines)
	for endOld > start && endNew > start && oldLines[endOld-1] == newLines[endNew-1] {
		endOld--
		endNew--
	}

	var diff []string
	for i := start; i < endOld; i++ {
		diff = append(diff, "- "+oldLines[i])
	}
	for i := start; i < endNew; i++ {
		diff = append(diff, "+ "+newLines[i])
	}
	return diff
}
