// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package schedules

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestSchedulesInWords(t *testing.T) {
	for schedule, want := range map[string]string{
		"0 2 * * *":          "Every day at 02:00",
		"@daily":             "Every day at midnight",
		"0 0,12 * * *":       "Every 12 hours",
		"30 4 * * 0":         "Every Sunday at 04:30",
		"30 4 * * 7":         "Every Sunday at 04:30",
		"0 9 * * mon-fri":    "Monday to Friday at 09:00",
		"0 9 * * 6,0":        "Saturday and Sunday at 09:00",
		"0 9 * * 5-7":        "Every Friday, Saturday and Sunday at 09:00",
		"15 8,17 * * 1,4":    "Every Monday and Thursday at 08:15 and 17:15",
		"* * * * *":          "Every minute",
		"*/5 * * * *":        "Every 5 minutes",
		"0,30 * * * *":       "Every 30 minutes",
		"@hourly":            "Every hour",
		"1 * * * *":          "Every hour, at 1 minute past",
		"10 */6 * * *":       "Every 6 hours, at 10 minutes past",
		"0 8-17 * * 1-5":     "Every hour from 08:00 to 17:00, Monday to Friday",
		"*/10 8-17 * * *":    "Every 10 minutes from 08:00 to 17:59",
		"*/5 3 1 * *":        "Every 5 minutes from 03:00 to 03:59, on the 1st of every month",
		"0 4 1 * *":          "On the 1st of every month at 04:00",
		"0 4 1,15,22 * *":    "On the 1st, 15th and 22nd of every month at 04:00",
		"0 0 1 1 *":          "Every year on 1 January at midnight",
		"@reboot":            "When the server starts",
		"0 4 13 * 5":         "", // the 13th or any Friday
		"3,17,41 * * * *":    "",
		"0 1,3,5,8,9 * * *":  "",
		"0 4 * 1-3 *":        "",
		"0 4 1,2,3,4,20 * *": "",
	} {
		parsed, err := Parse(schedule)
		if err != nil {
			t.Errorf("%s: %v", schedule, err)
		} else if got := parsed.Words(); got != want {
			t.Errorf("%s: %q, want %q", schedule, got, want)
		}
	}
	for _, schedule := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "a * * * *", "@sometimes", "1,,2 * * * *", "* * * * * *"} {
		if _, err := Parse(schedule); err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%q: %v", schedule, err)
		}
	}
}

func TestTheNextTimes(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	next := func(schedule, after string, zone *time.Location) string {
		t.Helper()
		parsed, err := Parse(schedule)
		if err != nil {
			t.Fatal(err)
		}
		from, err := time.ParseInLocation("2006-01-02 15:04", after, zone)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, at := range parsed.Next(from, 3) {
			out = append(out, at.Format("2006-01-02 15:04 -07"))
		}
		return strings.Join(out, ", ")
	}
	for _, c := range []struct{ schedule, after, want string }{
		{"0 2 * * *", "2026-12-26 02:00", "2026-12-27 02:00 +01, 2026-12-28 02:00 +01, 2026-12-29 02:00 +01"},
		{"0 2 * * *", "2026-12-26 01:59", "2026-12-26 02:00 +01, 2026-12-27 02:00 +01, 2026-12-28 02:00 +01"},
		{"59 23 31 12 *", "2026-12-31 23:58", "2026-12-31 23:59 +01, 2027-12-31 23:59 +01, 2028-12-31 23:59 +01"},
		{"0 0 29 2 *", "2026-01-01 00:00", "2028-02-29 00:00 +01, 2032-02-29 00:00 +01"},
		// The 13th or a Friday, as both are named.
		{"0 0 13 * 5", "2026-12-10 12:00", "2026-12-11 00:00 +01, 2026-12-13 00:00 +01, 2026-12-18 00:00 +01"},
		// The clocks change on 28 March 2027, at 02:00.
		{"30 2 * * *", "2027-03-27 12:00", "2027-03-28 03:30 +02, 2027-03-29 02:30 +02, 2027-03-30 02:30 +02"},
		{"0 0 30 2 *", "2026-01-01 00:00", ""},
	} {
		if got := next(c.schedule, c.after, berlin); got != c.want {
			t.Errorf("%s after %s:\n got %s\nwant %s", c.schedule, c.after, got, c.want)
		}
	}
	table := Table{Zone: "Nowhere/Known", Offset: 5*3600 + 1800}
	if _, offset := time.Now().In(table.Location(Entry{})).Zone(); offset != table.Offset {
		t.Errorf("a time zone this machine does not know: %d", offset)
	}
	if got := table.Location(Entry{Zone: "Europe/Berlin"}).String(); got != "Europe/Berlin" {
		t.Errorf("CRON_TZ: %s", got)
	}
}

func TestEverythingInACrontab(t *testing.T) {
	entries, err := Entries(`# notes
MAILTO=ada
PATH = "/opt/bin:/usr/bin"
*/5 * * * * /usr/local/bin/check --all
# >>> fleet:backup >>>
0 2 * * * tar czf /b/$(date +\%F).tgz /srv
# <<< fleet:backup <<<
CRON_TZ=Asia/Tokyo
@reboot TOKEN=x /usr/local/bin/check
0 1 * * * /opt/backup
# >>> fleet:open >>>
0 3 * * * never closed
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Name: "check", Schedule: "*/5 * * * *", Command: "/usr/local/bin/check --all"},
		{Name: "backup", Schedule: "0 2 * * *", Command: "tar czf /b/$(date +%F).tgz /srv", Managed: true},
		{Name: "check 2", Schedule: "@reboot", Command: "TOKEN=x /usr/local/bin/check", Zone: "Asia/Tokyo"},
		{Name: "backup 2", Schedule: "0 1 * * *", Command: "/opt/backup", Zone: "Asia/Tokyo"},
		{Name: "open", Schedule: "0 3 * * *", Command: "never closed", Managed: true, Zone: "Asia/Tokyo"},
	}
	if len(entries) != len(want) {
		t.Fatalf("%+v", entries)
	}
	for i, e := range entries {
		env := e.env
		if e.env = nil; e.Name != want[i].Name || e.Schedule != want[i].Schedule || e.Command != want[i].Command || e.Managed != want[i].Managed || e.Zone != want[i].Zone {
			t.Errorf("%+v, want %+v", e, want[i])
		}
		if env["PATH"] != "/opt/bin:/usr/bin" {
			t.Errorf("%s: variables %v", e.Name, env)
		}
	}
	// It runs as cron would run it, and mail is not a matter of the command.
	job := entries[1].Job("db-01")
	if job.Name != "backup" || job.Command != want[1].Command || job.Input.Env["PATH"] == "" || len(job.Input.Env) != 1 || job.Input.Shell != "" {
		t.Errorf("%+v", job)
	}
}

// A server decides what is in its crontab. However that looks, reading it does
// not take the daemon's time.
func TestAHugeCrontabIsReadInTime(t *testing.T) {
	testutil.Within(t, 20*time.Second, func() {
		open := strings.Repeat("# >>> fleet:a >>>\n", 400_000)
		if jobs := core.ParseManagedCron(open); len(jobs) != 400_000 {
			t.Errorf("%d jobs", len(jobs))
		}
		if _, err := core.RemoveManagedCron(open, "a"); err == nil {
			t.Error("a block without an end was removed")
		}
		if _, err := Entries(open); !errors.Is(err, ErrTooLong) {
			t.Errorf("blocks without an end: %v", err)
		}
		var blocks, variables, usual strings.Builder
		for i := range maxCrontab / 100 {
			fmt.Fprintf(&blocks, "# >>> fleet:%d >>>\n* * * * * x\n# <<< fleet:%d <<<\n", i, i)
			fmt.Fprintf(&variables, "V%d=x\n* * * * * x\n", i)
		}
		for i := range maxEntries {
			fmt.Fprintf(&usual, "0 1 * * * /opt/%d\n", i)
		}
		if _, err := Entries(blocks.String()); !errors.Is(err, ErrTooLong) {
			t.Errorf("many blocks: %v", err)
		}
		if _, err := Entries(variables.String()); !errors.Is(err, ErrTooLong) {
			t.Errorf("many variables: %v", err)
		}
		if entries, err := Entries(usual.String()); err != nil || len(entries) != maxEntries {
			t.Errorf("as many as there may be: %d, %v", len(entries), err)
		}
	})
	if _, err := readResult("web", proto.ExecResult{Stdout: strings.Repeat("#", maxCrontab+1)}); !errors.Is(err, ErrTooLong) {
		t.Errorf("a large one: %v", err)
	}
}

func TestAStepPastTheEnd(t *testing.T) {
	got, err := Parse("1/9223372036854775807 0 * * *")
	if err != nil || got.minutes != 1<<1 {
		t.Errorf("%+v, %v", got, err)
	}
}
