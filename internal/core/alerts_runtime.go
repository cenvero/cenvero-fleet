// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
)

// fireNotify queues a notification for every subscribed target for event,
// best-effort: any failure (load or send) is swallowed so it can never break the
// operation that triggered it. Delivery happens on the App's background
// dispatcher (notify_queue.go), so a slow or dead webhook (8s timeout per
// target) no longer stalls the metrics poller; App.Close flushes the queue.
// The store is loaded at delivery time so it reflects the latest targets. The
// message may quote a managed server's error text and leaves this machine, so
// it goes through notificationText first.
func (a *App) fireNotify(event, message string) {
	if a == nil {
		return
	}
	defer func() {
		// A panic in best-effort notification must never propagate.
		_ = recover()
	}()
	a.notificationQueue().enqueue(notifyJob{event: event, message: notificationText(a.ConfigDir, message), at: time.Now().UTC()})
}

// maxNotificationText bounds one notification's message.
const maxNotificationText = 2 << 10

// notificationText prepares text for a chat or webhook: the output redaction
// policy is applied, control and bidi characters are made visible and the
// length is bounded. Without a readable policy the text cannot be checked, so
// only a pointer to the controller is sent.
func notificationText(configDir, message string) string {
	policy, err := NewRedactStore(configDir)
	if err != nil {
		return "[message withheld: the redaction policy cannot be read; run `fleet alerts` on the controller]"
	}
	message = safetext.Terminal(policy.Redact(message), false)
	if len(message) > maxNotificationText {
		message = safetext.Bound(message, maxNotificationText) + "…"
	}
	return message
}

// alertTouchInterval is how often an alert that the metrics poller keeps
// observing in exactly the same state is re-persisted (refreshing updated_at
// and folding in the occurrences counted in memory meanwhile). Between touches
// such a poll costs a read, not a rewrite + fsync of the alert file.
const alertTouchInterval = 5 * time.Minute

// observeAlert is raiseAlert for periodic observations (the metrics poller,
// `fleet top`): when the alert already exists with the same severity, code,
// server and message, no notification is due, and it was persisted less than
// alertTouchInterval ago, the observation is only counted in memory instead of
// rewriting the file. Anything else — a new, changed, escalated or
// notification-due alert — goes through raiseAlert immediately, so
// notification and cooldown semantics are unchanged.
func (a *App) observeAlert(alert alerts.Alert) error {
	existing, err := a.Alerts.Get(alert.ID)
	if err == nil && existing.Severity == alert.Severity && existing.Code == alert.Code &&
		existing.Server == alert.Server && existing.Message == alert.Message &&
		time.Since(existing.UpdatedAt) < alertTouchInterval &&
		!a.shouldNotifyAlert(existing, existing, false, false) {
		a.alertPendingMu.Lock()
		if a.alertPending == nil {
			a.alertPending = map[string]int{}
		}
		a.alertPending[alert.ID]++
		a.alertPendingMu.Unlock()
		return nil
	}
	return a.raiseAlert(alert)
}

// takePendingAlertOccurrences returns and clears the observations counted in
// memory for an alert since it was last persisted.
func (a *App) takePendingAlertOccurrences(id string) int {
	a.alertPendingMu.Lock()
	defer a.alertPendingMu.Unlock()
	n := a.alertPending[id]
	delete(a.alertPending, id)
	return n
}

// raiseAlert records one observation of an alert and sends a notification for
// it when one is due. The stored alert is read, merged and written in one step
// (alerts.Store.Update), so an acknowledgement or suppression made meanwhile,
// here or in another process, is never undone. A due notification is recorded
// in that same step, so two observers cannot both send it.
func (a *App) raiseAlert(alert alerts.Alert) error {
	pending := a.takePendingAlertOccurrences(alert.ID)
	memory := a.loadAlertMemory(alert)
	notify := false
	var before alerts.Alert
	saved, err := a.Alerts.Update(alert.ID, func(existing alerts.Alert, found bool) (alerts.Alert, bool) {
		before = existing
		now := time.Now().UTC()
		next := alert
		next.UpdatedAt = now
		if !found {
			next.CreatedAt = now
			next.Occurrences = 1
			if memory.SuppressedUntil != nil && memory.SuppressedUntil.After(now) && next.SuppressedUntil == nil {
				next.SuppressedUntil = memory.SuppressedUntil
			}
			// The same alert was cleared and is back: a notification sent
			// for it before still counts for the cooldown.
			next.LastNotifiedAt = memory.NotifiedAt
			before = next
			notify = a.shouldNotifyAlert(next, before, next.LastNotifiedAt == nil, false)
		} else {
			if next.CreatedAt.IsZero() {
				next.CreatedAt = existing.CreatedAt
			}
			next.Occurrences = existing.Occurrences + 1 + pending
			next.NotifyCount = existing.NotifyCount
			next.LastNotifiedAt = existing.LastNotifiedAt
			next.SuppressedUntil = existing.SuppressedUntil
			escalated := severityRank(next.Severity) > severityRank(existing.Severity)
			// An acknowledgement covers the condition, not the wording: a threshold
			// alert's message carries the live value ("CPU usage is 91.3%"), which
			// changes on nearly every poll. Only an escalation or a different
			// condition (code) re-opens it; alerts without a code fall back to the
			// message.
			changed := next.Code != existing.Code
			if next.Code == "" && existing.Code == "" {
				changed = next.Message != existing.Message
			}
			if escalated || changed {
				next.AcknowledgedAt = nil
			} else if next.AcknowledgedAt == nil {
				next.AcknowledgedAt = existing.AcknowledgedAt
			}
			notify = a.shouldNotifyAlert(next, existing, false, escalated)
		}
		if notify {
			next.LastNotifiedAt = &now
			next.NotifyCount++
		}
		return next, true
	})
	if err != nil {
		return err
	}
	if notify {
		a.notifyAlert(saved, before)
	}
	return nil
}

// collectionFailureCode marks the alert for a server metrics cannot be
// collected from.
const collectionFailureCode = "metrics.collect.failed"

// alertTargetsWanted reports whether alert is one the "alert" notification
// event covers and some configured target subscribes to that event. A
// collection failure is not covered: the debounced "offline" and "online"
// events announce it.
func (a *App) alertTargetsWanted(alert alerts.Alert) bool {
	if alert.Code == collectionFailureCode {
		return false
	}
	targets, err := NewNotifyStore(a.ConfigDir).List()
	return err == nil && slices.ContainsFunc(targets, func(t NotifyTarget) bool { return t.Subscribed(NotifyEventAlert) })
}

// notifyAlert sends a notification raiseAlert found due (and has recorded) to
// the notify targets and the desktop notifier, whichever there are. before is
// the alert as it was, to take the record back if nothing was sent.
func (a *App) notifyAlert(alert, before alerts.Alert) {
	sent := false
	if a.alertTargetsWanted(alert) {
		a.fireNotify(NotifyEventAlert, "critical alert: "+alert.Message)
		sent = true
	}
	if a.Notifier != nil {
		title := "Cenvero Fleet critical alert"
		if strings.TrimSpace(alert.Server) != "" {
			title = fmt.Sprintf("Cenvero Fleet: %s", alert.Server)
		}
		if err := a.Notifier.Notify(title, alert.Message); err == nil {
			sent = true
		} else if a.AuditLog != nil {
			_ = a.AuditLog.Append(logs.AuditEntry{
				Action:   "alert.notify.failed",
				Target:   alert.ID,
				Operator: a.operator(),
				Details:  err.Error(),
			})
		}
	}
	if sent {
		a.updateAlertMemory(alert.ID, func(m *alertMemory) { m.NotifiedAt = alert.LastNotifiedAt })
		return
	}
	_, _ = a.Alerts.Update(alert.ID, func(existing alerts.Alert, found bool) (alerts.Alert, bool) {
		if !found || !sameTimePtr(existing.LastNotifiedAt, alert.LastNotifiedAt) {
			return existing, false
		}
		existing.LastNotifiedAt, existing.NotifyCount = before.LastNotifiedAt, before.NotifyCount
		return existing, true
	})
}

// shouldNotifyAlert reports whether a notification for alert is due and there
// is somewhere to send it. With nowhere to send it the answer is no, so an
// open alert is not rewritten on every poll for a notification nobody gets.
func (a *App) shouldNotifyAlert(alert, existing alerts.Alert, created, escalated bool) bool {
	return a.alertNotificationDue(alert, existing, created, escalated) &&
		(a.Notifier != nil || a.alertTargetsWanted(alert))
}

func (a *App) alertNotificationDue(alert, existing alerts.Alert, created, escalated bool) bool {
	if alert.Severity != alerts.SeverityCritical {
		return false
	}
	now := time.Now().UTC()
	if alert.SuppressedUntil != nil && alert.SuppressedUntil.After(now) {
		return false
	}
	if created || escalated {
		return true
	}
	if alert.AcknowledgedAt != nil {
		return false
	}
	if existing.LastNotifiedAt == nil {
		return true
	}
	cooldown, err := a.alertNotifyCooldown()
	if err != nil || cooldown <= 0 {
		return false
	}
	return existing.LastNotifiedAt.Add(cooldown).Before(now)
}

// alertMemory is what outlives a critical metrics alert that is cleared and
// raised again, as a reading hovering around its threshold does every few
// polls: when it was last notified, so the cooldown holds, and an operator's
// suppression. It is kept in the state database under alertMemoryKey.
type alertMemory struct {
	NotifiedAt      *time.Time `json:"notified_at,omitempty"`
	SuppressedUntil *time.Time `json:"suppressed_until,omitempty"`
}

func alertMemoryKey(id string) string { return "alert_memory." + id }

// loadAlertMemory returns what is remembered for alert, leaving out a
// notification older than the cooldown. Without a cooldown, nothing limits
// repeats and an earlier notification is ignored.
func (a *App) loadAlertMemory(alert alerts.Alert) alertMemory {
	if alert.Severity != alerts.SeverityCritical || alert.Code == collectionFailureCode {
		return alertMemory{}
	}
	m := a.readAlertMemory(alert.ID)
	cooldown, err := a.alertNotifyCooldown()
	if err != nil || m.NotifiedAt == nil || time.Since(*m.NotifiedAt) >= cooldown {
		m.NotifiedAt = nil
	}
	return m
}

func (a *App) readAlertMemory(id string) (m alertMemory) {
	if a.StateDB == nil {
		return m
	}
	if raw, err := a.StateDB.GetState(alertMemoryKey(id)); err != nil || json.Unmarshal([]byte(raw), &m) != nil {
		return alertMemory{}
	}
	return m
}

// updateAlertMemory changes what is remembered for an alert. Best effort: a
// failure costs at most a repeated notification.
func (a *App) updateAlertMemory(id string, change func(*alertMemory)) {
	if a.StateDB == nil {
		return
	}
	m := a.readAlertMemory(id)
	change(&m)
	if data, err := json.Marshal(m); err == nil {
		_ = a.StateDB.PutState(alertMemoryKey(id), string(data))
	}
}

// clearCriticalAlert deletes a critical metrics alert whose reading recovered,
// remembering a suppression that is still running.
func (a *App) clearCriticalAlert(id string) error {
	alert, err := a.Alerts.Get(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		if remembered := a.readAlertMemory(id); !sameTimePtr(remembered.SuppressedUntil, alert.SuppressedUntil) {
			a.updateAlertMemory(id, func(m *alertMemory) { m.SuppressedUntil = alert.SuppressedUntil })
		}
	}
	return a.Alerts.Delete(id)
}

func (a *App) alertNotifyCooldown() (time.Duration, error) {
	if a == nil {
		return 0, nil
	}
	cooldown := strings.TrimSpace(a.liveConfig().Runtime.AlertNotifyCooldown)
	if cooldown == "" {
		return 0, nil
	}
	return time.ParseDuration(cooldown)
}

func severityRank(severity alerts.Severity) int {
	switch severity {
	case alerts.SeverityCritical:
		return 3
	case alerts.SeverityWarning:
		return 2
	case alerts.SeverityInfo:
		return 1
	default:
		return 0
	}
}
