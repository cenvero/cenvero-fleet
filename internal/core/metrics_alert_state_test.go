// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
)

// TestAckedThresholdAlertStaysAcked: the ack was dropped whenever the message
// changed, and a threshold alert's message carries the live value, so an
// acknowledged CPU alert re-opened on the next poll (FND-0482).
func TestAckedThresholdAlertStaysAcked(t *testing.T) {
	app := newFanoutTestApp(t, 1)
	server := fanoutServerName(0)
	id := metricAlertID(server, "cpu", alerts.SeverityCritical)
	if err := app.syncThresholdAlert(server, "cpu", 92.0, 80, 90, "CPU"); err != nil {
		t.Fatal(err)
	}
	if err := app.AckAlert(id); err != nil {
		t.Fatal(err)
	}
	for _, v := range []float64{93.4, 91.2, 99.9} {
		if err := app.syncThresholdAlert(server, "cpu", v, 80, 90, "CPU"); err != nil {
			t.Fatal(err)
		}
		got, err := app.Alerts.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.AcknowledgedAt == nil {
			t.Fatalf("ack dropped when the value moved to %.1f%% (%q)", v, got.Message)
		}
	}
	// A different condition (warning -> critical is an escalation) re-opens.
	warnID := metricAlertID(server, "memory", alerts.SeverityWarning)
	if err := app.syncThresholdAlert(server, "memory", 86, 85, 95, "memory"); err != nil {
		t.Fatal(err)
	}
	if err := app.AckAlert(warnID); err != nil {
		t.Fatal(err)
	}
	if err := app.raiseAlert(alerts.Alert{ID: warnID, Code: "metrics.memory.critical", Server: server, Severity: alerts.SeverityCritical, Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := app.Alerts.Get(warnID); got.AcknowledgedAt != nil {
		t.Fatal("an escalated alert kept its acknowledgement")
	}
}

// TestAlertIDsAreDistinctPerServer: IDs were a lossy slug of the name, so
// web_1, web.1 and web-1 (or Web1 and web1) shared alerts and one server's
// successful poll deleted another's offline alert (FND-0485).
func TestAlertIDsAreDistinctPerServer(t *testing.T) {
	names := []string{"web-1", "web_1", "web.1", "Web-1", "WEB-1", "web1", "Web1", "web--1", "web-1-", "a_0", "a.", "a__", "a_", "_",
		strings.Repeat("A", 63), strings.Repeat("a.", 31) + "a", strings.Repeat("Z_", 31) + "Z", strings.Repeat("z", 63)}
	seen := map[string]string{}
	store := alerts.NewStore(t.TempDir())
	for _, name := range names {
		ids := []string{collectionFailureAlertID(name)}
		for _, metric := range []string{"cpu", "memory", "disk"} {
			for _, sev := range []alerts.Severity{alerts.SeverityWarning, alerts.SeverityCritical} {
				ids = append(ids, metricAlertID(name, metric, sev))
			}
		}
		for _, id := range ids {
			// Distinct on a case-insensitive filesystem too.
			key := strings.ToLower(id)
			if other, dup := seen[key]; dup {
				t.Fatalf("servers %q and %q share alert id %q", other, name, id)
			}
			seen[key] = name
			if err := store.Save(alerts.Alert{ID: id, Severity: alerts.SeverityWarning, Message: "x"}); err != nil {
				t.Fatalf("alert id %q for %q is not storable: %v", id, name, err)
			}
		}
	}
	// The usual names keep the IDs they had.
	if got := collectionFailureAlertID("web-01"); got != "metrics-web-01-collect-failed" {
		t.Fatalf("id for web-01 changed to %q", got)
	}

	// One server's successful poll no longer clears another's offline alert.
	app := newFanoutTestApp(t, 0)
	if err := app.saveCollectionFailureAlert("web_1", errors.New("down")); err != nil {
		t.Fatal(err)
	}
	if err := app.clearCollectionFailureAlert("web.1"); err != nil {
		t.Fatal(err)
	}
	if got, err := app.Alerts.Get(collectionFailureAlertID("web_1")); err != nil || got.Server != "web_1" {
		t.Fatalf("web_1's offline alert = %+v, %v after web.1 recovered", got, err)
	}
}

// TestLegacyAlertIDIsClearedForItsOwnServerOnly: an alert left under the old
// slug ID is removed for the server it belongs to, never for another server
// that now owns that ID.
func TestLegacyAlertIDIsClearedForItsOwnServerOnly(t *testing.T) {
	app := newFanoutTestApp(t, 0)
	legacy := legacyCollectionFailureAlertID("Web1") // == the new ID of "web1"
	if legacy != collectionFailureAlertID("web1") {
		t.Fatalf("test premise: %q vs %q", legacy, collectionFailureAlertID("web1"))
	}
	if err := app.Alerts.Save(alerts.Alert{ID: legacy, Server: "web1", Severity: alerts.SeverityCritical, Message: "web1 down"}); err != nil {
		t.Fatal(err)
	}
	if err := app.clearCollectionFailureAlert("Web1"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Alerts.Get(legacy); err != nil {
		t.Fatalf("Web1's poll removed web1's alert: %v", err)
	}
	if err := app.Alerts.Save(alerts.Alert{ID: legacy, Server: "Web1", Severity: alerts.SeverityCritical, Message: "Web1 down"}); err != nil {
		t.Fatal(err)
	}
	if err := app.clearCollectionFailureAlert("Web1"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Alerts.Get(legacy); err == nil {
		t.Fatal("Web1's alert under the old ID was left open")
	}
}

// notifyRecorder is a webhook target that records the events it receives.
type notifyRecorder struct {
	mu     sync.Mutex
	events []string
}

func newNotifyRecorder(t *testing.T, app *App) *notifyRecorder {
	t.Helper()
	rec := &notifyRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		rec.mu.Lock()
		rec.events = append(rec.events, body["event"])
		rec.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	if err := NewNotifyStore(app.ConfigDir).Add(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL,
		Events: []string{NotifyEventOffline, NotifyEventOnline}, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func (r *notifyRecorder) take(t *testing.T, app *App) string {
	t.Helper()
	if !app.FlushNotifications(5 * time.Second) {
		t.Fatal("notifications not delivered")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := strings.Join(r.events, ",")
	r.events = nil
	return out
}

// poll records one metrics poll of server: ok or failed.
func poll(t *testing.T, app *App, server string, ok bool) {
	t.Helper()
	var err error
	if ok {
		err = app.clearCollectionFailureAlert(server)
	} else {
		err = app.saveCollectionFailureAlert(server, errors.New("i/o timeout"))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestOfflineOnlineNotificationsAreDebounced: 'offline' fired whenever the
// failure alert was absent and 'online' on every success after it, with no
// hysteresis or cooldown, and recovery deleted the alert with its
// suppression, so a flapping server posted two messages per flap and could
// not be silenced (FND-0484).
func TestOfflineOnlineNotificationsAreDebounced(t *testing.T) {
	app := newFanoutTestApp(t, 0)
	rec := newNotifyRecorder(t, app)
	const server = "flappy"

	// Polls alternating between failure and success send nothing.
	for i := 0; i < 6; i++ {
		poll(t, app, server, i%2 == 1)
	}
	if got := rec.take(t, app); got != "" {
		t.Fatalf("a flapping server sent %q", got)
	}

	// Two failures in a row: offline, once. Two successes: online, once.
	poll(t, app, server, false)
	poll(t, app, server, false)
	poll(t, app, server, false)
	if got := rec.take(t, app); got != NotifyEventOffline {
		t.Fatalf("after an outage got %q, want one offline", got)
	}
	poll(t, app, server, true)
	if got := rec.take(t, app); got != "" {
		t.Fatalf("one good poll already sent %q", got)
	}
	poll(t, app, server, true)
	poll(t, app, server, true)
	if got := rec.take(t, app); got != NotifyEventOnline {
		t.Fatalf("after recovery got %q, want one online", got)
	}

	// Another outage within the cooldown sends neither message.
	for _, ok := range []bool{false, false, true, true} {
		poll(t, app, server, ok)
	}
	if got := rec.take(t, app); got != "" {
		t.Fatalf("a second outage within the cooldown sent %q", got)
	}
}

// TestSuppressedOfflineAlertStaysSilentAcrossFlaps: suppressing the offline
// alert silences the notifications, and the suppression survives the alert
// being cleared and raised again.
func TestSuppressedOfflineAlertStaysSilentAcrossFlaps(t *testing.T) {
	app := newFanoutTestApp(t, 0)
	rec := newNotifyRecorder(t, app)
	const server = "muted"
	poll(t, app, server, false)
	if err := app.SuppressAlert(collectionFailureAlertID(server), time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, ok := range []bool{false, false, true, true, false, false, true, true, false, false} {
		poll(t, app, server, ok)
	}
	if got := rec.take(t, app); got != "" {
		t.Fatalf("a suppressed server sent %q", got)
	}
	alert, err := app.Alerts.Get(collectionFailureAlertID(server))
	if err != nil || alert.SuppressedUntil == nil || !alert.SuppressedUntil.After(time.Now()) {
		t.Fatalf("re-raised alert lost its suppression: %+v, %v", alert, err)
	}
}
