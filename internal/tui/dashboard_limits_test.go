// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// The colours go by the same limits as the alerts, also when they were changed.
func TestDashboardColoursFollowTheLimitsOfAlerts(t *testing.T) {
	now := time.Now()
	snap := &core.DashboardSnapshot{Servers: []core.ServerRecord{{Name: "web",
		Observed: core.ServerObservation{Reachable: true, LastSeen: now},
		Metrics:  proto.MetricsSnapshot{Timestamp: now, CPUPercent: 45, MemoryPercent: 45, DiskPercent: 45}}}}
	styled := &dashPalette{}
	styled.on[sOK], styled.on[sWarn], styled.on[sCrit] = "\x1b[1m", "\x1b[2m", "\x1b[3m"
	for _, c := range []struct {
		limits         core.AlertLimits
		cpu, mem, disk string
		hot            int
	}{
		{core.AlertLimits{}, styled.on[sOK], styled.on[sOK], styled.on[sOK], 0},
		{core.AlertLimits{CPU: core.AlertLimit{Warning: 40, Critical: 50}, Memory: core.AlertLimit{Warning: 30, Critical: 45}, Disk: core.AlertLimit{Warning: 46, Critical: 50}},
			styled.on[sWarn], styled.on[sCrit], styled.on[sOK], 2},
	} {
		snap.AlertLimits = c.limits
		b := dashBuildBase(snap, nil, nil, nil, now)
		if hot := b.fleet.hotCPU + b.fleet.hotMem + b.fleet.hotDisk; hot != c.hot {
			t.Errorf("%+v: %d readings are hot, want %d", c.limits, hot, c.hot)
		}
		m := &model{snapshot: *snap, base: b}
		for _, line := range m.resourcesBox(&drctx{p: styled, now: now}, 60, 6) {
			for label, want := range map[string]string{"CPU": c.cpu, "MEM": c.mem, "DISK": c.disk} {
				if strings.Contains(line, label) && !strings.Contains(line, want) {
					t.Errorf("%+v: %q, want the colour %q", c.limits, line, want)
				}
			}
		}
	}
}
