// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
)

func auditEntriesFor(t *testing.T, dir, action string) []logs.AuditEntry {
	t.Helper()
	all, err := logs.NewAuditLog(filepath.Join(dir, "logs", "_audit.log")).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var out []logs.AuditEntry
	for _, e := range all {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// FND-0605 and FND-0606: changes to notification targets are on record, and
// neither the record nor any output holds the secret part of a URL.
func TestNotifyCommandsHideURLsAndAreAudited(t *testing.T) {
	const secret = "s3cr3t-hook-path"
	dir := newServerCommandTestConfig(t)
	t.Setenv("FLEET_TOKEN", "")
	var shown strings.Builder
	run := func(args ...string) fleetRun {
		r := runExecFleet(t, dir, append([]string{"notify"}, args...)...)
		shown.WriteString(r.combined)
		if r.err != nil {
			shown.WriteString(r.err.Error())
		}
		return r
	}
	ok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer bad.Close()

	for _, url := range []string{ok.URL + "/" + secret, bad.URL + "/x?token=" + secret} {
		if r := run("add", "webhook", url, "--on", "offline,drift", "--allow-internal"); r.err != nil || !strings.Contains(r.stdout, "http://127.0.0.1:") {
			t.Fatalf("add: %v\n%s", r.err, r.combined)
		}
	}
	if r := run("test"); r.err == nil || !strings.Contains(r.stdout, "OK   webhook "+ok.URL) || !strings.Contains(r.stderr, "FAIL webhook "+bad.URL) {
		t.Fatalf("test: %v\n%s", r.err, r.combined)
	}
	if r := run("list"); r.err != nil || !strings.Contains(r.stdout, ok.URL) || !strings.Contains(r.stdout, "\n1  webhook") {
		t.Fatalf("list: %v\n%s", r.err, r.combined)
	}
	// Errors quote what they were given.
	if r := run("add", "webhook", "hooks.example.com/"+secret, "--on", "offline"); r.err == nil {
		t.Fatal("added a URL without a scheme")
	}
	if r := run("rm", "https://hooks.example.com/"+secret); r.err == nil || !strings.Contains(r.err.Error(), "https://hooks.example.com/") {
		t.Fatalf("rm of an unknown URL: %v", r.err)
	}
	// What list prints is enough to remove a target; so is the exact URL.
	if r := run("rm", "1"); r.err != nil || !strings.Contains(r.stdout, bad.URL) {
		t.Fatalf("rm: %v\n%s", r.err, r.combined)
	}
	if strings.Contains(shown.String(), secret) {
		t.Fatalf("a webhook URL was printed in full:\n%s", shown.String())
	}
	if r := runExecFleet(t, dir, "notify", "list", "--show-urls"); r.err != nil || !strings.Contains(r.stdout, ok.URL+"/"+secret) {
		t.Fatalf("list --show-urls: %v\n%s", r.err, r.combined)
	}
	if r := run("rm", ok.URL+"/"+secret); r.err != nil {
		t.Fatalf("rm by URL: %v", r.err)
	}
	if left, err := core.NewNotifyStore(dir).List(); err != nil || len(left) != 0 {
		t.Fatalf("targets left: %v, %v", left, err)
	}

	added, removed := auditEntriesFor(t, dir, "notify.add"), auditEntriesFor(t, dir, "notify.remove")
	if len(added) != 2 || len(removed) != 2 {
		t.Fatalf("audit: added %+v, removed %+v", added, removed)
	}
	for _, e := range append(added, removed...) {
		if strings.Contains(e.Details+e.Target, secret) || e.Target != "webhook" || !strings.Contains(e.Details, "http://127.0.0.1:") || e.Operator == "" {
			t.Fatalf("audit entry %+v", e)
		}
	}
	if !strings.Contains(added[0].Details, "allow_internal=true") || !strings.Contains(added[0].Details, "offline,drift") {
		t.Fatalf("audit entry %+v", added[0])
	}
}
