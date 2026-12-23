// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// breakPath puts a non-empty directory where a file belongs, so the file can
// neither be replaced nor opened for writing, by root either.
func breakPath(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// FND-0248: a claim that is not on disk would be claimed again at every poll.
func TestClaimAgentAutoSyncNeedsASavedClaim(t *testing.T) {
	dir := t.TempDir()
	breakPath(t, AgentSyncStatePath(dir))
	if ClaimAgentAutoSync(dir, "helper", time.Now()) {
		t.Fatal("claimed a run although the claim could not be saved")
	}
	if claimed, err := claimAgentAutoSync(dir, "daemon", time.Now()); claimed || err == nil {
		t.Fatalf("claimAgentAutoSync() = %t, %v; want an error", claimed, err)
	}
}

// FND-0249: with a config that does not load, nobody can tell whether
// automatic updates are still wanted, so none is made on any path.
func TestAutomaticUpdatesStopWhileTheConfigCannotBeLoaded(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	if err := os.WriteFile(ConfigPath(ta.ConfigDir), []byte("[updates\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ta.agentAutoUpdateGate(); err == nil || agentAutoSyncSkip(err) {
		t.Fatalf("agentAutoUpdateGate() = %v, want the load error", err)
	}
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "helper", Auto: true}); err == nil {
		t.Fatal("an automatic run went ahead")
	}
	ta.agentSyncQ = &agentConnectSyncQueue{queued: map[string]struct{}{}, lastQueue: map[string]time.Time{}, kick: make(chan struct{}, 1)}
	if !ta.queueConnectedAgentSync("old", "v2.5.0") {
		t.Fatal("a connecting agent was left to the caller, which follows the policy the daemon started with")
	}
	if len(ta.agentSyncQ.queued) != 0 {
		t.Fatal("a connecting agent was queued")
	}
	server, err := ta.GetServer("old")
	if err != nil {
		t.Fatal(err)
	}
	if r := ta.applyAgentUpdate(context.Background(), server); r.Error == "" {
		t.Fatal("the connect-time update went ahead")
	}
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("updated %v", got)
	}
}

// The connect-time update follows the policy on disk, not the one the daemon
// started with.
func TestConnectTimeUpdateFollowsThePolicyOnDisk(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	if _, err := ModifyConfig(ta.ConfigDir, func(cfg *Config) error {
		cfg.Updates.Policy = update.PolicyNotifyOnly
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	server, err := ta.GetServer("old")
	if err != nil {
		t.Fatal(err)
	}
	if r := ta.applyAgentUpdate(context.Background(), server); r.Error == "" {
		t.Fatal("the connect-time update went ahead under notify-only")
	}
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("updated %v", got)
	}
}

// FND-0251: nobody asked for an automatic update, so no operator is named.
func TestAgentUpdatesAreAuditedByWhoeverStartedThem(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"bad": "v2.5.0", "good": "v2.5.0"})
	ta.Config.Operator = "ops"
	ta.onApply = func(server string, _ proto.UpdateApplyPayload) (proto.Envelope, bool) {
		return proto.Envelope{Error: &proto.Error{Code: "update_failed", Message: "no space"}}, server == "bad"
	}
	check := func(action, server, operator, trigger string) {
		t.Helper()
		entries := auditEntries(t, ta.App, action)
		if len(entries) == 0 {
			t.Fatalf("no %s entry", action)
		}
		last := entries[len(entries)-1]
		if last.Target != server || last.Operator != operator || strings.Contains(last.Details, "trigger=") != (trigger != "") ||
			!strings.Contains(last.Details, trigger) {
			t.Fatalf("%s entry = %+v, want %s by %s (%s)", action, last, server, operator, trigger)
		}
	}
	sync := func(server string, opts AgentSyncOptions) {
		t.Helper()
		if _, err := ta.RunAgentSync(context.Background(), []string{server}, opts); err != nil {
			var partial *PartialFailureError
			if !errors.As(err, &partial) {
				t.Fatal(err)
			}
		}
	}
	sync("bad", AgentSyncOptions{Trigger: "daemon", Auto: true})
	check("agent.update.failed", "bad", "system", "trigger=daemon")
	sync("good", AgentSyncOptions{Trigger: "helper", Auto: true})
	check("agent.update.apply", "good", "system", "trigger=helper")
	sync("bad", AgentSyncOptions{Trigger: "manual"})
	check("agent.update.failed", "bad", "ops", "")
}

// FND-0422: a panic over one agent's reply fails that server only, and one in
// the progress callback fails none.
func TestAgentSyncContainsPanics(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"a": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0"})
	ta.onApply = func(server string, _ proto.UpdateApplyPayload) (proto.Envelope, bool) {
		if server == "b" {
			panic("bad reply")
		}
		return proto.Envelope{}, false
	}
	result, err := ta.SyncAgent(context.Background(), nil, func(p SyncAgentProgress) {
		if p.Server == "c" {
			panic("bad callback")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Synced != 2 || result.Failed != 1 || len(result.Agents) != 3 {
		t.Fatalf("result = %+v", result)
	}
	if r := result.Agents[1]; r.Server != "b" || !strings.Contains(r.Error, "bad reply") {
		t.Fatalf("result of b = %+v", r)
	}
	if entries := auditEntries(t, ta.App, "agent.update.failed"); len(entries) != 1 || entries[0].Target != "b" {
		t.Fatalf("audit = %+v", entries)
	}
}

// FND-0423: servers not reached before an interruption were not updated and
// did not fail.
func TestInterruptedRolloutsLeaveTheRestAlone(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	agents := map[string]string{"a": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0"}
	noFailures := func(ta *agentSyncTestApp) {
		t.Helper()
		if entries := auditEntries(t, ta.App, "agent.update.failed"); len(entries) != 0 {
			t.Fatalf("failures audited for servers that were left alone: %+v", entries)
		}
	}

	ta := newAgentSyncTestApp(t, agents)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := ta.SyncAgent(ctx, nil, nil)
	if !errors.Is(err, context.Canceled) || len(result.NotStarted) != 3 || result.Failed != 0 || len(result.Agents) != 0 {
		t.Fatalf("SyncAgent() = %+v, %v", result, err)
	}
	noFailures(ta)

	// Interrupted during the first agent of `update apply`.
	ta = newAgentSyncTestApp(t, agents)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	ta.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		return update.ApplyResult{Version: "v2.5.1", Applied: true}, nil
	}
	ta.onApply = func(string, proto.UpdateApplyPayload) (proto.Envelope, bool) {
		cancel()
		return proto.Envelope{}, false
	}
	applied, err := ta.ApplyFleetUpdate(ctx, nil, false, false)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "controller was updated to v2.5.1") {
		t.Fatalf("ApplyFleetUpdate() error = %v", err)
	}
	if applied.Attempted != 1 || applied.Succeeded != 1 || strings.Join(applied.NotStarted, " ") != "b c" || !applied.Controller.Applied {
		t.Fatalf("ApplyFleetUpdate() = %+v", applied)
	}
	noFailures(ta)

	// An automatic run, interrupted before its canary: nothing is blamed on
	// the canary.
	ta = newAgentSyncTestApp(t, agents)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	fetch := fetchAgentSyncManifest
	fetchAgentSyncManifest = func(c context.Context, url string) (update.Manifest, error) {
		cancel()
		return fetch(c, url)
	}
	auto, err := ta.RunAgentSync(ctx, nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if !errors.Is(err, context.Canceled) || len(auto.NotStarted) != 3 || auto.Failed != 0 {
		t.Fatalf("RunAgentSync() = %+v, %v", auto, err)
	}
	if state := ReadAgentSyncState(ta.ConfigDir); state.LastSkipped != 3 || strings.Contains(state.LastError, "canary") {
		t.Fatalf("state = %+v", state)
	}
	noFailures(ta)
}

// writeRollbackFixture sets up a controller binary at bin with the state and
// backup its last update left behind.
func writeRollbackFixture(t *testing.T, configDir, bin string) {
	t.Helper()
	backup := filepath.Join(configDir, "backups", "updates", filepath.Base(bin)+".20260101T000000.000000000Z.bak")
	state, err := json.Marshal(map[string]string{
		"executable_path": bin, "backup_path": backup, "previous_version": "v1.0.0", "applied_version": "v2.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		bin: "current", backup: "previous", filepath.Join(configDir, "data", "update-rollback.json"): string(state),
	} {
		if err := os.WriteFile(path, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// FND-0424: the binary is restored whether or not the audit entry is written.
func TestRollbackUpdateSurvivesAFailedAuditEntry(t *testing.T) {
	app := newDashboardTestApp(t)
	bin := filepath.Join(t.TempDir(), "fleet")
	writeRollbackFixture(t, app.ConfigDir, bin)
	app.ExecutablePath = bin
	broken := filepath.Join(t.TempDir(), "audit.log")
	breakPath(t, broken)
	app.AuditLog = logs.NewAuditLog(broken)
	result, err := app.RollbackUpdate()
	if err != nil {
		t.Fatalf("RollbackUpdate() error = %v", err)
	}
	if !result.Restored || !strings.Contains(result.Note, "audit log") {
		t.Fatalf("result = %+v", result)
	}
	if data, err := os.ReadFile(bin); err != nil || string(data) != "previous" {
		t.Fatalf("binary = %q, %v", data, err)
	}
}
