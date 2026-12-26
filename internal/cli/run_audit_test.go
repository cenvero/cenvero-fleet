// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
)

func auditActions(t *testing.T, configDir string) []string {
	t.Helper()
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "playbook.") {
			out = append(out, e.Action+" "+e.Target+" "+e.Details)
		}
	}
	return out
}

// TestRunPlaybookIsAudited: `fleet run` executed every check, apply and
// rollback command on every target with no audit entry (FND-0598).
func TestRunPlaybookIsAudited(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "web-01", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	pbPath := filepath.Join(t.TempDir(), "deploy.yaml")
	if err := os.WriteFile(pbPath, []byte("name: deploy\nsteps:\n  - name: install\n    check: test -f /opt/app\n    apply: touch /opt/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// No agent is connected, so the commands fail; the run is still on record.
	cmd := newRunCommand(&configDir)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{pbPath, "web-01"})
	if err := cmd.Execute(); err == nil {
		t.Fatalf("a playbook against an unreachable server succeeded:\n%s", out.String())
	}
	got := auditActions(t, configDir)
	if len(got) < 3 || !strings.HasPrefix(got[0], `playbook.run web-01 playbook="deploy"`) ||
		!strings.HasPrefix(got[1], `playbook.exec web-01 playbook="deploy" command="test -f /opt/app" error=`) ||
		!strings.HasPrefix(got[len(got)-1], `playbook.result web-01 playbook="deploy" status=failed`) {
		t.Fatalf("playbook audit entries:\n%s", strings.Join(got, "\n"))
	}
}

// TestPlaybookExecAuditsEachCommand: each command a playbook runs is audited
// with its exit code, through the redaction policy.
func TestPlaybookExecAuditsEachCommand(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(core.ServerRecord{Name: "web-01", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	app.ReverseRPCContext = func(_ context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		if env.Action != "shell.exec" {
			return proto.Envelope{}, errors.New("unexpected " + env.Action)
		}
		return proto.Envelope{Payload: proto.ExecResult{ExitCode: 3}}, nil
	}
	code, _, _, err := playbookExec(app, configDir, "deploy")("web-01", "systemctl restart app")
	if err != nil || code != 3 {
		t.Fatalf("exec = %d, %v", code, err)
	}
	got := auditActions(t, configDir)
	if len(got) != 1 || got[0] != `playbook.exec web-01 playbook="deploy" command="systemctl restart app" exit_code=3` {
		t.Fatalf("audit entries:\n%s", strings.Join(got, "\n"))
	}
}

// The output of playbook and guard commands goes through the redaction
// patterns, as that of `fleet exec` does.
func TestPlaybookAndGuardOutputIsRedacted(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	store, err := core.NewRedactStore(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPatterns([]string{"hunter[0-9]"}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(core.ServerRecord{Name: "web-01", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	remote := proto.ExecResult{ExitCode: 1, Stdout: "out hunter2\n", Stderr: "err hunter2\n"}
	app.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{Payload: remote}, nil
	}
	_, stdout, stderr, err := playbookExec(app, configDir, "deploy")("web-01", "deploy")
	if err != nil || !strings.HasPrefix(stdout, "out ") || !strings.HasPrefix(stderr, "err ") || strings.Contains(stdout+stderr, "hunter2") {
		t.Fatalf("playbook output = %q, %q, %v", stdout, stderr, err)
	}

	cmd := &cobra.Command{}
	var shown bytes.Buffer
	cmd.SetOut(&shown)
	cmd.SetErr(&shown)
	err = reportGuardRevert(cmd, configDir, core.NewGuardStore(configDir), "g1", "web-01", remote, nil)
	if err == nil || !strings.Contains(shown.String(), "out ") || strings.Contains(shown.String()+err.Error(), "hunter2") {
		t.Fatalf("guard output = %q, %v", shown.String(), err)
	}

	// A guard is confirmed or reverted also when the policy cannot be read:
	// its output is withheld, not shown.
	if err := os.WriteFile(core.PolicyPath(configDir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := guards.Shown(configDir, remote); strings.Contains(got.Stdout+got.Stderr, "hunter2") || got.Stdout == "" {
		t.Fatalf("output with an unreadable policy = %+v", got)
	}
}
