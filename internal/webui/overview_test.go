// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func getOverview(t *testing.T, s *Server, base string) (int, overviewPayload, string) {
	t.Helper()
	res, err := tokenGet(base + "/api/overview?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	var out overviewPayload
	_ = json.Unmarshal(body, &out)
	return res.StatusCode, out, string(body)
}

func seedOverview(t *testing.T, s *Server) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.app.SaveServer(core.ServerRecord{
		Name: "web-01", Mode: transport.ModeDirect, Address: "10.0.0.5",
		KeyPath: "/very/secret/id_ed25519", EnrollSecret: "enroll-secret-value",
		Agent:    core.AgentInstall{LoginKey: "/secret/login-key"},
		Observed: core.ServerObservation{Reachable: true, OS: "linux", Arch: "amd64", LastSeen: now, AgentVersion: "2.4.3"},
		Metrics:  proto.MetricsSnapshot{Timestamp: now, CPUPercent: 42.5, MemoryPercent: 61, DiskPercent: 93},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.app.SaveServer(core.ServerRecord{
		Name: "db-01", Mode: transport.ModeReverse,
		Observed: core.ServerObservation{Reachable: false, LastSeen: now.Add(-time.Hour), LastError: "connection refused"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := core.NewTagStore(s.app.ConfigDir).SetTags("web-01", map[string]string{"role": "web", "env": "prod"}); err != nil {
		t.Fatal(err)
	}
	acked := now
	suppressed := now.Add(time.Hour)
	for _, a := range []alerts.Alert{
		{ID: "a1", Server: "web-01", Severity: alerts.SeverityCritical, Message: "disk 93%", CreatedAt: now, UpdatedAt: now},
		{ID: "a2", Server: "db-01", Severity: alerts.SeverityWarning, Message: "unreachable", CreatedAt: now, UpdatedAt: now},
		{ID: "a3", Server: "web-01", Severity: alerts.SeverityWarning, Message: "acked", CreatedAt: now, AcknowledgedAt: &acked},
		{ID: "a4", Server: "web-01", Severity: alerts.SeverityInfo, Message: "muted", CreatedAt: now, SuppressedUntil: &suppressed},
	} {
		if err := s.app.Alerts.Save(a); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOverviewListsServersAlertsAndTags(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	code, out, raw := getOverview(t, s, ts.URL)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}
	// Credential-bearing fields must never reach the browser.
	for _, secret := range []string{"enroll-secret-value", "/very/secret/id_ed25519", "/secret/login-key", "key_path", "enroll_secret", "login_key"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("overview leaked %q: %s", secret, raw)
		}
	}
	if out.Summary.Total != 2 || out.Summary.Online != 1 || out.Summary.Offline != 1 {
		t.Fatalf("summary = %+v", out.Summary)
	}
	if out.Summary.Alerts.Critical != 1 || out.Summary.Alerts.Warning != 1 || out.Summary.Alerts.Info != 0 {
		t.Fatalf("alert summary = %+v (acked/suppressed alerts must not count)", out.Summary.Alerts)
	}
	if len(out.Alerts) != 2 {
		t.Fatalf("open alerts = %+v", out.Alerts)
	}
	byName := map[string]overviewServer{}
	for _, srv := range out.Servers {
		byName[srv.Name] = srv
	}
	web := byName["web-01"]
	if web.Status != "online" || web.Mode != "direct" || web.Metrics == nil || web.Metrics.DiskPercent == nil || *web.Metrics.DiskPercent != 93 || web.Tags["role"] != "web" || web.Alerts.Critical != 1 {
		t.Fatalf("web-01 = %+v", web)
	}
	db := byName["db-01"]
	if db.Status != "offline" || db.Mode != "reverse" || db.Metrics != nil || db.LastError != "connection refused" || db.Alerts.Warning != 1 {
		t.Fatalf("db-01 = %+v", db)
	}
}

func TestOverviewHonoursLaunchToken(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)

	s.SetCommandAuthorizer(func(command string) error {
		if command == "alerts" || command == "tag" {
			return errors.New("denied: command not in allow list")
		}
		return nil
	})
	code, out, raw := getOverview(t, s, ts.URL)
	if code != http.StatusOK || !out.AlertsRestricted || !out.TagsRestricted || len(out.Alerts) != 0 {
		t.Fatalf("restricted overview: %d %s", code, raw)
	}
	for _, srv := range out.Servers {
		if len(srv.Tags) != 0 || srv.Alerts.Critical+srv.Alerts.Warning+srv.Alerts.Info != 0 {
			t.Fatalf("restricted data leaked for %s: %+v", srv.Name, srv)
		}
	}

	s.SetCommandAuthorizer(func(string) error { return errors.New("denied: unknown or revoked token") })
	if code, _, raw := getOverview(t, s, ts.URL); code != http.StatusForbidden || !strings.Contains(raw, "revoked") {
		t.Fatalf("denied overview: %d %s", code, raw)
	}
}

func TestServerStatusMatchesCLI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		rec  core.ServerRecord
		want string
	}{
		{core.ServerRecord{Observed: core.ServerObservation{Reachable: true}}, "online"},
		{core.ServerRecord{Agent: core.AgentInstall{Status: "failed"}}, "install-failed"},
		{core.ServerRecord{Agent: core.AgentInstall{Status: "reconcile-required"}}, "reconcile-required"},
		{core.ServerRecord{Observed: core.ServerObservation{LastError: "x"}}, "offline"},
		{core.ServerRecord{}, "pending"},
	}
	for _, c := range cases {
		if got := serverStatus(c.rec); got != c.want {
			t.Fatalf("serverStatus(%+v) = %q, want %q", c.rec, got, c.want)
		}
	}
}

// FND-0016: the CLI refuses `fleet alerts` to every scoped token. The UI's
// authorizer now applies that same rule (uiCommandAuthorizer in the CLI), so
// the overview asks it about "alerts" like about everything else: refused, the
// fleet-wide alert list and every count stay out; allowed, they are shown.
func TestOverviewAlertsFollowTheAuthorizer(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	s.SetCommandAuthorizer(func(command string) error { // what a scoped token gets
		if command == "alerts" {
			return errors.New("denied: a scoped token cannot read \"alerts\"")
		}
		return nil
	})
	code, out, raw := getOverview(t, s, ts.URL)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}
	if !out.AlertsRestricted || len(out.Alerts) != 0 || out.Summary.Alerts != (overviewAlertCounts{}) {
		t.Fatalf("alerts reached an overview that may not show them: %s", raw)
	}
	for _, srv := range out.Servers {
		if srv.Alerts != (overviewAlertCounts{}) {
			t.Fatalf("per-server alert counts reached an overview that may not show them: %+v", srv)
		}
	}
	if out.TagsRestricted || len(out.Servers) != 2 {
		t.Fatalf("the rest of the overview should stay: %s", raw)
	}

	s.SetCommandAuthorizer(func(string) error { return nil }) // an unscoped token
	if code, out, raw := getOverview(t, s, ts.URL); code != http.StatusOK || out.AlertsRestricted || len(out.Alerts) != 2 {
		t.Fatalf("alerts hidden from a token that may read them: %d %s", code, raw)
	}
}

// FND-0017 / FND-0018: an unreadable alert or tags file is reported next to
// the servers instead of taking them down or passing for "none".
func TestOverviewSurvivesUnreadableAlertsAndTags(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	dir := s.app.ConfigDir
	alertFiles, err := filepath.Glob(filepath.Join(dir, "alerts", "*.json"))
	if err != nil || len(alertFiles) == 0 {
		t.Skipf("no alert files under the config dir: %v", err)
	}
	for _, p := range []string{alertFiles[0], core.TagsPath(dir)} {
		if err := os.WriteFile(p, []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, raw := getOverview(t, s, ts.URL)
	if code != http.StatusOK || len(out.Servers) != 2 || out.Summary.Total != 2 {
		t.Fatalf("overview with unreadable alerts and tags: %d %s", code, raw)
	}
	if out.AlertsError == "" || out.AlertsRestricted || out.TagsError == "" || out.TagsRestricted {
		t.Fatalf("the read errors are not reported: %s", raw)
	}
	if strings.Contains(raw, dir) {
		t.Fatalf("the config dir's path reached the browser: %s", raw)
	}
}

// FND-0019: error texts quote key paths; the browser gets only their last part.
func TestOverviewShortensKeyPathsInErrors(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	own := filepath.Join(t.TempDir(), "very-private", "id_web")
	def := filepath.Join(s.app.ConfigDir, "keys", s.app.Config.Crypto.PrimaryKey)
	if err := s.app.SaveServer(core.ServerRecord{
		Name: "web-01", Mode: transport.ModeDirect, Address: "10.0.0.5", KeyPath: own,
		Observed: core.ServerObservation{LastError: "stat private key " + own + ": permission denied"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.app.Alerts.Save(alerts.Alert{ID: "a1", Server: "web-01", Severity: alerts.SeverityCritical, Message: "read private key " + def + ": no such file"}); err != nil {
		t.Fatal(err)
	}
	code, out, raw := getOverview(t, s, ts.URL)
	if code != http.StatusOK || len(out.Servers) != 1 || len(out.Alerts) != 1 {
		t.Fatalf("overview: %d %s", code, raw)
	}
	if got, want := out.Servers[0].LastError, "stat private key …/id_web: permission denied"; got != want {
		t.Fatalf("last_error = %q, want %q", got, want)
	}
	if got, want := out.Alerts[0].Message, "read private key …/"+filepath.Base(def)+": no such file"; got != want {
		t.Fatalf("alert message = %q, want %q", got, want)
	}
}

// FND-0020: a severity core does not know is listed but, as in the dashboard,
// not counted.
func TestOverviewDoesNotCountUnknownSeverities(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	if err := s.app.Alerts.Save(alerts.Alert{ID: "odd", Server: "web-01", Severity: "error", Message: "odd one"}); err != nil {
		t.Fatal(err)
	}
	_, out, raw := getOverview(t, s, ts.URL)
	if len(out.Alerts) != 3 || out.Summary.Alerts.Info != 0 {
		t.Fatalf("unknown severity: %s", raw)
	}
	list, err := s.app.ListAlerts("", "")
	if err != nil {
		t.Fatal(err)
	}
	if stats := core.ComputeAlertStats(list, time.Now().UTC()); stats.OpenInfo != out.Summary.Alerts.Info || stats.OpenWarning != out.Summary.Alerts.Warning || stats.OpenCritical != out.Summary.Alerts.Critical {
		t.Fatalf("overview counts %+v, dashboard %+v", out.Summary.Alerts, stats)
	}
}

// A reading the agent could not take is left out, not shown as 0 percent.
func TestOverviewLeavesOutUnavailableReadings(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	server, err := s.app.GetServer("web-01")
	if err != nil {
		t.Fatal(err)
	}
	server.Metrics = proto.MetricsSnapshot{Timestamp: time.Now(), CPUPercent: 0, MemoryUnavailable: true, DiskUnavailable: true}
	if err := s.app.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	_, out, raw := getOverview(t, s, ts.URL)
	for _, srv := range out.Servers {
		if srv.Name != "web-01" {
			continue
		}
		if m := srv.Metrics; m == nil || m.CPUPercent == nil || *m.CPUPercent != 0 || m.MemoryPercent != nil || m.DiskPercent != nil {
			t.Fatalf("metrics = %+v in %s", m, raw)
		}
		return
	}
	t.Fatalf("web-01 is missing: %s", raw)
}

// The page colours readings by the limits of alerts as config.toml has them now.
func TestOverviewHasTheLimitsOfAlerts(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	seedOverview(t, s)
	if _, out, raw := getOverview(t, s, ts.URL); out.AlertLimits != core.DefaultAlertLimits || !strings.Contains(raw, `"alert_limits":{"cpu":{"warning":80,"critical":90}`) {
		t.Errorf("Fleet's own limits: %s", raw)
	}
	if _, err := core.ModifyConfig(s.app.ConfigDir, func(cfg *core.Config) error { cfg.Alerts.Disk = core.AlertLimit{Warning: 40, Critical: 60}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, out, raw := getOverview(t, s, ts.URL); out.AlertLimits.Disk != (core.AlertLimit{Warning: 40, Critical: 60}) || out.AlertLimits.CPU != core.DefaultAlertLimits.CPU {
		t.Errorf("after a change: %s", raw)
	}
}
