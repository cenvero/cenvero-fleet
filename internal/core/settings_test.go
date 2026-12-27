// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/alerts"
)

// Every setting can be explained, has a value that it takes itself, and refuses
// nonsense.
func TestSettingsExplainThemselves(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	var sections []string
	for _, s := range Settings() {
		if s.Title == "" || s.Help == "" || strings.HasSuffix(s.Title, ".") || strings.HasSuffix(s.Help, ".") {
			t.Errorf("%s: %q, %q", s.Key, s.Title, s.Help)
		}
		if !slices.Contains(sections, s.Section) {
			sections = append(sections, s.Section)
		} else if sections[len(sections)-1] != s.Section {
			t.Errorf("%s is apart from the others of %s", s.Key, s.Section)
		}
		if err := s.Set(&cfg, "nonsense!"); err == nil {
			t.Errorf("%s takes nonsense", s.Key)
		}
		now := s.Get(cfg)
		if err := s.Set(&cfg, now); err != nil || !SameSetting(s.Get(cfg), now) {
			t.Errorf("%s does not take its own value %q: %v", s.Key, now, err)
		}
		for _, choice := range s.Choices {
			if err := s.Set(&cfg, choice.Value); err != nil || !SameSetting(s.Get(cfg), choice.Value) || cfg.Validate() != nil {
				t.Errorf("%s does not take %q: %v, %v", s.Key, choice.Value, err, cfg.Validate())
			}
		}
		for _, alias := range s.aliases {
			if found, ok := FindSetting(alias); !ok || found.Key != s.Key {
				t.Errorf("%s is not found as %s", s.Key, alias)
			}
		}
	}
}

func TestLimitsOfAlertsCountAtOnce(t *testing.T) {
	app := newBootstrapTestApp(t)
	daemonApps.Store(app, struct{}{})
	t.Cleanup(func() { daemonApps.Delete(app) })
	severity := func() alerts.Severity {
		t.Helper()
		list, err := app.ListAlerts("web", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			return ""
		}
		return list[0].Severity
	}
	observeCPU(t, app, "web", 60)
	if got := severity(); got != "" {
		t.Errorf("60 %% is %q", got)
	}
	if _, err := ModifyConfig(app.ConfigDir, func(cfg *Config) error {
		cfg.Alerts.CPU = AlertLimit{Warning: 50, Critical: 70}
		return cfg.Validate()
	}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		cpu  float64
		want alerts.Severity
	}{{60, alerts.SeverityWarning}, {75, alerts.SeverityCritical}, {40, ""}} {
		observeCPU(t, app, "web", step.cpu)
		if got := severity(); got != step.want {
			t.Errorf("%v %% is %q, want %q", step.cpu, got, step.want)
		}
	}
	for _, bad := range []AlertLimit{{Warning: 90, Critical: 80}, {Warning: -1, Critical: 50}, {Warning: 50, Critical: 101}} {
		if (AlertLimits{Disk: bad}).Validate() == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

func TestNotifyTargetsByID(t *testing.T) {
	store := NewNotifyStore(t.TempDir())
	if err := store.write(notifyDocument{Targets: []NotifyTarget{{Kind: NotifyKindWebhook, URL: "https://a.example/x", Events: []string{NotifyEventOffline}, Secret: "0123456789abcdef"}}}); err != nil {
		t.Fatal(err)
	}
	targets, err := store.EnsureIDs()
	if err != nil || len(targets) != 1 || targets[0].ID == "" {
		t.Fatalf("%+v, %v", targets, err)
	}
	if again, _ := store.EnsureIDs(); again[0].ID != targets[0].ID {
		t.Error("another ID each time")
	}
	saved, err := store.Put(NotifyTarget{ID: targets[0].ID, Events: []string{NotifyEventOnline}}, false)
	if err != nil || saved.URL != "https://a.example/x" || saved.Secret == "" || saved.Kind != NotifyKindWebhook {
		t.Errorf("what was not given is lost: %v", err)
	}
	if saved, err = store.Put(NotifyTarget{ID: targets[0].ID, Events: []string{NotifyEventOnline}}, true); err != nil || saved.Secret != "" {
		t.Errorf("still signed: %v", err)
	}
	if _, err := store.Put(NotifyTarget{Kind: NotifyKindWebhook, URL: "https://a.example/x", Events: []string{NotifyEventOnline}}, false); err != ErrNotifyTargetExists {
		t.Errorf("the same twice: %v", err)
	}
	if _, err := store.RemoveID(""); err != ErrNoNotifyTarget {
		t.Errorf("without an ID: %v", err)
	}
	if _, err := store.RemoveID(targets[0].ID); err != nil {
		t.Error(err)
	}
	if left, _ := store.List(); len(left) != 0 {
		t.Errorf("%d left", len(left))
	}
}

// A dashboard that is open shows the limits as they are now.
func TestTheDashboardHasTheLimitsOfAlerts(t *testing.T) {
	app := newBootstrapTestApp(t)
	limits := func() AlertLimits {
		t.Helper()
		data, err := app.DashboardData(DashboardOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return data.AlertLimits
	}
	if got := limits(); got != DefaultAlertLimits {
		t.Errorf("%+v", got)
	}
	if _, err := ModifyConfig(app.ConfigDir, func(cfg *Config) error { cfg.Alerts.CPU = AlertLimit{Warning: 50, Critical: 70}; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := limits(); got.CPU != (AlertLimit{Warning: 50, Critical: 70}) || got.Disk != DefaultAlertLimits.Disk {
		t.Errorf("%+v", got)
	}
}
