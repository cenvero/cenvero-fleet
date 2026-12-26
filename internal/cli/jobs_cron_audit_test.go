// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/schedules"
	"github.com/cenvero/fleet/pkg/proto"
)

// crontabHost is a fake agent for one server that keeps a crontab and starts
// jobs: it answers the crontab read, applies crontab writes, and reports a
// wrapper pid for a job launch.
type crontabHost struct {
	mu       sync.Mutex
	crontab  string
	commands []string
	// readFails, when set, is the stderr `crontab -l` fails with.
	readFails string
	// edit, when set, changes the crontab after fleet read it.
	edit func(crontab string) string
}

func (h *crontabHost) call(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
	payload, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
	if err != nil {
		return proto.Envelope{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.commands = append(h.commands, payload.Command)
	out := ""
	switch command := payload.Command; {
	case command == schedules.ReadCommand && h.readFails != "":
		return proto.Envelope{Payload: proto.ExecResult{Stderr: h.readFails, ExitCode: 1}}, nil
	case command == schedules.ReadCommand:
		out = h.crontab
		if h.edit != nil {
			h.crontab = h.edit(h.crontab)
		}
	case strings.HasPrefix(command, "{ want=$(cat); } <<'"): // core.CronReplaceCommand
		first, rest, _ := strings.Cut(command, "\n")
		delim := strings.TrimSuffix(strings.TrimPrefix(first, "{ want=$(cat); } <<'"), "'")
		want, rest, _ := strings.Cut(rest, delim+"\n")
		if strings.TrimRight(want, "\n") != strings.TrimRight(h.crontab, "\n") {
			return proto.Envelope{Payload: proto.ExecResult{ExitCode: core.CronChangedExit}}, nil
		}
		_, write, _ := strings.Cut(rest, "\n")
		if write == "crontab -r\n" {
			h.crontab = ""
			break
		}
		_, body, _ := strings.Cut(write, "\n")
		h.crontab, _, _ = strings.Cut(body, delim+"\n")
	case strings.Contains(command, "fleet-job-pid:"):
		out = "fleet-job-pid:4242\n"
	}
	return proto.Envelope{Payload: proto.ExecResult{Stdout: out}}, nil
}

func (h *crontabHost) calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.commands...)
}

func setupCrontabHost(t *testing.T, crontab string) (string, *crontabHost) {
	t.Helper()
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	host := &crontabHost{crontab: crontab}
	openAppHook = func(a *core.App) { a.ReverseRPCContext = host.call }
	return dir, host
}

func requireAuditFor(t *testing.T, dir, action string, details ...string) {
	t.Helper()
	for _, e := range cliAudit(t, dir, action) {
		if e.Target != "srv" || e.Operator == "" {
			continue
		}
		ok := true
		for _, d := range details {
			ok = ok && strings.Contains(e.Details, d)
		}
		if ok {
			return
		}
	}
	t.Errorf("missing audit %s for srv with details %q; have %+v", action, details, cliAudit(t, dir, action))
}

// `job run` starts a detached command that runs for as long as it takes,
// and nothing recorded it in the audit log; `fleet exec` audits the same
// thing. It is now audited before the launch and with its outcome.
func TestJobRunIsAudited(t *testing.T) {
	dir, _ := setupCrontabHost(t, "")
	if r := runExecFleet(t, dir, "job", "run", "srv", "--name", "nightly", "--", "/opt/import.sh", "--all"); r.err != nil {
		t.Fatalf("job run: %v\n%s", r.err, r.combined)
	}
	requireAuditFor(t, dir, "job.run.start", `name="nightly"`, `command="/opt/import.sh --all"`)
	requireAuditFor(t, dir, "job.run", "id=1 started")
}

// A Windows agent runs commands through cmd.exe, where the job launcher and
// its probes cannot work: `job run` says so instead of recording a job that
// never leaves "running".
func TestJobRunRefusesWindowsServers(t *testing.T) {
	dir, host := setupCrontabHost(t, "")
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := app.GetServer("srv")
	if err != nil {
		t.Fatal(err)
	}
	rec.Observed.OS = "windows"
	if err := app.SaveServer(rec); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	r := runExecFleet(t, dir, "job", "run", "srv", "--", "dir")
	if r.err == nil || !strings.Contains(r.err.Error(), "not supported on Windows") {
		t.Fatalf("job run on a Windows server: %v", r.err)
	}
	if calls := host.calls(); len(calls) != 0 {
		t.Fatalf("a launch reached the Windows server: %q", calls)
	}
	if jobs, err := core.NewJobStore(dir).List(); err != nil || len(jobs) != 0 {
		t.Fatalf("a job was recorded: %+v %v", jobs, err)
	}
}

// `cron add` and `cron rm` install and delete commands that run on every
// schedule tick, with no audit entry. Both are now audited, before the write
// and with its outcome.
func TestCronAddAndRemoveAreAudited(t *testing.T) {
	dir, host := setupCrontabHost(t, "")
	if r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "backup", "--schedule", "0 3 * * *", "--cmd", "/opt/backup.sh --full"); r.err != nil {
		t.Fatalf("cron add: %v\n%s", r.err, r.combined)
	}
	requireAuditFor(t, dir, "cron.add.start", "name=backup", `schedule="0 3 * * *"`, `command="/opt/backup.sh --full"`)
	requireAuditFor(t, dir, "cron.add", "name=backup ok")
	if !strings.Contains(host.crontab, "0 3 * * * /opt/backup.sh --full") {
		t.Fatalf("crontab = %q", host.crontab)
	}
	if r := runExecFleet(t, dir, "cron", "rm", "srv", "--name", "backup"); r.err != nil {
		t.Fatalf("cron rm: %v\n%s", r.err, r.combined)
	}
	requireAuditFor(t, dir, "cron.rm.start", "name=backup", `command="/opt/backup.sh --full"`)
	requireAuditFor(t, dir, "cron.rm", "name=backup ok")
}

// The cmd-policy gate on a crontab write was run over the whole new crontab,
// so one entry anywhere in it that matched a deny pattern (a hand-written
// one, say) blocked every `cron add` and `cron rm` on that server. The gate
// now sees the crontab action only; the new job's command is gated as
// before.
func TestCronWritePolicyIgnoresOtherEntries(t *testing.T) {
	dir, host := setupCrontabHost(t, "0 0 * * * rm -rf /var/tmp/scratch/*\n")
	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetDenyPatterns([]string{"rm -rf /"}); err != nil {
		t.Fatal(err)
	}
	if r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "backup", "--schedule", "0 3 * * *", "--cmd", "/opt/backup.sh"); r.err != nil {
		t.Fatalf("cron add blocked by another entry: %v\n%s", r.err, r.combined)
	}
	if r := runExecFleet(t, dir, "cron", "rm", "srv", "--name", "backup"); r.err != nil {
		t.Fatalf("cron rm blocked by another entry: %v\n%s", r.err, r.combined)
	}
	// The job's own command is still held to the policy.
	if r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "wipe", "--schedule", "0 3 * * *", "--cmd", "rm -rf /"); r.err == nil {
		t.Fatal("a denied cron command was installed")
	}
	// And a pattern for the crontab action still refuses the write.
	if err := policy.SetDenyPatterns([]string{"crontab -"}); err != nil {
		t.Fatal(err)
	}
	before := len(host.calls())
	if r := runExecFleet(t, dir, "cron", "add", "srv", "--name", "backup", "--schedule", "0 3 * * *", "--cmd", "/opt/backup.sh"); r.err == nil || !strings.Contains(r.err.Error(), "deny pattern") {
		t.Fatalf("a denied crontab write: %v", r.err)
	}
	for _, c := range host.calls()[before:] {
		if strings.Contains(c, "crontab - <<") {
			t.Fatalf("the denied write reached the server: %q", c)
		}
	}
}

// A fleet block whose end marker was removed by hand made `cron add` and
// `cron rm` for that name drop every later crontab line. They now refuse and
// leave the crontab alone.
func TestCronRefusesAnUnterminatedBlock(t *testing.T) {
	crontab := "# >>> fleet:backup >>>\n0 3 * * * /opt/backup.sh\n*/5 * * * * /usr/local/bin/hand-written\n"
	dir, host := setupCrontabHost(t, crontab)
	for _, args := range [][]string{
		{"cron", "add", "srv", "--name", "backup", "--schedule", "0 4 * * *", "--cmd", "/opt/backup.sh"},
		{"cron", "rm", "srv", "--name", "backup"},
	} {
		r := runExecFleet(t, dir, args...)
		if r.err == nil || !strings.Contains(r.err.Error(), "no end marker") {
			t.Fatalf("%v: %v", args, r.err)
		}
		if host.crontab != crontab {
			t.Fatalf("%v changed the crontab to %q", args, host.crontab)
		}
	}
}
