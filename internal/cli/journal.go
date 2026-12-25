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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
)

// FL-022 — journal/service log tailing.
//
// The existing `fleet logs` command (in root.go) reads tracked-service logs and
// the controller audit log. This command pages or streams the systemd journal
// for an arbitrary unit over the live agent transport:
//
//	fleet journal <server> --unit <name> [--since 1h] [--follow] [--grep PATTERN] [-n N]
//
// It runs `journalctl -u <unit>` via App.ExecCommand. There is no streaming exec
// primitive on App, so --follow polls the journal on a short interval. Each poll
// asks journalctl only for the entries after the cursor it printed last time
// (--show-cursor / --after-cursor), so nothing is lost or repeated however fast
// the unit logs. --grep is applied here, to the whole printed line, so it finds
// the same lines on every server; journalctl's own --grep (systemd >= 237)
// matches only the message, not the time, host or program[pid] before it.
//
// newJournalCommand is exported so root.go can register it with
// root.AddCommand(newJournalCommand(&configDir)).

func newJournalCommand(configDir *string) *cobra.Command {
	var unit, since, grep string
	var lines int
	var follow bool

	cmd := &cobra.Command{
		Use:               "journal <server> --unit <name>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Page or follow the systemd journal for a unit",
		Long: `Read journalctl -u <unit> from a server over the live agent transport.

  fleet journal web-01 --unit nginx
  fleet journal web-01 --unit nginx --since 1h -n 200
  fleet journal web-01 --unit nginx --follow --grep error

--since takes how far back to start (30m, 1h, 2d, 1h30m) or anything
journalctl accepts: '2026-01-31 08:00', yesterday, '2 hours ago'.

--grep keeps the lines that contain the text anywhere: in the time, host,
program[pid] or message. It looks through the unit's newest entries, as many
as it needs to find -n lines, up to 20000 (or -n, when that is more), and says
so when it stopped there.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			server := args[0]
			if strings.TrimSpace(unit) == "" {
				return fmt.Errorf("--unit is required")
			}
			if err := validUnitName(unit); err != nil {
				return err
			}
			if err := validJournalSince(since); err != nil {
				return err
			}
			var err error
			if since, err = journalSince(since); err != nil {
				return err
			}
			if lines <= 0 {
				lines = 200
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			if follow {
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stop()
				// The first Ctrl-C ends the follow; a second one ends the
				// process, whatever it is waiting for.
				context.AfterFunc(ctx, stop)
				return followJournal(ctx, cmd, app, server, unit, since, grep, lines)
			}
			return pageJournal(cmd, app, server, unit, since, grep, lines)
		},
	}
	cmd.Flags().StringVar(&unit, "unit", "", "systemd unit name (required)")
	cmd.Flags().StringVar(&since, "since", "", "start this far back (30m, 1h, 2d) or at a time ('2026-01-31 08:00', yesterday)")
	cmd.Flags().StringVar(&grep, "grep", "", "only show lines containing this text, anywhere in the line (case-insensitive)")
	cmd.Flags().IntVarP(&lines, "lines", "n", 200, "number of newest lines to show (with --grep: of matching lines)")
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new journal lines until Ctrl-C")
	return cmd
}

// journalCommand builds the plain remote journalctl invocation. tail caps the
// number of returned lines.
func journalCommand(unit, since string, tail int) string {
	return journalQuery{unit: unit, since: since, tail: tail}.command()
}

// journalQuery is one journalctl invocation. Every value that can come from a
// user, an AI agent or the remote host is shell-quoted as a single word, and
// the options carrying such values use the --option=value form so the value
// can never be parsed as an option of its own.
type journalQuery struct {
	unit  string
	since string // ignored when cursor is set (journalctl rejects both)
	// cursor resumes after a cursor printed by --show-cursor.
	cursor     string
	tail       int // -n; 0 = no limit
	quiet      bool
	showCursor bool
}

func (q journalQuery) command() string {
	parts := []string{"journalctl", "-u", shellQuote(q.unit), "--no-pager"}
	if q.quiet {
		parts = append(parts, "-q")
	}
	if q.cursor != "" {
		parts = append(parts, shellQuote("--after-cursor="+q.cursor))
	} else if q.since != "" {
		parts = append(parts, "--since", shellQuote(q.since))
	}
	if q.tail > 0 {
		parts = append(parts, "-n", strconv.Itoa(q.tail))
	}
	if q.showCursor {
		parts = append(parts, "--show-cursor")
	}
	return strings.Join(parts, " ")
}

// journalExec runs one command on the server (App.ExecCommand in production).
type journalExec func(command string) (proto.ExecResult, error)

// journalExitError is a journalctl run that exited non-zero, as opposed to a
// transport failure; only these are worth retrying with fewer features.
type journalExitError struct{ err error }

func (e journalExitError) Error() string { return e.err.Error() }
func (e journalExitError) Unwrap() error { return e.err }

const journalCursorPrefix = "-- cursor: "

// runJournal executes the remote journalctl and returns its non-empty output
// lines. journalctl exits 0 with a "-- No entries --" banner when empty; the
// caller treats that as no lines via grep/printing logic. With --show-cursor
// the trailing "-- cursor: ..." line is removed from the lines and returned
// separately ("" when journalctl printed none, e.g. for an empty journal).
func runJournal(exec journalExec, server string, q journalQuery) ([]string, string, error) {
	res, err := exec(q.command())
	if err != nil {
		return nil, "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("journalctl exited %d", res.ExitCode)
		}
		return nil, "", journalExitError{fmt.Errorf("journal read on %s failed: %s", server, msg)}
	}
	var out []string
	for _, line := range strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, line)
	}
	cursor := ""
	if q.showCursor && len(out) > 0 {
		if last := out[len(out)-1]; strings.HasPrefix(last, journalCursorPrefix) {
			out = out[:len(out)-1]
			if c := strings.TrimSpace(strings.TrimPrefix(last, journalCursorPrefix)); validJournalCursor(c) {
				cursor = c
			}
		}
	}
	return out, cursor, nil
}

// validJournalCursor accepts the sd-journal cursor format
// ("s=<hex>;i=<hex>;b=<hex>;m=<hex>;t=<hex>;x=<hex>"). It is shell-quoted
// anyway; this just refuses anything that is not a cursor.
func validJournalCursor(c string) bool {
	if c == "" || len(c) > 512 {
		return false
	}
	for _, r := range c {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '=', r == ';', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func matchGrep(line, grep string) bool {
	if grep == "" {
		return true
	}
	return strings.Contains(strings.ToLower(line), strings.ToLower(grep))
}

// How many entries --grep looks through: the first window, and the limit the
// window grows to while too few lines match.
var (
	journalGrepWindow    = 1000
	journalGrepMaxWindow = 20000
)

// journalTail is the newest part of a unit's journal.
type journalTail struct {
	lines  []string // the last q.tail lines, or matching lines
	last   string   // the newest line read, matching or not
	cursor string
	// searched is how many entries were looked through when that limit was
	// reached before enough lines matched; 0 when nothing was left out.
	searched int
}

// readJournalTail reads the last q.tail lines, or with grep the last q.tail
// lines that match, reading further back until it has them.
func readJournalTail(exec journalExec, server string, q journalQuery, grep string) (journalTail, error) {
	want, before := q.tail, -1
	if grep != "" {
		q.tail = max(want, journalGrepWindow)
	}
	for {
		lines, cursor, err := runJournal(exec, server, q)
		if err != nil {
			return journalTail{}, err
		}
		t := journalTail{lines: lines, cursor: cursor}
		if len(lines) > 0 {
			t.last = lines[len(lines)-1]
		}
		if grep == "" {
			return t, nil
		}
		t.lines = nil
		for _, line := range lines {
			if matchGrep(line, grep) {
				t.lines = append(t.lines, line)
			}
		}
		if len(t.lines) >= want {
			t.lines = t.lines[len(t.lines)-want:]
			return t, nil
		}
		// Fewer lines than entries asked for, or no more than last time: that
		// was the whole journal.
		if len(lines) < q.tail || len(lines) == before {
			return t, nil
		}
		if q.tail >= journalGrepMaxWindow {
			t.searched = q.tail
			return t, nil
		}
		before = len(lines)
		q.tail = min(q.tail*5, journalGrepMaxWindow)
	}
}

// note tells the operator that older entries were not searched.
func (t journalTail) note(w io.Writer) {
	if t.searched > 0 {
		fmt.Fprintf(w, "(--grep looked through the newest %d entries; raise -n to look further back)\n", t.searched)
	}
}

func printJournalLines(out io.Writer, lines []string, grep string) error {
	for _, line := range lines {
		if matchGrep(line, grep) {
			if _, err := fmt.Fprintln(out, safetext.Terminal(line, false)); err != nil {
				return err
			}
		}
	}
	return nil
}

// journalExecOn runs commands on server until ctx is cancelled.
func journalExecOn(ctx context.Context, app *core.App, server string) journalExec {
	return func(command string) (proto.ExecResult, error) {
		return app.ExecCommandContext(ctx, server, command)
	}
}

func pageJournal(cmd *cobra.Command, app *core.App, server, unit, since, grep string, lines int) error {
	return pageJournalTo(cmd.OutOrStdout(), cmd.ErrOrStderr(), journalExecOn(cmd.Context(), app, server), server, unit, since, grep, lines)
}

func pageJournalTo(w, notes io.Writer, exec journalExec, server, unit, since, grep string, lines int) error {
	tail, err := readJournalTail(exec, server, journalQuery{unit: unit, since: since, tail: lines}, grep)
	if err != nil {
		return err
	}
	if err := printJournalLines(w, tail.lines, grep); err != nil {
		return err
	}
	tail.note(notes)
	return nil
}

// followJournal prints the recent journal window and then every new entry
// until ctx is cancelled, which also ends a remote call it is waiting for.
func followJournal(ctx context.Context, cmd *cobra.Command, app *core.App, server, unit, since, grep string, lines int) error {
	f := newJournalFollower(journalExecOn(ctx, app, server), cmd.OutOrStdout(), server, unit, since, grep, lines)
	f.notes = cmd.ErrOrStderr()
	err := f.follow(ctx)
	if ctx.Err() != nil {
		return nil // Ctrl-C: the error is the call it cut short
	}
	return err
}

func (f *journalFollower) follow(ctx context.Context) error {
	if err := f.start(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(core.DefaultLogFollowInterval):
		}
		for {
			more, err := f.poll()
			if err != nil {
				return err
			}
			if !more || ctx.Err() != nil {
				break
			}
		}
	}
}

// journalFollowPage is how many entries one cursor poll asks for; a full page
// is followed immediately by the next.
var journalFollowPage = 1000

// journalFollower tracks what has been printed while following the journal.
//
// With a cursor, each poll runs
//
//	journalctl -u UNIT --no-pager -q '--after-cursor=C' -n PAGE --show-cursor
//
// and prints exactly the entries after the last one printed. Without one (the
// journal was empty, the cursor was rejected, or journalctl lacks
// --show-cursor), it falls back to the original approach: re-read the last
// `lines` entries and print what follows the last line printed.
type journalFollower struct {
	exec   journalExec
	out    io.Writer
	notes  io.Writer // for notes about the search, nil for none
	server string
	unit   string
	since  string
	grep   string
	lines  int

	cursors  bool   // journalctl accepts --show-cursor
	cursor   string // resume point, "" for none
	lastSeen string // last output line, for the fallback de-duplication
}

func newJournalFollower(exec journalExec, out io.Writer, server, unit, since, grep string, lines int) *journalFollower {
	return &journalFollower{exec: exec, out: out, server: server, unit: unit, since: since, grep: grep, lines: lines, cursors: true}
}

// start prints the initial window: the page-mode command plus --show-cursor.
// If journalctl rejects that option it retries without it.
func (f *journalFollower) start() error {
	tail, err := readJournalTail(f.exec, f.server, f.tailQuery(), f.grep)
	if err != nil && f.cursors && errors.As(err, new(journalExitError)) {
		f.cursors = false
		tail, err = readJournalTail(f.exec, f.server, f.tailQuery(), f.grep)
	}
	if err != nil {
		return err
	}
	if err := f.printed(tail.lines); err != nil {
		return err
	}
	f.lastSeen, f.cursor = tail.last, tail.cursor
	if f.notes != nil {
		tail.note(f.notes)
	}
	return nil
}

// poll prints what is new. more reports a full page: poll again right away.
func (f *journalFollower) poll() (bool, error) {
	if f.cursor != "" {
		q := journalQuery{unit: f.unit, cursor: f.cursor, tail: journalFollowPage, quiet: true, showCursor: true}
		lines, cursor, err := runJournal(f.exec, f.server, q)
		if err != nil && !errors.As(err, new(journalExitError)) {
			return false, err
		}
		if err == nil && cursor != "" {
			if err := f.print(lines); err != nil {
				return false, err
			}
			f.cursor = cursor
			return len(lines) >= journalFollowPage, nil
		}
		// The cursor was rejected (its entry was vacuumed) or the cursor line
		// is missing: fall back to re-reading the tail, de-duplicated.
		f.cursor = ""
	}
	batch, cursor, err := runJournal(f.exec, f.server, f.tailQuery())
	if err != nil {
		return false, err
	}
	fresh := newJournalLines(batch, f.lastSeen)
	if err := f.printed(fresh); err != nil {
		return false, err
	}
	if len(batch) > 0 {
		f.lastSeen = batch[len(batch)-1]
	}
	f.cursor = cursor
	return false, nil
}

func (f *journalFollower) tailQuery() journalQuery {
	return journalQuery{unit: f.unit, since: f.since, tail: f.lines, showCursor: f.cursors}
}

func (f *journalFollower) print(lines []string) error {
	if len(lines) > 0 {
		f.lastSeen = lines[len(lines)-1]
	}
	return f.printed(lines)
}

func (f *journalFollower) printed(lines []string) error {
	return printJournalLines(f.out, lines, f.grep)
}

// newJournalLines returns the lines in batch that appear after the last
// occurrence of lastSeen. When lastSeen is absent from the batch (log rotated or
// the tail window moved past it) the whole batch is treated as new.
func newJournalLines(batch []string, lastSeen string) []string {
	if lastSeen == "" {
		return batch
	}
	for i := len(batch) - 1; i >= 0; i-- {
		if batch[i] == lastSeen {
			return batch[i+1:]
		}
	}
	return batch
}

// validJournalSince guards the --since value so it cannot smuggle shell words
// into the remote command. journalctl accepts free-form times, but we restrict
// to a safe character set (digits, letters, space, dash, colon, dot).
func validJournalSince(since string) error {
	since = strings.TrimSpace(since)
	if since == "" {
		return nil
	}
	if len(since) > 64 {
		return fmt.Errorf("--since value too long")
	}
	for _, r := range since {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ' ', r == '-', r == ':', r == '.', r == '+':
		default:
			return fmt.Errorf("invalid --since value %q: contains %q", since, string(r))
		}
	}
	return nil
}

// journalSinceUnits are the units journalctl takes in a relative time.
var journalSinceUnits = map[string]bool{
	"s": true, "sec": true, "second": true, "seconds": true,
	"m": true, "min": true, "minute": true, "minutes": true,
	"h": true, "hr": true, "hour": true, "hours": true,
	"d": true, "day": true, "days": true, "w": true, "week": true, "weeks": true,
	"M": true, "month": true, "months": true, "y": true, "year": true, "years": true,
}

var journalSincePart = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) *([A-Za-z]*) *`)

// journalSince turns a bare duration such as 1h or "1h 30m" into the form
// journalctl reads as "this long ago" (-1h); without the sign it refuses it.
// Every other value is passed on as it is. A bare number has no unit, which
// journalctl would report only as an unreadable timestamp.
func journalSince(since string) (string, error) {
	since = strings.TrimSpace(since)
	for rest, units := since, 0; ; units++ {
		if rest == "" {
			if units == 0 {
				return since, nil
			}
			return "-" + since, nil
		}
		m := journalSincePart.FindStringSubmatch(rest)
		if m == nil {
			return since, nil
		}
		if m[2] == "" && m[0] == since {
			return "", fmt.Errorf("--since %q has no unit: write for example %sm or %sh", since, m[1], m[1])
		}
		if !journalSinceUnits[m[2]] {
			return since, nil
		}
		rest = rest[len(m[0]):]
	}
}
