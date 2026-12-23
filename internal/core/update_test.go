// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestApplyFleetUpdateRollsAcrossAgentsAndKeepsFailuresIsolated(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	app.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		return update.ApplyResult{
			Channel:        "stable",
			CurrentVersion: "dev",
			Version:        "v1.2.3",
		}, nil
	}

	servers := []ServerRecord{
		{
			Name:    "ok-node",
			Address: "127.0.0.1",
			Port:    2301,
			Mode:    transport.ModeDirect,
			User:    "cenvero-agent",
			Agent: AgentInstall{
				Managed:     true,
				ServiceName: "cenvero-fleet-agent",
			},
			Observed: ServerObservation{AgentVersion: "v1.2.2"},
		},
		{
			Name:    "bad-node",
			Address: "127.0.0.1",
			Port:    2302,
			Mode:    transport.ModeDirect,
			User:    "cenvero-agent",
			Agent: AgentInstall{
				Managed:     true,
				ServiceName: "cenvero-fleet-agent",
			},
			Observed: ServerObservation{AgentVersion: "v1.2.2"},
		},
	}
	for _, server := range servers {
		if err := app.AddServer(server); err != nil {
			t.Fatalf("AddServer(%s) error = %v", server.Name, err)
		}
	}

	goodAgent := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "good_agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
		Updater: fakeAgentUpdater{result: proto.UpdateApplyResult{
			Channel:          "stable",
			CurrentVersion:   "v1.2.2",
			Version:          "v1.2.3",
			Applied:          true,
			RestartScheduled: true,
			ServiceName:      "cenvero-fleet-agent",
		}},
	}
	badAgent := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "bad_agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
		Updater:            fakeAgentUpdater{err: &agent.RPCError{Code: "download_failed", Message: "network timeout"}},
	}

	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:50000", address)
		switch address {
		case "127.0.0.1:2301":
			go func() { _ = goodAgent.ServeConn(serverConn) }()
		case "127.0.0.1:2302":
			go func() { _ = badAgent.ServeConn(serverConn) }()
		default:
			t.Fatalf("unexpected dial target %s", address)
		}
		return clientConn, nil
	}

	// One agent failed, so the rollout is a partial failure: the complete
	// result comes back with an error that makes `fleet update apply` exit 3
	// (it used to be nil, and the command exited 0).
	result, err := app.ApplyFleetUpdate(context.Background(), nil, false, false)
	var partial *PartialFailureError
	if !errors.As(err, &partial) {
		t.Fatalf("ApplyFleetUpdate() error = %v, want a *PartialFailureError", err)
	}
	if partial.ExitCode() != 3 || len(partial.Failed) != 1 || partial.Failed[0] != "bad-node" || partial.Total != 2 {
		t.Fatalf("partial failure = %+v (exit %d)", partial, partial.ExitCode())
	}
	if result.Attempted != 2 || result.Succeeded != 1 || result.Failed != 1 {
		t.Fatalf("unexpected rollout counts: %#v", result)
	}
	if len(result.Agents) != 2 {
		t.Fatalf("expected two agent results, got %d", len(result.Agents))
	}
	if result.Agents[0].Server != "bad-node" && result.Agents[1].Server != "bad-node" {
		t.Fatalf("expected bad-node result to be present: %#v", result.Agents)
	}

	okNode, err := app.GetServer("ok-node")
	if err != nil {
		t.Fatalf("GetServer(ok-node) error = %v", err)
	}
	if okNode.Observed.AgentVersion != "v1.2.3" {
		t.Fatalf("expected ok-node version to update, got %q", okNode.Observed.AgentVersion)
	}
	badNode, err := app.GetServer("bad-node")
	if err != nil {
		t.Fatalf("GetServer(bad-node) error = %v", err)
	}
	if badNode.Observed.AgentVersion == "v1.2.3" {
		t.Fatalf("expected bad-node to avoid the new target version after a failed update, got %q", badNode.Observed.AgentVersion)
	}
}

func TestApplyFleetUpdateSkipsControllerForHomebrewInstall(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	app.ExecutablePath = "/opt/homebrew/bin/fleet"
	app.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		t.Fatalf("ControllerUpdater should not run for Homebrew-managed installs")
		return update.ApplyResult{}, nil
	}

	result, err := app.ApplyFleetUpdate(context.Background(), nil, false, false)
	if err != nil {
		t.Fatalf("ApplyFleetUpdate() error = %v", err)
	}
	if result.Controller.Applied {
		t.Fatalf("expected controller update to be skipped for Homebrew install")
	}
	if result.Controller.Note == "" {
		t.Fatalf("expected Homebrew guidance note in controller result")
	}
	if result.Attempted != 0 {
		t.Fatalf("expected no agent updates without servers, got %d", result.Attempted)
	}
}

type fakeAgentUpdater struct {
	result proto.UpdateApplyResult
	err    error
}

func (f fakeAgentUpdater) Apply(context.Context, proto.UpdateApplyPayload) (agent.UpdateOperation, error) {
	if f.err != nil {
		return agent.UpdateOperation{}, f.err
	}
	return agent.UpdateOperation{Result: f.result}, nil
}

func TestApplyFleetUpdateCanTargetSubset(t *testing.T) {
	setControllerVersion(t, "v1.2.3")
	ta := newAgentSyncTestApp(t, map[string]string{"one": "v1.2.2", "two": "v1.2.2"})
	controllerUpdates := 0
	ta.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		controllerUpdates++
		return update.ApplyResult{Channel: "stable", CurrentVersion: "v1.2.2", Version: "v1.2.3"}, nil
	}

	result, err := ta.ApplyFleetUpdate(context.Background(), []string{"two"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ta.takeCalls(); len(got) != 1 || got[0] != "two" {
		t.Fatalf("updated %v, want [two]", got)
	}
	if result.Attempted != 1 || result.Succeeded != 1 || len(result.Agents) != 1 || result.Agents[0].Server != "two" || controllerUpdates != 1 {
		t.Fatalf("result = %+v after %d controller update(s)", result, controllerUpdates)
	}

	// A name that does not exist stops the command before the controller is
	// replaced.
	if _, err := ta.ApplyFleetUpdate(context.Background(), []string{"two", "missing-node"}, false, false); err == nil {
		t.Fatal("ApplyFleetUpdate() accepted a server that does not exist")
	}
	if got := ta.takeCalls(); len(got) != 0 || controllerUpdates != 1 {
		t.Fatalf("updated %v and the controller %d time(s) for a server that does not exist", got, controllerUpdates-1)
	}
}

func TestApplyFleetUpdateSkipsControllerForWinGetInstall(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	app.ExecutablePath = `C:\Users\operator\AppData\Local\Microsoft\WinGet\Packages\Cenvero.Fleet_Microsoft.Winget.Source_8wekyb3d8bbwe\fleet.exe`
	app.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		t.Fatalf("ControllerUpdater should not run for WinGet-managed installs")
		return update.ApplyResult{}, nil
	}

	result, err := app.ApplyFleetUpdate(context.Background(), nil, false, false)
	if err != nil {
		t.Fatalf("ApplyFleetUpdate() error = %v", err)
	}
	if result.Controller.Applied {
		t.Fatal("expected controller update to be skipped for WinGet install")
	}
	if !strings.Contains(result.Controller.Note, "WinGet") || !strings.Contains(result.Controller.Note, "winget upgrade") {
		t.Fatalf("expected WinGet guidance note, got %q", result.Controller.Note)
	}
	if result.Attempted != 0 {
		t.Fatalf("expected no agent updates without servers, got %d", result.Attempted)
	}
}

func TestAgentSupportsUnattendedUpdateActivation(t *testing.T) {
	t.Parallel()

	if !agentSupportsUnattendedUpdateActivation("linux") || !agentSupportsUnattendedUpdateActivation(" Linux ") {
		t.Fatal("Linux managed agents should support unattended update activation")
	}
	for _, goos := range []string{"windows", "darwin", "", "freebsd"} {
		if agentSupportsUnattendedUpdateActivation(goos) {
			t.Fatalf("%q unexpectedly supports unattended update activation", goos)
		}
	}
}

func TestWindowsAgentDeliveryPreservesObservedVersionUntilReconnect(t *testing.T) {
	originalVersion := version.Version
	version.Version = "v1.2.3"
	defer func() { version.Version = originalVersion }()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	server := ServerRecord{
		Name:    "windows-node",
		Address: "127.0.0.1",
		Port:    2310,
		Mode:    transport.ModeDirect,
		User:    "operator",
		Agent: AgentInstall{
			Managed:     true,
			ServiceName: "cenvero-fleet-agent",
		},
		Observed: ServerObservation{AgentVersion: "v1.2.2", OS: "windows"},
	}
	if err := app.AddServer(server); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}

	windowsAgent := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "windows_agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
		// The live agent is still the old binary: it says so in hello, and
		// keeps saying so until it restarts. (In-process, its version would
		// otherwise be this test's v1.2.3.)
		ReportedVersion: "v1.2.2",
		Updater: fakeAgentUpdater{result: proto.UpdateApplyResult{
			Channel:           "stable",
			CurrentVersion:    "v1.2.2",
			Version:           "v1.2.3",
			Applied:           true,
			SHA256Verified:    true,
			SignatureVerified: true,
			RestartScheduled:  false,
			ServiceName:       "cenvero-fleet-agent",
		}},
	}
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:50000", address)
		go func() { _ = windowsAgent.ServeConn(serverConn) }()
		return clientConn, nil
	}

	var progress []SyncAgentProgress
	result, err := app.SyncAgent(context.Background(), []string{server.Name}, func(update SyncAgentProgress) {
		progress = append(progress, update)
	})
	if err != nil {
		t.Fatalf("SyncAgent() error = %v", err)
	}
	if result.Synced != 1 || result.Failed != 0 || len(result.Agents) != 1 {
		t.Fatalf("unexpected sync result: %#v", result)
	}
	agentResult := result.Agents[0]
	if !agentResult.Updated || !agentResult.ActivationPending || agentResult.RestartHandled {
		t.Fatalf("expected delivered update pending activation: %#v", agentResult)
	}
	if agentResult.AgentVersion != "v1.2.2" || agentResult.WantedVersion != "v1.2.3" {
		t.Fatalf("pending result must preserve live old→target versions: %#v", agentResult)
	}
	if len(progress) != 2 || progress[1].State != "pending-activation" || progress[1].From != "v1.2.2" || progress[1].To != "v1.2.3" {
		t.Fatalf("unexpected pending-activation progress: %#v", progress)
	}
	encoded, err := json.Marshal(agentResult)
	if err != nil {
		t.Fatal(err)
	}
	jsonResult := string(encoded)
	for _, want := range []string{`"agent_version":"v1.2.2"`, `"wanted_version":"v1.2.3"`, `"activation_pending":true`} {
		if !strings.Contains(jsonResult, want) {
			t.Fatalf("pending result JSON missing %s: %s", want, jsonResult)
		}
	}

	stored, err := app.GetServer(server.Name)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Observed.AgentVersion != "v1.2.2" {
		t.Fatalf("observed live version advanced before restart/reconnect: %q", stored.Observed.AgentVersion)
	}
	if stored.Agent.UpdatedAt.IsZero() {
		t.Fatal("successful binary delivery did not record agent update time")
	}

	// The operator restarts the service: the new binary now answers.
	app.DisconnectPooledSessions()
	windowsAgent.ReportedVersion = "v1.2.3"
	session, hello, err := app.openDirectSessionContext(context.Background(), server, false)
	if err != nil {
		t.Fatalf("reconnect after activation: %v", err)
	}
	_ = session.Close()
	if hello.AgentVersion != "v1.2.3" {
		t.Fatalf("reconnected agent reported %q, want v1.2.3", hello.AgentVersion)
	}
	stored, err = app.GetServer(server.Name)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Observed.AgentVersion != "v1.2.3" {
		t.Fatalf("reconnect did not activate observed target version: %q", stored.Observed.AgentVersion)
	}
}

// `update apply --allow-downgrade` passes the flag on to the agents (it used
// to stop at the controller). An agent from before the flag still refuses; it
// is reported as too old for it, not told to pass the flag that was passed.
func TestApplyFleetUpdateDowngradeReachesAgents(t *testing.T) {
	setControllerVersion(t, "v1.2.3")
	ta := newAgentSyncTestApp(t, map[string]string{"newer": "v1.2.3", "older": "v1.2.1", "outdated": "v1.2.3"})
	ta.ControllerUpdater = func(_ context.Context, opts update.ApplyOptions) (update.ApplyResult, error) {
		if !opts.AllowDowngrade {
			t.Error("the controller update did not get AllowDowngrade")
		}
		return update.ApplyResult{Channel: "stable", CurrentVersion: "v1.2.3", Version: "v1.2.2", Applied: true}, nil
	}
	ta.onApply = func(server string, payload proto.UpdateApplyPayload) (proto.Envelope, bool) {
		if !payload.AllowDowngrade {
			t.Errorf("%s did not get allow_downgrade", server)
		}
		if server == "outdated" {
			return proto.Envelope{Error: &proto.Error{Code: "update_failed", Message: "refusing to downgrade from v1.2.3 to v1.2.2 (anti-rollback); pass --allow-downgrade to override"}}, true
		}
		return proto.Envelope{}, false
	}
	result, err := ta.ApplyFleetUpdate(context.Background(), nil, false, true)
	var partial *PartialFailureError
	if !errors.As(err, &partial) || partial.ExitCode() != 3 || len(partial.Failed) != 1 || partial.Failed[0] != "outdated" {
		t.Fatalf("err = %v, want a partial failure of outdated", err)
	}
	if got := ta.takeCalls(); len(got) != 2 {
		t.Fatalf("updated %v, want [newer older]", got)
	}
	for _, r := range result.Agents {
		if r.Server == "outdated" && !strings.Contains(r.Error, "too old to accept --allow-downgrade") {
			t.Fatalf("outdated: %+v", r)
		}
	}
	if entries := auditEntries(t, ta.App, "agent.update.apply"); len(entries) != 2 || !strings.Contains(entries[0].Details, "override=allow-downgrade") {
		t.Fatalf("audit = %+v", entries)
	}
}

// FND-0734: what the operator allowed, and the running version, reach the
// controller's updater; nothing is allowed unasked.
func TestApplyFleetUpdateForwardsItsOptions(t *testing.T) {
	for _, tc := range []struct {
		running, want       string
		unsigned, downgrade bool
	}{
		{"v1.2.3", "v1.2.3", false, false},
		{"v1.2.3", "v1.2.3", true, false},
		{"v1.2.3", "v1.2.3", false, true},
		{"dev", "", false, false},
	} {
		setControllerVersion(t, tc.running)
		ta := newAgentSyncTestApp(t, map[string]string{"one": "v1.2.2"})
		ta.head = "v1.2.3"
		var got update.ApplyOptions
		ta.ControllerUpdater = func(_ context.Context, opts update.ApplyOptions) (update.ApplyResult, error) {
			got = opts
			return update.ApplyResult{
				Channel: "stable", CurrentVersion: "v1.2.2", Version: "v1.2.3", Applied: true, BackupPath: "/backup/fleet",
				SignatureVerified: !tc.unsigned, UnsignedOverride: tc.unsigned, DowngradeOverride: tc.downgrade,
			}, nil
		}
		ta.onApply = func(_ string, payload proto.UpdateApplyPayload) (proto.Envelope, bool) {
			if payload.AllowDowngrade != tc.downgrade {
				t.Errorf("%+v: the agent got allow_downgrade=%t", tc, payload.AllowDowngrade)
			}
			return proto.Envelope{}, false
		}
		if _, err := ta.ApplyFleetUpdate(context.Background(), nil, tc.unsigned, tc.downgrade); err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if got.AllowUnsigned != tc.unsigned || got.AllowDowngrade != tc.downgrade || got.CurrentVersion != tc.want {
			t.Errorf("%+v: options = %+v", tc, got)
		}
		// The audit entry says what was verified and what was overridden.
		entries := auditEntries(t, ta.App, "update.apply")
		if len(entries) != 1 || !strings.Contains(entries[0].Details, "/backup/fleet") ||
			strings.Contains(entries[0].Details, "override=allow-unsigned") != tc.unsigned ||
			strings.Contains(entries[0].Details, "override=allow-downgrade") != tc.downgrade {
			t.Errorf("%+v: audit = %+v", tc, entries)
		}
	}
}

// After replacing the controller binary, update apply names a running daemon
// (and background console) that still runs the old one.
func TestApplyUpdateNamesARunningDaemonToRestart(t *testing.T) {
	ta := newAgentSyncTestApp(t, nil)
	// A closed control port: only the daemon lock below can count as a
	// running daemon, whatever else runs on this machine.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ta.Config.Runtime.ControlAddress = ln.Addr().String()
	_ = ln.Close()
	ta.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		return update.ApplyResult{Channel: "stable", CurrentVersion: "v1.2.2", Version: "v1.2.3", Applied: true}, nil
	}
	result, err := ta.ApplyUpdate(context.Background(), false, false)
	if err != nil || result.Note != "" {
		t.Fatalf("no daemon: note %q, err %v", result.Note, err)
	}
	daemon, err := ClaimDaemon(ta.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Release()
	result, err = ta.ApplyUpdate(context.Background(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"restart required", "the daemon", "fleet stop", "v1.2.3"} {
		if !strings.Contains(result.Note, want) {
			t.Fatalf("note %q does not mention %q", result.Note, want)
		}
	}
}

// The canary gate is picked from servers that need the update, and only a
// canary whose new agent was installed and restarted opens it: an already
// current server, or one whose update waits for a manual restart, does not
// (both used to pass the gate without any server running the new agent).
func TestCanaryRolloutPicksServersThatNeedTheUpdate(t *testing.T) {
	t.Parallel()
	needs := map[string]bool{"a-current": false, "b-pending": true, "c-restarts": true, "d-restarts": true}
	run := func(verifyErr error, servers ...string) ([][]string, CanaryRolloutOutcome, error) {
		var batches [][]string
		outcome, err := RunCanaryRollout(CanaryRollout{
			Servers:     servers,
			Canary:      1,
			NeedsUpdate: func(name string) bool { return needs[name] },
			Update: func(batch []string, canary bool) ([]SyncAgentResult, error) {
				label := "rest"
				if canary {
					label = "canary"
				}
				batches = append(batches, append([]string{label}, batch...))
				results := make([]SyncAgentResult, 0, len(batch))
				for _, name := range batch {
					r := SyncAgentResult{Server: name}
					switch {
					case !needs[name]:
						r.AlreadySynced = true
					case name == "b-pending":
						r.Updated, r.ActivationPending = true, true
					default:
						r.Updated, r.RestartHandled = true, true
					}
					results = append(results, r)
				}
				return results, nil
			},
			Verify: func([]string, []SyncAgentResult) error { return verifyErr },
		})
		return batches, outcome, err
	}

	batches, outcome, err := run(nil, "a-current", "b-pending", "c-restarts", "d-restarts")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"canary", "b-pending"}, {"canary", "c-restarts"}, {"rest", "a-current", "d-restarts"}}
	if fmt.Sprint(batches) != fmt.Sprint(want) {
		t.Fatalf("batches = %v, want %v", batches, want)
	}
	if len(outcome.Canaries) != 1 || outcome.Canaries[0] != "c-restarts" || len(outcome.Results) != 4 {
		t.Fatalf("outcome = %+v", outcome)
	}

	batches, outcome, err = run(errors.New("not back"), "a-current", "c-restarts", "d-restarts")
	if err == nil || !outcome.Aborted || fmt.Sprint(outcome.Held) != "[a-current d-restarts]" || len(batches) != 1 {
		t.Fatalf("failed canary: batches %v, outcome %+v, err %v", batches, outcome, err)
	}

	// With nothing to update, the first server still gets the gate's check.
	batches, _, err = run(nil, "a-current")
	if err != nil || fmt.Sprint(batches) != "[[canary a-current]]" {
		t.Fatalf("all current: batches %v, err %v", batches, err)
	}
}
