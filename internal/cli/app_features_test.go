// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/tunnels"
)

// The daemon offers what the apps know by these names, each once, and makes the
// API without an app only for something that goes on.
func TestTheDaemonOffersTheFeatures(t *testing.T) {
	var names []string
	for _, e := range allAppExtensions() {
		names = append(names, e.Feature)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"agents", "ansible", "backups", "connection", "copies", "drift", "enroll", "guards", "health", "helpers", "inventory", "jobs", "keys", "notify", "playbooks", "ports", "rules", "schedules", "scripts", "secrets", "settings", "syncs", "tags", "templates", "tokens", "tunnels"}) {
		t.Errorf("features %v", names)
	}
	dir := t.TempDir()
	endpoint := appEndpoint(nil)
	if endpoint.Wanted(dir) {
		t.Error("a daemon without tunnels has something to do")
	}
	if err := fsx.WritePrivate(tunnels.Path(dir), []byte(`{"tunnels":[{"id":"t1","server":"db-01","host":"localhost","port":5432,"local_port":5432}]}`)); err != nil {
		t.Fatal(err)
	}
	if !endpoint.Wanted(dir) {
		t.Error("a tunnel that is kept waits for an app")
	}
}

// `fleet job` tells one that a person stopped from one that failed or was lost.
func TestAStoppedJobOnTheCommandLine(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	if err := fsx.WritePrivate(core.JobsPath(dir), []byte(`{"counter":1,"jobs":[{"id":1,"server":"srv","command":"build","status":"stopped","stopped_by":"ada (app)","started":"2026-12-26T10:00:00Z","finished":"2026-12-26T10:01:00Z"}]}`)); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "job", "wait", "1")
	if r.err == nil || r.err.Error() != "job 1 on srv was stopped by ada (app)" {
		t.Errorf("job wait: %v", r.err)
	}
	if r := runExecFleet(t, dir, "job", "status", "1"); r.err != nil || !strings.HasSuffix(r.stdout, "\njob 1 was stopped by ada (app)\n") {
		t.Errorf("job status: %v, %q", r.err, r.stdout)
	}
}
