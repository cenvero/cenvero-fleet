// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/pkg/proto"
)

// alertHook is a webhook target that records the messages it receives.
type alertHook struct {
	mu       sync.Mutex
	messages []string
}

func newAlertHook(t *testing.T, app *App, events ...string) *alertHook {
	t.Helper()
	hook := &alertHook{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		hook.mu.Lock()
		hook.messages = append(hook.messages, body["event"]+": "+body["message"])
		hook.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	if err := NewNotifyStore(app.ConfigDir).Add(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, Events: events, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	return hook
}

func (h *alertHook) take(t *testing.T, app *App) []string {
	t.Helper()
	if !app.FlushNotifications(5 * time.Second) {
		t.Fatal("notifications not delivered")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.messages
	h.messages = nil
	return out
}

func observeCPU(t *testing.T, app *App, server string, value float64) {
	t.Helper()
	if err := app.evaluateMetricAlerts(server, proto.MetricsSnapshot{CPUPercent: value, MemoryPercent: 10, DiskPercent: 10}); err != nil {
		t.Fatal(err)
	}
}

// TestCriticalAlertsReachNotifyTargets drives what production wires: no desktop
// notifier, only configured targets (FND-0481, FND-0791).
func TestCriticalAlertsReachNotifyTargets(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	if app.Config.Runtime.AlertNotifyCooldown = "1h"; app.Notifier != nil {
		t.Fatal("test premise: production has no desktop notifier")
	}
	hook := newAlertHook(t, app, NotifyEventAlert)
	id := metricAlertID("web", "cpu", alerts.SeverityCritical)

	observeCPU(t, app, "web", 85) // a warning is not sent
	if got := hook.take(t, app); len(got) != 0 {
		t.Fatalf("a warning was sent: %q", got)
	}
	for _, v := range []float64{92.5, 92.5, 97.1} {
		observeCPU(t, app, "web", v)
	}
	if got := hook.take(t, app); len(got) != 1 || !strings.Contains(got[0], "alert: critical alert: CPU usage is 92.5% on web") {
		t.Fatalf("notifications = %q, want one for the new critical alert", got)
	}

	// Recovering and coming back within the cooldown is not a new message.
	observeCPU(t, app, "web", 20)
	observeCPU(t, app, "web", 95)
	if got := hook.take(t, app); len(got) != 0 {
		t.Fatalf("an alert that came back within the cooldown was sent: %q", got)
	}

	// The reminder after the cooldown.
	aged := func() {
		if _, err := app.Alerts.Update(id, func(a alerts.Alert, found bool) (alerts.Alert, bool) {
			past := time.Now().Add(-2 * time.Hour)
			a.LastNotifiedAt = &past
			return a, found
		}); err != nil {
			t.Fatal(err)
		}
	}
	aged()
	observeCPU(t, app, "web", 95)
	if got := hook.take(t, app); len(got) != 1 {
		t.Fatalf("reminder after the cooldown = %q, want one", got)
	}

	// Acknowledged and suppressed alerts stay quiet, a suppression also when
	// the alert is cleared and raised again.
	aged()
	if err := app.SuppressAlert(id, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	observeCPU(t, app, "web", 95)
	observeCPU(t, app, "web", 20)
	app.updateAlertMemory(id, func(m *alertMemory) { m.NotifiedAt = nil })
	observeCPU(t, app, "web", 95)
	if got := hook.take(t, app); len(got) != 0 {
		t.Fatalf("a suppressed alert was sent: %q", got)
	}
	if a, err := app.Alerts.Get(id); err != nil || a.SuppressedUntil == nil {
		t.Fatalf("the suppression was lost: %+v, %v", a, err)
	}
}

// TestCriticalAlertWithoutATargetIsNotRewritten: with nobody to notify, every
// unacknowledged critical alert was rewritten and fsynced on every poll.
func TestCriticalAlertWithoutATargetIsNotRewritten(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	hook := newAlertHook(t, app, NotifyEventDrift) // a target, but not for alerts
	id := metricAlertID("web", "cpu", alerts.SeverityCritical)
	observeCPU(t, app, "web", 95)
	info, saved := alertFileState(t, app, id)
	if saved.LastNotifiedAt != nil || saved.NotifyCount != 0 {
		t.Fatalf("an alert nobody was told about is recorded as notified: %+v", saved)
	}
	for i := 0; i < 3; i++ {
		observeCPU(t, app, "web", 95)
	}
	if again, _ := alertFileState(t, app, id); !os.SameFile(info, again) {
		t.Fatal("the alert was rewritten although nothing changed")
	}
	if got := hook.take(t, app); len(got) != 0 {
		t.Fatalf("sent %q", got)
	}
	// Subscribing later delivers the alert that is still open.
	late := newAlertHook(t, app, NotifyEventAlert)
	observeCPU(t, app, "web", 95)
	if got := late.take(t, app); len(got) != 1 {
		t.Fatalf("open alert after subscribing = %q, want one", got)
	}
}

// TestUnreachableServerIsNotAlsoAnAlertEvent: the debounced offline event
// covers it, and its alert is not rewritten per poll either.
func TestUnreachableServerIsNotAlsoAnAlertEvent(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	hook := newAlertHook(t, app, NotifyEventAlert, NotifyEventOffline)
	poll(t, app, "down", false)
	info, _ := alertFileState(t, app, collectionFailureAlertID("down"))
	poll(t, app, "down", false)
	poll(t, app, "down", false)
	if got := hook.take(t, app); len(got) != 1 || !strings.HasPrefix(got[0], NotifyEventOffline+": ") {
		t.Fatalf("notifications = %q, want one offline", got)
	}
	if again, _ := alertFileState(t, app, collectionFailureAlertID("down")); !os.SameFile(info, again) {
		t.Fatal("the offline alert was rewritten on every poll")
	}
}

// TestNotificationTextIsRedactedAndNeutralised: the error text comes from the
// agent and goes to a chat.
func TestNotificationTextIsRedactedAndNeutralised(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	hook := newAlertHook(t, app, NotifyEventOffline)
	policy, err := NewRedactStore(app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetPatterns([]string{`hunter2`}); err != nil {
		t.Fatal(err)
	}
	app.fireNotify(NotifyEventOffline, "agent said \x1b[2Jpass hunter2 \u202eevil"+strings.Repeat("A", 5000))
	got := hook.take(t, app)
	if len(got) != 1 || strings.Contains(got[0], "hunter2") || containsControl(got[0]) ||
		strings.Contains(got[0], "\u202e") || len(got[0]) > maxNotificationText+64 {
		t.Fatalf("sent %.200q", got)
	}
}

// TestUnavailableReadingsNeitherRaiseNorClearAlerts: a reading the agent could
// not take is 0 in the snapshot but means unknown (FND-0192).
func TestUnavailableReadingsNeitherRaiseNorClearAlerts(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	high := proto.MetricsSnapshot{CPUPercent: 95, MemoryPercent: 97, DiskPercent: 99}
	if err := app.evaluateMetricAlerts("web", high); err != nil {
		t.Fatal(err)
	}
	unknown := proto.MetricsSnapshot{CPUUnavailable: true, MemoryUnavailable: true, DiskUnavailable: true}
	if err := app.evaluateMetricAlerts("web", unknown); err != nil {
		t.Fatal(err)
	}
	if list, err := app.ListAlerts("web", ""); err != nil || len(list) != 3 {
		t.Fatalf("alerts after unknown readings = %d (%v), want the 3 open ones", len(list), err)
	}
	if err := app.evaluateMetricAlerts("web", proto.MetricsSnapshot{CPUPercent: 1, MemoryPercent: 1, DiskPercent: 1}); err != nil {
		t.Fatal(err)
	}
	if list, _ := app.ListAlerts("web", ""); len(list) != 0 {
		t.Fatalf("real readings did not clear the alerts: %+v", list)
	}
	if got := metricsAuditDetails(unknown); got != "cpu=unknown memory=unknown disk=unknown" {
		t.Fatalf("audit details = %q", got)
	}

	payload, _ := json.Marshal(proto.MetricsSnapshot{Timestamp: time.Now().UTC(), CPUUnavailable: true, MemoryPercent: 5, DiskUnavailable: true, LoadUnavailable: true})
	if err := app.MetricsDB.AppendMetricSnapshot("web", time.Now(), string(payload)); err != nil {
		t.Fatal(err)
	}
	points, err := app.RecentMetricHistory("web", 5)
	if err != nil || len(points) != 1 || !points[0].CPUUnknown || points[0].MemoryUnknown || !points[0].DiskUnknown || !points[0].Load1Unknown {
		t.Fatalf("history = %+v, %v", points, err)
	}
}

// TestCancelledPollIsNotAnOutage: stopping the daemon cancels the polls in
// flight, which raised a critical alert and an offline notification for each
// healthy server (FND-0483).
func TestCancelledPollIsNotAnOutage(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 2)
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	app.ReverseRPCContext = func(ctx context.Context, _ string, _ proto.Envelope) (proto.Envelope, error) {
		once.Do(cancel)
		<-ctx.Done()
		return proto.Envelope{}, ctx.Err()
	}
	before, _ := app.AuditLog.ReadAll()
	app.collectMetricsCycleContext(ctx)
	if list, err := app.ListAlerts("", ""); err != nil || len(list) != 0 {
		t.Fatalf("a cancelled poll raised %+v (%v)", list, err)
	}
	if after, _ := app.AuditLog.ReadAll(); len(after) != len(before) {
		t.Fatalf("a cancelled poll was audited as a failure: %+v", after[len(before):])
	}
	// A poll that runs out of time is still a failure.
	app.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{}, context.DeadlineExceeded
	}
	if _, err := app.CollectMetrics(fanoutServerName(0)); err == nil {
		t.Fatal("no error")
	}
	if list, _ := app.ListAlerts("", ""); len(list) != 1 {
		t.Fatalf("alerts after a real failure = %d, want 1", len(list))
	}
}

// TestPollFailureAuditIsBounded: one entry per cycle carried every failing
// server's full error, up to 64 KiB each (FND-0488).
func TestPollFailureAuditIsBounded(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, maxAuditedPollFailures+5)
	app.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{}, errors.New("\x1b[2J" + strings.Repeat("é", 32<<10))
	}
	app.collectMetricsCycle()
	entries, err := app.AuditLog.Tail(1)
	if err != nil || len(entries) != 1 || entries[0].Action != "metrics.poll.failed" {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	details := entries[0].Details
	if len(details) > maxAuditedPollFailures*(maxAuditedPollError+32)+64 || containsControl(details) ||
		!strings.Contains(details, fanoutServerName(0)+": ") || !strings.HasSuffix(details, "and 5 more server(s)") {
		t.Fatalf("audit details (%d bytes) = %.200q ... %q", len(details), details, details[len(details)-40:])
	}
}

// TestRemovedServerLeavesNothingBehind: a server removed while down left a
// critical alert for ever, and one removed while its poll ran got a new one
// (FND-0486). Its metrics and state go too, another server's stay.
func TestRemovedServerLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 2)
	app.ReverseDisconnect = func(string) error { return nil }
	gone, kept := fanoutServerName(0), fanoutServerName(1)
	for _, name := range []string{gone, kept} {
		if err := app.persistMetricsSnapshot(name, proto.MetricsSnapshot{Timestamp: time.Now().UTC(), CPUPercent: 95}); err != nil {
			t.Fatal(err)
		}
		observeCPU(t, app, name, 95)
		app.updateAlertMemory(metricAlertID(name, "cpu", alerts.SeverityCritical), func(m *alertMemory) { now := time.Now(); m.NotifiedAt = &now })
	}
	if err := app.RemoveServerWithOptions(gone, RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	stored := func(name string) (alertCount, history int, latest, memory bool) {
		list, _ := app.ListAlerts(name, "")
		rows, _ := app.MetricsDB.ListMetricSnapshots(name, 0)
		_, latestErr := app.MetricsDB.GetState("latest." + name)
		m := app.readAlertMemory(metricAlertID(name, "cpu", alerts.SeverityCritical))
		return len(list), len(rows), latestErr == nil, m.NotifiedAt != nil
	}
	if a, h, l, m := stored(gone); a != 0 || h != 0 || l || m {
		t.Fatalf("left of the removed server: alerts=%d history=%d latest=%v memory=%v", a, h, l, m)
	}
	if a, h, l, m := stored(kept); a != 1 || h != 1 || !l || !m {
		t.Fatalf("the other server lost data: alerts=%d history=%d latest=%v memory=%v", a, h, l, m)
	}

	// Removed while its poll is in flight.
	app.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		if err := os.Remove(filepath.Join(app.ConfigDir, "servers", kept+".toml")); err != nil {
			t.Error(err)
		}
		return proto.Envelope{}, errors.New("connection reset")
	}
	if _, err := app.CollectMetrics(kept); err == nil {
		t.Fatal("no error")
	}
	if a, _, _, _ := stored(kept); a != 0 {
		t.Fatal("a poll that outlived its server left an alert")
	}
}

// TestPassphraseFixCommandIsQuoted: the default config directories on macOS and
// Windows contain spaces (FND-0480).
func TestPassphraseFixCommandIsQuoted(t *testing.T) {
	for _, c := range []struct{ goos, path, want string }{
		{"darwin", "/Users/o'brien/Library/Application Support/Cenvero Fleet/keys/id", `ssh-keygen -p -N '' -f '/Users/o'"'"'brien/Library/Application Support/Cenvero Fleet/keys/id'`},
		{"windows", `C:\Users\op\AppData\Local\Cenvero Fleet\keys\id`, `ssh-keygen -p -f "C:\Users\op\AppData\Local\Cenvero Fleet\keys\id"`},
	} {
		if got := removePassphraseCommand(c.goos, c.path); got != c.want {
			t.Errorf("%s: %s, want %s", c.goos, got, c.want)
		}
	}
}
