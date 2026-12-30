// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

// The tests that set version.Version are NOT t.Parallel: it is a package
// global other tests read.

func setControllerVersion(t *testing.T, v string) {
	t.Helper()
	orig := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = orig })
}

// agentSyncTestApp is a reverse-mode controller whose agents answer
// update.apply through a stub. windows names the servers whose update is only
// delivered (no managed restart), like a Windows agent. Its policy is
// auto-update, the release manifest serves the controller's version on its
// channel (head overrides that), and an agent whose restart was scheduled
// reports the new version to the canary probe unless it is in stuck.
type agentSyncTestApp struct {
	*App
	mu       sync.Mutex
	calls    []string
	live     map[string]string
	stuck    map[string]bool
	noop     map[string]bool
	head     string
	fetchErr error
	// onApply, when set, sees each update.apply first and may answer it.
	onApply func(server string, payload proto.UpdateApplyPayload) (reply proto.Envelope, answered bool)
}

func newAgentSyncTestApp(t *testing.T, agents map[string]string, windows ...string) *agentSyncTestApp {
	t.Helper()
	return newAgentSyncTestAppWithPolicy(t, update.PolicyAutoUpdate, agents, windows...)
}

func newAgentSyncTestAppWithPolicy(t *testing.T, policy update.Policy, agents map[string]string, windows ...string) *agentSyncTestApp {
	t.Helper()
	configDir := t.TempDir()
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: policy,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	app.Notifier = nil
	for name, ver := range agents {
		if err := app.AddServer(ServerRecord{
			Name: name, Address: "127.0.0.1", Mode: transport.ModeReverse,
			Agent:    AgentInstall{Managed: true},
			Observed: ServerObservation{AgentVersion: ver},
		}); err != nil {
			t.Fatal(err)
		}
	}
	delivered := map[string]bool{}
	for _, name := range windows {
		delivered[name] = true
	}
	ta := &agentSyncTestApp{App: app, live: map[string]string{}, stuck: map[string]bool{}, noop: map[string]bool{}}
	for name, ver := range agents {
		ta.live[name] = ver
	}
	origFetch, origWait, origPoll := fetchAgentSyncManifest, agentAutoSyncCanaryWait, agentAutoSyncCanaryPoll
	t.Cleanup(func() {
		fetchAgentSyncManifest, agentAutoSyncCanaryWait, agentAutoSyncCanaryPoll = origFetch, origWait, origPoll
	})
	agentAutoSyncCanaryWait, agentAutoSyncCanaryPoll = 300*time.Millisecond, 20*time.Millisecond
	fetchAgentSyncManifest = func(context.Context, string) (update.Manifest, error) {
		ta.mu.Lock()
		defer ta.mu.Unlock()
		if ta.fetchErr != nil {
			return update.Manifest{}, ta.fetchErr
		}
		return update.Manifest{Channels: map[string]update.ChannelInfo{"stable": {Version: ta.channelHead()}}}, nil
	}
	app.ReverseStatusLookup = func(name string) (ReverseSessionInfo, error) {
		ta.mu.Lock()
		defer ta.mu.Unlock()
		return ReverseSessionInfo{Server: name, Connected: true, Hello: proto.HelloPayload{AgentVersion: ta.live[name]}}, nil
	}
	app.ReverseRPCContext = func(_ context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		if env.Action != "update.apply" {
			return proto.Envelope{}, errors.New("unexpected action " + env.Action)
		}
		if ta.onApply != nil {
			payload, err := proto.DecodePayload[proto.UpdateApplyPayload](env.Payload)
			if err != nil {
				return proto.Envelope{}, err
			}
			if reply, answered := ta.onApply(server, payload); answered {
				return reply, nil
			}
		}
		ta.mu.Lock()
		defer ta.mu.Unlock()
		ta.calls = append(ta.calls, server)
		head := ta.channelHead()
		if ta.noop[server] {
			return proto.Envelope{Payload: proto.UpdateApplyResult{Channel: "stable", CurrentVersion: head, Version: head}}, nil
		}
		restart := !delivered[server]
		if restart && !ta.stuck[server] {
			ta.live[server] = head
		}
		return proto.Envelope{Payload: proto.UpdateApplyResult{
			Channel: "stable", CurrentVersion: agents[server], Version: head,
			Applied: true, SHA256Verified: true, SignatureVerified: true,
			RestartScheduled: restart,
		}}, nil
	}
	return ta
}

// channelHead is the version the stub manifest serves; ta.mu is held.
func (ta *agentSyncTestApp) channelHead() string {
	if ta.head != "" {
		return ta.head
	}
	return version.Version
}

func (ta *agentSyncTestApp) takeCalls() []string {
	ta.mu.Lock()
	defer ta.mu.Unlock()
	out := ta.calls
	ta.calls = nil
	sort.Strings(out)
	return out
}

func TestClaimAgentAutoSyncOncePerInterval(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	t0 := time.Date(2026, 10, 7, 10, 0, 0, 0, time.UTC)

	if !claimedAutoSync(dir, "cli", t0) {
		t.Fatal("first claim should succeed")
	}
	if claimedAutoSync(dir, "cli", t0.Add(59*time.Minute)) {
		t.Fatal("claim within the interval should fail")
	}
	if !claimedAutoSync(dir, "daemon", t0.Add(61*time.Minute)) {
		t.Fatal("claim after the interval should succeed")
	}
	if got := ReadAgentSyncState(dir).LastTrigger; got != "daemon" {
		t.Fatalf("LastTrigger = %q, want daemon", got)
	}

	// The clock went back two hours: the recorded start is in the future, which
	// must not block syncing until the clock catches up.
	if !claimedAutoSync(dir, "cli", t0.Add(-time.Hour)) {
		t.Fatal("claim with a start far in the future should succeed")
	}
}

func TestClaimAgentAutoSyncExactlyOneWinner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if claimedAutoSync(dir, "cli", now) {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Fatalf("%d concurrent claims won, want exactly 1", got)
	}
}

func TestRunAgentSyncAutoTouchesOnlyOlderAgents(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{
		"old":     "v2.5.0",
		"old-win": "v2.5.0",
		"current": "v2.5.1",
		"newer":   "v2.6.0",
		"never":   "",
	}, "old-win")

	result, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "cli", Auto: true})
	if err != nil {
		t.Fatalf("RunAgentSync: %v", err)
	}
	if got := ta.takeCalls(); len(got) != 2 || got[0] != "old" || got[1] != "old-win" {
		t.Fatalf("updated %v, want [old old-win]", got)
	}
	if result.Synced != 2 || result.Failed != 0 {
		t.Fatalf("result = %+v", result)
	}
	state := ReadAgentSyncState(ta.ConfigDir)
	if state.Pending["old-win"] != "v2.5.1" || len(state.Pending) != 1 {
		t.Fatalf("pending = %v, want only old-win awaiting v2.5.1", state.Pending)
	}
	if state.LastSynced != 2 || state.LastFinishedAt.IsZero() {
		t.Fatalf("state = %+v", state)
	}

	// Next hour: "old" now reports the new version, and old-win's delivered
	// update is still waiting for a restart, so nothing is re-sent.
	result, err = ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "cli", Auto: true})
	if err != nil {
		t.Fatalf("second RunAgentSync: %v", err)
	}
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("second run updated %v, want nothing", got)
	}
	if got := ReadAgentSyncState(ta.ConfigDir).LastSkipped; got != 1 {
		t.Fatalf("LastSkipped = %d, want 1 (old-win)", got)
	}

	// A manual run still re-delivers it.
	if _, err := ta.RunAgentSync(context.Background(), []string{"old-win"}, AgentSyncOptions{Trigger: "manual"}); err != nil {
		t.Fatalf("manual RunAgentSync: %v", err)
	}
	if got := ta.takeCalls(); len(got) != 1 || got[0] != "old-win" {
		t.Fatalf("manual run updated %v, want [old-win]", got)
	}

	// Once old-win reconnects on the new version it is no longer pending.
	server, _ := ta.GetServer("old-win")
	server.Observed.AgentVersion = "v2.5.1"
	if err := ta.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); err != nil {
		t.Fatal(err)
	}
	if p := ReadAgentSyncState(ta.ConfigDir).Pending; len(p) != 0 {
		t.Fatalf("pending = %v after activation, want none", p)
	}
}

func TestRunAgentSyncAutoRespectsOff(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	if err := SetAgentAutoSync(ta.ConfigDir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "cli", Auto: true}); !errors.Is(err, ErrAgentAutoSyncOff) {
		t.Fatalf("err = %v, want ErrAgentAutoSyncOff", err)
	}
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("updated %v while auto-sync is off", got)
	}
	// Turning it off never blocks an explicit sync.
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "manual"}); err != nil {
		t.Fatal(err)
	}
	if got := ta.takeCalls(); len(got) != 1 {
		t.Fatalf("manual run updated %v, want [old]", got)
	}
}

func TestRunAgentSyncNeverOverlaps(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	release, err := acquireAgentSyncLock(context.Background(), ta.ConfigDir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !AgentSyncRunning(ta.ConfigDir) {
		t.Fatal("AgentSyncRunning = false while the lock is held")
	}
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "cli", Auto: true}); !errors.Is(err, ErrAgentSyncBusy) {
		t.Fatalf("err = %v, want ErrAgentSyncBusy", err)
	}

	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{
			Trigger: "manual", Wait: true, OnWait: func() { close(waiting) },
		})
		done <- err
	}()
	// OnWait is called once, after the run found the lock held.
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("the run did not wait for the lock (err %v)", err)
	case <-time.After(30 * time.Second):
		t.Fatal("OnWait was not called")
	}
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("a waiting run updated %v before the lock was free", got)
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("waiting run: %v", err)
	}
	if got := ta.takeCalls(); len(got) != 1 {
		t.Fatalf("updated %v after the lock was free, want [old]", got)
	}
	// A manual full-fleet run restarts the automatic schedule.
	if AgentAutoSyncDue(ReadAgentSyncState(ta.ConfigDir), time.Now()) {
		t.Fatal("automatic run still due right after a manual full run")
	}
}

func TestQueueConnectedAgentSyncOnlyInDaemon(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, nil)
	if ta.queueConnectedAgentSync("web", "v2.5.0") {
		t.Fatal("queued outside a daemon")
	}
	q := &agentConnectSyncQueue{queued: map[string]struct{}{}, lastQueue: map[string]time.Time{}, kick: make(chan struct{}, 1)}
	ta.agentSyncQ = q
	if ta.queueConnectedAgentSync("web", "v2.5.1") || ta.queueConnectedAgentSync("web", "v2.6.0") || ta.queueConnectedAgentSync("web", "") {
		t.Fatal("queued an agent that is not older than the controller")
	}
	if !ta.queueConnectedAgentSync("web", "v2.5.0") {
		t.Fatal("did not queue an older agent")
	}
	delete(q.queued, "web")
	if !ta.queueConnectedAgentSync("web", "v2.5.0") {
		t.Fatal("a reconnect within the hour should still be reported as handled")
	}
	if _, again := q.queued["web"]; again {
		t.Fatal("re-queued an agent within the hour")
	}
}

func TestDaemonAgentAutoSyncLoop(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	origDelay, origPoll, origDebounce := agentAutoSyncStartDelay, agentAutoSyncPollInterval, agentConnectSyncDebounce
	agentAutoSyncStartDelay, agentAutoSyncPollInterval, agentConnectSyncDebounce = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		agentAutoSyncStartDelay, agentAutoSyncPollInterval, agentConnectSyncDebounce = origDelay, origPoll, origDebounce
	})

	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0", "current": "v2.5.1"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := ta.startAgentAutoSync(ctx)
	defer stop()

	waitForCalls := func(want int) []string {
		t.Helper()
		var got []string
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			got = append(got, ta.takeCalls()...)
			if len(got) >= want {
				return got
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("got calls %v, want %d", got, want)
		return nil
	}

	// The scheduled run syncs the out-of-date agent once…
	if got := waitForCalls(1); got[0] != "old" {
		t.Fatalf("scheduled run updated %v, want [old]", got)
	}
	time.Sleep(200 * time.Millisecond) // several polls: not due again for an hour
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("polls re-ran the sync: %v", got)
	}

	// …and an agent that connects out of date is synced right away.
	server, _ := ta.GetServer("current")
	server.Observed.AgentVersion = "v2.4.0"
	if err := ta.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	if !ta.queueConnectedAgentSync("current", "v2.4.0") {
		t.Fatal("daemon did not take the connected agent")
	}
	if got := waitForCalls(1); got[0] != "current" {
		t.Fatalf("connect run updated %v, want [current]", got)
	}
}

// callsInOrder returns the update.apply calls so far in the order they came.
func (ta *agentSyncTestApp) callsInOrder() []string {
	ta.mu.Lock()
	defer ta.mu.Unlock()
	out := ta.calls
	ta.calls = nil
	return out
}

// Automatic runs replace and restart agents only under updates.policy =
// auto-update: notify-only and disabled report out-of-date agents and touch
// none (they used to update them whatever the policy).
func TestRunAgentSyncAutoFollowsUpdatePolicy(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	for _, policy := range []update.Policy{update.PolicyNotifyOnly, update.PolicyDisabled} {
		t.Run(string(policy), func(t *testing.T) {
			ta := newAgentSyncTestAppWithPolicy(t, policy, map[string]string{"old": "v2.5.0"})
			if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "cli", Auto: true}); !errors.Is(err, ErrAgentAutoUpdatePolicy) {
				t.Fatalf("err = %v, want ErrAgentAutoUpdatePolicy", err)
			}
			var log bytes.Buffer
			_, skipped, err := ta.runAutomaticAgentSync(context.Background(), &log, "helper")
			if err != nil || !strings.Contains(skipped, "updates.policy is "+string(policy)) || !strings.Contains(skipped, "1 agent(s) differ") {
				t.Fatalf("background run: skipped %q, err %v", skipped, err)
			}
			// The daemon neither queues a connecting agent nor runs the schedule.
			ta.agentSyncQ = &agentConnectSyncQueue{queued: map[string]struct{}{}, lastQueue: map[string]time.Time{}, kick: make(chan struct{}, 1)}
			if ta.queueConnectedAgentSync("old", "v2.5.0") {
				t.Fatal("the daemon queued an agent update under " + string(policy))
			}
			ta.agentSyncQ = nil
			if got := ta.takeCalls(); len(got) != 0 {
				t.Fatalf("updated %v under %s", got, policy)
			}
			if st := ReadAgentAutoSyncStatus(ta.ConfigDir, ta.Config); !st.Enabled || st.AutoUpdates || st.Policy != policy {
				t.Fatalf("status = %+v", st)
			}
			// An explicit sync still updates.
			if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "manual"}); err != nil {
				t.Fatal(err)
			}
			if got := ta.takeCalls(); len(got) != 1 {
				t.Fatalf("manual run updated %v, want [old]", got)
			}
		})
	}

	// The daemon's schedule follows a policy change on disk without a restart.
	origDelay, origPoll := agentAutoSyncStartDelay, agentAutoSyncPollInterval
	agentAutoSyncStartDelay, agentAutoSyncPollInterval = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { agentAutoSyncStartDelay, agentAutoSyncPollInterval = origDelay, origPoll })
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	cfg, err := LoadConfig(ConfigPath(ta.ConfigDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Updates.Policy = update.PolicyNotifyOnly
	if err := SaveConfig(ConfigPath(ta.ConfigDir), cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := ta.startAgentAutoSync(ctx)
	time.Sleep(200 * time.Millisecond)
	stop()
	cancel()
	if got := ta.takeCalls(); len(got) != 0 || !ReadAgentSyncState(ta.ConfigDir).LastStartedAt.IsZero() {
		t.Fatalf("the daemon ran an automatic sync under notify-only: %v", got)
	}
}

// An automatic run updates one canary first and the others only once it is
// back on the new version; a canary that does not come back holds them all,
// and stays the canary on the next run.
func TestRunAgentSyncAutoCanaryGatesTheRest(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"a": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0"})
	ta.stuck["a"] = true // its new agent never comes back

	result, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if err != nil {
		t.Fatalf("RunAgentSync: %v", err)
	}
	if got := ta.callsInOrder(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("updated %v, want only the canary a", got)
	}
	if result.Failed != 1 || result.Synced != 0 || len(result.Agents) != 1 || !strings.Contains(result.Agents[0].Error, "canary") {
		t.Fatalf("result = %+v", result)
	}
	state := ReadAgentSyncState(ta.ConfigDir)
	if state.LastFailed != 1 || state.LastSkipped != 2 || !strings.Contains(state.LastError, "held back") || !strings.Contains(state.LastError, "b, c") {
		t.Fatalf("state = %+v", state)
	}
	if rec, _ := ta.GetServer("a"); rec.Observed.AgentVersion != "v2.5.0" {
		t.Fatalf("a failed canary is recorded on %q, want its old version", rec.Observed.AgentVersion)
	}

	// Next run: another one is the canary, as a alone must not hold back the others. It
	// fails, too, so the version is suspected and nothing but a is tried after that.
	ta.mu.Lock()
	ta.stuck["b"] = true
	ta.mu.Unlock()
	for i, want := range []string{"b", "a", "a"} {
		if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); err != nil {
			t.Fatal(err)
		}
		if got := ta.callsInOrder(); len(got) != 1 || got[0] != want {
			t.Fatalf("run %d updated %v, want only the canary %s", i+2, got, want)
		}
	}
	if state := ReadAgentSyncState(ta.ConfigDir); len(state.CanaryFailed) != 2 {
		t.Fatalf("state = %+v", state)
	}

	// Once the canary comes back, the rest follow it.
	ta.mu.Lock()
	ta.stuck["a"], ta.stuck["b"] = false, false
	ta.mu.Unlock()
	result, err = ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	got := ta.callsInOrder()
	if len(got) != 3 || got[0] != "a" {
		t.Fatalf("updated %v, want a first and then b and c", got)
	}
	if result.Synced != 3 || result.Failed != 0 {
		t.Fatalf("result = %+v", result)
	}
	if state := ReadAgentSyncState(ta.ConfigDir); len(state.CanaryFailed) != 0 {
		t.Fatalf("state = %+v", state)
	}
}

// One server that says it has taken an update, and never does, does not keep it from
// the others.
func TestOneBadCanaryDoesNotHoldBackTheRest(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"a": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0"})
	ta.stuck["a"] = true
	var got []string
	for range 2 {
		if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); err != nil {
			t.Fatal(err)
		}
		got = ta.callsInOrder()
	}
	if len(got) != 3 || got[0] != "b" {
		t.Fatalf("the second run updated %v, want b first and then the others", got)
	}
	for _, name := range []string{"b", "c"} {
		if rec, _ := ta.GetServer(name); rec.Observed.AgentVersion != "v2.5.1" {
			t.Errorf("%s is on %s", name, rec.Observed.AgentVersion)
		}
	}
}

// Automatic runs bring agents to the release the channel serves, which is
// what update.apply installs. An agent already on it is left alone even when
// the controller is newer (it used to get a no-op update every hour, counted
// as updated), and a no-op reply counts as up to date.
func TestRunAgentSyncAutoTargetsTheChannelRelease(t *testing.T) {
	setControllerVersion(t, "v2.6.0")
	ta := newAgentSyncTestApp(t, map[string]string{"at-head": "v2.5.1", "older": "v2.5.0"})
	ta.head = "v2.5.1"

	result, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := ta.takeCalls(); len(got) != 1 || got[0] != "older" {
		t.Fatalf("updated %v, want only [older]", got)
	}
	if result.Synced != 1 || result.Agents[0].WantedVersion != "v2.5.1" {
		t.Fatalf("result = %+v", result)
	}
	for i := 0; i < 2; i++ {
		if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); err != nil {
			t.Fatal(err)
		}
		if got := ta.takeCalls(); len(got) != 0 {
			t.Fatalf("run %d re-sent update.apply to %v", i+2, got)
		}
	}

	ta.noop["at-head"] = true
	result, err = ta.RunAgentSync(context.Background(), []string{"at-head"}, AgentSyncOptions{Trigger: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Synced != 0 || result.AlreadyUpToDate != 1 || !result.Agents[0].AlreadySynced {
		t.Fatalf("a no-op reply was counted as an update: %+v", result)
	}

	// Without the manifest the run fails and touches nothing.
	ta2 := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	ta2.fetchErr = errors.New("offline")
	if _, err := ta2.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); err == nil || !strings.Contains(err.Error(), "release manifest") {
		t.Fatalf("err = %v, want a manifest error", err)
	}
	if got := ta2.takeCalls(); len(got) != 0 {
		t.Fatalf("updated %v without a manifest", got)
	}
	if state := ReadAgentSyncState(ta2.ConfigDir); !strings.Contains(state.LastError, "offline") {
		t.Fatalf("state = %+v", state)
	}
}

// Every path that sends update.apply waits for another one to the same agent
// to finish, and a rollout holding the run lock keeps automatic runs out.
func TestAgentUpdatesOfOneServerNeverOverlap(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	release, err := acquireFileRunLock(context.Background(), agentUpdateLockPath(ta.ConfigDir, "old"), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := ta.GetServer("old")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan FleetUpdateAgentResult, 1)
	go func() {
		done <- ta.applyAgentUpdateWith(context.Background(), server, agentUpdateRun{trigger: "connect"})
	}()
	time.Sleep(300 * time.Millisecond)
	if got := ta.takeCalls(); len(got) != 0 {
		t.Fatalf("update.apply sent while another update of the agent ran: %v", got)
	}
	release()
	if r := <-done; r.Error != "" {
		t.Fatalf("applyAgentUpdate: %s", r.Error)
	}
	if got := ta.takeCalls(); len(got) != 1 {
		t.Fatalf("calls after the lock was free = %v", got)
	}

	unlock, err := ta.LockAgentRollout(context.Background(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true}); !errors.Is(err, ErrAgentSyncBusy) {
		t.Fatalf("err = %v, want ErrAgentSyncBusy while a rollout runs", err)
	}

	// `fleet update apply` waits for the rollout before it touches the
	// controller or any agent.
	server.Observed.AgentVersion = "v2.5.0"
	if err := ta.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	controllerUpdated := false
	ta.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		controllerUpdated = true
		return update.ApplyResult{Channel: "stable", Version: "v2.5.1"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := ta.ApplyFleetUpdate(ctx, nil, false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ApplyFleetUpdate during a rollout: err = %v, want it to wait", err)
	}
	if got := ta.takeCalls(); len(got) != 0 || controllerUpdated {
		t.Fatalf("update apply did not wait for the rollout: agents %v, controller %t", got, controllerUpdated)
	}

	// Outside the daemon, an agent that connects out of date during a
	// rollout (such as its own canary probe) is left to that rollout: the
	// connect path must not send a second update.apply.
	if !ta.queueConnectedAgentSync("old", "v2.5.0") {
		t.Fatal("the connect path may start its own update during a rollout")
	}
	unlock()
	if ta.queueConnectedAgentSync("old", "v2.5.0") {
		t.Fatal("claimed an agent outside the daemon with no rollout running")
	}
}

// An unreachable canary (the request never reached it) says nothing about
// the release: it is reported failed and the next server becomes the canary,
// instead of holding the whole fleet every hour.
func TestRunAgentSyncAutoSkipsAnUnreachableCanary(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"a": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0"})
	stub := ta.ReverseRPCContext
	ta.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		if server == "a" {
			return proto.Envelope{}, transport.NotSent(errors.New("reverse agent a is not connected"))
		}
		return stub(ctx, server, env)
	}
	result, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := ta.callsInOrder(); len(got) != 2 || got[0] != "b" {
		t.Fatalf("updated %v, want b as the canary and then c", got)
	}
	if result.Failed != 1 || result.Synced != 2 {
		t.Fatalf("result = %+v", result)
	}
	if state := ReadAgentSyncState(ta.ConfigDir); state.LastSkipped != 0 || strings.Contains(state.LastError, "held back") {
		t.Fatalf("state = %+v", state)
	}
}

// A manual sync in which servers failed returns the result with a partial
// failure (exit 3, or 1 when nothing succeeded); an automatic run reports
// failures only in its result.
func TestRunAgentSyncReportsPartialFailure(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0", "bad": "v2.5.0"})
	stub := ta.ReverseRPCContext
	ta.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		if server == "bad" {
			return proto.Envelope{Error: &proto.Error{Code: "download_failed", Message: "network timeout"}}, nil
		}
		return stub(ctx, server, env)
	}
	result, err := ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "manual"})
	var partial *PartialFailureError
	if !errors.As(err, &partial) || partial.ExitCode() != 3 || len(partial.Failed) != 1 || partial.Failed[0] != "bad" {
		t.Fatalf("err = %v, want a partial failure of bad", err)
	}
	if result.Synced != 1 || result.Failed != 1 || len(result.Agents) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if state := ReadAgentSyncState(ta.ConfigDir); state.LastError != "" || state.LastFailed != 1 {
		t.Fatalf("state = %+v", state)
	}
	if _, err := ta.RunAgentSync(context.Background(), []string{"bad"}, AgentSyncOptions{Trigger: "manual"}); !errors.As(err, &partial) || partial.ExitCode() != 1 {
		t.Fatalf("all failed: err = %v, want exit 1", err)
	}
	if result, err := ta.RunAgentSync(context.Background(), []string{"bad"}, AgentSyncOptions{Trigger: "daemon", Auto: true}); err != nil || result.Failed != 1 {
		t.Fatalf("automatic run: %+v, %v", result, err)
	}
}

// A server record that cannot be read is reported as a failed server by every
// fleet-wide rollout, instead of being skipped without a word.
func TestRolloutsReportUnreadableServerRecords(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"old": "v2.5.0"})
	if err := os.WriteFile(filepath.Join(ta.ConfigDir, "servers", "broken.toml"), []byte("name = = \"x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hasBroken := func(results []SyncAgentResult) bool {
		for _, r := range results {
			if r.Server == "broken" && r.Error != "" {
				return true
			}
		}
		return false
	}

	result, err := ta.SyncAgent(context.Background(), nil, nil)
	if err != nil || result.Failed != 1 || result.Synced != 1 || !hasBroken(result.Agents) {
		t.Fatalf("SyncAgent: %+v, %v", result, err)
	}
	result, err = ta.RunAgentSync(context.Background(), nil, AgentSyncOptions{Trigger: "daemon", Auto: true})
	if err != nil || result.Failed != 1 || !hasBroken(result.Agents) {
		t.Fatalf("automatic run: %+v, %v", result, err)
	}
	if state := ReadAgentSyncState(ta.ConfigDir); len(state.LastFailedNames) != 1 || state.LastFailedNames[0] != "broken" {
		t.Fatalf("state = %+v", state)
	}

	ta.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
		return update.ApplyResult{Channel: "stable", Version: "v2.5.1"}, nil
	}
	fleet, err := ta.ApplyFleetUpdate(context.Background(), nil, false, false)
	var partial *PartialFailureError
	if !errors.As(err, &partial) || len(partial.Failed) != 1 || partial.Failed[0] != "broken" || fleet.Failed != 1 || fleet.Attempted != 2 {
		t.Fatalf("ApplyFleetUpdate: %+v, %v", fleet, err)
	}
}

// claimedAutoSync is whether claimAgentAutoSync got the run.
func claimedAutoSync(dir, trigger string, now time.Time) bool {
	claimed, _ := claimAgentAutoSync(dir, trigger, now)
	return claimed
}
