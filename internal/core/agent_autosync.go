// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// Agent auto-sync updates managed agents that are older than the controller to
// the release the update channel serves, without the operator having to
// remember `fleet sync-agent`. It replaces and restarts agents only when
// updates.policy is auto-update: with notify-only or disabled an automatic run
// touches no agent, and out-of-date agents are only reported. Its own switch
// (`fleet sync-agent auto off`, or `updates.agent_auto_sync = false`) turns it
// off under any policy. Every run is canary-gated: the first agent that needs
// the update is updated alone and must come back on the new version before
// the others are touched, and a failed canary holds the rest back until the
// next run. Two things start a run:
//
//   - the background helper (helper.go), whose "agent-sync" task checks every
//     few minutes whether the last run started more than
//     AgentAutoSyncInterval ago, claims the slot and runs it; it leaves the
//     work to the daemon while one runs;
//   - the daemon (`fleet start`), which checks the same schedule itself and also
//     syncs an agent that connects running an older version.
//
// Both share data/agent-sync.json, so between them a fleet is synced about once
// an hour no matter how it is used. A run lock (data/agent-sync.lock) keeps the
// helper, daemon, `fleet sync-agent`, `fleet agent update` and `fleet update
// apply` from rolling out agents at the same time, and a per-server lock
// (data/agent-update/) keeps any two update.apply requests for one agent apart.
// (Older releases launched `fleet sync-agent --background` from every command
// instead; that entry point still works.)

// AgentAutoSyncInterval is how often agents are synced automatically.
const AgentAutoSyncInterval = time.Hour

const (
	// agentAutoSyncRunTimeout bounds one automatic run, so a hung agent can't
	// keep the run lock (and the background process) forever.
	agentAutoSyncRunTimeout = 30 * time.Minute
	// agentSyncLogRotateBytes rotates agent-sync.log to agent-sync.log.1.
	agentSyncLogRotateBytes = 5 << 20
	// agentAutoSyncClockSkew lets a run whose recorded start lies this far in
	// the future (the clock was set back) count as due instead of never.
	agentAutoSyncClockSkew = 5 * time.Minute
)

// Daemon schedule, variables so tests can shorten them.
var (
	// agentAutoSyncStartDelay gives reverse agents time to reconnect and report
	// their versions before the daemon's first check.
	agentAutoSyncStartDelay = time.Minute
	// agentAutoSyncPollInterval is how often the daemon checks whether a run is
	// due. Checking more often than the interval means a run started by a CLI
	// command resets the daemon's schedule too.
	agentAutoSyncPollInterval = 5 * time.Minute
	// agentConnectSyncDebounce collects agents that connect close together
	// (a daemon restart, a network blip) into a single run.
	agentConnectSyncDebounce = 15 * time.Second
	// agentAutoSyncCanaryWait is how long an automatic run waits for its
	// canary to come back on the new version, polling every
	// agentAutoSyncCanaryPoll.
	agentAutoSyncCanaryWait = 3 * time.Minute
	agentAutoSyncCanaryPoll = 5 * time.Second
	// fetchAgentSyncManifest reads the release manifest an automatic run
	// takes its target version from.
	fetchAgentSyncManifest = update.Fetch
)

// agentAutoSyncCanary is how many agents an automatic run updates, and sees
// come back, before it updates the rest.
const agentAutoSyncCanary = 1

// agentAutoSyncManifestTimeout bounds the manifest fetch of an automatic run.
const agentAutoSyncManifestTimeout = time.Minute

// ErrAgentSyncBusy reports that another agent sync holds the run lock.
var ErrAgentSyncBusy = errors.New("another agent sync is already running")

// ErrAgentAutoSyncOff reports that automatic agent sync is turned off.
var ErrAgentAutoSyncOff = errors.New("agent auto-sync is off (turn it on with `fleet sync-agent auto on`)")

// ErrAgentAutoUpdatePolicy reports that updates.policy does not allow Fleet to
// replace and restart agents on its own.
var ErrAgentAutoUpdatePolicy = errors.New("agents are not updated automatically unless updates.policy is auto-update; out-of-date agents are only reported (update them with `fleet sync-agent` or `fleet agent update`)")

// AgentAutoSyncEnabled reports whether automatic agent sync is on: it is unless
// the operator turned it off. Whether it may update agents also depends on
// updates.policy; see AgentAutoUpdateAllowed.
func (u UpdateConfig) AgentAutoSyncEnabled() bool {
	return u.AgentAutoSync == nil || *u.AgentAutoSync
}

// AgentAutoUpdateAllowed reports whether Fleet may replace and restart agents
// without an operator command: auto-sync is on and updates.policy is
// auto-update. notify-only and disabled (and an unset or unknown policy) only
// report out-of-date agents.
func (u UpdateConfig) AgentAutoUpdateAllowed() bool {
	return u.AgentAutoSyncEnabled() && u.Policy == update.PolicyAutoUpdate
}

// agentAutoUpdateGate is the check automatic agent updates make first (hourly
// runs and the daemon's connect-time runs): nil when allowed,
// otherwise ErrAgentAutoSyncOff or
// ErrAgentAutoUpdatePolicy. It reads config.toml, so a long-running daemon
// follows `fleet sync-agent auto off` or a policy change without a restart.
// When the file cannot be loaded nobody can tell whether updates are still
// wanted, so none is made: the error is then the load error.
func (a *App) agentAutoUpdateGate() error {
	cfg, err := LoadConfig(ConfigPath(a.ConfigDir))
	if err != nil {
		return fmt.Errorf("agents are not updated automatically while the config cannot be loaded: %w", err)
	}
	switch {
	case !cfg.Updates.AgentAutoSyncEnabled():
		return ErrAgentAutoSyncOff
	case !cfg.Updates.AgentAutoUpdateAllowed():
		policy := string(cfg.Updates.Policy)
		if policy == "" {
			policy = "unset"
		}
		return fmt.Errorf("%w (updates.policy is %s)", ErrAgentAutoUpdatePolicy, policy)
	}
	return nil
}

// agentAutoSyncSkip reports whether err from an automatic run means the run
// did not happen (and why is not a failure).
func agentAutoSyncSkip(err error) bool {
	return errors.Is(err, ErrAgentSyncBusy) || errors.Is(err, ErrAgentAutoSyncOff) || errors.Is(err, ErrAgentAutoUpdatePolicy)
}

// AgentAutoSyncSupported reports whether this build syncs agents automatically.
// A dev build has no release to sync agents to, so it never does.
func AgentAutoSyncSupported() bool {
	v := strings.TrimSpace(version.Version)
	return v != "" && v != "dev" && version.Canonical(v) != ""
}

// AgentSyncStatePath is where the auto-sync schedule and last result are kept.
func AgentSyncStatePath(configDir string) string {
	return filepath.Join(configDir, "data", "agent-sync.json")
}

// AgentSyncLogPath is where background agent syncs write their output.
func AgentSyncLogPath(configDir string) string {
	return filepath.Join(configDir, "logs", "agent-sync.log")
}

func agentSyncRunLockPath(configDir string) string {
	return filepath.Join(configDir, "data", "agent-sync.lock")
}

func agentSyncStateLockPath(configDir string) string {
	return filepath.Join(configDir, "data", "agent-sync.state.lock")
}

// AgentSyncState is data/agent-sync.json.
type AgentSyncState struct {
	// LastStartedAt is when the last run was claimed; the next automatic run is
	// due AgentAutoSyncInterval after it.
	LastStartedAt  time.Time `json:"last_started_at"`
	LastFinishedAt time.Time `json:"last_finished_at,omitempty"`
	// LastTrigger is what started the last run: "helper", "daemon",
	// "connect", "manual", or "cli" (`fleet sync-agent --background`, which
	// older releases started from every command).
	LastTrigger     string   `json:"last_trigger,omitempty"`
	LastSynced      int      `json:"last_synced"`
	LastUpToDate    int      `json:"last_up_to_date"`
	LastFailed      int      `json:"last_failed"`
	LastSkipped     int      `json:"last_skipped"`
	LastError       string   `json:"last_error,omitempty"`
	LastFailedNames []string `json:"last_failed_servers,omitempty"`
	// Pending maps a server whose new agent was delivered but can't be
	// activated unattended (Windows, macOS) to the version it was delivered
	// (older releases: the controller's version). Automatic runs skip it until
	// that target changes, rather than re-delivering the same binary every
	// hour; it is dropped once the agent reports the new version.
	Pending map[string]string `json:"pending,omitempty"`
	// CanaryFailed maps the servers that did not take an update as the canary to its
	// version (see canaryOrder).
	CanaryFailed map[string]string `json:"canary_failed,omitempty"`
}

// ReadAgentSyncState returns the stored state, or a zero state when there is
// none (or it is unreadable — the next run rewrites it).
func ReadAgentSyncState(configDir string) AgentSyncState {
	var state AgentSyncState
	if data, err := fsx.ReadFile(AgentSyncStatePath(configDir)); err == nil { // fixed file inside the controller's own config dir
		_ = json.Unmarshal(data, &state)
	}
	return state
}

// AgentAutoSyncDue reports whether the next automatic run is due at now.
func AgentAutoSyncDue(state AgentSyncState, now time.Time) bool {
	elapsed := now.Sub(state.LastStartedAt)
	return elapsed >= AgentAutoSyncInterval || elapsed < -agentAutoSyncClockSkew
}

// claimAgentAutoSync records a run as started now when one is due, and reports
// whether it did. The check and the write happen under a lock, so when several
// fleet commands (and the daemon) race, exactly one of them starts the run.
//
// A claim that could not be saved is no claim: without the new time on disk
// every later poll would start another run.
func claimAgentAutoSync(configDir, trigger string, now time.Time) (bool, error) {
	claimed := false
	err := updateAgentSyncState(configDir, func(state *AgentSyncState) bool {
		if !AgentAutoSyncDue(*state, now) {
			return false
		}
		state.LastStartedAt = now.UTC()
		state.LastTrigger = trigger
		claimed = true
		return true
	})
	if err != nil {
		return false, fmt.Errorf("save the agent sync schedule: %w", err)
	}
	return claimed, nil
}

// updateAgentSyncState applies fn to the stored state under the state lock and
// writes it back when fn reports a change.
func updateAgentSyncState(configDir string, fn func(*AgentSyncState) bool) error {
	return withAdvisoryFileLock(agentSyncStateLockPath(configDir), func() error {
		state := ReadAgentSyncState(configDir)
		if !fn(&state) {
			return nil
		}
		return writeAgentSyncState(configDir, state)
	})
}

// writeAgentSyncState replaces the state file atomically (temp file + rename).
func writeAgentSyncState(configDir string, state AgentSyncState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	path := AgentSyncStatePath(configDir)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-sync-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsx.Replace(tmpPath, path)
}

// AgentSyncRunning reports whether an agent sync currently holds the run lock.
func AgentSyncRunning(configDir string) bool {
	file, err := os.OpenFile(agentSyncRunLockPath(configDir), os.O_RDWR, 0) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return false
	}
	defer func() { _ = fsx.Unlock(file) }()
	acquired, err := fsx.TryLock(file)
	return err == nil && !acquired
}

// acquireAgentSyncLock takes the run lock. Without wait it fails with
// ErrAgentSyncBusy when another sync holds it; with wait it calls onWait once
// and blocks until the lock is free or ctx ends.
func acquireAgentSyncLock(ctx context.Context, configDir string, wait bool, onWait func()) (func(), error) {
	return acquireFileRunLock(ctx, agentSyncRunLockPath(configDir), wait, onWait)
}

// acquireFileRunLock takes the advisory lock on path (created owner-only)
// for as long as an operation runs, with acquireAgentSyncLock's wait rules.
// The lock is per open file, so two holders in one process exclude each other
// too.
func acquireFileRunLock(ctx context.Context, path string, wait bool, onWait func()) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed lock file inside the controller's own config dir
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", filepath.Base(path), err)
	}
	waited := false
	for {
		acquired, err := fsx.TryLock(file)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("acquire lock %s: %w", filepath.Base(path), err)
		}
		if acquired {
			return func() { _ = fsx.Unlock(file) }, nil
		}
		if !wait {
			_ = file.Close()
			return nil, ErrAgentSyncBusy
		}
		if !waited && onWait != nil {
			onWait()
		}
		waited = true
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// AgentSyncOptions controls RunAgentSync.
type AgentSyncOptions struct {
	// Trigger is recorded in the state and audit log: "manual", "helper",
	// "cli", "daemon" or "connect".
	Trigger string
	// Auto applies the automatic-run rules: refuse unless auto-sync is on and
	// updates.policy is auto-update; touch only agents known to be older than
	// both the controller and the release the channel serves (skipping
	// unobserved agents, agents awaiting activation of a delivered update, and
	// reverse agents this process can't reach); and update one canary first,
	// holding the rest back unless it comes back on the new version.
	Auto bool
	// Wait blocks for a sync already in progress instead of failing with
	// ErrAgentSyncBusy; OnWait is called once if it has to.
	Wait   bool
	OnWait func()
	// Progress streams per-server status (see SyncAgent).
	Progress func(SyncAgentProgress)
}

// RunAgentSync is SyncAgent under the run lock, recording the result in the
// auto-sync state. A manual full-fleet run also restarts the automatic
// schedule, since it just did the same work.
//
// A manual run in which some servers failed returns the result with a
// *PartialFailureError. An automatic run reports failures only in the result
// and the state: its error means the run itself failed or did not happen.
func (a *App) RunAgentSync(ctx context.Context, serverNames []string, opts AgentSyncOptions) (FleetSyncAgentResult, error) {
	if opts.Auto {
		if !AgentAutoSyncSupported() {
			return FleetSyncAgentResult{}, fmt.Errorf("agent auto-sync is not available in a %q build", version.Version)
		}
		if err := a.agentAutoUpdateGate(); err != nil {
			return FleetSyncAgentResult{}, err
		}
	}
	release, err := acquireAgentSyncLock(ctx, a.ConfigDir, opts.Wait, opts.OnWait)
	if err != nil {
		return FleetSyncAgentResult{}, err
	}
	defer release()

	started := time.Now().UTC()
	if !opts.Auto {
		result, err := a.SyncAgent(ctx, serverNames, opts.Progress)
		a.recordAgentSync(opts, serverNames, started, result, agentSyncRunInfo{target: version.Canonical(version.Version)}, err)
		if err == nil && result.Failed > 0 {
			err = syncPartialFailure(result)
		}
		return result, err
	}

	pending := ReadAgentSyncState(a.ConfigDir).Pending
	plan, err := a.autoSyncTargets(ctx, serverNames, pending)
	if err != nil {
		a.recordAgentSync(opts, serverNames, started, FleetSyncAgentResult{}, agentSyncRunInfo{}, err)
		return FleetSyncAgentResult{}, err
	}
	info := agentSyncRunInfo{target: plan.want, skipped: plan.skipped}
	if len(plan.targets) == 0 && len(plan.unreadable) == 0 {
		result := FleetSyncAgentResult{ControllerVersion: version.Canonical(version.Version), Agents: []SyncAgentResult{}}
		a.recordAgentSync(opts, serverNames, started, result, info, nil)
		return result, nil
	}
	result, held := a.autoSyncRollout(ctx, plan, agentUpdateRun{trigger: opts.Trigger}, opts.Progress)
	info.held = held
	err = result.stopped(ctx)
	a.recordAgentSync(opts, serverNames, started, result, info, err)
	return result, err
}

// syncPartialFailure is the error for a manual sync in which some servers
// failed.
func syncPartialFailure(result FleetSyncAgentResult) *PartialFailureError {
	failed := make([]string, 0, result.Failed)
	for _, r := range result.Agents {
		if r.Error != "" {
			failed = append(failed, r.Server)
		}
	}
	return &PartialFailureError{
		Operation:    "agent sync",
		Failed:       failed,
		Total:        len(result.Agents),
		AnySucceeded: result.Synced+result.AlreadyUpToDate > 0,
	}
}

// autoSyncPlan is what an automatic run will do.
type autoSyncPlan struct {
	// want is the version the channel serves, which update.apply installs.
	want       string
	targets    []ServerRecord
	unreadable []UnreadableServerRecord
	skipped    int
}

// autoSyncTargets picks the servers an automatic run updates, and counts the
// ones it leaves alone. Only an agent older than the controller is a
// candidate, and only one older than the release the channel serves is a
// target: update.apply installs that release, so an agent already on it would
// get a no-op request every hour forever. The manifest is read only when
// there is a candidate; when it cannot be read the run fails and no agent is
// touched.
func (a *App) autoSyncTargets(ctx context.Context, serverNames []string, pending map[string]string) (autoSyncPlan, error) {
	var plan autoSyncPlan
	var servers []ServerRecord
	if len(serverNames) == 0 {
		all, unreadable, err := a.ListServerRecords()
		if err != nil {
			return plan, err
		}
		servers, plan.unreadable = all, unreadable
	}
	for _, name := range serverNames {
		// A queued server may have been removed since; skip it rather than
		// failing the run for the others.
		if server, err := a.GetServer(name); err == nil {
			servers = append(servers, server)
		}
	}
	controller := version.Canonical(version.Version)
	var candidates []ServerRecord
	for _, server := range servers {
		have := version.Canonical(strings.TrimSpace(server.Observed.AgentVersion))
		// Never observed (nothing known to fix), already current, or newer
		// than the controller (the controller is what needs updating).
		if have != "" && isNewerVersion(controller, have) {
			candidates = append(candidates, server)
		}
	}
	if len(candidates) == 0 {
		plan.want = controller
		return plan, nil
	}
	want, err := a.agentSyncChannelVersion(ctx)
	if err != nil {
		return plan, err
	}
	plan.want = want

	// Reverse agents are reached through the daemon. Without one, this process
	// can't reach them, and trying would only log a failure every hour.
	_, isDaemon := daemonApps.Load(a)
	reverseReachable := isDaemon || a.ReverseRPCContext != nil || a.ReverseRPC != nil ||
		DaemonStatus(a.ConfigDir, a.Config.Runtime.ControlAddress).Running

	for _, server := range candidates {
		have := version.Canonical(strings.TrimSpace(server.Observed.AgentVersion))
		switch {
		case !isNewerVersion(want, have):
			// Already on the release the channel serves: nothing to install.
			continue
		case pending[server.Name] == want:
			plan.skipped++ // delivered; waiting for a restart to activate it
		case server.Mode == transport.ModeReverse && !reverseReachable:
			plan.skipped++
		default:
			plan.targets = append(plan.targets, server)
		}
	}
	return plan, nil
}

// agentSyncChannelVersion returns the version the configured channel serves.
func (a *App) agentSyncChannelVersion(ctx context.Context) (string, error) {
	channel := strings.TrimSpace(a.Config.Updates.Channel)
	if channel == "" {
		channel = "stable"
	}
	ctx, cancel := context.WithTimeout(ctx, agentAutoSyncManifestTimeout)
	defer cancel()
	manifest, err := fetchAgentSyncManifest(ctx, a.Config.ManifestURL)
	if err != nil {
		return "", fmt.Errorf("read the release manifest: %w", err)
	}
	info, ok := manifest.Channels[channel]
	if !ok {
		return "", fmt.Errorf("channel %q is not in the release manifest", channel)
	}
	want := version.Canonical(info.Version)
	if want == "" {
		return "", fmt.Errorf("the release manifest serves an invalid version %q on channel %q", info.Version, channel)
	}
	return want, nil
}

// autoSyncRollout updates plan's targets behind the canary gate and returns
// the result and the servers a failed canary held back. When ctx ends, the
// servers not reached are the result's NotStarted instead.
func (a *App) autoSyncRollout(ctx context.Context, plan autoSyncPlan, run agentUpdateRun, progress func(SyncAgentProgress)) (FleetSyncAgentResult, []string) {
	byName := make(map[string]ServerRecord, len(plan.targets))
	names := make([]string, 0, len(plan.targets))
	for _, server := range plan.targets {
		byName[server.Name] = server
		names = append(names, server.Name)
	}
	sort.Strings(names)
	names = canaryOrder(names, ReadAgentSyncState(a.ConfigDir).CanaryFailed, plan.want)
	var notStarted []string
	outcome, _ := RunCanaryRollout(CanaryRollout{
		Servers: names,
		Canary:  agentAutoSyncCanary,
		Update: func(batch []string, _ bool) ([]SyncAgentResult, error) {
			records := make([]ServerRecord, 0, len(batch))
			for _, name := range batch {
				records = append(records, byName[name])
			}
			synced := a.syncAgentRecords(ctx, records, nil, plan.want, run, progress)
			byResult := make(map[string]SyncAgentResult, len(synced.Agents))
			for _, r := range synced.Agents {
				byResult[r.Server] = r
			}
			results := make([]SyncAgentResult, 0, len(batch))
			var failed []string
			notStarted = append(notStarted, synced.NotStarted...)
			for _, name := range batch {
				r, started := byResult[name]
				if !started {
					continue
				}
				// An unreachable canary is not held against the release:
				// RunCanaryRollout tries the next server instead.
				if r.Error != "" && !r.NotSent {
					failed = append(failed, name)
				}
				results = append(results, r)
			}
			if len(failed) > 0 {
				return results, fmt.Errorf("%d agent update(s) failed: %s", len(failed), strings.Join(failed, ", "))
			}
			return results, synced.stopped(ctx)
		},
		Verify: func(_ []string, results []SyncAgentResult) error {
			var failed []string
			for i := range results {
				r := &results[i]
				if r.Error != "" || !r.Updated || !r.RestartHandled {
					continue
				}
				if err := a.waitForAgentVersion(ctx, r.Server, r.AgentVersion); err != nil {
					a.markCanaryFailed(byName[r.Server], r, err)
					failed = append(failed, r.Server)
				}
			}
			if len(failed) > 0 {
				return fmt.Errorf("canary %s did not come back on the new agent version", strings.Join(failed, ", "))
			}
			return nil
		},
	})
	// A record that cannot be read is a server this run could not update.
	unreadable := a.syncAgentRecords(ctx, nil, plan.unreadable, plan.want, run, progress)
	outcome.Results = append(outcome.Results, unreadable.Agents...)

	result := FleetSyncAgentResult{
		ControllerVersion: version.Canonical(version.Version),
		Agents:            make([]SyncAgentResult, 0, len(outcome.Results)),
	}
	for _, r := range outcome.Results {
		result.Agents = append(result.Agents, r)
		switch {
		case r.Error != "":
			result.Failed++
		case r.AlreadySynced:
			result.AlreadyUpToDate++
		default:
			result.Synced++
		}
	}
	sort.Slice(result.Agents, func(i, j int) bool { return result.Agents[i].Server < result.Agents[j].Server })
	if ctx.Err() != nil {
		result.NotStarted = append(notStarted, outcome.Held...)
		sort.Strings(result.NotStarted)
		return result, nil
	}
	return result, outcome.Held
}

// canaryOrder puts names in the order in which they are tried as the canary for
// version want. A server that failed as the canary is tried last: a single one that is
// broken, or hostile, must not keep an update from all others for ever. When two of
// them have failed, it is the version that is suspected: one of these stays the canary,
// and no other server is touched until it passes.
func canaryOrder(names []string, failed map[string]string, want string) []string {
	bad := func(name string) bool { return failed[name] == want }
	n := 0
	for _, name := range names {
		if bad(name) {
			n++
		}
	}
	if n == 0 {
		return names
	}
	ordered := slices.Clone(names)
	slices.SortStableFunc(ordered, func(a, b string) int {
		if bad(a) == bad(b) {
			return 0
		}
		if bad(a) == (n > 1) {
			return -1
		}
		return 1
	})
	return ordered
}

// waitForAgentVersion polls name until its agent answers a fresh probe
// reporting want, for up to agentAutoSyncCanaryWait (the update restarted it).
func (a *App) waitForAgentVersion(ctx context.Context, name, want string) error {
	deadline := time.Now().Add(agentAutoSyncCanaryWait)
	var last error
	for {
		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		hello, err := a.ProbeAgent(callCtx, name)
		cancel()
		switch {
		case err != nil:
			last = err
		case version.Canonical(hello.AgentVersion) == version.Canonical(want):
			return nil
		default:
			last = fmt.Errorf("the agent reports %s", strings.TrimSpace(hello.AgentVersion))
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("not back on %s within %s: %v", want, agentAutoSyncCanaryWait, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not back on %s: %w", want, ctx.Err())
		case <-time.After(agentAutoSyncCanaryPoll):
		}
	}
}

// markCanaryFailed records a canary that did not come back: its result fails,
// and its record goes back to the version it had, so that the next run does not
// take it for updated.
func (a *App) markCanaryFailed(server ServerRecord, r *SyncAgentResult, cause error) {
	r.Error = "canary: " + cause.Error()
	previous := server.Observed.AgentVersion
	r.AgentVersion = version.Canonical(strings.TrimSpace(previous))
	_ = a.updateExistingServer(server.Name, func(s *ServerRecord) bool {
		s.Observed.AgentVersion = previous
		s.Observed.LastError = truncateUpdateError(r.Error)
		return true
	})
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "agent.update.failed",
		Target:   server.Name,
		Operator: "system",
		Details:  r.Error,
	})
}

// agentSyncRunInfo is what recordAgentSync stores besides the result.
type agentSyncRunInfo struct {
	// target is the version the run brought agents to.
	target  string
	skipped int
	// held are the servers a failed canary kept from being updated.
	held []string
}

// recordAgentSync stores a run's outcome and audits it. Failing to record is
// not an error for the caller: the agents were synced either way.
func (a *App) recordAgentSync(opts AgentSyncOptions, serverNames []string, started time.Time, result FleetSyncAgentResult, info agentSyncRunInfo, runErr error) {
	fullFleet := len(serverNames) == 0
	want := info.target
	if want == "" {
		want = version.Canonical(version.Version)
	}
	skipped := info.skipped + len(info.held) + len(result.NotStarted)
	note := ""
	if len(info.held) > 0 {
		note = fmt.Sprintf("the canary update failed, so %d agent(s) were held back until the next run: %s",
			len(info.held), strings.Join(info.held, ", "))
	}
	_ = updateAgentSyncState(a.ConfigDir, func(state *AgentSyncState) bool {
		if fullFleet {
			if opts.Trigger == "manual" && started.After(state.LastStartedAt) {
				state.LastStartedAt = started
			}
			if state.LastTrigger == "" || opts.Trigger == "manual" {
				state.LastTrigger = opts.Trigger
			}
			state.LastFinishedAt = time.Now().UTC()
			state.LastSynced, state.LastUpToDate = result.Synced, result.AlreadyUpToDate
			state.LastFailed, state.LastSkipped = result.Failed, skipped
			state.LastError = note
			if runErr != nil {
				state.LastError = truncateUpdateError(runErr.Error())
			}
			state.LastFailedNames = nil
		}
		if state.Pending == nil {
			state.Pending = map[string]string{}
		}
		for _, r := range result.Agents {
			switch {
			case r.Error != "":
				if fullFleet {
					state.LastFailedNames = append(state.LastFailedNames, r.Server)
				}
			case r.ActivationPending:
				state.Pending[r.Server] = want
			default:
				delete(state.Pending, r.Server)
			}
		}
		for name, version := range state.CanaryFailed {
			if _, err := a.GetServer(name); version != want || err != nil {
				delete(state.CanaryFailed, name)
			}
		}
		for _, r := range result.Agents {
			switch {
			case r.Error == "":
				delete(state.CanaryFailed, r.Server)
			case len(info.held) > 0 && !r.NotSent: // the canary, as nothing else was tried
				if state.CanaryFailed == nil {
					state.CanaryFailed = map[string]string{}
				}
				state.CanaryFailed[r.Server] = want
			}
		}
		a.prunePendingAgentSync(state.Pending)
		if len(state.Pending) == 0 {
			state.Pending = nil
		}
		return true
	})

	if len(result.Agents) == 0 && runErr == nil {
		return // nothing to do is not worth an audit entry every hour
	}
	details := fmt.Sprintf("trigger=%s synced=%d up_to_date=%d failed=%d skipped=%d",
		opts.Trigger, result.Synced, result.AlreadyUpToDate, result.Failed, skipped)
	if note != "" {
		details += " note=" + truncateUpdateError(note)
	}
	if runErr != nil {
		details += " error=" + truncateUpdateError(runErr.Error())
	}
	operator := a.operator()
	if opts.Auto {
		operator = "system"
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "agent.sync",
		Target:   "fleet",
		Operator: operator,
		Details:  details,
	})
}

// prunePendingAgentSync drops pending entries for servers that were removed or
// whose agent now reports the version it was delivered (or a later one).
func (a *App) prunePendingAgentSync(pending map[string]string) {
	controller := version.Canonical(version.Version)
	for name, delivered := range pending {
		server, err := a.GetServer(name)
		if err != nil {
			delete(pending, name)
			continue
		}
		want := version.Canonical(delivered)
		if want == "" {
			want = controller
		}
		have := version.Canonical(strings.TrimSpace(server.Observed.AgentVersion))
		if have != "" && !isNewerVersion(want, have) {
			delete(pending, name)
		}
	}
}

// AgentAutoSyncStatus is what `fleet sync-agent auto status` reports.
type AgentAutoSyncStatus struct {
	Enabled bool `json:"enabled"`
	// Policy is updates.policy; AutoUpdates reports whether automatic runs
	// update agents (auto-sync on and the policy auto-update) or only report
	// them.
	Policy      update.Policy  `json:"policy"`
	AutoUpdates bool           `json:"auto_updates"`
	Supported   bool           `json:"supported"`
	Running     bool           `json:"running"`
	Interval    string         `json:"interval"`
	NextDueAt   time.Time      `json:"next_due_at"`
	LogPath     string         `json:"log_path"`
	State       AgentSyncState `json:"state"`
}

// ReadAgentAutoSyncStatus gathers the auto-sync status for configDir.
func ReadAgentAutoSyncStatus(configDir string, cfg Config) AgentAutoSyncStatus {
	state := ReadAgentSyncState(configDir)
	next := state.LastStartedAt.Add(AgentAutoSyncInterval)
	if state.LastStartedAt.IsZero() {
		next = time.Time{} // due now
	}
	return AgentAutoSyncStatus{
		Enabled:     cfg.Updates.AgentAutoSyncEnabled(),
		Policy:      cfg.Updates.Policy,
		AutoUpdates: cfg.Updates.AgentAutoUpdateAllowed(),
		Supported:   AgentAutoSyncSupported(),
		Running:     AgentSyncRunning(configDir),
		Interval:    AgentAutoSyncInterval.String(),
		NextDueAt:   next,
		LogPath:     AgentSyncLogPath(configDir),
		State:       state,
	}
}

// SetAgentAutoSync turns automatic agent sync on or off in config.toml.
func SetAgentAutoSync(configDir string, on bool) error {
	_, err := ModifyConfig(configDir, func(cfg *Config) error {
		cfg.Updates.AgentAutoSync = &on
		return nil
	})
	return err
}

// RunBackgroundAgentSync is the body of `fleet sync-agent --background`: one
// automatic run with timestamped progress written to out (the sync log). The
// background helper runs the same thing (helperAgentSync); this entry point is
// kept for older releases, which started it from every command.
func (a *App) RunBackgroundAgentSync(ctx context.Context, out io.Writer) error {
	_, _, err := a.runAutomaticAgentSync(ctx, out, "cli")
	return err
}

// runAutomaticAgentSync is one automatic, full-fleet run with timestamped
// progress written to out. A run that does not happen because auto-sync is
// off, updates.policy does not allow automatic agent updates, or another sync
// holds the lock is not an error: skipped then says why.
func (a *App) runAutomaticAgentSync(ctx context.Context, out io.Writer, trigger string) (result FleetSyncAgentResult, skipped string, err error) {
	ctx, cancel := context.WithTimeout(ctx, agentAutoSyncRunTimeout)
	defer cancel()
	logf := func(format string, args ...any) {
		fmt.Fprintf(out, "%s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
	}
	logf("agent auto-sync started (controller %s, pid %d, %s)", version.Canonical(version.Version), os.Getpid(), trigger)
	result, err = a.RunAgentSync(ctx, nil, AgentSyncOptions{
		Trigger:  trigger,
		Auto:     true,
		Progress: agentSyncProgressLogger(logf),
	})
	switch {
	case agentAutoSyncSkip(err):
		reason := err.Error()
		if errors.Is(err, ErrAgentAutoUpdatePolicy) {
			// Report only: say how many agents are behind.
			if stale, _ := a.AgentsNeedingSync(); len(stale) > 0 {
				reason += fmt.Sprintf("; %d agent(s) differ from the controller's version", len(stale))
			}
		}
		logf("agent auto-sync skipped: %s", reason)
		return result, reason, nil
	case err != nil:
		logf("agent auto-sync failed: %v", err)
		return result, "", err
	}
	logf("agent auto-sync done: %d updated/delivered, %d up to date, %d failed", result.Synced, result.AlreadyUpToDate, result.Failed)
	if state := ReadAgentSyncState(a.ConfigDir); state.LastError != "" && result.Failed > 0 {
		logf("  %s", state.LastError)
	}
	return result, "", nil
}

func agentSyncProgressLogger(logf func(string, ...any)) func(SyncAgentProgress) {
	return func(p SyncAgentProgress) {
		switch p.State {
		case "updated":
			logf("  %s: updated %s -> %s", p.Server, p.From, p.To)
		case "pending-activation":
			logf("  %s: delivered %s -> %s; restart the agent service to activate it", p.Server, p.From, p.To)
		case "uptodate":
			logf("  %s: up to date (%s)", p.Server, p.From)
		case "error":
			logf("  %s: failed: %s", p.Server, p.Err)
		}
	}
}

// openRotatingLog opens path for appending (owner-only), first moving it to
// path.1 when it is larger than rotateAt, and returns the offset new output
// starts at.
func openRotatingLog(path string, rotateAt int64) (*os.File, int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, 0, fmt.Errorf("create log directory: %w", err)
	}
	if info, err := os.Stat(path); err == nil && info.Size() > rotateAt {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return nil, 0, fmt.Errorf("open log %s: %w", path, err)
	}
	_ = f.Chmod(0o600)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("open log %s: %w", path, err)
	}
	return f, info.Size(), nil
}

// agentConnectSyncQueue collects agents the daemon saw connect with an older
// version, for runAgentAutoSync to sync together.
type agentConnectSyncQueue struct {
	mu        sync.Mutex
	queued    map[string]struct{}
	lastQueue map[string]time.Time
	kick      chan struct{}
}

// queueConnectedAgentSync asks the daemon to sync an agent that just connected
// running agentVersion. It reports false, doing nothing, when the agent is not
// older than the controller, auto-sync is off or updates.policy does not allow
// automatic agent updates (see agentAutoUpdateGate), or this App is not a
// daemon running auto-sync and no agent sync holds the run lock. Nothing else
// updates an agent because it connected. Each server is queued at most once
// per AgentAutoSyncInterval, so an agent whose update keeps failing isn't
// retried on every reconnect.
func (a *App) queueConnectedAgentSync(serverName, agentVersion string) bool {
	want := version.Canonical(version.Version)
	have := version.Canonical(strings.TrimSpace(agentVersion))
	if have == "" || !isNewerVersion(want, have) {
		return false
	}
	q := a.agentSyncQueue()
	if q == nil {
		// Outside the daemon: while an agent sync or rollout holds the run
		// lock it handles this agent. This includes a canary probe of this
		// very process reaching the old agent before its scheduled restart.
		return AgentSyncRunning(a.ConfigDir)
	}
	// The settings on disk, not the daemon's startup copy: `fleet sync-agent
	// auto off` or a policy change takes effect without a daemon restart.
	switch err := a.agentAutoUpdateGate(); {
	case agentAutoSyncSkip(err):
		return false
	case err != nil:
		return true // the config cannot be loaded: no update
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if last, ok := q.lastQueue[serverName]; ok && time.Since(last) < AgentAutoSyncInterval {
		return true // handled: already synced (or tried) recently
	}
	q.lastQueue[serverName] = time.Now()
	q.queued[serverName] = struct{}{}
	select {
	case q.kick <- struct{}{}:
	default:
	}
	return true
}

func (a *App) agentSyncQueue() *agentConnectSyncQueue {
	a.agentSyncMu.Lock()
	defer a.agentSyncMu.Unlock()
	return a.agentSyncQ
}

// agentAutoSyncStopWait bounds how long a stopping daemon waits for an agent
// sync it cancelled to wind down.
const agentAutoSyncStopWait = 5 * time.Second

// startAgentAutoSync sets up the daemon's connect queue — before the daemon
// accepts agents, so none connects unnoticed — and starts runAgentAutoSync.
// The returned func stops the loop (cancelling a run in progress), waits
// briefly for it to exit, and clears the queue.
func (a *App) startAgentAutoSync(ctx context.Context) func() {
	if !AgentAutoSyncSupported() {
		return func() {}
	}
	q := &agentConnectSyncQueue{
		queued:    map[string]struct{}{},
		lastQueue: map[string]time.Time{},
		kick:      make(chan struct{}, 1),
	}
	a.agentSyncMu.Lock()
	a.agentSyncQ = q
	a.agentSyncMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runAgentAutoSync(ctx, q)
	}()
	return func() {
		a.agentSyncMu.Lock()
		a.agentSyncQ = nil
		a.agentSyncMu.Unlock()
		cancel()
		select {
		case <-done:
		case <-time.After(agentAutoSyncStopWait):
		}
	}
}

// runAgentAutoSync is the daemon's agent auto-sync loop: an hourly full-fleet
// run on the shared schedule, plus runs for agents that connect out of date.
func (a *App) runAgentAutoSync(ctx context.Context, q *agentConnectSyncQueue) {
	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "%s agent auto-sync: "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
	}
	run := func(names []string, trigger string) {
		defer guardPanic("agent auto-sync")
		runCtx, cancel := context.WithTimeout(ctx, agentAutoSyncRunTimeout)
		defer cancel()
		result, err := a.RunAgentSync(runCtx, names, AgentSyncOptions{
			Trigger: trigger,
			Auto:    true,
			// A connect-triggered run waits out a sync in progress (which
			// started before this agent was back); the hourly one is skipped
			// if something else is already syncing.
			Wait:     trigger == "connect",
			Progress: agentSyncProgressLogger(logf),
		})
		switch {
		case agentAutoSyncSkip(err), errors.Is(err, context.Canceled):
		case err != nil:
			logf("%s run failed: %v", trigger, err)
		case len(result.Agents) > 0:
			logf("%s run: %d updated/delivered, %d up to date, %d failed", trigger, result.Synced, result.AlreadyUpToDate, result.Failed)
		}
	}
	lastProblem := ""
	checkSchedule := func() {
		err := a.agentAutoUpdateGate()
		if agentAutoSyncSkip(err) {
			return
		}
		claimed := false
		if err == nil {
			claimed, err = claimAgentAutoSync(a.ConfigDir, "daemon", time.Now())
		}
		// Polls are minutes apart; say the same thing once.
		problem := ""
		if err != nil {
			problem = err.Error()
		}
		if problem != "" && problem != lastProblem {
			logf("no scheduled run: %s", problem)
		}
		lastProblem = problem
		if claimed {
			run(nil, "daemon")
		}
	}

	poll := time.NewTimer(agentAutoSyncStartDelay)
	defer poll.Stop()
	var debounce <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			checkSchedule()
			poll.Reset(agentAutoSyncPollInterval)
		case <-q.kick:
			if debounce == nil {
				debounce = time.After(agentConnectSyncDebounce)
			}
		case <-debounce:
			debounce = nil
			q.mu.Lock()
			names := make([]string, 0, len(q.queued))
			for name := range q.queued {
				names = append(names, name)
			}
			q.queued = map[string]struct{}{}
			q.mu.Unlock()
			sort.Strings(names)
			if len(names) > 0 {
				run(names, "connect")
			}
		}
	}
}
