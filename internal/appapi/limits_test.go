// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestAlertsOneByOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	h.mu.Lock()
	h.agent = func(_ string, env proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{Payload: proto.MetricsSnapshot{CPUPercent: 95, MemoryPercent: 86, DiskPercent: 60}}, nil
	}
	h.mu.Unlock()
	collect := func() {
		t.Helper()
		if _, err := h.daemon.CollectMetrics("web"); err != nil {
			t.Fatal(err)
		}
	}
	collect()
	look := func() []alertItem {
		t.Helper()
		return want[struct{ Alerts []alertItem }](t, h, "GET", "/api/app/alerts/list", nil).Alerts
	}
	got := look()
	if len(got) != 2 || got[0].Metric != "cpu" || got[0].Severity != "critical" || got[1].Metric != "memory" || got[1].Severity != "warning" || got[0].Since.IsZero() || !strings.Contains(got[0].Title, "web") {
		t.Fatalf("%+v", got)
	}
	act := func(body m) { want[map[string]any](t, h, "POST", "/api/app/alerts", body) }
	act(m{"ids": []string{got[0].ID}, "action": "later", "minutes": 60})
	act(m{"ids": []string{got[1].ID}, "action": "ack"})
	if now := look(); len(now) != 2 || now[0].Metric != "memory" || now[0].Seen.IsZero() || now[1].Until.IsZero() {
		t.Errorf("what was put aside: %+v", now)
	}

	// Other limits.
	limits := want[struct {
		alertLimits
		Usual alertLimits
	}](t, h, "GET", "/api/app/alerts/limits", nil)
	if limits.alertLimits != limits.Usual || limits.CPU.Critical != 90 {
		t.Errorf("%+v", limits)
	}
	changed := limits.alertLimits
	changed.Disk, changed.RepeatHours = core.AlertLimit{Warning: 50, Critical: 70}, 2.5
	body := m{"cpu": changed.CPU, "memory": changed.Memory, "disk": changed.Disk, "repeat_hours": changed.RepeatHours, "previous": limits.alertLimits}
	if saved := want[alertLimits](t, h, "POST", "/api/app/alerts/limits", body); saved != changed {
		t.Errorf("%+v", saved)
	}
	h.refused(t, "POST", "/api/app/alerts/limits", body, 409, "conflict") // from before
	for _, bad := range []m{{}, {"cpu": changed.CPU, "memory": changed.Memory, "disk": core.AlertLimit{Warning: 90, Critical: 80}},
		{"cpu": changed.CPU, "memory": changed.Memory, "disk": changed.Disk, "repeat_hours": -1}} {
		h.refused(t, "POST", "/api/app/alerts/limits", bad, 400, "bad-request")
	}
	if now := want[alertLimits](t, h, "GET", "/api/app/alerts/limits", nil); now != changed {
		t.Errorf("%+v", now)
	}
	// They count with the next reading, in the daemon that runs.
	view, err := h.daemon.LocalView(core.AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	if _, err := view.CollectMetrics("web"); err != nil {
		t.Fatal(err)
	}
	if now := look(); !slices.ContainsFunc(now, func(a alertItem) bool { return a.Metric == "disk" && a.Severity == "warning" }) {
		t.Errorf("no alert about the disk: %+v", now)
	}
}

func TestScriptsAndSecretsForServers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	ran := make(chan execRequest, 1)
	h.execs.run = func(_ context.Context, _ string, req execRequest) execOutcome {
		ran <- req
		return execOutcome{Status: execOK}
	}
	for name, text := range map[string]string{"plain": "df -h\n", "sh": "#!/bin/sh -e\ndf -h\n", "bash": "#!/usr/bin/env bash\necho 'it'\n", "python": "#!/usr/bin/python3\nprint()\n",
		"long": strings.Repeat("x", maxExecCommandBytes+1)} {
		if _, err := core.SaveAutomation(h.app.ConfigDir, name, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/app/exec"
	for name, command := range map[string]string{"plain": "df -h\n", "sh": "#!/bin/sh -e\ndf -h\n", "bash": "bash -c " + core.ShellQuote("#!/usr/bin/env bash\necho 'it'\n")} {
		id := want[struct{ ID string }](t, h, "POST", path, m{"script": name, "all": true, "secrets": []string{"TOKEN=@api"}}).ID
		if req := <-ran; req.Command != command || !slices.Equal(req.Secrets, []string{"TOKEN=@api"}) {
			t.Errorf("%s ran as %+v", name, req)
		}
		if d := want[execDetail](t, h, "GET", path+"?id="+id, nil); d.Script != name {
			t.Errorf("%s is called %q", name, d.Script)
		}
	}
	h.refused(t, "POST", path, m{"script": "python", "all": true}, 501, "unsupported")
	h.refused(t, "POST", path, m{"script": "long", "all": true}, 413, "too-large")
	h.refused(t, "POST", path, m{"script": "none", "all": true}, 404, "not-found")
	h.refused(t, "POST", path, m{"script": "../../etc/x", "all": true}, 404, "not-found")
	h.refused(t, "POST", path, m{"script": "plain", "command": "id", "all": true}, 400, "bad-request")
	for _, secret := range []string{"TOKEN=plain", "--json", "A B=@x", "=@x"} { // a value may stand in it, so it is not repeated
		h.refused(t, "POST", path, m{"command": "id", "all": true, "secrets": []string{secret}}, 400, "bad-request")
	}
	h.mu.Lock()
	h.policy = func(command string) error {
		if strings.Contains(command, "df") {
			return &PolicyError{Pattern: "df"}
		}
		return nil
	}
	h.mu.Unlock()
	h.refused(t, "POST", path, m{"script": "plain", "all": true}, 403, "blocked")
}
