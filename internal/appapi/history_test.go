// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/pkg/proto"
)

// storeDisk writes one reading an hour of the server's disk: usage(h) is the
// value h hours ago, and NaN leaves that hour out.
func (h *harness) storeDisk(t *testing.T, server string, hours int, usage func(ago int) float64) {
	t.Helper()
	var entries []store.MetricSnapshotEntry
	now := time.Now().UTC()
	for ago := hours; ago >= 0; ago-- {
		v := usage(ago)
		if math.IsNaN(v) {
			continue
		}
		at := now.Add(-time.Duration(ago) * time.Hour)
		data, err := json.Marshal(proto.MetricsSnapshot{Timestamp: at, CPUPercent: 10, MemoryPercent: 50, DiskPercent: v})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, store.MetricSnapshotEntry{Server: server, Timestamp: at, Payload: string(data)})
	}
	if err := h.app.MetricsDB.InsertMetricSnapshots(entries); err != nil {
		t.Fatal(err)
	}
}

func audit(t *testing.T, app *core.App, action, target, details string) {
	t.Helper()
	if err := app.Audit(action, target, details); err != nil {
		t.Fatal(err)
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	h.addServer(t, core.ServerRecord{Name: "db"})
	h.storeDisk(t, "web", 23, func(ago int) float64 {
		if ago == 12 {
			return math.NaN()
		}
		return 40.04
	})
	audit(t, h.app, "exec.run", "web", `command="uptime" exit_code=0`)
	audit(t, h.app, "exec.run", "db", `command="uptime" exit_code=0`)
	audit(t, h.app, "exec.run.start", "db", `command="uptime"`)
	audit(t, h.app, "service.restart", "web/nginx.service", "state=active/running")

	got := want[historyAnswer](t, h, "GET", "/api/app/history?hours=24&buckets=24", nil)
	if got.BucketSeconds != 3600 || !got.From.Add(24*time.Hour).Equal(got.To) || got.Sampled || time.Since(got.From) > 24*time.Hour || got.To.Before(time.Now()) {
		t.Errorf("from %s to %s in steps of %d s, sampled %v", got.From, got.To, got.BucketSeconds, got.Sampled)
	}
	if len(got.Servers) != 2 || got.Servers[1].Name != "web" {
		t.Fatalf("servers %+v", got.Servers)
	}
	gaps := 0
	for i, v := range got.Servers[1].Disk {
		if v == nil {
			gaps++
		} else if *v != 40 {
			t.Errorf("bucket %d is %v", i, *v)
		}
	}
	if gaps != 1 || len(got.Servers[1].CPU) != 24 || got.Servers[0].Memory[5] != nil {
		t.Errorf("%d gaps in web, db has %v", gaps, got.Servers[0].Memory)
	}
	if len(got.Events) != 2 || got.EventsTruncated {
		t.Fatalf("events %+v", got.Events)
	}
	both, restart := got.Events[0], got.Events[1]
	if both.Kind != "exec" || both.Server != "" || !slices.Equal(both.Servers, []string{"web", "db"}) || both.Detail != "uptime (exit 0)" ||
		!strings.HasSuffix(both.Operator, "(app)") || !strings.HasPrefix(both.Ref, "audit:") {
		t.Errorf("one command on two servers: %+v", both)
	}
	if restart.Kind != "service" || restart.Server != "web" || restart.Title != "Restarted nginx" {
		t.Errorf("restart: %+v", restart)
	}

	one := want[historyAnswer](t, h, "GET", "/api/app/history?server=db&events=1&buckets=7", nil)
	if len(one.Servers) != 1 || len(one.Servers[0].CPU) != 7 || len(one.Events) != 1 || one.Events[0].Server != "db" {
		t.Errorf("one server: %+v", one)
	}
	if none := want[historyAnswer](t, h, "GET", "/api/app/history?events=0", nil); none.Events == nil || len(none.Events) != 0 {
		t.Errorf("events=0: %+v", none.Events)
	}
	h.refused(t, "GET", "/api/app/history?hours=0", nil, 400, "bad-request")
	h.refused(t, "GET", "/api/app/history?buckets=100000", nil, 400, "bad-request")
	h.refused(t, "GET", "/api/app/history?server=none", nil, 404, "unknown-server")
}

func TestHistorySamples(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ servers, buckets, perBucket, want int }{
		{0, 48, 30, 0},     // nothing to read
		{10, 48, 30, 0},    // a day of a small fleet in full
		{100, 48, 30, 5},   // a day of a hundred servers
		{100, 48, 900, 5},  // a month
		{3, 48, 900, 12},   // a month of three servers
		{100, 720, 60, 1},  // very fine
		{1000, 720, 60, 1}, // never none
	} {
		if got := historySamples(c.servers, c.buckets, c.perBucket); got != c.want {
			t.Errorf("historySamples(%d, %d, %d) = %d, want %d", c.servers, c.buckets, c.perBucket, got, c.want)
		}
	}
}

func TestEventLogFollowsTheAuditLog(t *testing.T) {
	t.Parallel()
	app := newController(t)
	now := time.Now().UTC()
	add := func(ago time.Duration, action string) {
		t.Helper()
		if err := app.AuditLog.Append(logs.AuditEntry{Timestamp: now.Add(-ago), Action: action, Target: "web", Details: `command="x"`}); err != nil {
			t.Fatal(err)
		}
	}
	add(48*time.Hour, "exec.run")
	add(5*time.Hour, "exec.run")
	add(time.Hour, "exec.run.failed")
	log := newEventLog(core.AuditLogPath(app.ConfigDir))
	count := func(since time.Duration, want int) {
		t.Helper()
		events, cut, err := log.Since(now.Add(-since))
		if err != nil || cut || len(events) != want {
			t.Fatalf("since %s: %d events, cut %v, %v; want %d", since, len(events), cut, err, want)
		}
		if !slices.IsSortedFunc(events, func(a, b Event) int { return a.At.Compare(b.At) }) {
			t.Fatalf("not in order: %+v", events)
		}
	}
	count(6*time.Hour, 2)
	add(30*time.Minute, "server.reboot")
	add(20*time.Minute, "server.list") // no event
	count(6*time.Hour, 3)
	count(72*time.Hour, 4) // further back than before
	count(40*time.Minute, 1)
}

func TestDescribeAudit(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	for _, c := range []struct {
		action, target, details      string
		kind, server, title, contain string
	}{
		{"exec.run", "web", `command="rm -rf \"/tmp/x\"" timed_out=true`, "exec", "web", "Ran a command", `rm -rf "/tmp/x" (timed out)`},
		{"exec.run", "web", `command="a=1 b" exit_code=137 signal=SIGKILL`, "exec", "web", "Ran a command", "a=1 b (exit 137)"},
		{"exec.run", "web", `command="x" error="connection refused"`, "exec", "web", "Ran a command", "x (no answer)"},
		{"playbook.result", "web", `playbook="site" status=failed steps="a=ok"`, "playbook", "web", "Ran a playbook", "site (failed)"},
		{"server.offline", "web", `error="connection refused"`, "offline", "web", "Went offline", "connection refused"},
		{"file.upload", "web", "a -> b", "transfer", "web", "Uploaded a file", "a -> b"},
		{"file.copy", "web -> web", "web:/a -> web:/b", "transfer", "web", "Copied files", "/a -> /b"},
		{"file.copy.failed", "local -> web", "x", "transfer", "web", "Copied files (failed)", "x"},
		{"file.delete", "local", "/tmp/x", "transfer", "", "Deleted files", "/tmp/x"},
		{"agent.sync", "fleet", "trigger=daemon synced=3 up_to_date=1 failed=1 skipped=0", "deploy", "", "Updated the agents", "3 updated, 1 failed"},
		{"config.set", "app.enabled", `value="off"`, "config", "", "Changed a setting", "app.enabled"},
		{"server.add", "web", "mode=direct address=10.0.0.5 port=2222 user=root", "config", "web", "Added the server", "10.0.0.5:2222, direct connection"},
	} {
		e, ok := describeAudit(logs.AuditEntry{Timestamp: now, Action: c.action, Target: c.target, Details: c.details, Operator: "ada", Hash: strings.Repeat("ab", 32)})
		if !ok || e.Kind != c.kind || e.Server != c.server || e.Title != c.title || !strings.Contains(e.Detail, c.contain) || e.Ref != "audit:abababababab" || e.Operator != "ada" {
			t.Errorf("%s: %+v, %v", c.action, e, ok)
		}
	}
	for _, action := range []string{"metrics.poll.failed", "file.list", "exec.run.start", "service.logs", "webui.command", ""} {
		if e, ok := describeAudit(logs.AuditEntry{Action: action}); ok {
			t.Errorf("%q became the event %+v", action, e)
		}
	}
	// A server's text cannot draw on the screen, or fill it.
	e, _ := describeAudit(logs.AuditEntry{Timestamp: now, Action: "server.offline", Target: "web", Details: `error="` + strings.Repeat("a", 9000) + `"`})
	if len(e.Detail) > 2*maxEventDetail {
		t.Errorf("a detail of %d bytes", len(e.Detail))
	}
	if e, _ := describeAudit(logs.AuditEntry{Action: "file.delete", Target: "web", Details: "a\x1b[2J\nb"}); strings.ContainsAny(e.Detail, "\x1b\n") {
		t.Errorf("control characters in %q", e.Detail)
	}
	// A restart is noticed later than it happened.
	reboot, _ := describeAudit(logs.AuditEntry{Timestamp: now, Action: "server.reboot", Target: "web", Details: "booted_at=" + now.Add(-90*time.Second).Format(time.RFC3339)})
	if !reboot.At.Equal(now.Add(-90 * time.Second)) {
		t.Errorf("restart at %s, noticed at %s", reboot.At, now)
	}
	lying, _ := describeAudit(logs.AuditEntry{Timestamp: now, Action: "server.reboot", Target: "web", Details: "booted_at=1999-01-01T00:00:00Z"})
	if !lying.At.Equal(now) {
		t.Errorf("an impossible time was believed: %s", lying.At)
	}
}

// What the audit log has as name=value reads as plain words.
func TestDescribeAuditInPlainWords(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("0f", 32)
	for _, c := range []struct{ action, target, details, title, detail string }{
		{"file.upload", "web", "/a b -> /c (3000000 bytes, sha256=" + hash + ")", "Uploaded a file", "/a b -> /c (3 MB)"},
		{"file.download", "web", "/a -> /c (12 bytes, sha256=" + hash + ")", "Downloaded a file", "/a -> /c (12 bytes)"},
		{"file.copy", "local -> web", "local:/a -> web:/c (web UI)", "Copied files", "/a -> /c"},
		{"file.copy", "web -> db", "web:/a -> db:/c", "Copied files", "web:/a -> db:/c"},
		{"file.delete", "web", "/a recursive=true", "Deleted files", "/a"},
		{"file.delete.failed", "web", "/a error=delete_failed: removeat a: no such file or directory", "Deleted files (failed)", "/a: no such file or directory"},
		{"file.sync.stop", "web", "/home/me/site (local->remote) web:/srv/site no-delete", "Synced a folder", "/home/me/site -> /srv/site"},
		{"file.sync.stop", "web", "/home/me/site (remote->local) web:/srv/site dry-run", "Synced a folder", "/srv/site -> /home/me/site (only looked)"},
		{"file.edit", "web", "/etc/x resolved=/etc/y undo=true", "Edited a file", "/etc/x -> /etc/y (taken back)"},
		{"server.add", "web", "mode=direct address=fd00::1 port=2222 user=root", "Added the server", "[fd00::1]:2222, direct connection"},
		{"server.remove", "web", "record_unreadable=true force=true (agent state unknown)", "Removed the server", ""},
		{"server.bootstrap", "web", "mode=direct login=root:22 service=x", "Installed the agent", "signed in as root:22"},
		{"agent.install", "web", "version=3.0.0 service=x port=2222 login=root:22", "Installed the agent", "version 3.0.0"},
		{"template.apply", "web", "base services=2 rules=1 ports=0", "Applied a template", "base"},
		{"cron.add", "web", "name=nightly ok", "Added a scheduled job", "nightly"},
		{"config.set", "app.enabled", `value="off"`, "Changed a setting", "app.enabled = off"},
		{"config.set", "alerts", limitsText(alertLimits{CPU: core.AlertLimit{Warning: 90, Critical: 95}, Memory: core.AlertLimit{Warning: 85, Critical: 95}, Disk: core.AlertLimit{Warning: 82.5, Critical: 95}, RepeatHours: 6}), "Changed a setting", "warnings from 90% CPU, 85% memory, 82.5% disk"},
		{"update.apply", "v3.0.0", "channel=stable", "Updated fleet", "v3.0.0"},
		{"service.restart", "web/nginx.service", "state=active/running", "Restarted nginx", ""},
		{"service.stop.failed", "web/cron", `task="service" error="x"`, "Stopped cron (failed)", ""},
		{"port.open", "web/443/tcp", "fw allow backend=ufw", "Opened port 443", ""},
		{"port.close", "web/53/udp", "fw close backend=ufw", "Closed port 53/udp", ""},
		{"port.close", "web/22", "", "Closed port 22", ""},
		{"exec.run", "web", `task="restart" command="shutdown" exit_code=0`, "Restarted the server", ""},
		{"exec.run", "web", `task="restart" command="shutdown" error="EOF"`, "Restarting the server failed", "no answer"},
		{"exec.run", "web", `task="check-updates" command="say \" exit_code=1\"" exit_code=0`, "Looked for updates", ""},
		{"exec.run", "web", `command="echo task=\"restart\"" exit_code=0`, "Ran a command", `echo task="restart" (exit 0)`},
		{"playbook.end", "web", `run=1 playbook="/b/shop.yaml" title="Release the shop" check=false state=succeeded duration_ms=4`, "Ran the playbook Release the shop", ""},
		{"playbook.end", "web", `run=1 playbook="/b/shop.yaml" title="Release the shop" check=true state=failed duration_ms=4`, "Tried the playbook Release the shop", "Something went wrong"},
		{"playbook.end", "web", `run=1 playbook="/b/shop.yaml" title="x" check=false state=canceled duration_ms=4 error="no"`, "Ran the playbook x", "Stopped"},
		{"ansible.end", "web", `run=1 playbook="/srv/site.yml" check=false state=succeeded duration_ms=4`, "Ran a playbook", "site.yml"},
		{"ansible.end", "web", `run=1 playbook="/srv/site.yml" check=true state=failed duration_ms=4`, "Tried a playbook", "site.yml (failed)"},
	} {
		e, ok := describeAudit(logs.AuditEntry{Action: c.action, Target: c.target, Details: c.details})
		if !ok || e.Title != c.title || e.Detail != c.detail {
			t.Errorf("%s: %q, %q, want %q, %q", c.action, e.Title, e.Detail, c.title, c.detail)
		}
	}
	if e, ok := describeAudit(logs.AuditEntry{Action: "agent.sync", Target: "fleet", Details: "trigger=daemon synced=0 up_to_date=4 failed=0 skipped=0"}); ok {
		t.Errorf("a sync that changed nothing became %+v", e)
	}
	if e, ok := describeAudit(logs.AuditEntry{Action: "file.delete", Target: "web", Details: "/srv/.fleet-case-probe-0f16cc62e2"}); ok {
		t.Errorf("a look at the server's file names became %+v", e)
	}
	if e, ok := describeAudit(logs.AuditEntry{Action: "playbook.result", Target: "web", Details: `playbook="x" status=ok steps="run=ok" run=1`}); ok {
		t.Errorf("a server's part of a run became %+v", e)
	}
	e, _ := describeAudit(logs.AuditEntry{Action: "ansible.end", Target: "db,web", Details: `playbook="site.yml" state=canceled`})
	if !slices.Equal(e.Servers, []string{"db", "web"}) || e.Server != "" || e.Detail != "site.yml (stopped)" {
		t.Errorf("a run on two servers: %+v", e)
	}
	for size, want := range map[int64]string{0: "0 bytes", 999: "999 bytes", 1000: "1 KB", 1536: "1.5 KB", 999_999: "1 MB", 12_300_000_000: "12.3 GB", 250_000: "250 KB"} {
		if got := tasks.Bytes(size); got != want {
			t.Errorf("%d: %q, want %q", size, got, want)
		}
	}
}

// The upload of one file is in the audit log as an upload and as a copy.
func TestMergeEventsListsATransferOnce(t *testing.T) {
	t.Parallel()
	at := time.Now()
	e := func(seconds int, server, title, detail string) Event {
		return Event{At: at.Add(time.Duration(seconds) * time.Second), Kind: kindTransfer, Server: server, Title: title, Detail: detail}
	}
	got := mergeEvents([]Event{
		e(0, "web", "Uploaded a file", "/a -> /b (3 MB)"), e(1, "web", "Copied files", "/a -> /b"),
		e(2, "db", "Copied files", "/a -> /b"), e(3, "web", "Copied files", "/dir -> /b"), e(90, "web", "Copied files", "/a -> /b"),
	})
	if len(got) != 4 || got[0].Title != "Uploaded a file" || got[1].Server != "db" || got[2].Detail != "/dir -> /b" || got[3].Server != "web" {
		t.Errorf("%+v", got)
	}
}

func TestMergeEvents(t *testing.T) {
	t.Parallel()
	at := time.Now()
	e := func(seconds int, server, detail string) Event {
		return Event{At: at.Add(time.Duration(seconds) * time.Second), Kind: "exec", Server: server, Title: "Ran", Detail: detail}
	}
	got := mergeEvents([]Event{e(0, "a", "x"), e(1, "b", "y"), e(2, "b", "x"), e(3, "a", "x"), e(200, "c", "x"), e(201, "", "z"), e(202, "", "z")})
	var brief []string
	for _, e := range got {
		brief = append(brief, e.Server+"["+strings.Join(e.Servers, ",")+"]"+e.Detail)
	}
	if want := []string{"[a,b]x", "b[]y", "c[]x", "[]z", "[]z"}; !slices.Equal(brief, want) {
		t.Errorf("merged to %q, want %q", brief, want)
	}
}

func points(hours int, value func(i int) float64) []trendPoint {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var out []trendPoint
	for i := range hours {
		if v := value(i); !math.IsNaN(v) {
			out = append(out, trendPoint{At: start.Add(time.Duration(i) * time.Hour), Value: v})
		}
	}
	return out
}

func TestDiskTrendFindsClearGrowth(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	for name, value := range map[string]func(i int) float64{
		"straight": func(i int) float64 { return 60 + 2.4*float64(i)/24 },
		"noisy":    func(i int) float64 { return 60 + 2.4*float64(i)/24 + random.Float64() - 0.5 },
		"in steps of a day": func(i int) float64 {
			return 60 + 2.4*float64(i/24) + 1.2
		},
		"with wild readings": func(i int) float64 {
			if i%25 == 7 {
				return 3
			}
			return 60 + 2.4*float64(i)/24
		},
		"with an outage": func(i int) float64 {
			if i > 60 && i < 110 {
				return math.NaN()
			}
			return 60 + 2.4*float64(i)/24
		},
	} {
		trend, ok := fitDiskTrend(points(168, value))
		if !ok {
			t.Errorf("%s: no trend", name)
			continue
		}
		if math.Abs(trend.perDay-2.4) > 0.3 {
			t.Errorf("%s: %.2f points a day, want 2.4", name, trend.perDay)
		}
		// 60 + 7 days at 2.4 is 76.8, so 23.2 points are left: 9.7 days.
		left := trend.fullAt.Sub(trend.points[len(trend.points)-1].At).Hours() / 24
		if math.Abs(left-9.7) > 1.5 {
			t.Errorf("%s: full in %.1f days, want about 9.7", name, left)
		}
	}
}

func TestDiskTrendSaysNothingWhenUnclear(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(3, 4))
	for name, series := range map[string][]trendPoint{
		"none":         nil,
		"flat":         points(168, func(int) float64 { return 70 }),
		"noise":        points(168, func(int) float64 { return 70 + 6*random.Float64() }),
		"falling":      points(168, func(i int) float64 { return 90 - float64(i)/24 }),
		"a short time": points(20, func(i int) float64 { return 50 + float64(i) }),
		"far away":     points(168, func(i int) float64 { return 20 + 1.2*float64(i)/24/2 }),
		"stopped":      points(168, func(i int) float64 { return 50 + 3*math.Min(float64(i), 90)/24 }),
		"full already": points(168, func(i int) float64 { return math.Min(100, 90+5*float64(i)/24) }),
		"cleaned up": points(168, func(i int) float64 {
			v := 40 + 6*float64(i)/24
			if i > 163 {
				v -= 35
			}
			return v
		}),
		"up and down":    points(168, func(i int) float64 { return 60 + 15*math.Sin(float64(i)/12) }),
		"daily rotation": points(168, func(i int) float64 { return 60 + float64(i%24)/2 }),
	} {
		if trend, ok := fitDiskTrend(series); ok {
			t.Errorf("%s: a trend of %.2f a day, full at %s", name, trend.perDay, trend.fullAt)
		}
	}
}

// findInsight returns the insight with that id.
func findInsight(t *testing.T, list []Insight, id string) *Insight {
	t.Helper()
	var found *Insight
	for i := range list {
		if list[i].ID == id {
			if found != nil {
				t.Errorf("%s is listed twice", id)
			}
			found = &list[i]
		}
	}
	return found
}

func TestInsights(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := time.Now().UTC()
	get := func() []Insight {
		t.Helper()
		got := want[insightsAnswer](t, h, "GET", "/api/app/insights", nil)
		if len(got.Problems) != 0 {
			t.Fatalf("problems %q", got.Problems)
		}
		return got.Insights
	}
	if got := get(); got == nil || len(got) != 0 {
		t.Fatalf("a new controller has %+v", got)
	}

	up := core.ServerObservation{Reachable: true, LastSeen: now}
	h.addServer(t, core.ServerRecord{Name: "fine", Observed: up})
	h.addServer(t, core.ServerRecord{Name: "new"})
	h.addServer(t, core.ServerRecord{Name: "gone", KeyPath: "/home/ada/.ssh/id_gone", Observed: core.ServerObservation{LastSeen: now.Add(-20 * time.Minute), LastError: "cannot use /home/ada/.ssh/id_gone"}})
	h.addServer(t, core.ServerRecord{Name: "filling", Observed: up})
	h.addServer(t, core.ServerRecord{Name: "web", Observed: up, Services: []core.ServiceRecord{
		{Name: "nginx.service", ActiveState: "failed", Critical: true, ObservedAt: now}, {Name: "cron.service", ActiveState: "active"},
	}})
	h.storeDisk(t, "filling", 167, func(ago int) float64 { return 95 - 3*float64(ago)/24 })
	h.storeDisk(t, "fine", 167, func(int) float64 { return 50 })
	save := func(a alerts.Alert) {
		t.Helper()
		if err := h.app.Alerts.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	save(alerts.Alert{ID: "gone-offline", Code: core.CollectionFailureAlertCode, Server: "gone", Severity: alerts.SeverityCritical, Message: "metrics collection failed", CreatedAt: now.Add(-19 * time.Minute)})
	save(alerts.Alert{ID: "filling-disk", Code: "metrics.disk.warning", Server: "filling", Severity: alerts.SeverityWarning, Message: "disk usage is 95.0% on filling", CreatedAt: now.Add(-3 * time.Hour)})
	save(alerts.Alert{ID: "fine-cpu", Code: "metrics.cpu.warning", Server: "fine", Severity: alerts.SeverityWarning, Message: "CPU usage is 85.0% on fine", CreatedAt: now.Add(-time.Minute)})
	event := func(ago time.Duration, action, target, details string) {
		t.Helper()
		if err := h.app.AuditLog.Append(logs.AuditEntry{Timestamp: now.Add(-ago), Action: action, Target: target, Details: details, Operator: "ada"}); err != nil {
			t.Fatal(err)
		}
	}
	event(50*time.Minute, "exec.run", "gone", `command="too early" exit_code=0`)
	event(21*time.Minute, "exec.run", "gone", `command="reboot" exit_code=0`)
	event(21*time.Minute, "exec.run", "fine", `command="elsewhere" exit_code=0`)
	event(5*time.Minute, "exec.run", "gone", `command="too late" exit_code=0`)
	approval, err := core.NewApprovalStore(h.app.ConfigDir).Stage("web", "reboot", 0)
	if err != nil {
		t.Fatal(err)
	}

	got := get()
	if len(got) != 5 {
		t.Errorf("%d insights: %+v", len(got), got)
	}
	gone := findInsight(t, got, "offline:gone")
	if gone == nil || gone.Severity != "critical" || !slices.Equal(gone.AlertIDs, []string{"gone-offline"}) || !gone.Since.Equal(now.Add(-20*time.Minute).Truncate(time.Nanosecond)) {
		t.Fatalf("offline: %+v", gone)
	}
	if gone.Event == nil || gone.Event.Detail != "reboot (exit 0)" || !strings.HasSuffix(gone.Detail, ": a command was run.") {
		t.Errorf("what was done before: %+v in %q", gone.Event, gone.Detail)
	}
	if len(gone.Times) != 2 || !strings.HasPrefix(gone.Pattern, "Last seen {0}. ") || !strings.HasSuffix(gone.Pattern, " {1}: a command was run.") || strings.ContainsAny(gone.Detail+gone.Pattern, "\x00") {
		t.Errorf("times %v in %q", gone.Times, gone.Pattern)
	}
	for _, word := range []string{"because", "caused", "due to", "/home/ada"} {
		if strings.Contains(gone.Detail, word) {
			t.Errorf("the detail says %q: %s", word, gone.Detail)
		}
	}
	disk := findInsight(t, got, "disk-full:filling")
	if disk == nil || disk.Severity != "critical" || disk.Basis == nil || math.Abs(disk.Basis.PercentPerDay-3) > 0.2 || !slices.Equal(disk.AlertIDs, []string{"filling-disk"}) {
		t.Fatalf("disk: %+v", disk)
	}
	if left := disk.FullAt.Sub(now).Hours() / 24; math.Abs(left-1.67) > 0.5 {
		t.Errorf("full in %.2f days", left)
	}
	if len(disk.Series) == 0 || len(disk.Series) > insightChartPoints || disk.Value == nil || *disk.Value < 94 {
		t.Errorf("chart of %d points, value %v", len(disk.Series), disk.Value)
	}
	if service := findInsight(t, got, "service-failed:web:nginx.service"); service == nil || service.Severity != "critical" || service.Actions[0].Unit != "nginx.service" {
		t.Errorf("service: %+v", service)
	}
	if waiting := findInsight(t, got, "approval:"+approval); waiting == nil || waiting.Actions[0].ApprovalID != approval {
		t.Errorf("approval: %+v", waiting)
	}
	if cpu := findInsight(t, got, "alert:fine-cpu"); cpu == nil || cpu.Kind != "alert" || cpu.Metric != "cpu" || len(cpu.Series) == 0 {
		t.Errorf("CPU: %+v", cpu)
	}
	if !slices.IsSortedFunc(got, func(a, b Insight) int { return severityOrder(a.Severity) - severityOrder(b.Severity) }) {
		t.Errorf("not the most urgent first: %+v", got)
	}

	// A terminal is offered, but not on Windows, where the agent has none.
	hasTerminal := func(in *Insight) bool {
		return in != nil && slices.ContainsFunc(in.Actions, func(a action) bool { return a.ID == "open-terminal" })
	}
	if !hasTerminal(disk) {
		t.Errorf("no terminal is offered: %+v", disk.Actions)
	}
	onWindows := up
	onWindows.OS = "windows"
	h.addServer(t, core.ServerRecord{Name: "filling", Observed: onWindows})
	if in := findInsight(t, get(), "disk-full:filling"); in == nil || hasTerminal(in) || len(in.Actions) < 2 {
		t.Errorf("on Windows: %+v", in)
	}

	// What the user has acknowledged is gone, forecast and all.
	ids := []string{"gone-offline", "filling-disk"}
	want[map[string]string](t, h, "POST", "/api/app/alerts", map[string]any{"ids": ids, "action": "ack"})
	got = get()
	if findInsight(t, got, "offline:gone") != nil || findInsight(t, got, "disk-full:filling") != nil || len(got) != 3 {
		t.Errorf("after acknowledging: %+v", got)
	}
	h.refused(t, "POST", "/api/app/alerts", map[string]any{"ids": []string{"nothing"}, "action": "ack"}, 404, "not-found")
	h.refused(t, "POST", "/api/app/alerts", map[string]any{"ids": ids, "action": "suppress"}, 400, "bad-request")
	h.refused(t, "POST", "/api/app/alerts", map[string]any{"ids": ids, "action": "delete"}, 400, "bad-request")
}

// An insight says that something was done, not how: a script means nothing to
// the one who reads it, and a look that changed nothing is no lead.
func TestInsightsSpeakOfTasks(t *testing.T) {
	t.Parallel()
	at := time.Now()
	event := func(ago time.Duration, details string) Event {
		e, _ := describeAudit(logs.AuditEntry{Timestamp: at.Add(-ago), Action: "exec.run", Target: "web", Details: details})
		return e
	}
	events := []Event{
		event(3*time.Minute, `task="restart" command="p=1; shutdown -r now" exit_code=0`),
		event(2*time.Minute, `task="check-updates" command="apt-get" exit_code=0`),
	}
	near := eventNear(events, "web", at, at)
	if near == nil || !strings.HasSuffix(eventSentence(*near), ": restarted the server.") {
		t.Errorf("near = %+v", near)
	}
	for _, c := range []struct{ title, detail, want string }{
		{"Ran a command", "secret-tool --all (exit 0)", ": a command was run."},
		{"Started a background job", "secret-tool", ": started a background job."},
		{"Opened a terminal", "", ": opened a terminal."},
	} {
		if got := eventSentence(Event{At: at, Kind: kindExec, Title: c.title, Detail: c.detail}); !strings.HasSuffix(got, c.want) {
			t.Errorf("%s: %q", c.title, got)
		}
	}
	command, err := tasks.Command(tasks.Restart, "linux", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	list := approvalInsights([]core.Approval{{ID: "1", Server: "web", Command: command, Status: core.ApprovalPending, RequestedBy: "token:ci", Expires: now.Add(time.Hour)}}, now)
	if len(list) != 1 || list[0].Title != "“Restart” waits for your approval" || strings.Contains(list[0].Detail, "shutdown") {
		t.Errorf("approval: %+v", list)
	}
	if info := describeApproval(core.Approval{Command: command}); info.Task != tasks.Restart {
		t.Errorf("the request is for %q", info.Task)
	}
	if info := describeApproval(core.Approval{Command: command, Exec: &core.ApprovalExec{Env: []string{"PATH=/tmp"}}}); info.Task != "" {
		t.Errorf("with another PATH it is no task, but %q", info.Task)
	}
}

func TestWriteTimes(t *testing.T) {
	at := time.Date(2020, 3, 4, 5, 6, 7, 0, time.UTC)
	in := Insight{Detail: "Seen " + timeAt(at) + " and " + timeAt(at.Add(time.Hour)) + "."}
	in.writeTimes()
	if in.Detail != "Seen "+localTime(at)+" and "+localTime(at.Add(time.Hour))+"." || in.Pattern != "Seen {0} and {1}." || len(in.Times) != 2 || !in.Times[0].Equal(at) {
		t.Errorf("%+v", in)
	}
	braces := Insight{Detail: "{0} was seen " + timeAt(at) + "."}
	braces.writeTimes()
	if braces.Detail != "{0} was seen "+localTime(at)+"." || braces.Pattern != "" {
		t.Errorf("%+v", braces)
	}
	none := Insight{Detail: "It was never reached."}
	none.writeTimes()
	if none.Detail != "It was never reached." || none.Pattern != "" || none.Times != nil {
		t.Errorf("%+v", none)
	}
}

func TestPlainUsage(t *testing.T) {
	for message, want := range map[string]string{
		"disk usage is 88.0% on web-01":  "88% in use",
		"memory usage is 91.6% on db":    "92% in use",
		"nginx is down on web-01":        "nginx is down on web-01",
		"disk usage is 88.0% on a and b": "disk usage is 88.0% on a and b",
	} {
		if got := plainUsage(message); got != want {
			t.Errorf("%q: %q", message, got)
		}
	}
}

// Whoever decides about a request sees every option it has.
func TestApprovalConditions(t *testing.T) {
	full := core.ApprovalExec{
		Timeout: "1m30s", Retry: 2, Backoff: "5s", Guard: true, Confirm: true, OnFail: "systemctl start nginx", IdempotencyKey: "deploy-7",
		Secrets: []string{"DB_PASSWORD=@db"}, Shell: "/bin/bash", Login: true, Env: []string{"PATH=/tmp", "A=b\u202ec"}, Script: "set -e\n\tid\n", ScriptArgs: []string{"one", "two words"},
	}
	got := ""
	for _, c := range approvalConditions(core.Approval{Server: "web", Target: "direct 10.0.0.1:2222", Exec: &full}) {
		got += c.Label + ": " + c.Value + "\n"
	}
	want := `The script: set -e
	id

Argument 1: one
Argument 2: two words
Run by: /bin/bash
Signs in first: With the user's own settings on the server
Variable: PATH=/tmp
Variable: "A=b\u202ec"
Secret: DB_PASSWORD, from the stored secret db
If it fails, this runs: systemctl start nginx
If the connection fails: It is tried up to 2 more times, waiting 5 seconds
Stopped after: 1 minute 30 seconds
Could cut off Fleet: It does not run then
Your rules: It counts as confirmed
Runs only once: An earlier result for “deploy-7” is used again
Address: 10.0.0.1:2222
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	// An option without a line would be approved unseen.
	fields := reflect.TypeFor[core.ApprovalExec]()
	for i := range fields.NumField() {
		e := core.ApprovalExec{}
		switch f := reflect.ValueOf(&e).Elem().Field(i); f.Kind() {
		case reflect.String:
			f.SetString("1m")
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int:
			f.SetInt(1)
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"A=b"}))
		default:
			t.Fatalf("%s is a %s", fields.Field(i).Name, f.Kind())
		}
		// The wait alone changes nothing: it is between the tries.
		if name := fields.Field(i).Name; name != "Backoff" && len(approvalConditions(core.Approval{Exec: &e})) == 0 {
			t.Errorf("%s is not shown", name)
		}
	}

	run := approvalConditions(core.Approval{Ansible: &core.ApprovalAnsible{Targets: map[string]string{"web": "", "db": ""}, Check: true, Options: []string{"--tags=x"}}})
	if len(run) != 3 || run[0].Value != "db, web" || run[1].Label != "Trial run" || !run[2].Code {
		t.Errorf("a playbook: %+v", run)
	}
	run = approvalConditions(core.Approval{Ansible: &core.ApprovalAnsible{Options: []string{"--limit", "web", "-e", "a=1\n--become", "--become", "-e", ""}}})
	if want := []condition{{Label: "Option --limit", Value: "web", Code: true}, {Label: "Option -e", Value: `"a=1\n--become"`, Code: true},
		{Label: "Option", Value: "--become", Code: true}, {Label: "Option -e", Value: `""`, Code: true}}; !slices.Equal(run, want) {
		t.Errorf("the options of a playbook: %+v", run)
	}
	run = approvalConditions(core.Approval{Playbook: &core.ApprovalRun{Title: "Shop", Targets: map[string]string{"web": ""}, Options: []string{"--set", "v=1"}, Shown: []core.ApprovalDetail{{Label: "Version", Value: "1"}}}})
	if want := []condition{{Label: "Playbook", Value: "Shop"}, {Label: "Servers", Value: "web"}, {Label: "Version", Value: "1"}}; !slices.Equal(run, want) {
		t.Errorf("one of fleet's playbooks: %+v", run)
	}
}

// One variable or argument with a line break is not shown as several, and is
// marked.
func TestApprovalShowsOneVariableAsOne(t *testing.T) {
	two := describeApproval(core.Approval{Command: "x", Exec: &core.ApprovalExec{Env: []string{"DRY_RUN=1", "MODE=safe"}}})
	one := describeApproval(core.Approval{Command: "x", Exec: &core.ApprovalExec{Env: []string{"A=x\nDRY_RUN=1\nMODE=safe"}}})
	if len(two.Conditions) != 2 || two.Unusual {
		t.Errorf("two variables: %+v", two)
	}
	if len(one.Conditions) != 1 || one.Conditions[0].Value != `"A=x\nDRY_RUN=1\nMODE=safe"` || !one.Unusual {
		t.Errorf("one variable: %+v", one)
	}
	arg := describeApproval(core.Approval{Command: "x", Exec: &core.ApprovalExec{Script: "x", ScriptArgs: []string{"--delete\n--dry-run", ""}}})
	if len(arg.Conditions) != 3 || arg.Conditions[1].Value != `"--delete\n--dry-run"` || arg.Conditions[2].Value != `""` || !arg.Unusual {
		t.Errorf("arguments: %+v", arg)
	}
	for name, approval := range map[string]core.Approval{
		"an option": {Ansible: &core.ApprovalRun{Options: []string{"-e", "a=1\nb=2"}}},
		"an input":  {Playbook: &core.ApprovalRun{Shown: []core.ApprovalDetail{{Label: "Note", Value: "a\u202eb"}}}},
	} {
		if !describeApproval(approval).Unusual {
			t.Errorf("%s is not marked", name)
		}
	}
	if describeApproval(core.Approval{Playbook: &core.ApprovalRun{Shown: []core.ApprovalDetail{{Label: "Note", Value: "two\nlines"}}}}).Unusual {
		t.Error("an input may have several lines")
	}
}
