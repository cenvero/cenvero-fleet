// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

func dashText(m model) string { return strings.Join(plainLines(m.View()), "\n") }

// lineWith returns the first line of frame holding all of want.
func lineWith(t *testing.T, frame string, want ...string) string {
	t.Helper()
	for _, ln := range strings.Split(frame, "\n") {
		all := true
		for _, w := range want {
			all = all && strings.Contains(ln, w)
		}
		if all {
			return ln
		}
	}
	t.Fatalf("no line with %q:\n%s", want, frame)
	return ""
}

// A reading the agent could not take arrives as 0 with a flag. It is shown as
// unknown everywhere, left out of averages and top lists, and sorted last.
func TestDashboardShowsUnknownReadings(t *testing.T) {
	t.Parallel()
	data := testDashData(3, dashTestNow)
	for i := range data.Servers {
		mt := &data.Servers[i].Metrics
		mt.CPUPercent, mt.MemoryPercent, mt.DiskPercent, mt.Load1 = 40, 50, 60, 1
	}
	blind := &data.Servers[0].Metrics
	blind.CPUPercent, blind.MemoryPercent, blind.DiskPercent, blind.Load1 = 0, 0, 0, 0
	blind.MemoryTotalBytes, blind.MemoryUsedBytes, blind.DiskTotalBytes, blind.DiskUsedBytes = 0, 0, 0, 0
	blind.CPUUnavailable, blind.MemoryUnavailable, blind.DiskUnavailable, blind.LoadUnavailable = true, true, true, true

	for _, size := range [][2]int{{160, 45}, {120, 40}, {80, 24}} {
		m := newTestDashWith(t, data, size[0], size[1])
		f := &m.base.fleet
		if f.reporting != 3 || f.avgCPU != 40 || f.avgMem != 50 || f.avgDisk != 60 {
			t.Fatalf("averages %v %v %v of %d servers count the unknown readings", f.avgCPU, f.avgMem, f.avgDisk, f.reporting)
		}
		for _, list := range [][]int{f.topCPU, f.topMem, f.topDisk} {
			if len(list) != 2 {
				t.Fatalf("top list %v holds an unknown reading", list)
			}
		}
		if frame := dashText(m); strings.Contains(frame, "0.0%") || strings.Contains(frame, "NaN") {
			t.Fatalf("%v: the overview shows an unknown reading as a number:\n%s", size, frame)
		}
		m = dashPress(m, "2")
		frame := dashText(m)
		if row := lineWith(t, frame, "›node-000"); strings.Contains(row, "0.0%") || strings.Contains(row, "0.00") || !strings.Contains(row, " - ") {
			t.Fatalf("%v: the row shows %q", size, row)
		}
		if strings.Contains(frame, "NaN") || strings.Contains(frame, "0.0%") {
			t.Fatalf("%v:\n%s", size, frame)
		}
	}

	m := dashPress(newTestDashWith(t, data, 160, 45), "2")
	if s, _ := m.selectedServer(); s.Name != "node-000" {
		t.Fatalf("setup: %s is selected", s.Name)
	}
	if ln := lineWith(t, dashText(m), "LOAD  "); !strings.Contains(ln, "LOAD  unknown") {
		t.Fatalf("load line %q", ln)
	}
	rows := m.base.rows
	for _, col := range []serverSortCol{ssCPU, ssMem, ssDisk, ssLoad} {
		if dashCompareServers(&m.snapshot, &rows[0], &rows[1], col) >= 0 {
			t.Errorf("sorting by %s puts an unknown reading above a known one", serverSortNames[col])
		}
	}

	// Nobody could read the CPU: no average to show, and not "0%".
	for i := range data.Servers {
		data.Servers[i].Metrics.CPUPercent, data.Servers[i].Metrics.CPUUnavailable = 0, true
	}
	m = newTestDashWith(t, data, 160, 45)
	if ln := lineWith(t, dashText(m), "CPU  ", "unknown"); strings.Contains(ln, "0.0%") {
		t.Fatalf("resources line %q", ln)
	}
	if got := dashMax64(math.NaN(), 3, math.NaN(), 7); got != 7 {
		t.Errorf("the largest of the known values is 7, not %v", got)
	}
}

// Unknown samples leave a gap in the history graph.
func TestDashboardHistoryHasGaps(t *testing.T) {
	t.Parallel()
	m := dashPress(newTestDash(t, 10, 160, 45), "2")
	s, _ := m.selectedServer()
	points := make([]core.MetricPoint, 20)
	for i := range points {
		points[i] = core.MetricPoint{Timestamp: dashTestNow.Add(time.Duration(i-20) * time.Minute), CPU: 99, Memory: 99, Disk: 99}
	}
	points[10] = core.MetricPoint{Timestamp: points[10].Timestamp, CPUUnknown: true, MemoryUnknown: true, DiskUnknown: true}
	next, _ := m.Update(dashHistMsg{server: s.Name, stamp: s.Metrics.Timestamp, points: points})
	frame := dashText(next.(model))
	want := strings.Repeat("█", 10) + " " + strings.Repeat("█", 9)
	for _, label := range []string{"CPU   ", "MEM   ", "DISK  "} {
		lineWith(t, frame, label+want)
	}
}

// A server whose record cannot be read is missing from every list: the
// dashboard says so on each size, and names it with the reason.
func TestDashboardShowsUnreadableServers(t *testing.T) {
	t.Parallel()
	data := testDashData(3, dashTestNow)
	data.UnreadableServers = []core.UnreadableServerInfo{{Name: "db-01", Error: "toml: line 3: bad value"}, {Name: "db-02", Error: "permission denied"}}
	for _, size := range [][2]int{{160, 45}, {120, 40}, {80, 24}} {
		m := newTestDashWith(t, data, size[0], size[1])
		lineWith(t, dashText(m), "Fleet", "2 unreadable")
		lineWith(t, dashText(dashPress(m, "2")), "Servers", "2 unreadable")
	}
	frame := dashText(dashPress(newTestDashWith(t, data, 160, 45), "6"))
	lineWith(t, frame, "db-01", "toml: line 3")
	lineWith(t, frame, "db-02", "permission denied")

	// With no readable server at all, this is not a new installation.
	data = testDashData(0, dashTestNow)
	data.UnreadableServers = []core.UnreadableServerInfo{{Name: "db-01", Error: "permission denied"}}
	m := newTestDashWith(t, data, 120, 40)
	frame = dashText(m)
	if strings.Contains(frame, "Get started") {
		t.Fatalf("the overview tells how to add the first server:\n%s", frame)
	}
	lineWith(t, frame, "db-01", "permission denied")
	lineWith(t, dashText(dashPress(m, "2")), "No server record could be read")

	if frame := dashText(newTestDash(t, 3, 160, 45)); strings.Contains(frame, "unreadable") {
		t.Fatalf("nothing is unreadable:\n%s", frame)
	}
}

// FND-0623: the age of a recorded service state is shown where it is known.
func TestDashboardShowsServiceStateAge(t *testing.T) {
	t.Parallel()
	svc := func(name string, age time.Duration) core.ServiceRecord {
		r := core.ServiceRecord{Name: name, ActiveState: "active"}
		if age > 0 {
			r.ObservedAt = dashTestNow.Add(-age)
		}
		return r
	}
	for _, tc := range []struct {
		want string
		svcs []core.ServiceRecord
	}{
		{"state read 5m ago", []core.ServiceRecord{svc("a", 5*time.Minute), svc("b", 5*time.Minute)}},
		{"state read 5m to 3h ago", []core.ServiceRecord{svc("a", 3*time.Hour), svc("b", 5*time.Minute)}},
		{dashSvcStateNote, []core.ServiceRecord{svc("a", 5*time.Minute), svc("b", 0)}},
	} {
		if got := dashSvcNote(dashTestNow, tc.svcs...); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
	data := testDashData(3, dashTestNow)
	data.Servers[0].Services = []core.ServiceRecord{svc("api.service", 3*time.Hour), svc("old.service", 0)}
	m := newTestDashWith(t, data, 200, 50)
	frame := dashText(dashPress(m, "3"))
	lineWith(t, frame, "SERVICE", "READ")
	if ln := lineWith(t, frame, "node-000", "api.service"); !strings.Contains(ln, " 3h ") {
		t.Errorf("row %q has no age", ln)
	}
	data.Servers[0].Services = data.Servers[0].Services[:1]
	lineWith(t, dashText(dashPress(newTestDashWith(t, data, 200, 50), "2")), "Services 1", "state read 3h ago")
}

// FND-0625: the time on metrics is the server's own, and metrics much older
// than the last contact stand out.
func TestDashboardMarksOldMetrics(t *testing.T) {
	t.Parallel()
	data := testDashData(2, dashTestNow)
	s := &data.Servers[0]
	lineWith(t, dashText(dashPress(newTestDashWith(t, data, 160, 45), "2")), "metrics 30s ago by its own clock")
	if dashMetricsLag(s, 5*time.Minute) {
		t.Error("fresh metrics count as old")
	}
	s.Metrics.Timestamp = dashTestNow.Add(-2 * time.Hour)
	if !dashMetricsLag(s, 5*time.Minute) {
		t.Error("metrics from two hours before the last contact count as fresh")
	}
	s.Observed.LastSeen = s.Metrics.Timestamp.Add(time.Minute)
	if dashMetricsLag(s, 5*time.Minute) {
		t.Error("metrics as old as the last contact are not behind it")
	}

	// With a time of receipt the age is the controller's, whatever the
	// server's clock says, and a wrong clock is named.
	s.Observed.LastSeen, s.Observed.MetricsAt = dashTestNow, dashTestNow.Add(-20*time.Second)
	for offset, want := range map[time.Duration]string{
		0:              "",
		2 * time.Hour:  "its clock is 2h ahead",
		-3 * time.Hour: "its clock is 3h behind",
	} {
		s.Metrics.Timestamp = s.Observed.MetricsAt.Add(offset)
		frame := dashText(dashPress(newTestDashWith(t, data, 160, 45), "2"))
		lineWith(t, frame, "metrics 20s ago")
		if want != "" {
			lineWith(t, frame, want)
		} else if strings.Contains(frame, "clock") {
			t.Errorf("a right clock is reported:\n%s", frame)
		}
		if dashMetricsLag(s, 5*time.Minute) {
			t.Errorf("clock off by %s: metrics received just now count as old", offset)
		}
	}
	s.Observed.MetricsAt = dashTestNow.Add(-2 * time.Hour)
	if !dashMetricsLag(s, 5*time.Minute) {
		t.Error("metrics received two hours before the last contact count as fresh")
	}
}

// dashClean removes what the finished frame would lose anyway, so a text is
// measured, cut and matched as it is drawn.
func TestDashCleanRemovesFormatCharacters(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a\u202eb\u2066c\u2069\u200bd\ufeffe": "abcde",
		"tab\there\u200b":                     "tab here",
		"line\u2028break":                     "line break",
		"family \U0001F468\u200d\U0001F469":   "family \U0001F468\u200d\U0001F469",
		"plain":                               "plain",
		"caf\u00e9":                           "caf\u00e9",
		"\x1b[31m\u202e":                      "\uFFFD[31m",
	} {
		if got := dashClean(in); got != want {
			t.Errorf("dashClean(%q) = %q, want %q", in, got, want)
		}
	}
}
