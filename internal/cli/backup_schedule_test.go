// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

func TestBackupSchedule(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	launches := fakeHelperLaunches(t)
	run := func(args ...string) string {
		t.Helper()
		out, err := runFleetIn(t, dir, append([]string{"backup", "schedule"}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	shown := func(args ...string) (s scheduleShown) {
		t.Helper()
		if err := json.Unmarshal([]byte(run(append(args, "--json")...)), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	kept := func() core.BackupSchedule {
		t.Helper()
		index, err := core.ReadBackups(dir)
		if err != nil {
			t.Fatal(err)
		}
		return index.Schedule
	}

	if out := run(); !strings.Contains(out, "No backups are made by themselves") {
		t.Errorf("%q", out)
	}
	if s := shown(); s.Every != "" || s.Keep != core.DefaultBackupsKept || s.Folder != core.BackupFolder(dir) || !s.Next.IsZero() {
		t.Errorf("before: %+v", s)
	}
	if out := run("day"); !strings.Contains(out, "every day") || !strings.Contains(out, "newest 7") || !strings.Contains(out, "within a few minutes") {
		t.Errorf("%q", out)
	}
	if *launches == 0 {
		t.Error("nobody makes them")
	}
	disk := filepath.Join(t.TempDir(), "disk")
	if s := shown("week", "--keep", "3", "--folder", disk); s.Every != "week" || s.Keep != 3 || s.Folder != disk || time.Until(s.Next) > time.Minute {
		t.Errorf("%+v", s)
	}
	if s := kept(); s.Every != "week" || s.Keep != 3 || s.Folder != disk {
		t.Errorf("%+v", s)
	}
	// What is not said stays.
	if s := shown("--keep", "4"); s.Every != "week" || s.Keep != 4 || s.Folder != disk {
		t.Errorf("only another number: %+v", s)
	}
	if s := shown("day"); s.Every != "day" || s.Keep != 4 || s.Folder != disk {
		t.Errorf("only more often: %+v", s)
	}
	if run("--folder", "default"); kept().Folder != "" {
		t.Errorf("%+v", kept())
	}
	if run("--folder", core.BackupFolder(dir)); kept().Folder != "" {
		t.Errorf("Fleet's own folder by its name: %+v", kept())
	}
	if out := run("off"); !strings.Contains(out, "No backups") || kept().Every != "" || kept().Keep != 4 {
		t.Errorf("%q, %+v", out, kept())
	}

	before := kept()
	for _, bad := range [][]string{{"hourly"}, {"day", "--keep", "0"}, {"day", "--keep", "1001"}, {"day", "--folder", ""},
		{"day", "--folder", dir}, {"day", "--folder", filepath.Join(dir, "backups")}, {"day", "week"}} {
		if _, err := runFleetIn(t, dir, append([]string{"backup", "schedule"}, bad...)...); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
	if kept() != before {
		t.Errorf("a mistake changed it: %+v", kept())
	}
	if _, err := runFleetIn(t, dir, "backup", "shedule"); err == nil || !strings.Contains(err.Error(), "schedule") {
		t.Errorf("a slip of the pen: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(disk)); len(entries) != 1 {
		t.Errorf("made %d folders", len(entries))
	}
}
