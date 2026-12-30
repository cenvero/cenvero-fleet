// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

// addToArchive writes a copy of a backup that has these files, too.
func addToArchive(t *testing.T, archive string, files map[string]string) string {
	t.Helper()
	var members []testArchiveMember
	for name, body := range readTarGzFiles(t, archive) {
		if _, replaced := files[name]; !replaced {
			members = append(members, testArchiveMember{name: name, body: body})
		}
	}
	for name, body := range files {
		members = append(members, testArchiveMember{name: name, body: []byte(body)})
	}
	return writeTestArchive(t, members)
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A backup that could be from somebody else sets nothing going, puts no program
// into place, and what it leads to is told. One of the controller that is here goes
// on as before, but for the programs.
func TestRestoreSetsNothingGoing(t *testing.T) {
	home := t.TempDir()
	theirs, live := filepath.Join(home, "theirs"), filepath.Join(home, "live")
	for _, dir := range []string{theirs, live} {
		if _, err := Initialize(InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeDirect, CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: "notify-only"}); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(home, "elsewhere")
	backUp := func(dir string) string {
		t.Helper()
		archive := filepath.Join(t.TempDir(), "b.tar.gz")
		if _, err := Backup(dir, BackupOptions{OutputPath: archive}); err != nil {
			t.Fatal(err)
		}
		return addToArchive(t, archive, map[string]string{
			"data/syncs.json":              asJSON(t, KeptSyncs{[]KeptSync{{ID: "a", Name: "Pictures", Server: "web", Local: outside, Remote: "/srv", From: "local"}}}),
			"data/tunnels.json":            asJSON(t, KeptTunnels{[]KeptTunnel{{ID: "b", Name: "Shop", Server: "web", Host: "localhost", Port: 80}}}),
			"data/backups.json":            asJSON(t, BackupIndex{Schedule: BackupSchedule{Every: "day", Keep: 3, Folder: outside}}),
			"data/update-transaction.json": "{}", "data/update-rollback.json": "{}", "backups/updates/fleet.x.bak": "x",
			"data/ansible/environment.json": "{}", "data/ansible/env-1/bin/ansible-playbook": "x", "data/ansible/library.json": "{}",
			"automations/default.sh": "true\n",
		})
	}
	look := func(dir string) (syncs KeptSyncs, tunnels KeptTunnels, backups BackupIndex) {
		t.Helper()
		for name, into := range map[string]any{"syncs.json": &syncs, "tunnels.json": &tunnels, "backups.json": &backups} {
			data, err := os.ReadFile(filepath.Join(dir, "data", name))
			if err == nil {
				err = json.Unmarshal(data, into)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		for name, wanted := range map[string]bool{"data/update-transaction.json": false, "data/update-rollback.json": false, "backups/updates": false,
			"data/ansible/environment.json": false, "data/ansible/env-1": false, "data/ansible/library.json": true, "automations/default.sh": true} {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); (err == nil) != wanted {
				t.Errorf("%s: %v", name, err)
			}
		}
		return syncs, tunnels, backups
	}
	fresh := filepath.Join(home, "new", "fleet")
	for name, c := range map[string]struct {
		archive, to string
		known       bool
	}{
		"a new computer":           {backUp(theirs), fresh, false},
		"over another controller":  {backUp(theirs), live, false},
		"over the same controller": {backUp(live), live, true},
	} {
		// The one before may have replaced it.
		if name == "over the same controller" {
			c.to = filepath.Join(home, "same")
			if _, err := RestoreBackupKeepingPrevious(c.archive, c.to); err != nil {
				t.Fatal(err)
			}
		}
		result, err := RestoreBackupKeepingPrevious(c.archive, c.to)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		syncs, tunnels, backups := look(c.to)
		if len(syncs.Syncs) != 1 || syncs.Syncs[0].Paused == c.known || syncs.Syncs[0].Local != outside || len(tunnels.Tunnels) != 1 || tunnels.Tunnels[0].Closed == c.known ||
			(backups.Schedule.Every == "day") != c.known || backups.Schedule.Folder != outside {
			t.Errorf("%s: %+v %+v %+v", name, syncs, tunnels, backups)
		}
		if want := map[bool]int{false: 3, true: 0}[c.known]; len(result.Paused) != want {
			t.Errorf("%s: paused %+v", name, result.Paused)
		}
		var told []string
		for _, item := range result.Outside {
			told = append(told, item.Line())
		}
		if want := []string{"A folder that is kept the same as /srv of the server web: " + outside, "The folder for scheduled backups: " + outside,
			"A script that new shells run if `fleet shell-init` was set up: default"}; !slices.Equal(told, want) {
			t.Errorf("%s: %q", name, told)
		}
	}
}

func TestRestoreTellsWhatLeadsOutside(t *testing.T) {
	dir := newBackupTestConfig(t)
	cfg, err := LoadConfig(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "x")
	cfg.Crypto.KnownHostsPath, cfg.Runtime.LogDir, cfg.Crypto.PrimaryKey = elsewhere, "logs", "../../id"
	if err := SaveConfig(ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	if err := NewNotifyStore(dir).write(notifyDocument{Targets: []NotifyTarget{{Kind: "webhook", URL: "https://hooks.example/very-secret"}}}); err != nil {
		t.Fatal(err)
	}
	if err := (&App{ConfigDir: dir}).writeServerFile(ServerRecord{Name: "web", Address: "192.0.2.1", Mode: transport.ModeDirect, KeyPath: elsewhere}); err != nil {
		t.Fatal(err)
	}
	out, err := leadsOutside(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []RestoredItem{{"The list of known servers", elsewhere}, {"A key of the controller", filepath.Join(filepath.Dir(dir), "id")}, {"The folder for logs", "logs"},
		{"The key for the server web", elsewhere}, {"Where notifications go", "hooks.example"}}
	if !slices.Equal(out, want) {
		t.Errorf("%+v", out)
	}
}
