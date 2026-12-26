// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
)

type logAnswer struct {
	Entries []LogEntry `json:"entries"`
	More    bool       `json:"more"`
	Next    string     `json:"next"`
}

func (h *harness) appendAudit(t *testing.T, entries ...logs.AuditEntry) {
	t.Helper()
	for _, e := range entries {
		if err := h.daemon.AuditLog.Append(e); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *harness) logOf(t *testing.T, query url.Values) logAnswer {
	t.Helper()
	return want[logAnswer](t, h, http.MethodGet, "/api/app/log/list?"+query.Encode(), nil)
}

func TestTheAuditLogInWords(t *testing.T) {
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web-01"})
	// A rule that is newer than the entry counts for it too.
	if _, err := core.SaveRules(h.app.ConfigDir, core.Rules{Hide: []string{"hunter\\d+"}}, nil); err != nil {
		t.Fatal(err)
	}
	h.appendAudit(t,
		logs.AuditEntry{Action: "secret.set", Target: "db-password", Operator: "alice"},
		logs.AuditEntry{Action: "service.restart", Target: "web-01/nginx.service", Operator: "alice (app)"},
		logs.AuditEntry{Action: "exec.start", Target: "web-01", Operator: "token:Build assistant", Details: `cmd="deploy password=hunter22"`},
		logs.AuditEntry{Action: "something.quite_new", Target: "gone-01", Operator: "bob"},
	)
	got := h.logOf(t, url.Values{"limit": {"4"}}).Entries
	if len(got) != 4 {
		t.Fatalf("%+v", got)
	}
	if e := got[0]; e.Action != "Something quite new" || e.Code != "something.quite_new" || e.Server != "" || e.Target != "gone-01" || e.ID == "" || e.At.IsZero() {
		t.Errorf("an action fleet has no words for: %+v", e)
	}
	if e := got[1]; e.Server != "web-01" || e.Kind != kindExec || strings.Contains(e.Detail, "hunter22") {
		t.Errorf("a command: %+v", e)
	}
	if e := got[2]; e.Server != "web-01" || e.Who != "alice (app)" || !strings.Contains(e.Action, "nginx") || e.Kind != kindService {
		t.Errorf("a service: %+v", e)
	}
	if e := got[3]; e.Action != "Stored a secret" || e.Kind != "access" || e.Target != "db-password" || e.Server != "" {
		t.Errorf("a secret: %+v", e)
	}
	for query, n := range map[string]int{
		"server=web-01": 2, "server=web-0": 0, "who=ALICE": 2, "who=bob": 1, "kind=service": 1, "q=stored+SECRET": 1, "q=nginx+bob": 0, "q=deploy": 1,
		// Not even a search tells what is hidden.
		"q=hunter22": 0,
	} {
		values, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		found := slices.DeleteFunc(h.logOf(t, values).Entries, func(e LogEntry) bool {
			return strings.HasPrefix(e.Code, "server.") || strings.HasPrefix(e.Code, "controller.")
		})
		if len(found) != n {
			t.Errorf("%s: %+v, want %d entries", query, found, n)
		}
	}
}

func TestTheAuditLogInPages(t *testing.T) {
	h := newHarness(t)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i := range 25 {
		h.appendAudit(t, logs.AuditEntry{Timestamp: start.Add(time.Duration(i) * 400 * time.Millisecond), Action: "job.run", Target: fmt.Sprintf("s%d", i), Operator: "alice"})
	}
	read := func(before func(logAnswer) string) []string {
		t.Helper()
		var targets, ids []string
		query := url.Values{"limit": {"4"}, "who": {"alice"}}
		for range 50 {
			answer := h.logOf(t, query)
			for _, e := range answer.Entries {
				if !slices.Contains(ids, e.ID) { // as the apps do
					ids, targets = append(ids, e.ID), append(targets, e.Target)
				}
			}
			if !answer.More {
				return targets
			}
			query.Set("before", before(answer))
		}
		t.Fatal("the pages have no end")
		return nil
	}
	var all []string
	for i := range 25 {
		all = append(all, fmt.Sprintf("s%d", 24-i))
	}
	last := func(a logAnswer) LogEntry { return a.Entries[len(a.Entries)-1] }
	for name, before := range map[string]func(logAnswer) string{
		"next": func(a logAnswer) string { return a.Next },
		"id":   func(a logAnswer) string { return last(a).ID },
		// Seconds only: what else happened in that second must not be missing.
		"time": func(a logAnswer) string { return last(a).At.Format(time.RFC3339) },
	} {
		if got := read(before); !slices.Equal(got, all) {
			t.Errorf("%s: %v", name, got)
		}
	}
	h.refused(t, http.MethodGet, "/api/app/log/list?before=yesterday", nil, http.StatusBadRequest, "bad-request")
	h.refused(t, http.MethodGet, "/api/app/log/list?limit=0", nil, http.StatusBadRequest, "bad-request")
	h.refused(t, http.MethodGet, "/api/app/log/list?before=7", nil, http.StatusConflict, "conflict")
}

func TestTheAuditLogIsChecked(t *testing.T) {
	h := newHarness(t)
	h.appendAudit(t, logs.AuditEntry{Action: "token.revoke", Target: "ci", Operator: "alice"})
	type report struct {
		Supported, Intact bool
		Entries           int
		Problems          []string
	}
	good := want[report](t, h, http.MethodGet, "/api/app/log/verify", nil)
	if !good.Supported || !good.Intact || good.Entries == 0 || good.Problems == nil || len(good.Problems) != 0 {
		t.Errorf("%+v", good)
	}
	path := core.AuditLogPath(h.app.ConfigDir)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "alice", "mallory", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := want[report](t, h, http.MethodGet, "/api/app/log/verify", nil); bad.Intact || len(bad.Problems) == 0 {
		t.Errorf("an entry that was changed: %+v", bad)
	}
}

func TestWhatATokenDid(t *testing.T) {
	h := newHarness(t)
	r := &Registrar{api: h.API}
	made := time.Now().UTC().Add(-time.Minute)
	do := func(who string, at time.Time) logs.AuditEntry {
		return logs.AuditEntry{Timestamp: at, Action: "exec", Target: "web-01", Operator: who}
	}
	h.appendAudit(t, do("token:ci", made.Add(-time.Hour)), // another one had the name then
		do("token:ci", made.Add(time.Second)), do("token:CI", made.Add(2*time.Second)), do("token:ci (app)", made.Add(3*time.Second)), do("token:ci2", made.Add(4*time.Second)))
	used := func() Use {
		t.Helper()
		use, err := r.TokenUse(map[string]time.Time{"ci": made})
		if err != nil {
			t.Fatal(err)
		}
		return use["ci"]
	}
	if use := used(); use.Count != 2 || !use.Last.Equal(made.Add(3*time.Second)) {
		t.Errorf("%+v", use)
	}
	h.appendAudit(t, do("token:ci", made.Add(5*time.Second)))
	if use := used(); use.Count != 3 || !use.Last.Equal(made.Add(5*time.Second)) {
		t.Errorf("after another: %+v", use)
	}
	entries, err := r.TokenActivity("ci", made, 100)
	if err != nil || len(entries) != 3 || !entries[0].At.After(entries[2].At) {
		t.Errorf("%+v, %v", entries, err)
	}
	if entries, _ = r.TokenActivity("ci", made, 2); len(entries) != 2 {
		t.Errorf("%+v", entries)
	}
}
