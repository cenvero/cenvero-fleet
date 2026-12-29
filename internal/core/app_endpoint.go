// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

// What the endpoint of the Mac and Windows apps (internal/appapi) needs from
// the controller. The endpoint runs inside the daemon as one of its
// DaemonServices.

// AppAuditSource marks the audit entries of what was done through the app.
const AppAuditSource = "app"

// AuditSourceEnv tells a fleet process that the daemon starts for the app which
// front end it acts for.
//
// It can only add "(app)" behind the operator. Who the operator is never comes
// from the environment, which any process can set.
const AuditSourceEnv = "FLEET_AUDIT_SOURCE"

var processAuditSource = sync.OnceValue(func() string {
	if os.Getenv(AuditSourceEnv) == AppAuditSource {
		return AppAuditSource
	}
	return ""
})

// withAuditSource is the operator as audit entries name it: "ada (app)" for
// something ada did in the app.
func withAuditSource(operator, source string) string {
	if source == "" {
		source = processAuditSource()
	}
	if source == "" || strings.HasSuffix(operator, " ("+source+")") {
		return operator
	}
	return operator + " (" + source + ")"
}

// LocalView opens a second App on the daemon's controller for a front end that
// runs inside the daemon. It uses the daemon's connections to the servers, and
// source marks its entries in the audit log. Close it before the daemon's own App.
func (a *App) LocalView(source string) (*App, error) {
	view, err := Open(a.ConfigDir)
	if err != nil {
		return nil, err
	}
	view.sessions, view.sharesSessions = a.sessions, true
	view.auditSource = source
	view.Notifier = a.Notifier
	view.BootstrapExecutor = a.BootstrapExecutor
	view.NetworkDialContext = a.NetworkDialContext
	view.ReverseRPC, view.ReverseRPCContext = a.ReverseRPC, a.ReverseRPCContext
	view.ReverseExecStream = a.ReverseExecStream
	view.ReverseStatusLookup, view.ReverseDisconnect = a.ReverseStatusLookup, a.ReverseDisconnect
	view.daemonHub.Store(a.daemonHub.Load())
	// Its calls must not go through the daemon's own control socket.
	daemonApps.Store(view, struct{}{})
	return view, nil
}

// ServerRemoved reports whether a server is known to be gone from the fleet. In
// any doubt it is not.
func (a *App) ServerRemoved(name string) bool { return a.serverRemoved(name) }

// ActsForToken reports whether this App was opened under an RBAC token.
func (a *App) ActsForToken() bool { return strings.HasPrefix(a.actingOperator, "token:") }

// ControlCallsInProgress counts the calls to servers that the daemon makes for
// other fleet processes right now.
func (a *App) ControlCallsInProgress() int {
	if hub := a.daemonHub.Load(); hub != nil {
		return len(hub.controlCalls) + len(daemonExecStreams)
	}
	return 0
}

// MetricsPollInterval is how often the daemon collects metrics, or 0 when it
// does not.
func (a *App) MetricsPollInterval() time.Duration { return a.metricsPollInterval() }

// KnownUpdate is what the last check for a newer fleet found.
type KnownUpdate struct {
	// Latest is the newest release on the configured channel, "" when that is
	// not known.
	Latest string
	// Available says that Latest is newer than this binary.
	Available bool
	CheckedAt time.Time
	// LastError is why the newest check failed, if it did.
	LastError string
}

// ReadKnownUpdate returns what the daemon last found. It contacts nothing.
func ReadKnownUpdate(configDir string) KnownUpdate {
	var cache homebrewHintCache
	data, err := fsx.ReadFile(UpdateCachePath(configDir)) // fixed file beneath the controller data directory
	if err != nil || json.Unmarshal(data, &cache) != nil {
		return KnownUpdate{}
	}
	return KnownUpdate{
		Latest:    cache.Latest,
		Available: cache.Latest != "" && isNewerVersion(cache.Latest, version.Version),
		CheckedAt: cache.CheckedAt,
		LastError: cache.LastError,
	}
}

// UpdateCachePath is the file the result of the last update check is kept in.
func UpdateCachePath(configDir string) string {
	return filepath.Join(configDir, "data", "update-available.json")
}

// AuditLogPath is the controller's audit log.
func AuditLogPath(configDir string) string {
	return filepath.Join(configDir, "logs", "_audit.log")
}

// CollectionFailureAlertCode is the code of the alert for a server whose
// metrics cannot be collected: it is offline, as far as fleet can tell.
const CollectionFailureAlertCode = collectionFailureCode

// What the daemon records about servers by itself.
const (
	auditServerOffline = "server.offline"
	auditServerOnline  = "server.online"
	auditServerReboot  = "server.reboot"
)

// recordReboot notes in the audit log that a server started again since its
// last metrics: its uptime went down.
func (a *App) recordReboot(serverName string, before, now proto.MetricsSnapshot) {
	if before.UptimeUnavailable || now.UptimeUnavailable || before.UptimeSeconds == 0 || now.UptimeSeconds >= before.UptimeSeconds {
		return
	}
	up := time.Duration(min(now.UptimeSeconds, uint64(maxFlexDuration/time.Second))) * time.Second
	a.appendPollAudit(auditServerReboot, serverName, "booted_at="+time.Now().UTC().Add(-up).Format(time.RFC3339))
}
