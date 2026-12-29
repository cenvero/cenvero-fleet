// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
)

// A backup from before a change of the key cannot sign in to the servers any
// more. Fleet says so, and a schedule makes a new one at once.
func TestABackupWithAnOldKey(t *testing.T) {
	app := newBootstrapTestApp(t)
	dir, folder := app.ConfigDir, t.TempDir()
	said := func() bool {
		return slices.ContainsFunc(CollectNotices(dir), func(n Notice) bool { return n.ID == "backup-old-key" })
	}
	change := func(do func(*Config)) {
		t.Helper()
		if _, err := ModifyConfig(dir, func(cfg *Config) error { do(cfg); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if _, known := BackupHasCurrentKey(dir); known || said() {
		t.Error("without a backup there is something to say about it")
	}
	if err := app.SetBackupSchedule("week", 3, folder); err != nil {
		t.Fatal(err)
	}
	if _, err := app.MakeBackup(folder, true); err != nil {
		t.Fatal(err)
	}
	if current, known := BackupHasCurrentKey(dir); !current || !known || said() || scheduledBackupDue(dir, time.Now()) {
		t.Errorf("a new backup: current %v, known %v, said %v", current, known, said())
	}

	// The controller moves to another key. Meanwhile the servers accept both.
	made := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(made, fleetcrypto.AlgorithmMLDSA44Ed25519, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"id_mldsa44_ed25519", "id_mldsa44_ed25519.pub"} {
		data, err := os.ReadFile(filepath.Join(made, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(KeysPath(dir), name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	was := app.Config.Crypto.PrimaryKey
	change(func(cfg *Config) {
		cfg.Crypto.PreviousPrimaryKey, cfg.Crypto.PrimaryKey = was, "id_mldsa44_ed25519"
		cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmMLDSA44Ed25519)
	})
	if said() || scheduledBackupDue(dir, time.Now()) {
		t.Error("while the servers accept the old key, the backup is good")
	}
	change(func(cfg *Config) { cfg.Crypto.PreviousPrimaryKey = "" })
	if !said() || !scheduledBackupDue(dir, time.Now()) {
		t.Errorf("the old key is gone: said %v, due %v", said(), scheduledBackupDue(dir, time.Now()))
	}
	// One that has just failed is not tried again every time.
	if err := changeBackups(dir, func(index *BackupIndex) error {
		index.Schedule.Tried, index.Schedule.Error = time.Now(), "the disk is full"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if scheduledBackupDue(dir, time.Now()) || !scheduledBackupDue(dir, time.Now().Add(61*time.Minute)) {
		t.Error("a backup that failed is tried again too soon, or never")
	}
	if _, err := app.MakeBackup(folder, false); err != nil {
		t.Fatal(err)
	}
	if said() {
		t.Error("there is a new backup")
	}
}
