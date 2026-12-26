// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

// endTokens lets the time of all tokens run out.
func endTokens(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(core.TokensPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, token := range doc["tokens"] {
		token["expires"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	}
	if data, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.TokensPath(dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestATokenIsMadeWithAnEnd(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	t.Setenv("FLEET_TOKEN", "")
	for _, bad := range [][]string{{"--expires", "-1h"}, {"--expires", "soon"}, {"--kind", "robot"}} {
		if res := runExecFleet(t, dir, append([]string{"token", "create", "--name", "bad"}, bad...)...); res.err == nil {
			t.Errorf("%q was taken: %s", bad, res.combined)
		}
	}
	if res := runExecFleet(t, dir, "token", "create", "--name", "ci", "--expires", "30d", "--kind", "script"); res.err != nil {
		t.Fatalf("%v (%s)", res.err, res.combined)
	}
	list, err := core.NewTokenStore(dir).List()
	if err != nil || len(list) != 1 || list[0].Kind != "script" {
		t.Fatalf("%+v, %v", list, err)
	}
	if left := time.Until(list[0].Expires); left < 29*24*time.Hour || left > 30*24*time.Hour {
		t.Errorf("it ends in %s", left)
	}
	if res := runExecFleet(t, dir, "token", "list"); !strings.Contains(res.stdout, "expires=") {
		t.Errorf("the list does not show the end: %s", res.stdout)
	}
	endTokens(t, dir)
	if res := runExecFleet(t, dir, "token", "list"); !strings.Contains(res.stdout, "expired=") {
		t.Errorf("the list does not show that it ended: %s", res.stdout)
	}
}

func TestTheWebUIRefusesAnExpiredToken(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	token, err := core.NewTokenStore(dir).Create(core.Token{Name: "admin", Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", token.ID)
	// It was good when the web UI was started, and is asked about every time.
	may := uiCommandAuthorizer(&cobra.Command{}, dir)
	if err := may("server"); err != nil {
		t.Fatal(err)
	}
	endTokens(t, dir)
	if err := may("server"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("after its end: %v", err)
	}
}

func TestTheCommandLineRefusesAnExpiredToken(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	token, err := core.NewTokenStore(dir).Create(core.Token{Name: "ci", Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if out, code := runFleetBin(bin, nil, "--config-dir", dir, "--token", token.ID, "server", "list"); code != 0 {
		t.Fatalf("before its end: %d %s", code, out)
	}
	endTokens(t, dir)
	out, code := runFleetBin(bin, nil, "--config-dir", dir, "--token", token.ID, "server", "list")
	if code == 0 || !strings.Contains(out, "this token expired on") {
		t.Errorf("after its end: %d %s", code, out)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	if last := entries[len(entries)-1]; last.Action != "rbac.denied" || !strings.Contains(last.Operator+last.Target+last.Details, "ci") {
		t.Errorf("the refusal is not in the audit log: %+v", last)
	}
}

func TestTagsAreInTheAuditLog(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.SaveServer(core.ServerRecord{Name: "web-01", Address: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runFleetIn(t, dir, "tag", "web-01", "env=prod", "old="); err != nil {
		t.Fatal(err)
	}
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	if last := entries[len(entries)-1]; last.Action != "tag.set" || last.Target != "web-01" || last.Details != `tags="env=prod,old="` {
		t.Errorf("%+v", last)
	}
}
