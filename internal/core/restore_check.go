// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/store"
)

// A backup is a whole configuration, and whoever made it decides what is in it. So
// what would do something by itself is not taken over from one that is not known
// to be this controller's, and what leads out of its folder is told.

// RestoredItem is something in a restored configuration that the user has to know
// about, in words.
type RestoredItem struct {
	What  string `json:"what"`
	Value string `json:"value"`
}

// dropWorkOf removes what only has a meaning where the backup was made, and would
// put a program into place here: an update that was going on there with the
// versions it can go back to, and the private environment of Ansible. A backup of
// any origin is without it afterwards.
func dropWorkOf(stage string) error {
	drop := []string{"data/update-transaction.json", "data/update-rollback.json", "backups/updates", "data/ansible/environment.json", "data/ansible/live"}
	entries, err := os.ReadDir(filepath.Join(stage, "data", "ansible"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if hasPrefixFold(entry.Name(), "env-") {
			drop = append(drop, "data/ansible/"+entry.Name())
		}
	}
	for _, name := range drop {
		// By the rules of this file system, which are those it would be found by.
		if err := os.RemoveAll(filepath.Join(stage, filepath.FromSlash(name))); err != nil {
			return err
		}
	}
	return nil
}

// privateKeys returns the hashes of the private keys below the keys folder of a
// configuration, those of earlier keys included.
func privateKeys(configDir string) map[[sha256.Size]byte]bool {
	found := map[[sha256.Size]byte]bool{}
	_ = filepath.WalkDir(filepath.Join(configDir, "keys"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil // what cannot be read proves nothing
		}
		if info, err := entry.Info(); err != nil || info.Size() > 1<<20 {
			return nil
		}
		if data, err := fsx.ReadFile(path); err == nil && bytes.Contains(data, []byte("PRIVATE KEY-----")) {
			found[sha256.Sum256(data)] = true
		}
		return nil
	})
	return found
}

// sameController reports whether the configuration in stage is one of the
// controller whose folder is live. What the backup says of itself proves nothing.
// But whoever has a private key of the controller that is here has made the backup
// from it, or could do everything it can without one.
func sameController(live, stage string) bool {
	here := privateKeys(live)
	for key := range privateKeys(stage) {
		if here[key] {
			return true
		}
	}
	return false
}

// pauseWork stops what the daemon and the helper would go on with by themselves,
// and returns what that is. to is where the configuration in stage will be.
func pauseWork(stage, to string) ([]RestoredItem, error) {
	var paused []RestoredItem
	var syncs KeptSyncs
	err := changeKept(SyncsPath(stage), &syncs, func() (changed bool) {
		for i := range syncs.Syncs {
			if s := &syncs.Syncs[i]; !s.Paused {
				s.Paused, changed = true, true
				paused = append(paused, RestoredItem{"A folder that was kept the same as " + s.Remote + " of the server " + s.Server, s.Local})
			}
		}
		return changed
	})
	if err != nil {
		return nil, err
	}
	var tunnels KeptTunnels
	err = changeKept(TunnelsPath(stage), &tunnels, func() (changed bool) {
		for i := range tunnels.Tunnels {
			if t := &tunnels.Tunnels[i]; !t.Closed {
				t.Closed, changed = true, true
				paused = append(paused, RestoredItem{"A tunnel through the server " + t.Server, fmt.Sprintf("%s (port %d)", cmp.Or(t.Name, t.Host), t.Port)})
			}
		}
		return changed
	})
	if err != nil {
		return nil, err
	}
	var backups BackupIndex
	err = changeKept(BackupsPath(stage), &backups, func() bool {
		s := &backups.Schedule
		if s.Every == "" || s.Folder == "" || filepath.Clean(s.Folder) == BackupFolder(to) {
			return false
		}
		s.Every = ""
		paused = append(paused, RestoredItem{"Backups by a schedule", s.Folder})
		return true
	})
	return paused, err
}

// changeKept reads a file into kept and writes it again if change says so. One that
// cannot be read is of no use to those who would work with it either.
func changeKept(path string, kept any, change func() bool) error {
	data, err := fsx.ReadFile(path) // a fixed name in the private staging folder
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if json.Unmarshal(data, kept) != nil {
		return os.Remove(path)
	}
	if !change() {
		return nil
	}
	if data, err = json.MarshalIndent(kept, "", "  "); err != nil {
		return err
	}
	return fsx.WritePrivate(path, data)
}

// leadsOutside lists what in the configuration in stage, which will be in to, leads
// out of that folder, and what other programs run of it.
func leadsOutside(stage, to string) ([]RestoredItem, error) {
	cfg, err := LoadConfig(ConfigPath(stage))
	if err != nil {
		return nil, err
	}
	out := []RestoredItem{}
	place := func(what, path string) {
		// A path that is not absolute is meant from wherever Fleet is started.
		if path != "" && (!filepath.IsAbs(path) || !pathWithinBase(to, path)) {
			out = append(out, RestoredItem{what, path})
		}
	}
	keys := filepath.Join(to, "keys")
	place("The list of known servers", cfg.Crypto.KnownHostsPath)
	place("The folder for keys that are replaced", cfg.Crypto.RotationDirectory)
	for _, key := range []string{cfg.Crypto.PrimaryKey, cfg.Crypto.PreviousPrimaryKey, cfg.Crypto.HostKey} {
		if key != "" {
			place("A key of the controller", filepath.Join(keys, key))
		}
	}
	place("The folder for data", cfg.Runtime.DataDir)
	place("The folder for logs", cfg.Runtime.LogDir)
	place("The folder for logs of servers", cfg.Runtime.AggregatedLogDir)
	switch cfg.Database.Backend {
	case store.BackendPostgres:
		out = append(out, RestoredItem{"The database", redactDSN(cfg.Database.Postgres.DSN)})
	case store.BackendMySQL:
		out = append(out, RestoredItem{"The database", redactDSN(cfg.Database.MySQL.DSN)})
	case store.BackendMariaDB:
		out = append(out, RestoredItem{"The database", redactDSN(cfg.Database.MariaDB.DSN)})
	default:
		for _, workload := range []store.Workload{store.WorkloadState, store.WorkloadMetrics, store.WorkloadEvents} {
			place("A database", cfg.Database.PathFor(workload))
		}
	}
	servers, _, err := (&App{ConfigDir: stage}).listServerRecords()
	if err != nil {
		return nil, err
	}
	for _, server := range servers {
		place("The key for the server "+server.Name, server.KeyPath)
		place("The key that installs the agent on "+server.Name, server.Agent.LoginKey)
	}
	var syncs KeptSyncs
	if err := changeKept(SyncsPath(stage), &syncs, func() bool { return false }); err != nil {
		return nil, err
	}
	for _, s := range syncs.Syncs {
		place("A folder that is kept the same as "+s.Remote+" of the server "+s.Server, s.Local)
	}
	var backups BackupIndex
	if err := changeKept(BackupsPath(stage), &backups, func() bool { return false }); err != nil {
		return nil, err
	}
	if s := backups.Schedule; s.Folder != "" && filepath.Clean(s.Folder) != BackupFolder(to) {
		place("The folder for scheduled backups", s.Folder)
	}
	if targets, err := NewNotifyStore(stage).List(); err == nil {
		for _, target := range targets {
			host := "?"
			if u, err := url.Parse(target.URL); err == nil {
				host = u.Host // the rest can be a secret
			}
			out = append(out, RestoredItem{"Where notifications go", host})
		}
	}
	scripts, err := Automations(stage)
	if err != nil {
		return nil, err
	}
	for _, script := range scripts {
		out = append(out, RestoredItem{"A script that new shells run if `fleet shell-init` was set up", script.Name})
	}
	return out, nil
}

// Line is an item as one line of text.
func (i RestoredItem) Line() string { return strings.TrimSpace(i.What + ": " + i.Value) }
