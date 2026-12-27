// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
)

func backupsOf(t *testing.T, app *App) BackupIndex {
	t.Helper()
	index, err := ReadBackups(app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func TestBackupsBySchedule(t *testing.T) {
	app := newBootstrapTestApp(t)
	folder := filepath.Join(t.TempDir(), "disk", "backups")
	byHand, err := app.MakeBackup(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if scheduledBackupDue(app.ConfigDir, time.Now()) {
		t.Error("due although nobody wants one")
	}
	for _, bad := range []func() error{
		func() error { return app.SetBackupSchedule("hour", 3, "") },
		func() error { return app.SetBackupSchedule("day", 0, "") },
	} {
		if bad() == nil {
			t.Error("a bad schedule was taken")
		}
	}
	if err := app.SetBackupSchedule("day", 2, folder); err != nil {
		t.Fatal(err)
	}
	var made []BackupRecord
	for range 3 {
		// The one before is a day old.
		if err := changeBackups(app.ConfigDir, func(index *BackupIndex) error {
			for i := range index.Backups {
				index.Backups[i].Created = index.Backups[i].Created.Add(-24 * time.Hour)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := helperBackup(context.Background(), app); err != nil {
			t.Fatal(err)
		}
		if err := helperBackup(context.Background(), app); err != nil { // not due any more
			t.Fatal(err)
		}
		index := backupsOf(t, app)
		made = append(made, index.Backups[0])
	}
	index := backupsOf(t, app)
	if len(index.Backups) != 3 || index.Backups[0].File != made[2].File || index.Backups[1].File != made[1].File || index.Backups[2].File != byHand.File {
		t.Errorf("kept %+v", index.Backups)
	}
	if _, err := os.Stat(made[0].File); !errors.Is(err, os.ErrNotExist) {
		t.Error("the oldest one is still there")
	}

	// The disk is gone: no backup goes into a folder in its place, and what is on it
	// is not forgotten.
	disk := filepath.Dir(folder)
	if err := os.Rename(disk, disk+"-away"); err != nil {
		t.Fatal(err)
	}
	if !scheduledBackupDue(app.ConfigDir, time.Now().Add(25*time.Hour)) {
		t.Fatal("not due a day later")
	}
	if err := helperBackup(context.Background(), app); err == nil {
		t.Error("no word about the missing folder")
	}
	if _, err := os.Stat(folder); err == nil {
		t.Error("the folder was made again")
	}
	index = backupsOf(t, app)
	if len(index.Backups) != 1 || index.Schedule.Error == "" {
		t.Errorf("%+v", index)
	}
	if at, ok := index.Schedule.Next(index.Backups); !ok || time.Until(at) < 50*time.Minute || time.Until(at) > time.Hour {
		t.Errorf("tried again at %v", at)
	}
	if err := os.Rename(disk+"-away", disk); err != nil {
		t.Fatal(err)
	}
	if index = backupsOf(t, app); len(index.Backups) != 3 {
		t.Errorf("with the disk back: %+v", index.Backups)
	}

	// Only what is on the list can be deleted.
	other := filepath.Join(folder, "photo.jpg")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{other, "", app.ConfigDir, ConfigPath(app.ConfigDir), made[0].File} {
		if err := app.RemoveBackup(file); !errors.Is(err, ErrNoBackup) {
			t.Errorf("%q: %v", file, err)
		}
	}
	if err := app.RemoveBackup(byHand.File); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(byHand.File); !errors.Is(err, os.ErrNotExist) || len(backupsOf(t, app).Backups) != 2 {
		t.Errorf("not deleted: %v", err)
	}
}

// The list of backups comes along when a controller is restored from one, and can
// say anything. Nothing but Fleet's own backups is deleted for it.
func TestTheScheduleDeletesOnlyBackups(t *testing.T) {
	app := newBootstrapTestApp(t)
	folder := t.TempDir()
	if err := app.SetBackupSchedule("day", 1, folder); err != nil {
		t.Fatal(err)
	}
	made, err := app.MakeBackup(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(made.File)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	write := func(name string, data []byte) string {
		file := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	keep := []string{
		write("letter.txt", []byte("dear")),                          // neither
		write("fleet-backup-20260102-030405.tar.gz", []byte("dear")), // only the name
		write("my-only-copy.tar.gz", backup),                         // only the content
		write("fleet-backup-20260102-030405.tar.gz.old", backup),     // nearly
	}
	gone := write("fleet-backup-20260102-030405-2.tar.gz", backup)
	if err := changeBackups(app.ConfigDir, func(index *BackupIndex) error {
		for _, file := range append(slices.Clone(keep), gone) {
			index.Backups = append(index.Backups, BackupRecord{File: file, Created: old, Scheduled: true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := helperBackup(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	for _, file := range keep {
		if _, err := os.Stat(file); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old backup of the schedule: %v", err)
	}
	// Nor when somebody asks for it by what the list says.
	if err := app.RemoveBackup(keep[0]); err == nil {
		t.Error("a letter was deleted")
	}
	if err := app.RemoveBackup(keep[2]); err != nil { // whatever its name
		t.Error(err)
	}
	if _, err := os.Stat(keep[0]); err != nil {
		t.Error(err)
	}
}

func TestWhatIsInABackup(t *testing.T) {
	app := newBootstrapTestApp(t)
	for _, name := range []string{"db-01", "app-01"} {
		if err := app.AddServer(ServerRecord{Name: name, Address: "192.0.2.4", Mode: transport.ModeDirect}); err != nil {
			t.Fatal(err)
		}
	}
	servers, err := app.ListServers()
	if err != nil {
		t.Fatal(err)
	}
	if err := NewSecretStore(app.ConfigDir).Set("db", "value"); err != nil {
		t.Fatal(err)
	}
	if _, err := ModifyConfig(app.ConfigDir, func(cfg *Config) error { cfg.LastSeenVersion = "v3.1.0"; return nil }); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	made, err := app.MakeBackup(folder, false)
	if err != nil {
		t.Fatal(err)
	}
	c, err := CheckBackup(made.File)
	if err != nil {
		t.Fatal(err)
	}
	if c.Servers != len(servers) || !c.Keys || !c.Secrets || c.Version != "v3.1.0" || c.Bytes != made.Bytes || made.Created.Sub(c.Created).Abs() > 2*time.Second {
		t.Errorf("%+v", c)
	}
	if left, _ := os.ReadDir(folder); len(left) != 1 {
		t.Errorf("something was unpacked: %v", left)
	}
	before := version.Version
	t.Cleanup(func() { version.Version = before })
	version.Version = "v3.0.0"
	if c, err := CheckBackup(made.File); err != nil || c.Problem == "" {
		t.Errorf("a backup of a newer Fleet: %+v, %v", c, err)
	}

	data, err := os.ReadFile(made.File)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"cut": data[:len(data)/2], "text": []byte("hello")} {
		file := filepath.Join(folder, name)
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if c, err := CheckBackup(file); err == nil {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if _, err := CheckBackup(folder); err == nil || strings.Contains(err.Error(), "panic") {
		t.Errorf("a folder: %v", err)
	}
}

// After a restore the list still has the backups made since, and the one that was
// restored.
func TestARestoreKeepsTheListOfBackups(t *testing.T) {
	app := newBootstrapTestApp(t)
	dir, folder := app.ConfigDir, t.TempDir()
	first, err := app.MakeBackup(folder, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := app.MakeBackup(folder, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if err := RestoreBackup(first.File, dir); err != nil {
		t.Fatal(err)
	}
	index, err := ReadBackups(dir)
	if err != nil || len(index.Backups) != 2 {
		t.Fatalf("%+v, %v", index, err)
	}
	for _, b := range index.Backups {
		if b.File != first.File && b.File != second.File {
			t.Errorf("%+v", b)
		}
	}
}
