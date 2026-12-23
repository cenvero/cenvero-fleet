// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

type FleetUpdateResult struct {
	Controller update.ApplyResult       `json:"controller"`
	Agents     []FleetUpdateAgentResult `json:"agents"`
	Attempted  int                      `json:"attempted"`
	Succeeded  int                      `json:"succeeded"`
	Failed     int                      `json:"failed"`
	// NotStarted lists the servers left alone because the command was
	// interrupted.
	NotStarted []string `json:"not_started,omitempty"`
}

// stoppedError is the error of a rollout that was interrupted with servers
// left to do. A caller may print only the error, so it says what was done.
func stoppedError(ctx context.Context, done string, notStarted []string) error {
	return fmt.Errorf("stopped before %d server(s) were started (%s); %s: %w",
		len(notStarted), strings.Join(notStarted, ", "), done, context.Cause(ctx))
}

// PartialFailureError is returned, with the complete result, by a command that
// works on several servers when some of them failed: `fleet update apply`,
// `fleet sync-agent` and `fleet agent update`. The caller prints the result as
// usual and then exits with ExitCode.
type PartialFailureError struct {
	// Operation names the command, e.g. "update apply".
	Operation string
	// Failed lists the servers that failed, in result order.
	Failed []string
	// Total is how many servers the command tried.
	Total int
	// AnySucceeded is set when part of the command did succeed: a server, or
	// the controller's own update.
	AnySucceeded bool
}

func (e *PartialFailureError) Error() string {
	return fmt.Sprintf("%s: %d of %d server(s) failed: %s", e.Operation, len(e.Failed), e.Total, strings.Join(e.Failed, ", "))
}

// ExitCode is the process exit status for the command: 3 when it partly
// succeeded, 1 when nothing it tried succeeded.
func (e *PartialFailureError) ExitCode() int {
	if e.AnySucceeded {
		return 3
	}
	return 1
}

type FleetUpdateAgentResult struct {
	Server            string `json:"server"`
	Channel           string `json:"channel"`
	CurrentVersion    string `json:"current_version"`
	Version           string `json:"version"`
	Applied           bool   `json:"applied"`
	SHA256Verified    bool   `json:"sha256_verified"`
	SignatureVerified bool   `json:"signature_verified"`
	RestartScheduled  bool   `json:"restart_scheduled"`
	ServiceName       string `json:"service_name,omitempty"`
	Error             string `json:"error,omitempty"`
	// NotSent marks an Error from a request that never reached the agent.
	NotSent bool `json:"-"`
}

// homebrewHintCache is data/update-available.json. CheckedAt/Latest are the
// original fields (the last SUCCESSFUL check and what it found) and keep their
// meaning, so older binaries keep reading the file correctly. The remaining
// fields are additive (older binaries ignore them): they record the last fetch
// attempt, successful or not, so a failing/unreachable manifest is retried only
// once per updateCheckInterval instead of on every command.
type homebrewHintCache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`

	AttemptedAt time.Time `json:"attempted_at,omitempty"`
	Failures    int       `json:"failures,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
}

// updateCheckInterval is how often the daemon refreshes the cached "is a newer
// release available" result — and the TTL the CLI honors for the same cache
// (including after a failed attempt), so neither hammers the CDN.
const updateCheckInterval = 10 * time.Minute

// cliUpdateCheckBudget caps the one synchronous manifest fetch a CLI command
// may make when the cache is stale: a single attempt, no retries. An offline or
// firewalled controller pays this at most once per updateCheckInterval.
const cliUpdateCheckBudget = 1500 * time.Millisecond

// daemonUpdateCheckBudget bounds the daemon's background refresh, which may use
// update.Fetch's retries since nobody is waiting on it.
const daemonUpdateCheckBudget = 30 * time.Second

// Manifest fetchers, replaceable in tests.
var (
	fetchManifestOnce  = update.FetchOnce
	fetchManifestRetry = update.Fetch
)

const (
	ansiYellow = "\033[33m"
	ansiReset  = "\033[0m"
)

// UpdateAvailable returns the latest version for the CONFIGURED channel when it is
// strictly newer than the running binary, or "" if up to date, disabled, a
// dev/unversioned build, or the manifest is unreachable. The manifest result is
// cached for updateCheckInterval (data/update-available.json); when the cache is
// stale, one single-attempt fetch bounded by cliUpdateCheckBudget refreshes it,
// and a failed attempt is recorded so the next one waits a full interval.
func UpdateAvailable(configDir, manifestURL, channel string, policy update.Policy) string {
	return updateAvailable(configDir, manifestURL, channel, policy, false)
}

// updateAvailable implements UpdateAvailable. daemon=true is the background
// refresher (runUpdateChecker): it fetches with retries and a longer budget.
func updateAvailable(configDir, manifestURL, channel string, policy update.Policy, daemon bool) string {
	if policy == update.PolicyDisabled {
		return ""
	}
	cur := strings.TrimSpace(version.Version)
	if cur == "" || cur == "dev" {
		return "" // a dev/unversioned build is never "out of date"
	}
	if strings.TrimSpace(channel) == "" {
		channel = "stable"
	}
	cacheFile := filepath.Join(configDir, "data", "update-available.json")
	var cache homebrewHintCache
	if data, err := os.ReadFile(cacheFile); err == nil { // #nosec G304 -- cache path is fixed beneath the controller data directory
		_ = json.Unmarshal(data, &cache)
	}
	due := updateCheckDue(cache, time.Now())
	if daemon {
		// The daemon's ticker already spaces its calls one interval apart, so it
		// refreshes whenever the last SUCCESS is (almost) an interval old — the
		// slack keeps tick jitter from skipping every other refresh — and it
		// keeps retrying on each tick while the manifest is unreachable.
		due = time.Since(cache.CheckedAt) > updateCheckInterval-time.Minute
	}
	if due {
		fetch, budget := fetchManifestOnce, cliUpdateCheckBudget
		if daemon {
			fetch, budget = fetchManifestRetry, daemonUpdateCheckBudget
		}
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		manifest, err := fetch(ctx, manifestURL)
		cancel()
		now := time.Now().UTC()
		cache.AttemptedAt = now
		if err == nil {
			if ch, ok := manifest.Channels[channel]; ok {
				cache.CheckedAt, cache.Latest = now, ch.Version
				cache.Failures, cache.LastError = 0, ""
			} else {
				err = fmt.Errorf("channel %q not in manifest", channel)
			}
		}
		if err != nil {
			// Keep the last known Latest (and CheckedAt): a transient failure must
			// not hide a notice we already know about.
			cache.Failures++
			cache.LastError = truncateUpdateError(err.Error())
		}
		writeUpdateCache(cacheFile, cache)
	}
	if cache.Latest != "" && isNewerVersion(cache.Latest, version.Version) {
		return cache.Latest
	}
	return ""
}

// updateCheckDue reports whether the CLI should fetch the manifest now: the last
// attempt (or, for caches written by older binaries without attempted_at, the
// last success) is older than updateCheckInterval.
func updateCheckDue(cache homebrewHintCache, now time.Time) bool {
	last := cache.AttemptedAt
	if cache.CheckedAt.After(last) {
		last = cache.CheckedAt
	}
	return now.Sub(last) > updateCheckInterval
}

func truncateUpdateError(msg string) string {
	const limit = 300
	if len(msg) > limit {
		return msg[:limit]
	}
	return msg
}

// writeUpdateCache replaces the cache file atomically (temp file + rename), so
// concurrent fleet processes never observe a torn document. Best-effort.
func writeUpdateCache(path string, cache homebrewHintCache) {
	data, err := json.Marshal(cache)
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".update-available-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}

// AgentVersionMismatch names a managed server whose last-observed agent version
// differs from this controller's version.
type AgentVersionMismatch struct {
	Server       string `json:"server"`
	AgentVersion string `json:"agent_version"`
}

// agentSupportsUnattendedUpdateActivation reports whether Fleet can replace,
// restart, and subsequently observe the managed agent without operator action.
// Windows replacement is supported, but service restart/reverification is not;
// macOS also has no managed service restart path today. Keep unattended updates
// Linux-only until those activation paths exist.
func agentSupportsUnattendedUpdateActivation(goos string) bool {
	return strings.EqualFold(strings.TrimSpace(goos), "linux")
}

// AgentsNeedingSync returns the managed servers whose last-observed agent
// version differs from the controller's, so the caller can nudge the operator
// to run `fleet sync-agent`. It reads only the versions already stored from
// prior connections — no network calls. Servers we have never observed a
// version for (empty AgentVersion) are skipped: we can't claim they're stale.
// When the controller itself is a "dev" build, every comparison is noise, so it
// returns nil. Versions compare canonically (leading-v / whitespace-insensitive).
func (a *App) AgentsNeedingSync() ([]AgentVersionMismatch, error) {
	controller := version.Canonical(version.Version)
	if version.Version == "dev" || controller == "" {
		return nil, nil
	}
	servers, err := a.ListServers()
	if err != nil {
		return nil, err
	}
	var out []AgentVersionMismatch
	for _, s := range servers {
		av := strings.TrimSpace(s.Observed.AgentVersion)
		if av == "" {
			continue
		}
		if version.Canonical(av) != controller {
			out = append(out, AgentVersionMismatch{Server: s.Name, AgentVersion: av})
		}
	}
	return out, nil
}

// UpdateNotice returns a ready-to-print update notice (with the correct upgrade
// command for the install method) when a newer release is available on the
// configured channel, or "" otherwise. When color is true it is wrapped in ANSI
// yellow.
func UpdateNotice(configDir, manifestURL, channel string, policy update.Policy, color bool) string {
	latest := UpdateAvailable(configDir, manifestURL, channel, policy)
	if latest == "" {
		return ""
	}
	msg := fmt.Sprintf("⬆  Update your fleet — Cenvero Fleet %s is available (you have %s). Upgrade with:\n     %s",
		latest, version.Canonical(version.Version), UpgradeCommand())
	if color {
		return ansiYellow + msg + ansiReset
	}
	return msg
}

// runUpdateChecker periodically refreshes the cached "newer release available"
// result on the user's configured channel, so the daemon keeps it warm and any
// CLI command (or the next dashboard render) can surface the yellow update
// notice even with no interactive activity. It logs once per newly-seen version.
func (a *App) runUpdateChecker(ctx context.Context) {
	if a.Config.Updates.Policy == update.PolicyDisabled {
		return
	}
	var lastSeen string
	check := func() {
		latest := updateAvailable(a.ConfigDir, a.Config.ManifestURL, a.Config.Updates.Channel, a.Config.Updates.Policy, true)
		if latest != "" && latest != lastSeen {
			lastSeen = latest
			_ = a.AuditLog.Append(logs.AuditEntry{
				Action:   "update.available",
				Target:   "controller",
				Operator: a.operator(),
				Details:  fmt.Sprintf("%s available on channel %q (running %s); upgrade: %s", latest, a.Config.Updates.Channel, version.Version, UpgradeCommand()),
			})
		}
	}
	check()
	ticker := time.NewTicker(updateCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

// isNewerVersion returns true only when both inputs are strict SemVer values and
// candidate has greater SemVer precedence. Malformed inputs fail closed.
func isNewerVersion(candidate, current string) bool {
	comparison, err := update.CompareSemVer(candidate, current)
	return err == nil && comparison > 0
}

func (a *App) ApplyUpdate(ctx context.Context, allowUnsigned, allowDowngrade bool) (update.ApplyResult, error) {
	apply := a.ControllerUpdater
	if apply == nil {
		apply = update.Apply
	}
	currentVersion := version.Version
	if currentVersion == "dev" {
		currentVersion = ""
	}
	result, err := apply(ctx, update.ApplyOptions{
		ManifestURL:    a.Config.ManifestURL,
		Channel:        a.Config.Updates.Channel,
		ConfigDir:      a.ConfigDir,
		ExecutablePath: a.ExecutablePath,
		CurrentVersion: currentVersion,
		AllowUnsigned:  allowUnsigned,
		AllowDowngrade: allowDowngrade,
	})
	if err != nil {
		return update.ApplyResult{}, err
	}
	if result.Applied {
		// A daemon or background console started before the update keeps
		// running the old binary (only the helper notices a replaced
		// executable and exits): say so, and how to restart them.
		if notice := a.restartRequiredNotice(result.Version); notice != "" {
			if result.Note != "" {
				result.Note += "; "
			}
			result.Note += notice
		}
		// Best-effort: the update was already applied; don't fail the call if
		// the audit log write fails (e.g. disk full after the binary replace).
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "update.apply",
			Target:   result.Version,
			Operator: a.operator(),
			Details:  result.AuditDetails(),
		})
	}
	return result, nil
}

// restartRequiredNotice names the long-running fleet processes for this config
// dir that still run the binary an update just replaced, or returns "".
func (a *App) restartRequiredNotice(newVersion string) string {
	var running, fixes []string
	if st := DaemonStatus(a.ConfigDir, a.Config.Runtime.ControlAddress); st.Running {
		name := "the daemon"
		if st.PID > 0 {
			name += fmt.Sprintf(" (pid %d)", st.PID)
		}
		running = append(running, name)
		fixes = append(fixes, "`fleet stop` then `fleet start` (or restart its service)")
	}
	if st := ReadConsole(a.ConfigDir); st.Running {
		name := "the background web console"
		if st.PID > 0 {
			name += fmt.Sprintf(" (pid %d)", st.PID)
		}
		running = append(running, name)
		fixes = append(fixes, "`fleet console stop`, then start the console again")
	}
	if len(running) == 0 {
		return ""
	}
	return fmt.Sprintf("restart required: %s still run(s) the previous version; to run %s, restart: %s",
		strings.Join(running, " and "), newVersion, strings.Join(fixes, "; "))
}

func (a *App) ApplyFleetUpdate(ctx context.Context, serverNames []string, allowUnsigned, allowDowngrade bool) (FleetUpdateResult, error) {
	// The rollout shares the run lock with `fleet sync-agent`, `fleet agent
	// update` and automatic syncs, so none of them updates agents while this
	// one does. It is taken before the controller is replaced, so a wait for
	// another sync never leaves a replaced controller with its agents not yet
	// rolled out.
	release, err := acquireAgentSyncLock(ctx, a.ConfigDir, true, nil)
	if err != nil {
		return FleetUpdateResult{}, err
	}
	defer release()

	// A misspelled --server must not cost a controller update.
	targets, unreadable, err := a.updateTargets(serverNames)
	if err != nil {
		return FleetUpdateResult{}, err
	}

	var controllerResult update.ApplyResult

	executablePath := a.ExecutablePath
	if executablePath == "" {
		executablePath, _ = os.Executable()
	}
	manager := DetectInstallManager(executablePath)
	if manager.ManagesController() {
		// The package manager owns the controller executable. Never mutate it
		// behind the manager's package database; managed agents remain a separate
		// Fleet-owned rollout below.
		controllerResult = update.ApplyResult{
			Applied: false,
			Version: version.Version,
			Note: fmt.Sprintf("managed by %s — run `%s` to update the controller",
				manager.DisplayName(), manager.UpgradeCommand()),
		}
	} else {
		controllerResult, err = a.ApplyUpdate(ctx, allowUnsigned, allowDowngrade)
		if err != nil {
			return FleetUpdateResult{}, err
		}
	}

	result := FleetUpdateResult{
		Controller: controllerResult,
		Agents:     make([]FleetUpdateAgentResult, 0, len(targets)+len(unreadable)),
	}
	for i, server := range targets {
		if ctx.Err() != nil {
			for _, left := range targets[i:] {
				result.NotStarted = append(result.NotStarted, left.Name)
			}
			break
		}
		targetResult := a.applyAgentUpdateWith(ctx, server, agentUpdateRun{allowDowngrade: allowDowngrade})
		result.Agents = append(result.Agents, targetResult)
		result.Attempted++
		if targetResult.Error == "" {
			result.Succeeded++
		} else {
			result.Failed++
		}
	}
	// A record that cannot be read is a server this rollout could not update.
	for _, problem := range unreadable {
		result.Agents = append(result.Agents, FleetUpdateAgentResult{
			Server:  problem.Name,
			Channel: a.Config.Updates.Channel,
			Error:   problem.Error(),
		})
		result.Attempted++
		result.Failed++
	}
	if len(result.NotStarted) > 0 {
		done := fmt.Sprintf("%d agent(s) succeeded, %d failed", result.Succeeded, result.Failed)
		if controllerResult.Applied {
			done = "the controller was updated to " + controllerResult.Version + ", " + done
		}
		return result, stoppedError(ctx, done, result.NotStarted)
	}
	if result.Failed > 0 {
		failed := make([]string, 0, result.Failed)
		for _, agentResult := range result.Agents {
			if agentResult.Error != "" {
				failed = append(failed, agentResult.Server)
			}
		}
		return result, &PartialFailureError{
			Operation:    "update apply",
			Failed:       failed,
			Total:        result.Attempted,
			AnySucceeded: result.Succeeded > 0 || controllerResult.Applied,
		}
	}
	return result, nil
}

// agentUpdateLockPath is the per-server lock that applyAgentUpdate holds.
func agentUpdateLockPath(configDir, server string) string {
	sum := sha256.Sum256([]byte(server))
	return filepath.Join(configDir, "data", "agent-update", hex.EncodeToString(sum[:16])+".lock")
}

// agentUpdateRun says why an agent is updated.
type agentUpdateRun struct {
	// trigger is what started an automatic run ("daemon", "helper",
	// "connect"); empty for an operator's command.
	trigger string
	// allowDowngrade is the operator's --allow-downgrade. Automatic runs never
	// set it.
	allowDowngrade bool
}

// auditAgentUpdate records what an update did to one server: as the operator
// for a command, as "system", with the trigger, for an automatic run.
func (a *App) auditAgentUpdate(run agentUpdateRun, action, server, details string) {
	operator := a.operator()
	if run.trigger != "" {
		operator = "system"
		details += " trigger=" + run.trigger
	}
	_ = a.AuditLog.Append(logs.AuditEntry{Action: action, Target: server, Operator: operator, Details: details})
}

// applyAgentUpdate is the update of an agent that just connected, which
// nobody asked for. It follows updates.policy as config.toml says it now; the
// caller may have checked the policy the daemon started with.
func (a *App) applyAgentUpdate(ctx context.Context, server ServerRecord) FleetUpdateAgentResult {
	run := agentUpdateRun{trigger: "connect"}
	if err := a.agentAutoUpdateGate(); err != nil && !errors.Is(err, ErrAgentAutoSyncOff) {
		a.auditAgentUpdate(run, "agent.update.failed", server.Name, "not started: "+err.Error())
		return FleetUpdateAgentResult{
			Server:         server.Name,
			Channel:        a.Config.Updates.Channel,
			CurrentVersion: server.Observed.AgentVersion,
			ServiceName:    agentServiceName(server),
			Error:          err.Error(),
			NotSent:        true,
		}
	}
	return a.applyAgentUpdateWith(ctx, server, run)
}

func (a *App) applyAgentUpdateWith(ctx context.Context, server ServerRecord, run agentUpdateRun) FleetUpdateAgentResult {
	serviceName := agentServiceName(server)
	// One update.apply per server at a time, whichever path sends it (`fleet
	// update apply`, `fleet sync-agent`, `fleet agent update`, automatic
	// syncs, the connect-time update) and whichever process: two at once race
	// on the agent's update journal.
	release, err := acquireFileRunLock(ctx, agentUpdateLockPath(a.ConfigDir, server.Name), true, nil)
	if err != nil {
		return FleetUpdateAgentResult{
			Server:         server.Name,
			Channel:        a.Config.Updates.Channel,
			CurrentVersion: server.Observed.AgentVersion,
			ServiceName:    serviceName,
			Error:          "wait for another update of this agent: " + err.Error(),
		}
	}
	defer release()
	response, err := a.callRPCContext(ctx, server, proto.Envelope{
		Action: "update.apply",
		Payload: proto.UpdateApplyPayload{
			ManifestURL:    a.Config.ManifestURL,
			Channel:        a.Config.Updates.Channel,
			ServiceName:    serviceName,
			AllowDowngrade: run.allowDowngrade,
		},
	})
	if err != nil {
		a.auditAgentUpdate(run, "agent.update.failed", server.Name, err.Error())
		return FleetUpdateAgentResult{
			Server:         server.Name,
			Channel:        a.Config.Updates.Channel,
			CurrentVersion: server.Observed.AgentVersion,
			ServiceName:    serviceName,
			Error:          err.Error(),
			NotSent:        transport.RequestNotSent(err),
		}
	}
	if response.Error != nil {
		message := response.Error.Code + ": " + response.Error.Message
		if run.allowDowngrade && strings.Contains(message, "pass --allow-downgrade") {
			// The agent did not know the flag it was sent.
			message = fmt.Sprintf("not downgraded: the agent (%s) is too old to accept --allow-downgrade from the controller; "+
				"reinstall the agent on this server to roll it back (%s)", server.Observed.AgentVersion, message)
		}
		a.auditAgentUpdate(run, "agent.update.failed", server.Name, message)
		return FleetUpdateAgentResult{
			Server:         server.Name,
			Channel:        a.Config.Updates.Channel,
			CurrentVersion: server.Observed.AgentVersion,
			ServiceName:    serviceName,
			Error:          message,
		}
	}

	applied, err := proto.DecodePayload[proto.UpdateApplyResult](response.Payload)
	if err != nil {
		a.auditAgentUpdate(run, "agent.update.failed", server.Name, err.Error())
		return FleetUpdateAgentResult{
			Server:         server.Name,
			Channel:        a.Config.Updates.Channel,
			CurrentVersion: server.Observed.AgentVersion,
			ServiceName:    serviceName,
			Error:          err.Error(),
		}
	}

	if strings.TrimSpace(applied.Version) != "" {
		now := time.Now().UTC()
		record := func(s *ServerRecord) {
			if applied.Applied {
				s.Agent.UpdatedAt = now
			}
			// A replacement without a managed restart is only delivered, not yet
			// observed live. Preserve the prior observed version until reconnect.
			if !applied.Applied || applied.RestartScheduled {
				s.Observed.AgentVersion = applied.Version
				s.Observed.LastSeen = now
				s.Observed.LastError = ""
			}
			if s.Agent.ServiceName == "" && applied.ServiceName != "" {
				s.Agent.ServiceName = applied.ServiceName
			}
		}
		record(&server) // the result below reports from this copy
		// Save onto the record as it is now, never a stale copy, and never
		// bring back a server removed while the update ran.
		_ = a.updateExistingServer(server.Name, func(s *ServerRecord) bool { record(s); return true })
	}

	details := fmt.Sprintf("version=%s applied=%t restart=%t", applied.Version, applied.Applied, applied.RestartScheduled)
	if applied.BackupPath != "" {
		details += " backup=" + applied.BackupPath
	}
	if run.allowDowngrade {
		details += " override=allow-downgrade"
	}
	a.auditAgentUpdate(run, "agent.update.apply", server.Name, details)

	return FleetUpdateAgentResult{
		Server:            server.Name,
		Channel:           applied.Channel,
		CurrentVersion:    applied.CurrentVersion,
		Version:           applied.Version,
		Applied:           applied.Applied,
		SHA256Verified:    applied.SHA256Verified,
		SignatureVerified: applied.SignatureVerified,
		RestartScheduled:  applied.RestartScheduled,
		ServiceName:       applied.ServiceName,
	}
}

// updateTargets resolves the servers a rollout works on. With no names it is
// every server, and it also returns the records it could not read: the
// caller reports each as a failed server rather than leaving it out unseen.
func (a *App) updateTargets(serverNames []string) ([]ServerRecord, []UnreadableServerRecord, error) {
	if len(serverNames) == 0 {
		return a.ListServerRecords()
	}
	targets := make([]ServerRecord, 0, len(serverNames))
	for _, name := range serverNames {
		server, err := a.GetServer(name)
		if err != nil {
			return nil, nil, err
		}
		targets = append(targets, server)
	}
	return targets, nil, nil
}

func agentServiceName(server ServerRecord) string {
	if server.Agent.ServiceName != "" {
		return server.Agent.ServiceName
	}
	if strings.EqualFold(server.User, defaultAgentUser) || server.Agent.Managed {
		return defaultServiceName
	}
	return ""
}

type SyncAgentResult struct {
	Server            string `json:"server"`
	AgentVersion      string `json:"agent_version"`
	WantedVersion     string `json:"wanted_version"`
	AlreadySynced     bool   `json:"already_synced,omitempty"`
	Updated           bool   `json:"updated,omitempty"`
	RestartHandled    bool   `json:"restart_handled,omitempty"`
	ActivationPending bool   `json:"activation_pending,omitempty"`
	Error             string `json:"error,omitempty"`
	// NotSent marks an Error from an update.apply request that never
	// reached the agent (it is unreachable): nothing ran there.
	NotSent bool `json:"-"`
}

type FleetSyncAgentResult struct {
	ControllerVersion string            `json:"controller_version"`
	Agents            []SyncAgentResult `json:"agents"`
	Synced            int               `json:"synced"`
	AlreadyUpToDate   int               `json:"already_up_to_date"`
	Failed            int               `json:"failed"`
	// NotStarted lists the servers left alone because the run was
	// interrupted.
	NotStarted []string `json:"not_started,omitempty"`
}

// stopped is the error of a run that was interrupted with servers left to do,
// or nil.
func (r FleetSyncAgentResult) stopped(ctx context.Context) error {
	if len(r.NotStarted) == 0 {
		return nil
	}
	return stoppedError(ctx, fmt.Sprintf("%d updated/delivered, %d up to date, %d failed", r.Synced, r.AlreadyUpToDate, r.Failed), r.NotStarted)
}

// syncAgentParallelism bounds how many servers SyncAgent updates concurrently.
const syncAgentParallelism = 8

// SyncAgentProgress is one streamed status update for a single server during a
// SyncAgent run. State is one of: "start", "updated", "pending-activation",
// "uptodate", "error".
type SyncAgentProgress struct {
	Server string
	State  string
	From   string // the agent's version before the sync
	To     string // the version it is brought to (or, pending, delivered)
	Err    string
}

// SyncAgent checks whether each managed server's agent version matches the
// controller version and, if not, triggers verified update delivery. Platforms
// with a managed restart path activate automatically; others report activation
// as pending. Pass serverNames=nil to target every registered server; a record
// that cannot be read is then reported as a failed server.
//
// Servers are synced CONCURRENTLY (bounded by syncAgentParallelism) so a large
// fleet updates in parallel rather than one-at-a-time — but SYNCHRONOUSLY: the
// call waits for every server before returning, so there are no detached or
// orphaned updates and the caller always gets the complete result. The optional
// progress callback streams per-server status as each server starts/finishes;
// it is invoked serially (never concurrently), so callers need no locking.
//
// When ctx ends, servers not yet started are left alone and listed in the
// result's NotStarted, and the error says so.
func (a *App) SyncAgent(ctx context.Context, serverNames []string, progress func(SyncAgentProgress)) (FleetSyncAgentResult, error) {
	targets, unreadable, err := a.updateTargets(serverNames)
	if err != nil {
		return FleetSyncAgentResult{}, err
	}
	result := a.syncAgentRecords(ctx, targets, unreadable, version.Canonical(version.Version), agentUpdateRun{}, progress)
	return result, result.stopped(ctx)
}

// syncAgentRecords is SyncAgent for resolved records: each agent not already
// on want is sent update.apply. unreadable records are reported as failed.
func (a *App) syncAgentRecords(ctx context.Context, targets []ServerRecord, unreadable []UnreadableServerRecord, want string, run agentUpdateRun, progress func(SyncAgentProgress)) FleetSyncAgentResult {
	result := FleetSyncAgentResult{
		ControllerVersion: version.Canonical(version.Version),
		Agents:            make([]SyncAgentResult, 0, len(targets)+len(unreadable)),
	}

	var (
		mu         sync.Mutex // guards result aggregation
		progressMu sync.Mutex // serializes progress callbacks
		wg         sync.WaitGroup
		sem        = make(chan struct{}, syncAgentParallelism)
	)
	emit := func(p SyncAgentProgress) {
		if progress == nil {
			return
		}
		// The callback failing says nothing about the agent, so its panic
		// stops here, without the lock staying held.
		defer guardPanic("agent sync progress")
		progressMu.Lock()
		defer progressMu.Unlock()
		progress(p)
	}
	// from is the agent's version before this sync, for progress.
	add := func(r SyncAgentResult, from string) {
		mu.Lock()
		result.Agents = append(result.Agents, r)
		switch {
		case r.Error != "":
			result.Failed++
		case r.AlreadySynced:
			result.AlreadyUpToDate++
		default:
			result.Synced++
		}
		mu.Unlock()

		p := SyncAgentProgress{Server: r.Server, From: from, To: r.WantedVersion}
		if r.Updated && !r.ActivationPending && r.AgentVersion != "" {
			p.To = r.AgentVersion // what was installed
		}
		switch {
		case r.Error != "":
			p.State, p.Err = "error", r.Error
		case r.AlreadySynced:
			p.State = "uptodate"
		case r.ActivationPending:
			p.State = "pending-activation"
		default:
			p.State = "updated"
		}
		emit(p)
	}

	for _, problem := range unreadable {
		add(SyncAgentResult{Server: problem.Name, WantedVersion: want, Error: problem.Error()}, "")
	}
	for _, server := range targets {
		wg.Add(1)
		go func(server ServerRecord) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				mu.Lock()
				result.NotStarted = append(result.NotStarted, server.Name)
				mu.Unlock()
				return
			}

			emit(SyncAgentProgress{Server: server.Name, State: "start"})
			r := a.syncAgentGuarded(ctx, server, want, run)
			from := version.Canonical(strings.TrimSpace(server.Observed.AgentVersion))
			if r.AlreadySynced {
				from = r.AgentVersion
			}
			add(r, from)
		}(server)
	}
	wg.Wait()
	// The goroutines append out of order; sort by server for deterministic output.
	sort.Slice(result.Agents, func(i, j int) bool { return result.Agents[i].Server < result.Agents[j].Server })
	sort.Strings(result.NotStarted)
	return result
}

// syncAgentGuarded is syncAgentOne for a goroutine of its own: a panic while
// handling one agent's reply fails that server instead of ending the daemon.
func (a *App) syncAgentGuarded(ctx context.Context, server ServerRecord, want string, run agentUpdateRun) (result SyncAgentResult) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "fleet: recovered panic in the agent update of %s: %v\n%s\n", server.Name, r, debug.Stack())
			message := fmt.Sprintf("internal error while updating the agent: %v", r)
			a.auditAgentUpdate(run, "agent.update.failed", server.Name, message)
			result = SyncAgentResult{
				Server:        server.Name,
				AgentVersion:  version.Canonical(strings.TrimSpace(server.Observed.AgentVersion)),
				WantedVersion: want,
				Error:         message,
			}
		}
	}()
	return a.syncAgentOne(ctx, server, want, run)
}

// AgentNeedsUpdate reports whether an agent observed at have is not known to
// run want, so a sync would send it update.apply.
func AgentNeedsUpdate(have, want string) bool {
	have = version.Canonical(strings.TrimSpace(have))
	want = version.Canonical(strings.TrimSpace(want))
	return have == "" || isNewerVersion(want, have) || isNewerVersion(have, want)
}

func (a *App) syncAgentOne(ctx context.Context, server ServerRecord, want string, run agentUpdateRun) SyncAgentResult {
	agentVer := version.Canonical(strings.TrimSpace(server.Observed.AgentVersion))

	base := SyncAgentResult{
		Server:        server.Name,
		AgentVersion:  agentVer,
		WantedVersion: want,
	}

	if !AgentNeedsUpdate(agentVer, want) {
		base.AlreadySynced = true
		return base
	}

	applied := a.applyAgentUpdateWith(ctx, server, run)
	if applied.Error != "" {
		base.Error, base.NotSent = applied.Error, applied.NotSent
		return base
	}
	if !applied.Applied {
		// The agent already runs the release its channel serves: nothing was
		// installed or restarted, so this is not an update (it used to be
		// counted and logged as one, every hour, when the controller's version
		// and the channel's differ).
		base.AlreadySynced = true
		if v := version.Canonical(applied.Version); v != "" {
			base.AgentVersion = v
		}
		return base
	}
	base.Updated = applied.Applied
	base.RestartHandled = applied.RestartScheduled
	base.ActivationPending = applied.Applied && !applied.RestartScheduled
	if !base.ActivationPending {
		base.AgentVersion = applied.Version
	}
	return base
}

// CanaryRollout describes a canary-gated agent rollout for RunCanaryRollout.
type CanaryRollout struct {
	// Servers are the rollout's targets, in order.
	Servers []string
	// Canary is how many servers must take the new agent, restart and pass
	// Verify before the others are touched; 0 updates every server at once.
	Canary int
	// NeedsUpdate reports whether a server's agent is not yet on the target
	// version; nil means every server does. Canaries are picked from these,
	// so a server that is already current never stands in for one.
	NeedsUpdate func(server string) bool
	// Update updates one batch and returns one result per server, in batch
	// order; canary is set for a canary batch. An error means some failed.
	Update func(servers []string, canary bool) ([]SyncAgentResult, error)
	// Verify checks a canary batch after its update; an error stops the
	// rollout. It may set Error on results it rejects.
	Verify func(servers []string, results []SyncAgentResult) error
}

// CanaryRolloutOutcome is what RunCanaryRollout did.
type CanaryRolloutOutcome struct {
	// Results holds every server's result, in the order they ran.
	Results []SyncAgentResult
	// Canaries are the servers that took the update, restarted and passed.
	Canaries []string
	// Aborted is set when the canary gate stopped the rollout; Held lists
	// the servers it left untouched.
	Aborted bool
	Held    []string
}

// RunCanaryRollout updates canaries first and the rest only once enough of
// them passed the gate. It is the gate both `fleet agent update` and the
// automatic agent sync use.
//
// A canary counts only when its new agent was installed and restarted (a
// result with Updated and RestartHandled) and Verify passed: a server that
// was already current, an update that changed nothing, or one that waits for
// a manual restart cannot show that the new agent runs, so the next server
// that needs the update is tried instead. So is a canary whose request never
// reached it (an unreachable server, result NotSent): it is reported failed,
// but it says nothing about the release. When fewer servers need an update
// than Canary, the first batch is filled up with current ones, which Verify
// still checks.
func RunCanaryRollout(r CanaryRollout) (CanaryRolloutOutcome, error) {
	var out CanaryRolloutOutcome
	done := make(map[string]bool, len(r.Servers))
	remaining := func() []string {
		var names []string
		for _, name := range r.Servers {
			if !done[name] {
				names = append(names, name)
			}
		}
		return names
	}
	if r.Canary > 0 && len(r.Servers) > 0 {
		var needy, current []string
		for _, name := range r.Servers {
			if r.NeedsUpdate == nil || r.NeedsUpdate(name) {
				needy = append(needy, name)
			} else {
				current = append(current, name)
			}
		}
		verified := 0
		for first := true; verified < r.Canary && (first || len(needy) > 0); first = false {
			n := min(r.Canary-verified, len(needy))
			batch := append([]string(nil), needy[:n]...)
			needy = needy[n:]
			if first && len(batch) < r.Canary {
				batch = append(batch, current[:min(r.Canary-len(batch), len(current))]...)
			}
			if len(batch) == 0 {
				break
			}
			for _, name := range batch {
				done[name] = true
			}
			results, err := r.Update(batch, true)
			for _, res := range results {
				if err == nil && res.Error != "" && !res.NotSent {
					err = fmt.Errorf("%s: %s", res.Server, res.Error)
				}
			}
			if err == nil && r.Verify != nil {
				if verr := r.Verify(batch, results); verr != nil {
					err = fmt.Errorf("canary health check failed, aborting rollout: %w", verr)
				}
			} else if err != nil {
				err = fmt.Errorf("canary update failed, aborting rollout: %w", err)
			}
			out.Results = append(out.Results, results...)
			if err != nil {
				out.Aborted, out.Held = true, remaining()
				return out, err
			}
			for _, res := range results {
				if res.Error == "" && res.Updated && res.RestartHandled {
					verified++
					out.Canaries = append(out.Canaries, res.Server)
				}
			}
		}
	}
	if rest := remaining(); len(rest) > 0 {
		results, err := r.Update(rest, false)
		out.Results = append(out.Results, results...)
		if err != nil {
			return out, fmt.Errorf("rollout to remaining servers failed: %w", err)
		}
	}
	return out, nil
}

// LockAgentRollout takes the agent sync run lock (data/agent-sync.lock) for a
// rollout that does not go through RunAgentSync, such as `fleet agent update`,
// so automatic syncs cannot overtake its canary gate. Without wait it fails
// with ErrAgentSyncBusy when another sync holds the lock; with wait it calls
// onWait once and blocks until the lock is free or ctx ends.
func (a *App) LockAgentRollout(ctx context.Context, wait bool, onWait func()) (func(), error) {
	return acquireAgentSyncLock(ctx, a.ConfigDir, wait, onWait)
}

// RollbackUpdate restores the controller binary the last update replaced. An
// audit entry that cannot be written is a note in the result.
func (a *App) RollbackUpdate() (update.RollbackResult, error) {
	result, err := update.Rollback(a.ConfigDir, a.ExecutablePath)
	if err != nil {
		return update.RollbackResult{}, err
	}
	if result.Restored {
		if err := a.AuditLog.Append(logs.AuditEntry{
			Action:   "update.rollback",
			Target:   result.Version,
			Operator: a.operator(),
			Details:  result.RestoredFrom,
		}); err != nil {
			// The binary is restored either way, so this is not a failure.
			if result.Note != "" {
				result.Note += "; "
			}
			result.Note += "the rollback could not be written to the audit log: " + err.Error()
		}
	}
	return result, nil
}
