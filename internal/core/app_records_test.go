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
	"unicode/utf8"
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
