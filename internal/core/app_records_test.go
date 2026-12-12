// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/pkg/proto"
)

// A failed install's stderr, an RPC error quoting what an agent sent: text a
// target controls, with a byte that is not UTF-8, an escape sequence and a
// multibyte character on every byte boundary of the old 2048-byte cut.
func hostileRecordText() string {
	return "remote command failed: \xff\xfe \x1b]0;owned\x07\x1b[2J " + strings.Repeat("é", 3000)
}

// FND-0330, FND-0398: text saved into a record must keep the record readable,
// for that server and for every listing of the fleet.
func TestSaveServerKeepsRecordReadableWithHostileText(t *testing.T) {
	app := newDashboardTestApp(t)
	for _, name := range []string{"bad-host", "good-host"} {
		if err := app.AddServer(ServerRecord{Name: name, Address: "192.0.2.1"}); err != nil {
			t.Fatal(err)
		}
	}
	record, err := app.GetServer("bad-host")
	if err != nil {
		t.Fatal(err)
	}
	record.Agent.LastError = hostileRecordText()
	record.Observed.LastError = strings.Repeat("rpc response request id \"x\" does not match ", 400000) // ~16 MiB
	record.Observed.NodeName = "node\xff"
	if err := app.SaveServer(record); err != nil {
		t.Fatal(err)
	}

	servers, problems, err := app.ListServerRecords()
	if err != nil || len(problems) != 0 || len(servers) != 2 {
		t.Fatalf("ListServerRecords() = %d servers, problems %v, err %v; want both servers", len(servers), problems, err)
	}
	stored, err := app.GetServer("bad-host")
	if err != nil {
		t.Fatalf("GetServer() error = %v", err)
	}
	for label, text := range map[string]string{"agent.last_error": stored.Agent.LastError, "observed.last_error": stored.Observed.LastError, "node_name": stored.Observed.NodeName} {
		if !utf8.ValidString(text) {
			t.Fatalf("%s is not valid UTF-8: %q", label, text)
		}
		if len(text) > maxServerRecordErrorBytes {
			t.Fatalf("%s is %d bytes, want at most %d", label, len(text), maxServerRecordErrorBytes)
		}
		if strings.ContainsAny(text, "\x1b\x07") {
			t.Fatalf("%s kept a terminal control character: %q", label, text)
		}
	}
	if !strings.Contains(stored.Agent.LastError, `\x1b]0;owned`) || !strings.HasSuffix(stored.Agent.LastError, "...") {
		t.Fatalf("agent.last_error = %q, want the escapes shown as text and the cut marked", stored.Agent.LastError)
	}

	// Records are read, changed and saved again on every poll: a second save
	// must not change the text again.
	before, err := os.ReadFile(filepath.Join(app.ConfigDir, "servers", "bad-host.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SaveServer(stored); err != nil {
		t.Fatal(err)
	}
	again, err := app.GetServer("bad-host")
	if err != nil {
		t.Fatal(err)
	}
	if again.Agent.LastError != stored.Agent.LastError || again.Observed.LastError != stored.Observed.LastError || again.Observed.NodeName != stored.Observed.NodeName {
		t.Fatal("saving a normalised record changed its text again")
	}
	after, err := os.ReadFile(filepath.Join(app.ConfigDir, "servers", "bad-host.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(before) || !utf8.Valid(after) {
		t.Fatal("record file is not valid UTF-8")
	}
}

// FND-0330: any other string field with a byte that is not UTF-8 is written
// as U+FFFD rather than making the record unreadable.
func TestSaveServerReplacesInvalidUTF8InAnyField(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "svc-host", Address: "192.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	record, err := app.GetServer("svc-host")
	if err != nil {
		t.Fatal(err)
	}
	record.Services = []ServiceRecord{{Name: "web.service", Description: "caf\xe9"}}
	record.Firewall.Rules = []string{"allow \xff"}
	if err := app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(app.ConfigDir, "servers", "svc-host.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(data) {
		t.Fatal("record file holds bytes that are not UTF-8; the TOML decoder refuses the whole file")
	}
	stored, err := app.GetServer("svc-host")
	if err != nil {
		t.Fatalf("GetServer() error = %v", err)
	}
	if stored.Services[0].Description != "caf\uFFFD" || stored.Firewall.Rules[0] != "allow \uFFFD" {
		t.Fatalf("stored = %q, %q", stored.Services[0].Description, stored.Firewall.Rules[0])
	}
}

// FND-0330: a record already written with a byte that is not UTF-8 (by an
// older controller) is read, listed and removable.
func TestLegacyRecordWithInvalidUTF8IsReadable(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "legacy", Address: "192.0.2.3"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(app.ConfigDir, "servers", "legacy.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("[agent]\n"), []byte("[agent]\n  last_error = \"remote command failed: \xff\"\n"), 1)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	stored, err := app.GetServer("legacy")
	if err != nil {
		t.Fatalf("GetServer() error = %v", err)
	}
	if stored.Agent.LastError != "remote command failed: \uFFFD" {
		t.Fatalf("last_error = %q", stored.Agent.LastError)
	}
	servers, err := app.ListServersStrict()
	if err != nil || len(servers) != 1 {
		t.Fatalf("ListServersStrict() = %d servers, %v", len(servers), err)
	}
	if err := app.RemoveServer("legacy"); err != nil {
		t.Fatalf("RemoveServer() error = %v", err)
	}
}

// FND-0370: the writers' temporary files are not records, and one record that
// cannot be decoded does not fail the listing of every other server.
func TestListServersSkipsTempFilesAndUnreadableRecords(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "good", Address: "192.0.2.4"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(app.ConfigDir, "servers")
	good, err := os.ReadFile(filepath.Join(dir, "good.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// A writer killed mid-write, and one killed after a complete write.
	if err := os.WriteFile(filepath.Join(dir, ".server-123.toml"), []byte("name = \"good\"\naddress = "), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".server-new-456.toml"), good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.toml"), []byte("name = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var warnings bytes.Buffer
	oldWarnings := serverRecordWarnings
	serverRecordWarnings = &warnings
	t.Cleanup(func() { serverRecordWarnings = oldWarnings })

	servers, err := app.ListServers()
	if err != nil {
		t.Fatalf("ListServers() error = %v", err)
	}
	if len(servers) != 1 || servers[0].Name != "good" {
		t.Fatalf("ListServers() = %+v, want only the good record", servers)
	}
	var cache ServerListCache
	cached, err := app.listServersCached(&cache)
	if err != nil || len(cached) != 1 || cached[0].Name != "good" {
		t.Fatalf("listServersCached() = %+v, %v; want only the good record", cached, err)
	}
	if !strings.Contains(warnings.String(), "broken.toml") || !strings.Contains(warnings.String(), "fleet server remove broken --force") {
		t.Fatalf("warning = %q", warnings.String())
	}
	if _, err := app.ListServers(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(warnings.String(), "broken.toml"); n != 1 {
		t.Fatalf("warned %d times about one record, want once per process", n)
	}

	_, problems, err := app.ListServerRecords()
	if err != nil || len(problems) != 1 || problems[0].Name != "broken" {
		t.Fatalf("ListServerRecords() problems = %v, err %v", problems, err)
	}
	if _, err := app.ListServersStrict(); err == nil || !strings.Contains(err.Error(), "broken.toml") {
		t.Fatalf("ListServersStrict() error = %v, want the unreadable record", err)
	}
	if _, err := app.Export(); err == nil {
		t.Fatal("Export() left out an unreadable record without an error")
	}
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("connection refused")
	}
	results := app.ExecCommandAll("true")
	var reported bool
	for _, result := range results {
		if result.Server == "broken" && result.Error != nil {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("ExecCommandAll() results %+v do not report the unreadable record", results)
	}
}

// FND-0370 (recovery): a record that cannot be decoded is reported by remove,
// and remove --force deletes it.
func TestRemoveServerForceDeletesUnreadableRecord(t *testing.T) {
	app := newDashboardTestApp(t)
	path := filepath.Join(app.ConfigDir, "servers", "broken.toml")
	if err := os.WriteFile(path, []byte("name = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := app.RemoveServer("broken")
	var decodeErr *ServerRecordDecodeError
	if !errors.As(err, &decodeErr) || !strings.Contains(err.Error(), "fleet server remove broken --force") {
		t.Fatalf("RemoveServer() error = %v, want the unreadable record and the --force hint", err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("record removed without --force: %v", statErr)
	}
	if err := app.RemoveServerWithOptions("broken", RemoveOptions{Force: true}); err != nil {
		t.Fatalf("RemoveServerWithOptions(Force) error = %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("record still present after remove --force: %v", statErr)
	}
}

// FND-0374: AddServer refuses an address or user that is not one, such as
// text carrying terminal escapes, and keeps accepting real ones.
func TestAddServerValidatesAddressAndUser(t *testing.T) {
	app := newDashboardTestApp(t)
	for i, address := range []string{
		"192.0.2.5", "2001:db8::1", "fe80::1%eth0", "web-1.example.com", "example.com.", "unknown", "bootstrap.test", "host_1",
	} {
		name := "ok-" + string(rune('a'+i))
		if err := app.AddServer(ServerRecord{Name: name, Address: address}); err != nil {
			t.Fatalf("AddServer(address %q) error = %v", address, err)
		}
	}
	for i, address := range []string{
		"evil\x1b]0;title\x07", "10.0.0.1 port=22", "10.0.0.1\n", "10.0.0.1:22", "[2001:db8::1]", "-oProxyCommand=x",
		"a..b", "fe80::1%eth0\x1b", strings.Repeat("a", 64) + ".com", "caf\xe9.com",
	} {
		name := "bad-addr-" + string(rune('a'+i))
		if err := app.AddServer(ServerRecord{Name: name, Address: address}); err == nil {
			t.Fatalf("AddServer(address %q) succeeded", address)
		}
	}
	for i, user := range []string{"root user", "root\n", "\x1b[2Jroot", "-root", "ro\u202eot", "ro\xffot"} {
		name := "bad-user-" + string(rune('a'+i))
		if err := app.AddServer(ServerRecord{Name: name, Address: "192.0.2.6", User: user}); err == nil {
			t.Fatalf("AddServer(user %q) succeeded", user)
		}
	}
	if err := app.AddServer(ServerRecord{Name: "ok-user", Address: "192.0.2.6", User: "deploy.bot@corp"}); err != nil {
		t.Fatalf("AddServer(ordinary user) error = %v", err)
	}
	servers, err := app.ListServers()
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		if strings.HasPrefix(server.Name, "bad-") {
			t.Fatalf("refused server %q was stored", server.Name)
		}
	}
}

// FND-0371: saving a copy of a server read before it was removed must not
// bring the server back.
func TestSaveServerDoesNotResurrectARemovedServer(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "web-01", Address: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	stale, err := app.GetServer("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.RemoveServerWithOptions("web-01", RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	stale.Observed.LastError = "late poll result"
	if err := app.SaveServer(stale); !errors.Is(err, ErrServerRemoved) {
		t.Fatalf("SaveServer(copy of a removed server) = %v, want ErrServerRemoved", err)
	}
	if _, err := os.Stat(filepath.Join(app.ConfigDir, "servers", "web-01.toml")); !os.IsNotExist(err) {
		t.Fatal("the removed server's record was written back")
	}
	// A record built from scratch (no UpdatedAt) is still created.
	if err := app.SaveServer(ServerRecord{Name: "web-02", Address: "192.0.2.2"}); err != nil {
		t.Fatalf("SaveServer(new record) = %v", err)
	}
}

// FND-0371: a copy read before another command re-pointed the server must not
// silently re-point it back; UpdateServer changes the record as it is now.
func TestSaveServerRefusesToUndoARepoint(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "web-01", Address: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	stale, err := app.GetServer("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateServer("web-01", func(s *ServerRecord) error { s.Address = "192.0.2.99"; return nil }); err != nil {
		t.Fatal(err)
	}
	stale.LastTemplate = "base"
	if err := app.SaveServer(stale); !errors.Is(err, ErrServerRecordConflict) {
		t.Fatalf("SaveServer(stale copy) = %v, want ErrServerRecordConflict", err)
	}
	current, err := app.GetServer("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if current.Address != "192.0.2.99" {
		t.Fatalf("address = %q; the re-point was undone", current.Address)
	}
	// AddService (a read-modify-write in app.go) keeps the re-point too.
	if err := app.AddService("web-01", "nginx", "/var/log/nginx.log", false); err != nil {
		t.Fatal(err)
	}
	if current, _ = app.GetServer("web-01"); current.Address != "192.0.2.99" || len(current.Services) != 1 {
		t.Fatalf("after AddService: %+v", current)
	}
}

// SaveServer applies AddServer's address and user checks to an address or user
// a caller changes on a record it read, but keeps saving a record whose stored
// (older) address it does not change.
func TestSaveServerValidatesChangedTargets(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "web-01", Address: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	record, _ := app.GetServer("web-01")
	record.User = "bad user"
	if err := app.SaveServer(record); err == nil || !strings.Contains(err.Error(), "invalid server user") {
		t.Fatalf("SaveServer(changed bad user) = %v", err)
	}
	record.User = "root"
	record.Address = "10.0.0.1\x1b]0;pwned\x07"
	if err := app.SaveServer(record); err == nil || !strings.Contains(err.Error(), "invalid server address") {
		t.Fatalf("SaveServer(changed bad address) = %v", err)
	}
	// A legacy record with an address today's check refuses still saves.
	legacy := filepath.Join(app.ConfigDir, "servers", "old.toml")
	if err := os.WriteFile(legacy, []byte("name = \"old\"\naddress = \"old host:22\"\nmode = \"direct\"\nport = 2222\nuser = \"root\"\nupdated_at = 2024-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := app.GetServer("old")
	if err != nil {
		t.Fatal(err)
	}
	old.Observed.LastError = "unreachable"
	if err := app.SaveServer(old); err != nil {
		t.Fatalf("SaveServer(legacy record, address unchanged) = %v", err)
	}
}

// D14: a pending enrollment token minted before tokens carried an expiry is
// stamped with one (7 days from the first read by this release) and stops
// working once it has passed.
func TestLegacyEnrollTokenGetsAnExpiry(t *testing.T) {
	app := newDashboardTestApp(t)
	legacyToken := strings.Repeat("ab", 24)
	path := filepath.Join(app.ConfigDir, "servers", "edge.toml")
	record := "name = \"edge\"\naddress = \"192.0.2.5\"\nmode = \"reverse\"\nport = 2222\nuser = \"root\"\nenroll_secret = \"" + legacyToken + "\"\n"
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	server, err := app.GetServer("edge")
	if err != nil {
		t.Fatal(err)
	}
	if server.EnrollSecret != legacyToken {
		t.Fatalf("token = %q", server.EnrollSecret)
	}
	stored, err := decodeServerFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := before.Add(DefaultEnrollSecretTTL)
	if stored.EnrollSecretExpires.Before(want.Add(-time.Minute)) || stored.EnrollSecretExpires.After(want.Add(time.Minute)) {
		t.Fatalf("stamped expiry = %v, want about %v", stored.EnrollSecretExpires, want)
	}
	if stored.EnrollSecret != legacyToken {
		t.Fatal("stamping changed the token text, which the agent sends back verbatim")
	}

	// Past the stamped expiry every reader, the reverse listener's included,
	// sees no pending token.
	stored.EnrollSecretExpires = time.Now().Add(-time.Hour).UTC()
	var buf bytes.Buffer
	if err := encodeServerRecord(&buf, stored); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	expired, err := decodeServerFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkEnrollSecret(expired, legacyToken, time.Now()); err == nil {
		t.Fatal("an expired pre-expiry token was still accepted")
	}

	// A token that carries its own expiry has it on the record too.
	if err := app.AddServer(ServerRecord{Name: "edge-2", Address: "192.0.2.6", Mode: "reverse", EnrollSecret: legacyToken + ".4102444800"}); err != nil {
		t.Fatal(err)
	}
	fresh, _ := app.GetServer("edge-2")
	if fresh.EnrollSecretExpires.Unix() != 4102444800 {
		t.Fatalf("record expiry = %v, want the token's", fresh.EnrollSecretExpires)
	}
}

// FND-0369 and the cleanup follow-ups: removing a server closes the daemon's
// reverse session for that name and forgets its alerts, tags, edit history and
// presence/replay state, so a server added again under the name starts clean.
func TestRemoveServerForgetsEverythingAboutTheServer(t *testing.T) {
	app := newDashboardTestApp(t)
	var disconnected []string
	app.ReverseDisconnect = func(name string) error {
		disconnected = append(disconnected, name)
		return nil
	}
	if err := app.AddServer(ServerRecord{Name: "edge", Address: "192.0.2.5", Mode: "reverse"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := app.Alerts.Save(alerts.Alert{ID: "edge-offline", Server: "edge", Severity: "critical", Message: "offline", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := app.Alerts.Save(alerts.Alert{ID: "other-offline", Server: "other", Severity: "critical", Message: "offline", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	tags := NewTagStore(app.ConfigDir)
	if err := tags.SetTags("edge", map[string]string{"env": "prod"}); err != nil {
		t.Fatal(err)
	}
	if err := app.StateDB.PutState(presenceStateKey("edge"), `{"failures":3,"offline":true}`); err != nil {
		t.Fatal(err)
	}
	if err := app.MetricsDB.PutState(replayBudgetKey("edge"), `{"snapshots":5}`); err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(app.editHistory().dir, hashName("edge"))
	if err := os.MkdirAll(history, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := app.RemoveServerWithOptions("edge", RemoveOptions{Force: true}); err != nil {
		t.Fatalf("RemoveServer() error = %v", err)
	}
	if len(disconnected) != 1 || disconnected[0] != "edge" {
		t.Fatalf("reverse disconnects = %v, want [edge]", disconnected)
	}
	left, err := app.Alerts.ListFiltered("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].Server != "other" {
		t.Fatalf("alerts after remove = %+v, want only the other server's", left)
	}
	if got := tags.GetTags("edge"); len(got) != 0 {
		t.Fatalf("tags after remove = %v", got)
	}
	if _, found := app.loadPresence("edge"); found {
		t.Fatal("presence state survived the removal")
	}
	if b := app.replayBudget("edge", time.Now()); b.Snapshots != 0 {
		t.Fatalf("replay budget survived the removal: %+v", b)
	}
	if _, err := os.Stat(history); !os.IsNotExist(err) {
		t.Fatal("edit history survived the removal")
	}
}

// The dashboard snapshot carries unreadable records instead of a stderr
// warning drawn over the dashboard.
func TestDashboardDataCarriesUnreadableRecords(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "good", Address: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.ConfigDir, "servers", "broken.toml"), []byte("name = \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warned bytes.Buffer
	serverRecordWarnedMu.Lock()
	origW := serverRecordWarnings
	serverRecordWarnings = &warned
	serverRecordWarnedMu.Unlock()
	t.Cleanup(func() {
		serverRecordWarnedMu.Lock()
		serverRecordWarnings = origW
		serverRecordWarnedMu.Unlock()
	})
	for _, cache := range []*ServerListCache{nil, NewServerListCache()} {
		data, err := app.DashboardData(DashboardOptions{ServerCache: cache, SkipLogPreviews: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Servers) != 1 || len(data.UnreadableServers) != 1 || data.UnreadableServers[0].Name != "broken" || data.UnreadableServers[0].Error == "" {
			t.Fatalf("servers %d, unreadable %+v; want the good one listed and the broken one reported", len(data.Servers), data.UnreadableServers)
		}
	}
	if strings.Contains(warned.String(), "broken") {
		t.Fatalf("the dashboard wrote a warning to stderr: %q", warned.String())
	}
}

// A service's stored state says when it was read.
func TestServiceStateRecordsWhenItWasObserved(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	services := upsertTrackedService(nil, "nginx", "restart", proto.ServiceInfo{ActiveState: "active"})
	if len(services) != 1 || services[0].ObservedAt.Before(before) {
		t.Fatalf("upsertTrackedService = %+v; want ObservedAt set", services)
	}
	services[0].ObservedAt = time.Time{}
	services = upsertTrackedService(services, "nginx", "stop", proto.ServiceInfo{ActiveState: "inactive"})
	if services[0].ObservedAt.Before(before) {
		t.Fatalf("update kept no ObservedAt: %+v", services[0])
	}
	merged := mergeLiveServices(nil, []proto.ServiceInfo{{Name: "sshd", ActiveState: "active"}})
	if merged[0].ObservedAt.Before(before) {
		t.Fatalf("mergeLiveServices: %+v", merged[0])
	}
}
