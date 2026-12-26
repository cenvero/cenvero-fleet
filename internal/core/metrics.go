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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
)

func (a *App) CollectMetrics(serverName string) (proto.MetricsSnapshot, error) {
	return a.collectMetrics(serverName, true)
}

// SampleMetrics collects, stores and alert-evaluates a live snapshot exactly
// like CollectMetrics but writes no audit entry. It is for high-frequency live
// views (`fleet top` refreshes every couple of seconds), which would otherwise
// append one audit record per server per frame.
func (a *App) SampleMetrics(serverName string) (proto.MetricsSnapshot, error) {
	return a.collectMetrics(serverName, false)
}

// SampleMetricsContext is SampleMetrics that gives up as soon as ctx ends.
func (a *App) SampleMetricsContext(ctx context.Context, serverName string) (proto.MetricsSnapshot, error) {
	return a.collectMetricsContext(ctx, serverName, false)
}

func (a *App) collectMetrics(serverName string, recordAudit bool) (proto.MetricsSnapshot, error) {
	return a.collectMetricsContext(context.Background(), serverName, recordAudit)
}

func (a *App) collectMetricsContext(ctx context.Context, serverName string, recordAudit bool) (proto.MetricsSnapshot, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return proto.MetricsSnapshot{}, err
	}
	// The server may be removed while its poll runs; what this poll stores
	// after that must not outlive it.
	defer a.forgetIfRemoved(serverName)

	// Raw call: this path saves the record itself below (with LastSeen), so
	// the generic last-seen refresh would only add a second write.
	response, err := a.callRPCContextRaw(ctx, server, proto.Envelope{
		Action:  "metrics.collect",
		Payload: proto.MetricsPayload{Server: serverName},
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			// The caller stopped waiting (the daemon is shutting down, or
			// Ctrl-C in `fleet top`): that says nothing about the server.
			return proto.MetricsSnapshot{}, err
		}
		_ = a.saveCollectionFailureAlert(serverName, err)
		return proto.MetricsSnapshot{}, err
	}
	if response.Error != nil {
		err := fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
		_ = a.saveCollectionFailureAlert(serverName, err)
		return proto.MetricsSnapshot{}, err
	}

	snapshot, err := proto.DecodePayload[proto.MetricsSnapshot](response.Payload)
	if err != nil {
		return proto.MetricsSnapshot{}, err
	}
	snapshot = boundSnapshotText(snapshot)

	// Update the record as it is now: the call may have redialled and recorded
	// a fresh hello (agent version, capabilities), which saving the copy read
	// before the call would silently revert, and the server may have been
	// removed while the poll was in flight, which saving would undo. A
	// successful poll is also a sighting.
	var before proto.MetricsSnapshot
	if err := a.updateExistingServer(serverName, func(s *ServerRecord) bool {
		before = s.Metrics
		s.Metrics = snapshot
		s.Observed.Reachable = true
		s.Observed.LastSeen = time.Now().UTC()
		s.Observed.MetricsAt = s.Observed.LastSeen
		s.Observed.LastError = ""
		return true
	}); err != nil {
		return proto.MetricsSnapshot{}, err
	}
	a.recordReboot(serverName, before, snapshot)
	if err := a.persistMetricsSnapshot(serverName, snapshot); err != nil {
		return proto.MetricsSnapshot{}, err
	}
	if err := a.clearCollectionFailureAlert(serverName); err != nil {
		return proto.MetricsSnapshot{}, err
	}
	if err := a.evaluateMetricAlerts(serverName, snapshot); err != nil {
		return proto.MetricsSnapshot{}, err
	}
	if recordAudit {
		if err := a.AuditLog.Append(logs.AuditEntry{
			Action:   "metrics.collect",
			Target:   serverName,
			Operator: a.operator(),
			Details:  metricsAuditDetails(snapshot),
		}); err != nil {
			return proto.MetricsSnapshot{}, err
		}
	}
	return snapshot, nil
}

// metricsAuditDetails sums up a snapshot for the audit log. A reading the
// agent could not take is "unknown", not 0.
func metricsAuditDetails(s proto.MetricsSnapshot) string {
	reading := func(value float64, unavailable bool) string {
		if unavailable {
			return "unknown"
		}
		return fmt.Sprintf("%.1f", value)
	}
	return "cpu=" + reading(s.CPUPercent, s.CPUUnavailable) +
		" memory=" + reading(s.MemoryPercent, s.MemoryUnavailable) +
		" disk=" + reading(s.DiskPercent, s.DiskUnavailable)
}

// maxSnapshotText bounds each free-text field of an agent's metrics snapshot.
const maxSnapshotText = 1 << 10

// boundSnapshotText caps and neutralises the text an agent reports in a metrics
// snapshot. Every poll stores the snapshot in the server record and the metrics
// history, so an unbounded hostname or disk path from a hostile agent would
// grow the controller's database by that much every poll interval.
func boundSnapshotText(s proto.MetricsSnapshot) proto.MetricsSnapshot {
	s.Hostname = safetext.Terminal(safetext.Bound(s.Hostname, maxSnapshotText), false)
	s.DiskPath = safetext.Terminal(safetext.Bound(s.DiskPath, maxSnapshotText), false)
	return s
}

func (a *App) persistMetricsSnapshot(serverName string, snapshot proto.MetricsSnapshot) error {
	if a.MetricsDB == nil {
		return nil
	}
	// History is stored under the agent's timestamp. One dated in the future
	// (a skewed or hostile agent) would never be pruned by retention, so it is
	// stored as taken now.
	if now := time.Now().UTC(); snapshot.Timestamp.After(now) {
		snapshot.Timestamp = now
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("marshal metrics snapshot: %w", err)
	}
	// One transaction for the latest-value row and the history row.
	return a.MetricsDB.RecordMetricSnapshot("latest."+serverName, serverName, snapshot.Timestamp, string(data))
}

// evaluateMetricAlerts raises or clears the threshold alerts for one snapshot.
// A reading the agent could not take is zero in the snapshot but means
// "unknown": it neither raises an alert nor clears an open one.
func (a *App) evaluateMetricAlerts(serverName string, snapshot proto.MetricsSnapshot) error {
	limits := a.liveConfig().Alerts.Whole()
	if !snapshot.CPUUnavailable {
		if err := a.syncThresholdAlert(serverName, "cpu", snapshot.CPUPercent, limits.CPU.Warning, limits.CPU.Critical, "CPU"); err != nil {
			return err
		}
	}
	if !snapshot.MemoryUnavailable {
		if err := a.syncThresholdAlert(serverName, "memory", snapshot.MemoryPercent, limits.Memory.Warning, limits.Memory.Critical, "memory"); err != nil {
			return err
		}
	}
	// Agents that predate DiskUnavailable report a failed disk reading as 0.
	if !snapshot.DiskUnavailable && snapshot.DiskPercent > 0 {
		if err := a.syncThresholdAlert(serverName, "disk", snapshot.DiskPercent, limits.Disk.Warning, limits.Disk.Critical, "disk"); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) syncThresholdAlert(serverName, metric string, value, warningThreshold, criticalThreshold float64, label string) error {
	warningID := metricAlertID(serverName, metric, alerts.SeverityWarning)
	criticalID := metricAlertID(serverName, metric, alerts.SeverityCritical)
	a.dropLegacyAlert(legacyMetricAlertID(serverName, metric, alerts.SeverityWarning), warningID, serverName)
	a.dropLegacyAlert(legacyMetricAlertID(serverName, metric, alerts.SeverityCritical), criticalID, serverName)

	switch {
	case value >= criticalThreshold:
		if err := a.Alerts.Delete(warningID); err != nil {
			return err
		}
		return a.observeAlert(alerts.Alert{
			ID:       criticalID,
			Code:     "metrics." + metric + ".critical",
			Server:   serverName,
			Severity: alerts.SeverityCritical,
			Message:  fmt.Sprintf("%s usage is %.1f%% on %s", label, value, serverName),
		})
	case value >= warningThreshold:
		if err := a.clearCriticalAlert(criticalID); err != nil {
			return err
		}
		return a.observeAlert(alerts.Alert{
			ID:       warningID,
			Code:     "metrics." + metric + ".warning",
			Server:   serverName,
			Severity: alerts.SeverityWarning,
			Message:  fmt.Sprintf("%s usage is %.1f%% on %s", label, value, serverName),
		})
	default:
		if err := a.Alerts.Delete(warningID); err != nil {
			return err
		}
		return a.clearCriticalAlert(criticalID)
	}
}

// Offline/online notifications are debounced: a server is declared offline
// only after offlineAfterFailures consecutive failed polls and back online
// only after onlineAfterSuccesses consecutive successful ones, so a server
// whose polls alternate between success and failure sends nothing. An
// offline notification is also not repeated for the same server within
// offlineNotifyCooldown, and "back online" is sent only for an outage whose
// "offline" was sent. An outage whose alert is suppressed or acknowledged
// sends neither.
const (
	offlineAfterFailures  = 2
	onlineAfterSuccesses  = 2
	offlineNotifyCooldown = 30 * time.Minute
)

// serverPresence is the debounce state of one server's offline/online
// notifications. It is kept in the state database (shared by the daemon and
// CLI processes) under presenceStateKey, and written only when it changes.
type serverPresence struct {
	Failures  int  `json:"failures,omitempty"`  // consecutive failed polls
	Successes int  `json:"successes,omitempty"` // consecutive successful polls while offline
	Offline   bool `json:"offline,omitempty"`   // declared offline
	// Notified: the offline notification of the current outage was sent.
	Notified          bool      `json:"notified,omitempty"`
	LastOfflineNotice time.Time `json:"last_offline_notice,omitempty"`
	// SuppressedUntil and AcknowledgedAt carry the operator's suppression or
	// acknowledgement of the collection-failure alert across the polls where
	// the alert is cleared and raised again: suppression until it runs out,
	// acknowledgement until the server is declared online.
	SuppressedUntil *time.Time `json:"suppressed_until,omitempty"`
	AcknowledgedAt  *time.Time `json:"acknowledged_at,omitempty"`
}

func presenceStateKey(serverName string) string {
	return "presence." + serverName
}

// presenceFallback holds the debounce state when there is no state database.
var presenceFallback sync.Map // configDir + "\x00" + server -> serverPresence

// loadPresence returns a server's debounce state; found is false when none
// was ever stored.
func (a *App) loadPresence(serverName string) (p serverPresence, found bool) {
	if a.StateDB == nil {
		v, ok := presenceFallback.Load(a.ConfigDir + "\x00" + serverName)
		if ok {
			p = v.(serverPresence)
		}
		return p, ok
	}
	raw, err := a.StateDB.GetState(presenceStateKey(serverName))
	if err != nil || json.Unmarshal([]byte(raw), &p) != nil {
		return serverPresence{}, false
	}
	return p, true
}

// savePresence stores a server's debounce state. Best effort: a failure only
// costs a repeated or missed notification.
func (a *App) savePresence(serverName string, p serverPresence) {
	if a.StateDB == nil {
		presenceFallback.Store(a.ConfigDir+"\x00"+serverName, p)
		return
	}
	if data, err := json.Marshal(p); err == nil {
		_ = a.StateDB.PutState(presenceStateKey(serverName), string(data))
	}
}

func samePresence(x, y serverPresence) bool {
	return x.Failures == y.Failures && x.Successes == y.Successes && x.Offline == y.Offline &&
		x.Notified == y.Notified && x.LastOfflineNotice.Equal(y.LastOfflineNotice) &&
		sameTimePtr(x.SuppressedUntil, y.SuppressedUntil) && sameTimePtr(x.AcknowledgedAt, y.AcknowledgedAt)
}

func sameTimePtr(x, y *time.Time) bool {
	if x == nil || y == nil {
		return x == y
	}
	return x.Equal(*y)
}

// rememberAlertMute copies an operator's suppression or acknowledgement of
// the collection-failure alert into p, so it outlives the alert.
func rememberAlertMute(p *serverPresence, alert alerts.Alert, now time.Time) {
	if alert.SuppressedUntil != nil && alert.SuppressedUntil.After(now) {
		until := *alert.SuppressedUntil
		p.SuppressedUntil = &until
	}
	if alert.AcknowledgedAt != nil {
		at := *alert.AcknowledgedAt
		p.AcknowledgedAt = &at
	}
}

func (a *App) saveCollectionFailureAlert(serverName string, err error) error {
	id := collectionFailureAlertID(serverName)
	a.dropLegacyAlert(legacyCollectionFailureAlertID(serverName), id, serverName)
	now := time.Now().UTC()
	p, found := a.loadPresence(serverName)
	existing, getErr := a.Alerts.Get(id)
	exists := getErr == nil
	if !found && exists {
		// Upgraded while this server was down: the old code already sent
		// its offline notification when it raised the alert.
		p.Offline, p.Notified = true, true
	}
	before := p
	if exists {
		rememberAlertMute(&p, existing, now)
	}
	// Counted only up to what the debounce needs, so a server that stays
	// down does not rewrite its state on every poll.
	p.Failures = min(p.Failures+1, offlineAfterFailures)
	p.Successes = 0

	alert := alerts.Alert{
		ID:       id,
		Code:     collectionFailureCode,
		Server:   serverName,
		Severity: alerts.SeverityCritical,
		Message:  fmt.Sprintf("metrics collection failed for %s: %s", serverName, err),
	}
	if !exists {
		// Raised again after a successful poll cleared it: keep what the
		// operator set on it.
		if p.SuppressedUntil != nil && p.SuppressedUntil.After(now) {
			alert.SuppressedUntil = p.SuppressedUntil
		}
		if p.Offline {
			alert.AcknowledgedAt = p.AcknowledgedAt
		}
	}

	if !p.Offline && p.Failures >= offlineAfterFailures {
		p.Offline, p.Notified = true, false
		a.appendPollAudit(auditServerOffline, serverName, "error="+strconv.Quote(auditPollError(err)))
		muted := (p.SuppressedUntil != nil && p.SuppressedUntil.After(now)) || p.AcknowledgedAt != nil
		cooling := !p.LastOfflineNotice.IsZero() && now.Sub(p.LastOfflineNotice) < offlineNotifyCooldown
		if !muted && !cooling {
			a.fireNotify(NotifyEventOffline, fmt.Sprintf("%s is offline: metrics collection failed (%s)", serverName, err))
			p.Notified, p.LastOfflineNotice = true, now
		}
	}
	if !samePresence(before, p) {
		a.savePresence(serverName, p)
	}
	return a.observeAlert(alert)
}

// clearCollectionFailureAlert records a successful poll (or a reverse agent's
// replay, which is a sighting too): it removes the server's collection-failure
// ("offline") alert and, once the server has been declared back online after
// a notified outage, fires the "online" notification. The Delete itself is
// idempotent, so the worst case of a racing read is a missed (or, far less
// likely, duplicate) online notification, never a broken collection.
func (a *App) clearCollectionFailureAlert(serverName string) error {
	id := collectionFailureAlertID(serverName)
	a.dropLegacyAlert(legacyCollectionFailureAlertID(serverName), id, serverName)
	now := time.Now().UTC()
	p, found := a.loadPresence(serverName)
	existing, getErr := a.Alerts.Get(id)
	exists := getErr == nil
	if !found && exists {
		p.Offline, p.Notified = true, true
	}
	before := p
	if exists {
		rememberAlertMute(&p, existing, now)
	}
	p.Failures = 0
	if p.Offline {
		p.Successes++
		if p.Successes >= onlineAfterSuccesses {
			if p.Notified {
				a.fireNotify(NotifyEventOnline, fmt.Sprintf("%s is back online: metrics collection recovered", serverName))
			}
			p.Offline, p.Notified, p.Successes, p.AcknowledgedAt = false, false, 0, nil
			a.appendPollAudit(auditServerOnline, serverName, "")
		}
	} else {
		p.Successes, p.AcknowledgedAt = 0, nil
	}
	if p.SuppressedUntil != nil && !p.SuppressedUntil.After(now) {
		p.SuppressedUntil = nil
	}
	if exists {
		if err := a.Alerts.Delete(id); err != nil {
			return err
		}
	}
	if !samePresence(before, p) {
		a.savePresence(serverName, p)
	}
	return nil
}

// dropLegacyAlert removes an alert this server had under the ID scheme
// before alertIDName (a lossy slug that several servers could share), so it
// does not stay open for ever after an upgrade. Only an alert recorded for
// exactly this server is removed: under the old scheme its ID may now belong
// to another server.
func (a *App) dropLegacyAlert(legacyID, currentID, serverName string) {
	if legacyID == currentID {
		return
	}
	if old, err := a.Alerts.Get(legacyID); err == nil && old.Server == serverName {
		_ = a.Alerts.Delete(legacyID)
	}
}

// forgetIfRemoved drops what a poll stored for a server whose record is gone.
// A configuration that is missing altogether (a volume that went away, say)
// says nothing about one server.
func (a *App) forgetIfRemoved(serverName string) {
	if info, err := os.Stat(filepath.Join(a.ConfigDir, "servers")); err != nil || !info.IsDir() || !IsInitialized(a.ConfigDir) {
		return
	}
	if _, err := os.Stat(filepath.Join(a.ConfigDir, "servers", serverName+".toml")); errors.Is(err, os.ErrNotExist) {
		a.forgetServerMonitoring(serverName)
	}
}

// forgetServerMonitoring removes the alerts, the metrics (latest snapshot and
// history) and the notification and replay state of a removed server, so
// nothing about it stays open and a server added later under the same name
// starts clean. Best effort.
func (a *App) forgetServerMonitoring(name string) {
	stateKeys := []string{presenceStateKey(name)}
	for _, metric := range []string{"cpu", "memory", "disk"} {
		stateKeys = append(stateKeys, alertMemoryKey(metricAlertID(name, metric, alerts.SeverityCritical)))
	}
	if a.Alerts != nil {
		if list, err := a.Alerts.ListFiltered(name, ""); err == nil {
			for _, alert := range list {
				if alert.Server == name {
					_ = a.Alerts.Delete(alert.ID)
				}
			}
		}
	}
	presenceFallback.Delete(a.ConfigDir + "\x00" + name)
	if a.StateDB != nil {
		_ = a.StateDB.DeleteState(stateKeys...)
	}
	if a.MetricsDB != nil {
		_ = a.MetricsDB.DeleteState(replayBudgetKey(name))
		// History left over when the time runs out is pruned by retention.
		ctx, cancel := context.WithTimeout(context.Background(), forgetMetricsBudget)
		defer cancel()
		_, _ = a.MetricsDB.DeleteServerMetrics(ctx, name)
	}
}

// forgetMetricsBudget bounds how long removing a server waits for its metrics
// history to be deleted.
const forgetMetricsBudget = 30 * time.Second

func metricAlertID(serverName, metric string, severity alerts.Severity) string {
	return "metrics-" + alertIDName(serverName) + "-" + slugify(metric) + "-" + string(severity)
}

func collectionFailureAlertID(serverName string) string {
	return "metrics-" + alertIDName(serverName) + "-collect-failed"
}

func legacyMetricAlertID(serverName, metric string, severity alerts.Severity) string {
	return "metrics-" + slugify(serverName) + "-" + slugify(metric) + "-" + string(severity)
}

func legacyCollectionFailureAlertID(serverName string) string {
	return "metrics-" + slugify(serverName) + "-collect-failed"
}

// maxAlertIDName keeps every metrics alert ID within the alert store's 128
// characters: "metrics-" + name + "-memory-critical" is the longest.
const maxAlertIDName = 128 - len("metrics-") - len("-memory-critical")

// alertIDName encodes a server name for an alert ID without losing anything,
// so distinct servers (web_1, web.1, web-1, Web-1) never share an alert. The
// result uses only lower-case letters, digits, '-' and '_', so alert files
// stay distinct on case-insensitive filesystems too. Lower-case letters,
// digits and '-' are kept, so the usual names keep their old IDs; '_' becomes
// "__", '.' "_0", an upper-case letter '_' and the letter in lower case, an
// empty name "_3", and any other byte "_2" and two hex digits. A name whose
// encoding would be too long becomes "_1" and 32 hex digits of its SHA-256;
// no escape starts with "_1", so the two forms cannot meet.
func alertIDName(name string) string {
	if name == "" {
		return "_3"
	}
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			out.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			out.WriteByte('_')
			out.WriteByte(c + ('a' - 'A'))
		case c == '_':
			out.WriteString("__")
		case c == '.':
			out.WriteString("_0")
		default:
			fmt.Fprintf(&out, "_2%02x", c)
		}
	}
	if out.Len() > maxAlertIDName {
		sum := sha256.Sum256([]byte(name))
		return "_1" + hex.EncodeToString(sum[:16])
	}
	return out.String()
}

func slugify(input string) string {
	input = strings.ToLower(strings.TrimSpace(input))
	var out strings.Builder
	lastDash := false
	for _, r := range input {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				out.WriteByte('-')
				lastDash = true
			}
		}
	}
	value := strings.Trim(out.String(), "-")
	if value == "" {
		return "unknown"
	}
	return value
}
