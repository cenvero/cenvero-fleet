// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
)

func runAuditCommand(t *testing.T, configDir string, args ...string) (string, error) {
	t.Helper()
	cmd := newAuditCommand(&configDir)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// TestAuditVerifyCommand: `fleet audit verify` passes on the log fleet wrote,
// exits non-zero and names the problem once entries are cut from its end, and
// `fleet audit reseal` re-anchors it (and records that it did).
func TestAuditVerifyCommand(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	for _, action := range []string{"one", "two", "three"} {
		if err := core.AuditEvent(configDir, "op", action, "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runAuditCommand(t, configDir, "verify")
	if err != nil || !strings.Contains(out, "Result       : intact") {
		t.Fatalf("verify on an intact log: %v\n%s", err, out)
	}

	// Cut the last two entries off.
	path := filepath.Join(configDir, "logs", "_audit.log")
	entries, err := logs.NewAuditLog(path).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries[:len(entries)-2] {
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runAuditCommand(t, configDir, "verify")
	if !errors.Is(err, errAuditNotIntact) || !strings.Contains(out, "NOT INTACT") || !strings.Contains(out, "removed from its end") {
		t.Fatalf("verify on a truncated log: %v\n%s", err, out)
	}
	out, err = runAuditCommand(t, configDir, "verify", "--json")
	var res logs.AuditVerifyResult
	if !errors.Is(err, errAuditNotIntact) || json.Unmarshal([]byte(out), &res) != nil || res.Intact || res.BrokenAt != len(entries)-2 {
		t.Fatalf("verify --json: %v\n%s", err, out)
	}

	out, err = runAuditCommand(t, configDir, "reseal")
	if err != nil || !strings.Contains(out, "removed from its end") {
		t.Fatalf("reseal: %v\n%s", err, out)
	}
	if out, err := runAuditCommand(t, configDir, "verify"); err != nil {
		t.Fatalf("verify after reseal: %v\n%s", err, out)
	}
	tail, err := logs.NewAuditLog(path).Tail(1)
	if err != nil || len(tail) != 1 || tail[0].Action != "audit.reseal" || !strings.Contains(tail[0].Details, "previous_head=") {
		t.Fatalf("reseal not audited: %+v, %v", tail, err)
	}
}

// TestAuditCommandRegisteredAndRefusedToScopedTokens: `fleet audit` is on the
// root command, runs without a token, and a scoped token may neither reseal
// the audit log nor read it through verify, even when allowed `audit` and
// destructive commands.
func TestAuditCommandRegisteredAndRefusedToScopedTokens(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)

	out, err := exec.Command(bin, "--config-dir", dir, "audit", "verify").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Result       : intact") {
		t.Fatalf("unscoped audit verify: err=%v out=%q", err, out)
	}

	scoped, err := core.NewTokenStore(dir).Create(core.Token{
		Name:               "agent",
		AllowCommands:      []string{"audit"},
		DestructiveAllowed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "logs", "_audit.log")
	for _, sub := range []string{"reseal", "verify"} {
		out, err := exec.Command(bin, "--config-dir", dir, "--token", scoped.ID, "audit", sub).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "scoped token cannot run 'audit "+sub+"'") {
			t.Fatalf("scoped audit %s: err=%v out=%q, want the scoped-token denial", sub, err, out)
		}
	}
	entries, err := logs.NewAuditLog(path).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Action == "audit.reseal" {
			t.Fatalf("a denied reseal still resealed the log: %+v", e)
		}
	}
}
