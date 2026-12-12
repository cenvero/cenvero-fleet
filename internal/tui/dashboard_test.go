// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	tea "github.com/charmbracelet/bubbletea"
	zone "github.com/lrstanley/bubblezone"
)

// clickZone renders the model and feeds handleMouse a left-click at the
// top-left cell of the given zone, once bubblezone holds this frame's zones.
func clickZone(t *testing.T, m *model, id string) bool {
	t.Helper()
	z := waitFrameZone(t, m, id)
	return m.handleMouse(tea.MouseMsg{
		X:      z.StartX,
		Y:      z.StartY,
		Button: tea.MouseButtonLeft,
		Action: tea.MouseActionPress,
	})
}

// waitFrameZone renders m (bypassing the frame cache and the unchanged-frame
// shortcut, so the zones are always handed to bubblezone) and returns the zone
// id once bubblezone reports, for every zone of THIS frame, exactly the
// rectangle the frame registered. bubblezone applies a scan asynchronously and
// until then answers with the previous scan's zones (possibly another test's,
// at another size); accepting any registered zone could click a stale one.
func waitFrameZone(t testing.TB, m *model, id string) *zone.ZoneInfo {
	t.Helper()
	if m.rt != nil {
		m.rt.frameOK, m.rt.lastScan = false, ""
	}
	r := m.newFrameCtx()
	m.drawFrame(r)
	m.registerZones(r)
	want := map[string]dashZone{}
	for _, z := range r.zones {
		want[z.id] = z
	}
	if _, ok := want[id]; !ok {
		t.Fatalf("zone %q is not part of the rendered frame", id)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		applied := true
		for _, z := range want {
			got := zone.Get(z.id)
			if got.IsZero() || got.StartX != z.x0 || got.StartY != z.y0 || got.EndX != z.x1 || got.EndY != z.y1 {
				applied = false
				break
			}
		}
		if applied {
			return zone.Get(id)
		}
		if time.Now().After(deadline) {
			t.Fatalf("bubblezone did not apply the frame's %d zones in time", len(want))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHandleMouseSelectsTabAndRows(t *testing.T) {
	m := model{
		width:     140,
		height:    40,
		activeTab: tabServers,
		snapshot: core.DashboardSnapshot{
			GeneratedAt: time.Now().UTC(),
			Servers: []core.ServerRecord{
				{Name: "alpha"},
				{Name: "beta"},
				{Name: "gamma"},
			},
			CachedLogs: []core.CachedLogPreview{
				{Server: "alpha", Service: "nginx.service", Available: true},
				{Server: "beta", Service: "api.service", Available: true},
			},
			RecentAlerts: []alerts.Alert{
				{ID: "a1", Message: "alpha alert"},
			},
		},
	}

	if !clickZone(t, &m, dashTabID(int(tabAlerts))) {
		t.Fatalf("expected tab click to be handled")
	}
	if m.activeTab != tabAlerts {
		t.Fatalf("expected active tab to switch to alerts, got %v", m.activeTab)
	}

	m.activeTab = tabServers
	if !clickZone(t, &m, dashRowID(int(tabServers), 2)) {
		t.Fatalf("expected server list click to be handled")
	}
	if m.serverIndex != 2 {
		t.Fatalf("expected server index 2, got %d", m.serverIndex)
	}

	m.activeTab = tabLogs
	if !clickZone(t, &m, dashRowID(int(tabLogs), 1)) {
		t.Fatalf("expected log list click to be handled")
	}
	if m.logIndex != 1 {
		t.Fatalf("expected log index 1, got %d", m.logIndex)
	}
}

func TestHandleMouseWheelMovesSelection(t *testing.T) {
	t.Parallel()

	m := model{
		activeTab: tabServers,
		snapshot: core.DashboardSnapshot{
			Servers: []core.ServerRecord{
				{Name: "alpha"},
				{Name: "beta"},
				{Name: "gamma"},
			},
		},
	}

	m.serverIndex = 1
	if !m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}) {
		t.Fatalf("expected wheel down to be handled")
	}
	if m.serverIndex != 2 {
		t.Fatalf("expected server index 2 after wheel down, got %d", m.serverIndex)
	}
	if !m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}) {
		t.Fatalf("expected wheel up to be handled")
	}
	if m.serverIndex != 1 {
		t.Fatalf("expected server index 1 after wheel up, got %d", m.serverIndex)
	}
}

// FND-0636: while a confirmation prompt is open the wheel and tab clicks must
// not move the selection or switch tabs (the prompt acts on the target chosen
// when it opened). A click on a choice chip picks that choice.
func TestPromptBlocksMouseNavigation(t *testing.T) {
	m := newTestDash(t, 30, 160, 45)
	m = dashPress(m, "5")
	m.setCursor(tabAlerts, 2)
	m = dashPress(m, "a")
	if m.prompt == nil {
		t.Fatalf("a should open a prompt")
	}
	target := m.prompt.action.args[len(m.prompt.action.args)-1]
	tabZone := waitFrameZone(t, &m, dashTabID(int(tabServers)))
	for _, ev := range []tea.MouseMsg{
		{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress},
		{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress},
		{X: tabZone.StartX, Y: tabZone.StartY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress},
	} {
		next, cmd := m.Update(ev)
		m = next.(model)
		if cmd != nil {
			t.Fatalf("mouse event %+v ran something while the prompt was open", ev)
		}
	}
	if m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}) {
		t.Fatalf("handleMouse should ignore the wheel while a prompt is open")
	}
	if m.activeTab != tabAlerts || m.alertIndex != 2 || m.prompt == nil {
		t.Fatalf("tab=%v alertIndex=%d prompt=%v: the prompt's screen changed under it", m.activeTab, m.alertIndex, m.prompt != nil)
	}
	if a := m.selectedAlert(); a == nil || a.ID != target {
		t.Fatalf("highlighted alert %v, prompt acts on %s", a, target)
	}

	// Choice chips are clickable.
	exe, out := fakeFleet(t, 0, "")
	m.rt.exe = exe
	m = dashPress(m, "esc", "z")
	if m.prompt == nil || len(m.prompt.choices) != 4 {
		t.Fatalf("z should offer suppression durations")
	}
	chip := waitFrameZone(t, &m, dashPromptID(2))
	next, cmd := m.Update(tea.MouseMsg{X: chip.StartX, Y: chip.StartY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = next.(model)
	if m.prompt != nil || cmd == nil {
		t.Fatalf("a click on a choice chip should pick it (prompt=%v)", m.prompt != nil)
	}
	dashRunCmd(t, cmd)
	data, _ := os.ReadFile(out)
	if want := "alerts\nsuppress\n--for\n24h0m0s\n--\n" + target + "\n"; !strings.Contains(string(data), want) {
		t.Fatalf("chip click argv = %q, want it to contain %q", data, want)
	}
}
