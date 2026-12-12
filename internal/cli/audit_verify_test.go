// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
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
