// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
)

func TestMovedPath(t *testing.T) {
	t.Parallel()
	to := filepath.Join(string(filepath.Separator)+"home", "bo", "fleet")
	for _, c := range []struct{ from, stored, want string }{
		{"/home/ada/fleet", "/home/ada/fleet/keys/known_hosts", filepath.Join(to, "keys", "known_hosts")},
		{"/home/ada/fleet/", "/home/ada/fleet", to},
		{"/home/ada/fleet", "/home/ada/fleet-old/keys/x", "/home/ada/fleet-old/keys/x"},
		{"/home/ada/fleet", "/home/ada/.ssh/id_ed25519", "/home/ada/.ssh/id_ed25519"},
		{"/home/ada/fleet", "/home/ada/fleet/../.ssh/id", "/home/ada/fleet/../.ssh/id"},
		{`C:\Users\Ada\Fleet`, `C:\Users\Ada\Fleet\keys\known_hosts`, filepath.Join(to, "keys", "known_hosts")},
		{`C:\Users\Ada\Fleet`, `c:\users\ada\fleet\data`, filepath.Join(to, "data")},
		{`C:\Users\Ada\Fleet`, `D:\db\state.db`, `D:\db\state.db`},
		{"/home/ada/fleet", "", ""},
		{"", "/x", "/x"},
	} {
		if got := movedPath(c.from, to, c.stored); got != c.want {
			t.Errorf("movedPath(%q, %q) = %q, want %q", c.from, c.stored, got, c.want)
		}
	}
}

// A backup that is restored somewhere else must not look for its keys and known
// identities on the old computer.
func TestRestoreSomewhereElseLeadsThere(t *testing.T) {
	old := filepath.Join(t.TempDir(), "old")
	if _, err := Initialize(InitOptions{ConfigDir: old, Alias: "fleet", DefaultMode: transport.ModeDirect, CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: "notify-only"}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(old)
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "id_mine")
	for _, server := range []ServerRecord{
		{Name: "web", Address: "192.0.2.1", Mode: transport.ModeDirect, Port: 2222, User: "root", KeyPath: filepath.Join(old, "keys", "web"), Agent: AgentInstall{Managed: true, LoginKey: filepath.Join(old, "keys", "id_ed25519")}},
		{Name: "db", Address: "192.0.2.2", Mode: transport.ModeDirect, Port: 2222, User: "root", KeyPath: own},
	} {
		if err := app.AddServer(server); err != nil {
			t.Fatal(err)
		}
	}
	_ = app.Close()
	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Backup(old, BackupOptions{OutputPath: archive}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "another", "fleet")
	result, err := RestoreBackupKeepingPrevious(archive, fresh)
	if err != nil || result.MadeFor != old || result.PreviousDir != "" {
		t.Fatalf("%+v, %v", result, err)
	}
	app, err = Open(fresh)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	text, err := os.ReadFile(ConfigPath(fresh))
	if err != nil || strings.Contains(string(text), old) {
		t.Errorf("config.toml leads to the old place (%v):\n%s", err, text)
	}
	if want := filepath.Join(app.ConfigDir, "keys", "known_hosts"); app.Config.Crypto.KnownHostsPath != want {
		t.Errorf("known hosts at %s, want %s", app.Config.Crypto.KnownHostsPath, want)
	}
	web, err := app.GetServer("web")
	if err != nil || web.KeyPath != filepath.Join(app.ConfigDir, "keys", "web") || web.Agent.LoginKey != filepath.Join(app.ConfigDir, "keys", "id_ed25519") {
		t.Errorf("web: %q, %q, %v", web.KeyPath, web.Agent.LoginKey, err)
	}
	if db, err := app.GetServer("db"); err != nil || db.KeyPath != own {
		t.Errorf("a key of one's own was moved: %q, %v", db.KeyPath, err)
	}
	// In its own place nothing is written anew.
	if _, err := Backup(fresh, BackupOptions{OutputPath: archive + "2"}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	if result, err := RestoreBackupKeepingPrevious(archive+"2", fresh); err != nil || result.MadeFor != "" {
		t.Errorf("in its own place: %+v, %v", result, err)
	}
}
