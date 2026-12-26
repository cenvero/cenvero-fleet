// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

func serverAuditActions(t *testing.T, app *App) []string {
	t.Helper()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "server.") {
			out = append(out, e.Action+" "+e.Target)
		}
	}
	return out
}

func TestOutagesAndRestartsAreRecorded(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	for _, ok := range []bool{false, true, false, false, false, true, true, true} {
		poll(t, app, "web", ok)
	}
	if got, want := serverAuditActions(t, app), []string{"server.offline web", "server.online web"}; !slices.Equal(got, want) {
		t.Fatalf("recorded %q, want %q", got, want)
	}

	up := func(seconds uint64) proto.MetricsSnapshot { return proto.MetricsSnapshot{UptimeSeconds: seconds} }
	unknown := proto.MetricsSnapshot{UptimeUnavailable: true}
	app.recordReboot("db", up(0), up(50))      // the first reading
	app.recordReboot("db", up(5000), up(5060)) // it just ran on
	app.recordReboot("db", up(5000), unknown)  // the agent cannot tell
	app.recordReboot("db", unknown, up(5))     // nor could it before
	before := time.Now().UTC().Add(-41 * time.Second)
	app.recordReboot("db", up(5000), up(40))
	entries, _ := app.AuditEntries()
	last := entries[len(entries)-1]
	if got := serverAuditActions(t, app); len(got) != 3 || last.Action != "server.reboot" || last.Target != "db" {
		t.Fatalf("recorded %q", got)
	}
	booted, err := time.Parse(time.RFC3339, strings.TrimPrefix(last.Details, "booted_at="))
	if err != nil || booted.Before(before.Truncate(time.Second)) || booted.After(before.Add(5*time.Second)) {
		t.Fatalf("details %q, want a time near %s", last.Details, before)
	}
}

func TestLocalViewUsesTheDaemonsConnections(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 1)
	var calls atomic.Int32
	app.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		calls.Add(1)
		return metricsReply("x", 10), nil
	}
	view, err := app.LocalView(AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := view.SampleMetrics(fanoutServerName(0)); err != nil || calls.Load() != 1 {
		t.Fatalf("a call through the view: %d calls, %v", calls.Load(), err)
	}
	if view.sessions != app.sessions {
		t.Error("the view opens connections of its own")
	}
	if got, want := view.Operator(), app.Operator()+" (app)"; got != want {
		t.Errorf("operator %q, want %q", got, want)
	}
	if view.directRelayEnabled(ServerRecord{Name: "x"}) {
		t.Error("the view would call through the daemon's own control socket")
	}
	if err := view.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SampleMetrics(fanoutServerName(0)); err != nil {
		t.Errorf("the daemon after the view was closed: %v", err)
	}
	if _, left := daemonApps.Load(view); left {
		t.Error("a closed view is still registered")
	}
}

func TestTheAuditSourceCannotNameSomeoneElse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ operator, source, want string }{
		{"ada", "", "ada"}, {"ada", "app", "ada (app)"}, {"token:ci", "app", "token:ci (app)"}, {"ada (app)", "app", "ada (app)"},
	} {
		if got := withAuditSource(c.operator, c.source); got != c.want {
			t.Errorf("withAuditSource(%q, %q) = %q, want %q", c.operator, c.source, got, c.want)
		}
	}
	env := daemonEnv([]string{"A=1", AuditSourceEnv + "=app", "FLEET_TOKEN=x"})
	if !slices.Equal(env, []string{"A=1"}) {
		t.Errorf("a daemon started from the app inherits %q", env)
	}
}

func TestReadKnownUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if got := ReadKnownUpdate(dir); got != (KnownUpdate{}) {
		t.Errorf("without a check: %+v", got)
	}
	at := time.Now().UTC().Truncate(time.Second)
	writeUpdateCache(UpdateCachePath(dir), homebrewHintCache{CheckedAt: at, Latest: "v999.0.0", LastError: "offline"})
	if got := ReadKnownUpdate(dir); got.Latest != "v999.0.0" || !got.CheckedAt.Equal(at) || got.LastError != "offline" {
		t.Errorf("%+v", got)
	}
}

func TestAppEndpointIsOnUnlessTurnedOff(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	path := ConfigPath(app.ConfigDir)
	cfg, err := LoadConfigStrict(path)
	if err != nil || !cfg.App.EndpointEnabled() {
		t.Fatalf("by default: %+v, %v", cfg.App, err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "[app]") {
		t.Error("the default is written out")
	}
	off := false
	if _, err := ModifyConfig(app.ConfigDir, func(cfg *Config) error { cfg.App.Enabled = &off; return nil }); err != nil {
		t.Fatal(err)
	}
	if cfg, err = LoadConfigStrict(path); err != nil || cfg.App.EndpointEnabled() {
		t.Fatalf("turned off: %+v, %v", cfg.App, err)
	}
}

// A service that fails or panics leaves the daemon alone, and the daemon waits
// for the others when it stops.
func TestDaemonServicesRunBesideTheDaemon(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	started, ended := make(chan struct{}), make(chan struct{})
	app.DaemonServices = []func(context.Context, *App){
		func(context.Context, *App) { panic("broken") },
		func(ctx context.Context, given *App) {
			if given != app {
				t.Error("a service got another App")
			}
			close(started)
			<-ctx.Done()
			close(ended)
		},
	}
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- app.runDaemonOn(ctx, listen(), listen()) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the daemon ended: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the service did not start")
	}
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-ended:
	default:
		t.Error("the daemon did not wait for its service")
	}
}
