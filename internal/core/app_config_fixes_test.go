// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

func mustAddServer(t *testing.T, app *App, server ServerRecord) {
	t.Helper()
	if err := app.AddServer(server); err != nil {
		t.Fatalf("AddServer(%s) error = %v", server.Name, err)
	}
}

func pinTestHost(t *testing.T, app *App, address string) {
	t.Helper()
	pub, err := os.ReadFile(filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(pub))
	f, err := os.OpenFile(app.Config.Crypto.KnownHostsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "%s %s %s\n", address, fields[0], fields[1]); err != nil {
		t.Fatal(err)
	}
}

func hostIsPinned(t *testing.T, app *App, address string) bool {
	t.Helper()
	data, err := os.ReadFile(app.Config.Crypto.KnownHostsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Contains(string(data), address+" ")
}

// FND-0083: two records may share an address, and then share its host-key pin.
func TestRemoveServerKeepsAHostKeyPinAnotherServerUses(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "one", Address: "192.0.2.5", Port: 2222})
	mustAddServer(t, app, ServerRecord{Name: "two", Address: "192.0.2.5", Port: 2222})
	mustAddServer(t, app, ServerRecord{Name: "six", Address: "2001:db8::1", Port: 2222})
	pinTestHost(t, app, "[192.0.2.5]:2222")
	pinTestHost(t, app, "[2001:db8::1]:2222")

	remove := func(name string) {
		t.Helper()
		if err := app.RemoveServerWithOptions(name, RemoveOptions{Force: true}); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
	}
	remove("one")
	if !hostIsPinned(t, app, "[192.0.2.5]:2222") {
		t.Fatal("removing one server dropped the pin the other relies on")
	}
	remove("two")
	if hostIsPinned(t, app, "[192.0.2.5]:2222") {
		t.Fatal("the pin survived the last server that used it")
	}
	remove("six")
	if hostIsPinned(t, app, "[2001:db8::1]:2222") {
		t.Fatal("the pin of an IPv6 server survived its removal")
	}
}

// An unreadable record may use the address, so the pin is kept.
func TestRemoveServerKeepsTheHostKeyPinWithAnUnreadableRecord(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "one", Address: "192.0.2.5", Port: 2222})
	pinTestHost(t, app, "[192.0.2.5]:2222")
	if err := os.WriteFile(filepath.Join(app.ConfigDir, "servers", "broken.toml"), []byte("name = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.RemoveServerWithOptions("one", RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if !hostIsPinned(t, app, "[192.0.2.5]:2222") {
		t.Fatal("the pin was dropped although a record that may use it cannot be read")
	}
}

// FND-0372: the key a reverse agent is recognised by must not outlive the
// server, readable record or not: the removed agent could attach to a later
// server of the same name.
func TestRemoveServerKeepsTheRecordIfTheAgentKeyCannotBeRemoved(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "edge", Address: "192.0.2.5", Mode: "reverse"})
	broken := filepath.Join(app.ConfigDir, "servers", "broken.toml")
	if err := os.WriteFile(broken, []byte("name = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"edge", "broken"} {
		record := filepath.Join(app.ConfigDir, "servers", name+".toml")
		// A directory with something in it cannot be removed, by root either.
		key := filepath.Join(app.ConfigDir, "keys", "agents", name+".pub")
		if err := os.MkdirAll(filepath.Join(key, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := app.RemoveServerWithOptions(name, RemoveOptions{Force: true})
		if err == nil || !strings.Contains(err.Error(), "pinned key") {
			t.Fatalf("remove %s = %v, want an error about the pinned key", name, err)
		}
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("the record of %s is gone (%v) but its agent's pinned key is not", name, err)
		}
		if err := os.RemoveAll(key); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(key, []byte("pinned\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := app.RemoveServerWithOptions(name, RemoveOptions{Force: true}); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
		for _, path := range []string{record, key} {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s survived the removal (%v)", path, err)
			}
		}
	}
}

// FND-0323: the version stamp changes one line and nothing else.
func TestStampLastSeenVersionKeepsTheRestOfTheFile(t *testing.T) {
	captureConfigWarnings(t)
	orig := version.Version
	version.Version = "v9.9.9"
	t.Cleanup(func() { version.Version = orig })

	configDir := initConfigDir(t)
	path := ConfigPath(configDir)
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var withoutStamp []string
	for line := range strings.Lines(string(encoded)) {
		if !strings.HasPrefix(line, "last_seen_version") {
			withoutStamp = append(withoutStamp, line)
		}
	}
	base := "# written by hand\nsetting_of_a_newer_release = true\n" + strings.Join(withoutStamp, "") +
		"\n[table_of_a_newer_release]\nlast_seen_version = \"not this one\"\n"
	for name, text := range map[string]string{
		"missing":       base,
		"older":         "last_seen_version = \"v1.0.0\" # note\n" + base,
		"single quotes": "last_seen_version='v1.0.0'\r\n" + base,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			StampLastSeenVersion(path, cfg)
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err = LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LastSeenVersion != "v9.9.9" {
				t.Fatalf("LastSeenVersion = %q, want v9.9.9", cfg.LastSeenVersion)
			}
			want := strings.NewReplacer(`"v1.0.0"`, `"v9.9.9"`, `'v1.0.0'`, `"v9.9.9"`).Replace(text)
			have := string(got)
			if name == "missing" {
				have = strings.Replace(have, "last_seen_version = \"v9.9.9\"\n", "", 1)
			}
			if have != want {
				t.Fatalf("the stamp changed more than its line:\n%s\nwant:\n%s", have, want)
			}
		})
	}
}

func TestWithLastSeenVersion(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty file", "", "last_seen_version = \"v2\"\n"},
		{"no final newline", "alias = \"a\"", "alias = \"a\"\nlast_seen_version = \"v2\"\n"},
		{"before the first table", "alias = \"a\"\n\n# about it\n[t]\nx = 1\n", "alias = \"a\"\nlast_seen_version = \"v2\"\n\n# about it\n[t]\nx = 1\n"},
	} {
		got, err := withLastSeenVersion([]byte(tc.in), "v2")
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	// Text that only looks like the setting is not edited.
	if got, err := withLastSeenVersion([]byte("note = \"\"\"\nlast_seen_version = \"v1\"\n\"\"\"\n"), "v2"); err == nil {
		t.Errorf("a line inside a string was edited: %q", got)
	}
	if _, err := withLastSeenVersion([]byte("alias = ["), "v2"); err == nil {
		t.Error("a file that does not decode was edited")
	}
}

// FND-0324: an automatic-sync switch writes its own setting only.
func TestSetAgentAutoSyncKeepsOtherSettings(t *testing.T) {
	configDir := initConfigDir(t)
	if err := SetAgentAutoSync(configDir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Updates.AgentAutoSyncEnabled() || cfg.Updates.Policy != update.PolicyNotifyOnly {
		t.Fatalf("updates = %+v", cfg.Updates)
	}
}

// FND-0346: once a firewall change may have reached the agent it is audited,
// whatever comes back.
func TestFirewallChangesAreAuditedWhateverComesBack(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "edge", Address: "192.0.2.5", Mode: "reverse"})
	server, err := app.GetServer("edge")
	if err != nil {
		t.Fatal(err)
	}
	lost := errors.New("connection lost")
	for _, tc := range []struct {
		name    string
		reply   proto.Envelope
		err     error
		audited string
	}{
		{"not sent", proto.Envelope{}, transport.NotSent(lost), ""},
		{"lost", proto.Envelope{}, lost, "may have run"},
		{"agent error", proto.Envelope{Error: &proto.Error{Code: "firewall", Message: "ufw failed"}}, nil, "reported an error"},
		{"unreadable reply", proto.Envelope{Payload: "not an object"}, nil, "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app.ReverseRPC = func(string, proto.Envelope) (proto.Envelope, error) { return tc.reply, tc.err }
			before := len(auditEntries(t, app, "firewall.enable"))
			_, err := app.changeFirewall(server, proto.Envelope{Action: "firewall.enable"}, "firewall.enable", "edge", "")
			if err == nil {
				t.Fatal("the failure was not returned")
			}
			entries := auditEntries(t, app, "firewall.enable")[before:]
			if tc.audited == "" {
				if len(entries) != 0 {
					t.Fatalf("a change that was never sent was audited: %+v", entries)
				}
				return
			}
			if len(entries) != 1 || !strings.Contains(entries[0].Details, tc.audited) {
				t.Fatalf("audit entries = %+v, want one with %q", entries, tc.audited)
			}
		})
	}

	app.ReverseRPC = func(string, proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{Payload: proto.FirewallInfo{Enabled: true}}, nil
	}
	if _, err := app.changeFirewall(server, proto.Envelope{Action: "firewall.add_rule"}, "firewall.rule.add", "edge", "allow 80/tcp"); err != nil {
		t.Fatal(err)
	}
	if entries := auditEntries(t, app, "firewall.rule.add"); len(entries) != 1 || entries[0].Details != "allow 80/tcp" {
		t.Fatalf("audit of a clean change = %+v", entries)
	}
}

// FND-0347: a caller that gave up says nothing about the server.
func TestEndedContextDoesNotMarkTheServerUnreachable(t *testing.T) {
	h := newConnectHarness(t, update.PolicyNotifyOnly, nil)
	if err := h.app.ReconnectServer("loopback", false); err != nil {
		t.Fatalf("ReconnectServer() error = %v", err)
	}
	server, err := h.app.GetServer("loopback")
	if err != nil {
		t.Fatal(err)
	}
	reachable := func(when string) {
		t.Helper()
		got, err := h.app.GetServer("loopback")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Observed.Reachable || got.Observed.LastError != "" {
			t.Fatalf("%s marked the server unreachable: %q", when, got.Observed.LastError)
		}
	}
	dials := h.dials.Load()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := proto.Envelope{Type: proto.EnvelopeTypeRequest, Action: "metrics.collect"}
	if _, err := h.app.callDirectPooledContext(ctx, server, env); !errors.Is(err, context.Canceled) {
		t.Fatalf("pooled call = %v, want context.Canceled", err)
	}
	reachable("a cancelled pooled call")
	h.app.DisconnectPooledSessions()
	if _, err := h.app.callDirectPooledContext(ctx, server, env); !errors.Is(err, context.Canceled) || !transport.RequestNotSent(err) {
		t.Fatalf("fresh call = %v, want context.Canceled, not sent", err)
	}
	reachable("a call cancelled before it dialled")
	if got := h.dials.Load(); got != dials {
		t.Fatalf("an ended context dialled %d time(s)", got-dials)
	}

	// Cancelled while it dials.
	dialCtx, stop := context.WithCancel(context.Background())
	h.app.NetworkDialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		stop()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := h.app.callDirectPooledContext(dialCtx, server, env); err == nil {
		t.Fatal("a cancelled dial succeeded")
	}
	reachable("a dial the caller cancelled")

	// A real failure still does.
	h.app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no route to host")
	}
	if _, err := h.app.callDirectPooledContext(context.Background(), server, env); err == nil {
		t.Fatal("a failed dial succeeded")
	}
	if got, _ := h.app.GetServer("loopback"); got.Observed.Reachable {
		t.Fatal("a failed dial left the server marked reachable")
	}
}

// FND-0348: $USER never names the operator.
func TestUnixOperatorIgnoresTheEnvironment(t *testing.T) {
	passwd := []byte("root:x:0:0:root:/root:/bin/sh\n# note\nops:x:1000:1000::/home/ops:/bin/sh\n")
	for _, tc := range []struct {
		name         string
		uid          int
		current, env string
		want         string
	}{
		{"in passwd", 1000, "ops", "someone-else", "ops"},
		{"in passwd, spoofed", 1000, "admin", "admin", "ops"},
		{"unknown uid, name from the environment", 4242, "admin", "admin", "uid:4242"},
		{"unknown uid, name from a directory service", 4242, "dir-user", "admin", "dir-user"},
		{"unknown uid, no name", 4242, "", "", "uid:4242"},
	} {
		if got := unixOperator(passwd, tc.uid, tc.current, tc.env); got != tc.want {
			t.Errorf("%s: unixOperator() = %q, want %q", tc.name, got, tc.want)
		}
	}
	if localOperator() == "" {
		t.Error("localOperator() is empty")
	}
}

// FND-0373: a record that names another server is unreadable, not that server.
func TestRecordNamingAnotherServerIsUnreadable(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "web", Address: "192.0.2.5", Port: 2222})
	dir := filepath.Join(app.ConfigDir, "servers")
	data, err := os.ReadFile(filepath.Join(dir, "web.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "copy.toml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unnamed.toml"), bytes.Replace(data, []byte(`name = "web"`), nil, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.GetServer("copy"); err == nil || !strings.Contains(err.Error(), `names server "web"`) {
		t.Fatalf("GetServer(copy) error = %v, want one naming the mismatch", err)
	}
	for name, list := range map[string]func() ([]ServerRecord, []UnreadableServerRecord, error){
		"listing": app.ListServerRecords,
		"cached": func() ([]ServerRecord, []UnreadableServerRecord, error) {
			return app.listServerRecordsCached(&ServerListCache{})
		},
	} {
		servers, unreadable, err := list()
		if err != nil {
			t.Fatal(err)
		}
		if len(servers) != 2 || len(unreadable) != 1 || unreadable[0].Name != "copy" {
			t.Fatalf("%s: servers = %+v, unreadable = %+v", name, servers, unreadable)
		}
	}
	if got, err := app.GetServer("unnamed"); err != nil || got.Name != "unnamed" {
		t.Fatalf("GetServer(unnamed) = %q, %v", got.Name, err)
	}
}

// AddServer never replaces a record file, readable or not.
func TestAddServerRefusesAnUnreadableRecordOfTheSameName(t *testing.T) {
	app := newDashboardTestApp(t)
	path := filepath.Join(app.ConfigDir, "servers", "broken.toml")
	if err := os.WriteFile(path, []byte("name = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "broken", Address: "192.0.2.5"}); err == nil {
		t.Fatal("AddServer() replaced an unreadable record")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "name = [\n" {
		t.Fatalf("record = %q, %v", data, err)
	}
}

// FND-0375: a directory without a config is reported as not initialized.
func TestMissingConfigIsNotInitialized(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir); !errors.Is(err, ErrNotInitialized) {
		t.Errorf("Open() = %v, want ErrNotInitialized", err)
	}
	if _, err := ShiftDatabase(dir, store.BackendSQLite, ""); !errors.Is(err, ErrNotInitialized) {
		t.Errorf("ShiftDatabase() = %v, want ErrNotInitialized", err)
	}
}

// FND-0462: a running daemon or console would go on writing to the old
// database.
func TestShiftDatabaseRefusesWhileTheDaemonOrConsoleRuns(t *testing.T) {
	configDir := initConfigDir(t)
	for _, tc := range []struct {
		path string
		want error
	}{
		{daemonLockPath(configDir), ErrDaemonRunning},
		{consolePath(configDir, consoleLockFile), ErrConsoleRunning},
	} {
		held, acquired, err := tryRestoreLock(tc.path)
		if err != nil || !acquired {
			t.Fatalf("lock %s: %t, %v", tc.path, acquired, err)
		}
		_, err = ShiftDatabase(configDir, store.BackendPostgres, "postgres://127.0.0.1:1/none")
		_ = held.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("ShiftDatabase() = %v, want %v", err, tc.want)
		}
	}
	// Both can start again after a shift, which here fails (no such server).
	if _, err := ShiftDatabase(configDir, store.BackendPostgres, "postgres://127.0.0.1:1/none?connect_timeout=2"); err == nil {
		t.Fatal("ShiftDatabase() to a missing server succeeded")
	}
	locks, err := claimShiftLocks(configDir)
	if err != nil {
		t.Fatalf("the locks were not released: %v", err)
	}
	locks.release()
}

// A restore does not stop the daemon, and says what to do: the apps would start it
// again at once.
func TestRestoreSaysHowToStopTheDaemon(t *testing.T) {
	configDir := initConfigDir(t)
	backup, err := Backup(configDir, BackupOptions{OutputPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err != nil {
		t.Fatal(err)
	}
	held, acquired, err := tryRestoreLock(daemonLockPath(configDir))
	if err != nil || !acquired {
		t.Fatal(acquired, err)
	}
	_, err = RestoreBackupKeepingPrevious(backup.OutputPath, configDir)
	_ = held.Close()
	if !errors.Is(err, ErrDaemonRunning) || !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "Quit the Fleet app") || !strings.Contains(err.Error(), "`fleet stop`") {
		t.Fatalf("%v", err)
	}
	if _, err := RestoreBackupKeepingPrevious(backup.OutputPath, configDir); err != nil {
		t.Fatal(err)
	}
}

// FND-0713: the legacy directory is found on every platform; Linux, where the
// other test cannot run, checks the rule for the rest.
func TestResolveConfigDirFindsALegacyInstallOnOtherPlatforms(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("covered by TestResolveConfigDirDiscoversLegacyInstall")
	}
	home := isolateHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	legacy := filepath.Join(home, ".cenvero-fleet")
	if got := resolveConfigDir("darwin", ""); got == legacy {
		t.Fatalf("resolved to the legacy directory %q before it exists", got)
	}
	if _, err := Initialize(InitOptions{
		ConfigDir: legacy, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigDir("darwin", ""); got != legacy {
		t.Fatalf("legacy config resolution = %q, want %q", got, legacy)
	}
}

// FND-0103: a misspelled policy cannot be saved; one already in the file does
// not stop fleet and is read as notify-only.
func TestUnknownUpdatePolicy(t *testing.T) {
	warnings := captureConfigWarnings(t)
	configDir := initConfigDir(t)
	path := ConfigPath(configDir)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Updates.Policy = "auto_update"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), string(update.PolicyAutoUpdate)) {
		t.Fatalf("Validate() = %v, want an error listing the policies", err)
	}
	if err := SaveConfig(path, cfg); err == nil {
		t.Fatal("SaveConfig() accepted an unknown policy")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), `"notify-only"`, `"auto_update"`, 1)
	if edited == string(data) {
		t.Fatal("no policy in the config file")
	}
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		cfg, err = LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if cfg.Updates.Policy != update.PolicyNotifyOnly || cfg.Updates.AgentAutoUpdateAllowed() {
			t.Fatalf("policy = %q, want notify-only", cfg.Updates.Policy)
		}
	}
	if got := strings.Count(warnings.String(), "auto_update"); got != 1 {
		t.Fatalf("%d warnings, want 1: %s", got, warnings.String())
	}
	if _, err := LoadConfigStrict(path); err == nil {
		t.Fatal("LoadConfigStrict() accepted an unknown policy")
	}
}

// FND-0744: a record replaced by one of the same size and mtime is another
// file, and is read again.
func TestServerListCacheNoticesAReplacedFile(t *testing.T) {
	app := newDashboardTestApp(t)
	mustAddServer(t, app, ServerRecord{Name: "edge", Address: "192.0.2.5"})
	ageServerFiles(t, app, time.Minute)
	path := filepath.Join(app.ConfigDir, "servers", "edge.toml")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var cache ServerListCache
	if _, err := app.listServersCached(&cache); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next := path + ".next"
	if err := os.WriteFile(next, bytes.Replace(data, []byte("192.0.2.5"), []byte("192.0.2.6"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(next, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("size and mtime changed: %d %v, %d %v", before.Size(), before.ModTime(), after.Size(), after.ModTime())
	}
	servers, err := app.listServersCached(&cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Address != "192.0.2.6" {
		t.Fatalf("servers = %+v, want the replaced record", servers)
	}
}
