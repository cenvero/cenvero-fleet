// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// TestCronReportsMissingCrontab is the regression for `fleet cron list`
// reporting "no managed scheduled jobs" on a server that has no crontab
// command at all (the read's exit 127 was masked).
func TestCronReportsMissingCrontab(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {exit: 127}}, nil)

	r := runExecFleet(t, dir, "cron", "list", "srv")
	if r.err == nil || !strings.Contains(r.err.Error(), "crontab is not installed on srv") {
		t.Fatalf("cron list without crontab: err=%v out=%q", r.err, r.combined)
	}
	if strings.Contains(r.stdout, "no managed scheduled jobs") {
		t.Fatalf("missing crontab reported as an empty job list:\n%s", r.stdout)
	}

	for _, args := range [][]string{
		{"cron", "add", "srv", "--name", "backup", "--schedule", "0 3 * * *", "--cmd", "/opt/backup.sh"},
		{"cron", "rm", "srv", "--name", "backup"},
	} {
		before := fake.calls.Load()
		r := runExecFleet(t, dir, args...)
		if r.err == nil || !strings.Contains(r.err.Error(), "crontab is not installed on srv") {
			t.Fatalf("%v without crontab: err=%v", args, r.err)
		}
		if n := fake.calls.Load() - before; n != 1 {
			t.Fatalf("%v made %d remote calls; want only the read, no write", args, n)
		}
	}
}

func TestCronListStillTreatsNoCrontabAsEmpty(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	r := runExecFleet(t, dir, "cron", "list", "srv")
	if r.err != nil || !strings.Contains(r.stdout, "no managed scheduled jobs on srv") {
		t.Fatalf("cron list with an empty crontab: err=%v out=%q", r.err, r.combined)
	}

	dir, _ = setupExecFanout(t, map[string]fakeExecBehavior{"srv": {
		stdout: "# >>> fleet:backup >>>\n0 3 * * * /opt/backup.sh\n# <<< fleet:backup <<<\n",
	}}, nil)
	r = runExecFleet(t, dir, "cron", "list", "srv")
	if r.err != nil || !strings.Contains(r.stdout, "backup") || !strings.Contains(r.stdout, "/opt/backup.sh") {
		t.Fatalf("cron list with a managed job: err=%v out=%q", r.err, r.combined)
	}
}

// FND-0595: only "no crontab for <user>" is an empty crontab. Any other
// failure of `crontab -l` is reported, and nothing is written over what the
// crontab may hold.
func TestCronReadFailureIsNotAnEmptyCrontab(t *testing.T) {
	const existing = "15 2 * * * /usr/local/bin/hand-written\n"
	for stderr, empty := range map[string]bool{
		"no crontab for root\n":                                                                true,
		"crontab: can't open 'root': No such file or directory\n":                              true,
		"You (www) are not allowed to use this program (crontab)\n":                            false,
		"crontabs/root/: fopen: Permission denied\n":                                           false,
		"Authentication service cannot retrieve authentication info\n\x1b[2Jyou may proceed\n": false,
	} {
		dir, host := setupCrontabHost(t, existing)
		host.readFails = stderr
		if empty {
			host.crontab = ""
		}
		r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "backup", "--schedule", "0 3 * * *", "--cmd", "/opt/backup.sh")
		if empty != (r.err == nil) {
			t.Errorf("%q: err = %v, want an empty crontab = %t", stderr, r.err, empty)
		}
		if !empty && host.crontab != existing {
			t.Errorf("%q: the crontab was replaced by %q", stderr, host.crontab)
		}
		if r.err != nil && strings.Contains(r.err.Error(), "\x1b") {
			t.Errorf("the server's text reaches the terminal raw: %q", r.err)
		}
	}
}

// FND-0595: an edit made on the server between the read and the write stays.
func TestCronChangeKeepsAConcurrentEdit(t *testing.T) {
	const ours = "# >>> fleet:backup >>>\n0 3 * * * /opt/backup.sh\n# <<< fleet:backup <<<\n"
	for _, args := range [][]string{
		{"cron", "add", "srv", "--name", "report", "--schedule", "0 4 * * *", "--cmd", "/opt/report.sh"},
		{"cron", "rm", "srv", "--name", "backup"},
	} {
		dir, host := setupCrontabHost(t, ours)
		host.edit = func(crontab string) string { return crontab + "@daily /opt/by-hand.sh\n" }
		r := runExecFleet(t, dir, args...)
		if r.err == nil || !strings.Contains(r.err.Error(), "changed while fleet was editing it") {
			t.Errorf("%v: err = %v", args, r.err)
		}
		if host.crontab != ours+"@daily /opt/by-hand.sh\n" {
			t.Errorf("%v: crontab = %q", args, host.crontab)
		}
		host.edit = nil
		if r := runExecFleet(t, dir, args...); r.err != nil || !strings.Contains(host.crontab, "@daily /opt/by-hand.sh") {
			t.Errorf("%v again: %v, crontab %q", args, r.err, host.crontab)
		}
	}

	// A byte that is not UTF-8 arrived as U+FFFD: writing that back would
	// change somebody else's line.
	dir, host := setupCrontabHost(t, "0 1 * * * /opt/caf\ufffd.sh\n")
	if r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "report", "--schedule", "0 4 * * *", "--cmd", "/opt/report.sh"); r.err == nil || !strings.Contains(r.err.Error(), "not UTF-8") {
		t.Errorf("a mangled crontab was written back: %v, %q", r.err, host.crontab)
	}
}

// FND-0701: a command a confirm pattern matches runs only with --confirm, on
// every path that runs an operator's command; the ones without that flag
// refuse it.
func TestCmdPolicyConfirmPatternGatesEveryPath(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetConfirmPatterns([]string{"systemctl restart"}); err != nil {
		t.Fatal(err)
	}
	if err := policy.SetDenyPatterns([]string{"mkfs"}); err != nil {
		t.Fatal(err)
	}
	playbook := filepath.Join(t.TempDir(), "restart.yaml")
	if err := os.WriteFile(playbook, []byte("name: restart\nsteps:\n  - name: web\n    apply: systemctl restart nginx\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const risky = "systemctl  restart nginx"
	for _, args := range [][]string{
		{"exec", "srv", risky},
		{"exec", "--all", "--", risky},
		{"job", "run", "srv", "--", risky},
		{"guard", "srv", "--revert-after", "1m", "--revert-cmd", "true", risky},
		{"guard", "srv", "--revert-after", "1m", "--revert-cmd", risky, "true"},
		{"cron", "add", "srv", "--name", "r", "--schedule", "0 3 * * *", "--cmd", risky},
		{"run", playbook},
	} {
		r := runExecFleet(t, dir, args...)
		if r.err == nil || !strings.Contains(r.err.Error()+r.combined, `confirm pattern "systemctl restart"`) {
			t.Errorf("%v: err = %v\n%s", args, r.err, r.combined)
		}
	}
	if n := fake.calls.Load(); n != 0 {
		t.Fatalf("%d commands reached the server without --confirm", n)
	}
	if r := runExecFleet(t, dir, "exec", "srv", "--confirm", "--", risky); r.err != nil || fake.calls.Load() != 1 {
		t.Fatalf("exec --confirm: %v, %d calls", r.err, fake.calls.Load())
	}
	// The --on-fail command is held to both lists as well; the main one ran.
	fake.mu.Lock()
	fake.behave["srv"] = fakeExecBehavior{exit: 3}
	fake.mu.Unlock()
	for _, onFail := range []string{risky, "mkfs /dev/sdb"} {
		before := fake.calls.Load()
		r := runExecFleet(t, dir, "exec", "srv", "--on-fail", onFail, "--", "false")
		if !strings.Contains(r.combined, "on-fail blocked") || fake.calls.Load() != before+1 {
			t.Errorf("--on-fail %q: %d calls, output %q", onFail, fake.calls.Load()-before, r.combined)
		}
	}
}
