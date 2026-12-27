// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package schedules reads and changes what servers do at set times, which is in
// the crontab of the agent's user: for `fleet cron` and for the apps. It also
// says in words, and as the next few times, what a schedule means. How fleet
// marks its entries is in core/cron.go.
package schedules

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
)

// ReadCommand exits 127 when there is no crontab binary at all. Its messages
// are asked for in English, for noCrontab.
const ReadCommand = "command -v crontab >/dev/null 2>&1 || exit 127; LC_ALL=C crontab -l"

const (
	maxCrontab   = 1 << 20
	maxEntries   = 1000
	maxVariables = 200
)

var (
	// ErrNoCron: the server has no crontab command, so there is nothing fleet
	// could manage.
	ErrNoCron = errors.New("crontab is not installed")
	// ErrChanged: a schedule is not what the caller took it for.
	ErrChanged = errors.New("it was changed meanwhile")
	// ErrExists: there is one of that name already.
	ErrExists = errors.New("there is a schedule of that name already")
	// ErrTooLong: what a server answers is its own affair, but nobody has such a
	// crontab.
	ErrTooLong = fmt.Errorf("is larger than Fleet looks through (%d MiB, %d entries, %d variables)", maxCrontab>>20, maxEntries, maxVariables)
	// ErrGone: there is none of that name.
	ErrGone = errors.New("no managed job")
)

// Read returns the server's current user crontab, "" when the user has none.
// Any other failure of `crontab -l` is an error: taken for an empty crontab, it
// made `cron add` replace every existing entry (FND-0595). A server without the
// crontab command is an error too.
func Read(ctx context.Context, app *core.App, server string) (string, error) {
	result, err := app.ExecCommandContext(ctx, server, ReadCommand)
	if err != nil {
		return "", err
	}
	return readResult(server, result)
}

func readResult(server string, result proto.ExecResult) (string, error) {
	switch {
	case result.ExitCode == 0 && len(result.Stdout) > maxCrontab:
		return "", fmt.Errorf("the crontab on %s %w", server, ErrTooLong)
	case result.ExitCode == 0:
		return result.Stdout, nil
	case result.ExitCode == 127:
		return "", fmt.Errorf("%w on %s (install cron, e.g. the cron or cronie package)", ErrNoCron, server)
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

// Previous is what the caller believes to be there before a change. Job nil says
// that there is no schedule of that name.
type Previous struct{ Job *core.CronJob }

// editing has a lock for every crontab that is being changed. The server checks
// that it still is what the change was made from, but between that check and
// the writing another change would be lost.
var editing sync.Map

func edit(app *core.App, server string) (done func()) {
	lock, _ := editing.LoadOrStore(app.ConfigDir+"\x00"+server, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

// Save adds a schedule or replaces the one of that name, and returns the new
// crontab. With previous nothing is written when the server has something else;
// a previous one of another name is replaced, so it can be given a new name.
// policy may refuse the change of the crontab; the command of the job has to be
// checked before.
func Save(ctx context.Context, app *core.App, policy func(command string) error, serverName string, job core.CronJob, previous *Previous) (string, error) {
	// Record the server under its own name, not however it was typed.
	server, err := app.GetServer(serverName)
	if err != nil {
		return "", err
	}
	defer edit(app, server.Name)()
	current, err := Read(ctx, app, server.Name)
	if err != nil {
		return "", err
	}
	base := current
	if previous != nil {
		have := managed(current, job.Name)
		if was := previous.Job; was == nil || was.Name != job.Name {
			if have != nil {
				return "", ErrExists
			}
			if was != nil {
				if now := managed(current, was.Name); now == nil || *now != *was {
					return "", ErrChanged
				}
				if base, err = core.RemoveManagedCron(current, was.Name); err != nil {
					return "", fmt.Errorf("%s: %w", server.Name, err)
				}
			}
		} else if have == nil || *have != *was {
			return "", ErrChanged
		}
	}
	updated, err := core.UpsertManagedCron(base, job)
	if err != nil {
		return "", fmt.Errorf("%s: %w", server.Name, err)
	}
	// Audit before writing: the job runs on every schedule tick from then on,
	// and what was installed must be on record either way.
	_ = app.Audit("cron.add.start", server.Name, fmt.Sprintf("name=%s schedule=%q command=%q", job.Name, job.Schedule, core.RedactForAudit(app.ConfigDir, job.Command)))
	err = write(ctx, app, policy, server.Name, current, updated)
	_ = app.Audit("cron.add", server.Name, auditDetails(app.ConfigDir, job.Name, err))
	return updated, err
}

func managed(crontab, name string) *core.CronJob {
	jobs := core.ParseManagedCron(crontab)
	i := slices.IndexFunc(jobs, func(j core.CronJob) bool { return j.Name == name })
	if i < 0 {
		return nil
	}
	return &jobs[i]
}

// Remove takes a schedule away and returns the new crontab.
func Remove(ctx context.Context, app *core.App, policy func(command string) error, serverName, name string, previous *Previous) (string, error) {
	server, err := app.GetServer(serverName)
	if err != nil {
		return "", err
	}
	defer edit(app, server.Name)()
	current, err := Read(ctx, app, server.Name)
	if err != nil {
		return "", err
	}
	removed := managed(current, name)
	if removed == nil {
		return "", fmt.Errorf("%w named %q on %s", ErrGone, name, server.Name)
	}
	if previous != nil && (previous.Job == nil || *previous.Job != *removed) {
		return "", ErrChanged
	}
	updated, err := core.RemoveManagedCron(current, name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", server.Name, err)
	}
	_ = app.Audit("cron.rm.start", server.Name, fmt.Sprintf("name=%s schedule=%q command=%q", name, removed.Schedule, core.RedactForAudit(app.ConfigDir, removed.Command)))
	err = write(ctx, app, policy, server.Name, current, updated)
	_ = app.Audit("cron.rm", server.Name, auditDetails(app.ConfigDir, name, err))
	return updated, err
}

// auditDetails records how a crontab write for job name ended.
func auditDetails(configDir, name string, err error) string {
	if err != nil {
		return fmt.Sprintf("name=%s failed error=%q", name, core.RedactForAudit(configDir, err.Error()))
	}
	return fmt.Sprintf("name=%s ok", name)
}

// ErrCrontabChanged: somebody edited the crontab during the change, and nothing
// was written.
var ErrCrontabChanged = errors.New("changed while fleet was editing it; nothing was written, run the command again")

// write replaces the server's user crontab, read as current, with content,
// unless it changed since. An empty content clears the crontab (`crontab -r`);
// otherwise it is piped via a quoted heredoc so nothing in the schedule or
// command is shell-expanded.
//
// SECURITY: this is the single crontab MUTATION chokepoint for `cron add`, `cron
// rm` and the apps. The caller already runs the job command through the
// cmd-policy gate, but removing the last job clears the whole crontab (`crontab
// -r`) with no gate, and the write is a state change too. The crontab action
// itself (`crontab -` or `crontab -r`) goes through the SAME gate, policy, so a
// deny pattern (e.g. `crontab -r`, `crontab`) can refuse it. The crontab's
// content is not matched: it holds every other entry on the server, and one of
// them matching a pattern used to block every `cron add` and `cron rm` there.
func write(ctx context.Context, app *core.App, policy func(command string) error, server, current, content string) error {
	// The agent's reply is text: a byte that is not UTF-8 arrived as U+FFFD,
	// and writing it back would change a line fleet does not own.
	if strings.ContainsRune(current, utf8.RuneError) {
		return fmt.Errorf("the crontab on %s has characters that are not UTF-8; edit it there with `crontab -e`", server)
	}
	action := "crontab -"
	if strings.TrimSpace(content) == "" {
		action = "crontab -r"
	}
	if err := policy(action); err != nil {
		return err
	}
	result, err := app.ExecCommandContext(ctx, server, core.CronReplaceCommand(current, content))
	if err != nil {
		return err
	}
	if result.ExitCode == core.CronChangedExit {
		return fmt.Errorf("the crontab on %s %w", server, ErrCrontabChanged)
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

// ---- everything in a crontab ----

// Entry is one line of a crontab that runs a command.
type Entry struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	// Managed says that it is one of fleet's. The others have a name made from
	// their command.
	Managed bool `json:"managed"`
	// Zone is the time zone the crontab sets for it, "" for the server's.
	Zone string `json:"zone,omitempty"`

	env map[string]string // what the crontab sets for it; shared by those with the same
}

// Table is what a server does at set times.
type Table struct {
	Entries []Entry `json:"entries"`
	// Zone is the server's time zone ("Europe/Berlin") and Offset what it is
	// ahead of UTC, in seconds, when it was asked.
	Zone   string `json:"zone,omitempty"`
	Offset int    `json:"offset"`
}

// askCommand prints the time zone in two lines and then the crontab.
const askCommand = `z=$(head -n 1 /etc/timezone 2>/dev/null); l=$(readlink /etc/localtime 2>/dev/null)
case $l in *zoneinfo/*) z=${l##*zoneinfo/} ;; esac
printf 'fleet:zone=%s\nfleet:offset=%s\n' "$z" "$(date +%z)"
` + ReadCommand

// Ask reads the whole table of a server.
func Ask(ctx context.Context, app *core.App, server string) (Table, error) {
	result, err := app.ExecCommandContext(ctx, server, askCommand)
	if err != nil {
		return Table{}, err
	}
	var t Table
	first, rest, _ := strings.Cut(result.Stdout, "\n")
	second, rest, _ := strings.Cut(rest, "\n")
	zone, ok := strings.CutPrefix(first, "fleet:zone=")
	offset, ok2 := strings.CutPrefix(second, "fleet:offset=")
	if !ok || !ok2 {
		return Table{}, errors.New("the server did not answer as expected")
	}
	if _, err := time.LoadLocation(zone); zone != "" && err == nil || zonePattern.MatchString(zone) {
		t.Zone = zone
	}
	if clock, err := time.Parse("-0700", strings.TrimSpace(offset)); err == nil {
		_, t.Offset = clock.Zone()
	}
	result.Stdout = rest
	crontab, err := readResult(server, result)
	if err != nil {
		return Table{}, err
	}
	if t.Entries, err = Entries(crontab); err != nil {
		return Table{}, fmt.Errorf("the crontab on %s %w", server, err)
	}
	return t, nil
}

var (
	zonePattern = regexp.MustCompile(`^[A-Za-z]+(/[A-Za-z0-9_+-]+)*$`)
	envPattern  = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*?)\s*$`)
)

// Entries reads all entries of a crontab, fleet's and the others. It fails with
// ErrTooLong when there are more than anybody has.
func Entries(crontab string) ([]Entry, error) {
	if len(crontab) > maxCrontab {
		return nil, ErrTooLong
	}
	out := []Entry{}
	env, shared := map[string]string{}, false
	names := map[string]int{}
	add := func(e Entry) {
		e.env, e.Zone, shared = env, env["CRON_TZ"], true
		out = append(out, e)
	}
	jobs := map[string]core.CronJob{}
	for _, job := range core.ParseManagedCron(crontab) {
		if _, twice := jobs[job.Name]; !twice {
			names[job.Name], jobs[job.Name] = 1, job
		}
	}
	inside, seen := "", map[string]bool{}
	for line := range strings.Lines(crontab) {
		if len(out) > maxEntries || len(env) > maxVariables {
			return nil, ErrTooLong
		}
		line = strings.TrimRight(line, "\r\n")
		if name, ok := core.CronBlockStart(line); ok {
			if inside = name; !seen[name] {
				if job, ok := jobs[name]; ok {
					add(Entry{Name: name, Schedule: job.Schedule, Command: job.Command, Managed: true})
				}
			}
			seen[name] = true
			continue
		}
		if core.CronBlockEnd(line, inside) {
			inside = ""
			continue
		}
		text := strings.TrimSpace(line)
		if inside != "" || text == "" || text[0] == '#' {
			continue
		}
		if m := envPattern.FindStringSubmatch(line); m != nil {
			if shared {
				env, shared = maps.Clone(env), false
			}
			env[m[1]] = strings.Trim(m[2], `"'`)
			continue
		}
		job := core.ParseCronLine(text)
		if job.Command == "" {
			continue
		}
		add(Entry{Name: nameOf(job.Command, names), Schedule: job.Schedule, Command: job.Command})
	}
	return out, nil
}

// nameOf makes a name for a command that nobody gave one: the program's, and a
// number when that is taken.
func nameOf(command string, taken map[string]int) string {
	name := "command"
	for _, word := range strings.Fields(command) {
		if strings.Contains(word, "=") { // a variable before the program
			continue
		}
		if base := strings.Trim(path.Base(strings.Trim(word, `"'(`)), "./"); base != "" {
			name = base
		}
		break
	}
	taken[name]++
	if n := taken[name]; n > 1 {
		numbered := name + " " + strconv.Itoa(n)
		taken[numbered]++
		return numbered
	}
	return name
}

// Job is what running an entry now takes: cron gives a command the variables the
// crontab sets and the shell it names.
func (e Entry) Job(server string) core.JobSpec {
	input := core.ExecInput{Env: map[string]string{}}
	for name, value := range e.env {
		switch name {
		case "SHELL":
			if value != "/bin/sh" {
				input.Shell = value
			}
		case "MAILTO", "MAILFROM", "CRON_TZ", "RANDOM_DELAY", "START_HOURS_RANGE":
		default:
			input.Env[name] = value
		}
	}
	return core.JobSpec{Server: server, Name: e.Name, Command: e.Command, Input: input}
}

// Find returns the entry of that name in a server's crontab as it is now.
func Find(ctx context.Context, app *core.App, server, name string) (Entry, error) {
	crontab, err := Read(ctx, app, server)
	if err != nil {
		return Entry{}, err
	}
	entries, err := Entries(crontab)
	if err != nil {
		return Entry{}, fmt.Errorf("the crontab on %s %w", server, err)
	}
	i := slices.IndexFunc(entries, func(e Entry) bool { return e.Name == name })
	if i < 0 {
		return Entry{}, ErrGone
	}
	return entries[i], nil
}

// Location is where the times of an entry are meant.
func (t Table) Location(e Entry) *time.Location {
	zone := e.Zone
	if zone == "" {
		zone = t.Zone
	}
	if zone != "" {
		if location, err := time.LoadLocation(zone); err == nil {
			return location
		}
	}
	return time.FixedZone(zone, t.Offset)
}
