// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/store"
)

func TestBackupSkipsOutputInsideConfigDir(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(configDir) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "marker.txt"), []byte("fleet\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(marker) error = %v", err)
	}

	outputPath := filepath.Join(configDir, "self.tar.gz")
	result, err := Backup(configDir, BackupOptions{OutputPath: outputPath})
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if result.OutputPath != outputPath {
		t.Fatalf("expected output path %q, got %q", outputPath, result.OutputPath)
	}

	names := readTarGzNames(t, outputPath)
	if slices.Contains(names, "self.tar.gz") {
		t.Fatalf("backup archive included itself: %#v", names)
	}
	if !slices.Contains(names, "marker.txt") {
		t.Fatalf("backup archive omitted marker.txt: %#v", names)
	}
}

func readTarGzNames(t *testing.T, path string) []string {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", path, err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip.NewReader() error = %v", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatalf("tar.Next() error = %v", err)
		}
		names = append(names, hdr.Name)
	}
}

// readTarGzFiles returns the regular members of the archive at path.
func readTarGzFiles(t *testing.T, path string) map[string][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = body
	}
}

func writeBackupTestFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// FND-0295: backup refuses to write an archive that restore would refuse.
func TestBackupEnforcesTheLimitsRestoreEnforces(t *testing.T) {
	for name, tc := range map[string]struct {
		files  map[string]int
		limits restoreLimits
		want   string
	}{
		"per-file size": {map[string]int{"big.log": 10}, restoreLimits{fileSize: 4, totalSize: 100, members: 100}, "for one file"},
		"total size":    {map[string]int{"a.log": 3, "b.log": 3}, restoreLimits{fileSize: 4, totalSize: 5, members: 100}, "more than 5 bytes"},
		"member count":  {map[string]int{"logs/a": 1, "logs/b": 1, "logs/c": 1}, restoreLimits{fileSize: 4, totalSize: 100, members: 3}, "more than 3 entries"},
	} {
		t.Run(name, func(t *testing.T) {
			configDir := filepath.Join(t.TempDir(), "fleet")
			for file, size := range tc.files {
				writeBackupTestFile(t, filepath.Join(configDir, filepath.FromSlash(file)), make([]byte, size))
			}
			output := filepath.Join(t.TempDir(), "backup.tar.gz")
			_, err := backupWithLimits(configDir, BackupOptions{OutputPath: output}, tc.limits)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("backupWithLimits() = %v, want an error containing %q", err, tc.want)
			}
			if _, err := os.Lstat(output); !os.IsNotExist(err) {
				t.Fatalf("refused backup left its output: %v", err)
			}
		})
	}
}

// FND-0294: a configured database spelled through a symlink is still matched
// to the walked file, so its WAL-only data is archived.
func TestBackupMatchesConfiguredDatabaseByIdentity(t *testing.T) {
	configDir := newBackupTestConfig(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(configDir, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLite.StatePath = filepath.Join(alias, "data", "state.db")
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.Database, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutState("only-in-wal", "present"); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	result, err := Backup(configDir, BackupOptions{OutputPath: archive, SQLiteStores: map[store.Workload]*store.Store{store.WorkloadState: st}})
	if err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	if len(result.ExternalDatabases) != 0 {
		t.Fatalf("database inside the config dir reported as external: %v", result.ExternalDatabases)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archive, restored); err != nil {
		t.Fatalf("RestoreBackup(): %v", err)
	}
	restoredDB, err := store.Open(store.DefaultDatabaseConfig(restored), store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	if got, err := restoredDB.GetState("only-in-wal"); err != nil || got != "present" {
		t.Fatalf("restored state = %q, %v; want the snapshot, not a raw copy behind the WAL", got, err)
	}
}

// FND-0294: when the directory was moved and config.toml still names the old
// place, the database that came along is archived as it is, with the
// write-ahead log that holds its latest changes.
func TestBackupKeepsTheJournalOfADatabaseNoSettingNames(t *testing.T) {
	configDir := newBackupTestConfig(t)
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	inDir := cfg.Database.SQLite.StatePath
	st, err := store.Open(cfg.Database, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close() // open, so that the change stays in the log
	if err := st.PutState("only-in-wal", "present"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(inDir + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("the change is not in a write-ahead log: %v", err)
	}
	elsewhere := t.TempDir()
	cfg.Database.SQLite.StatePath = filepath.Join(elsewhere, "state.db")
	cfg.Database.SQLite.MetricsPath = filepath.Join(elsewhere, "metrics.db")
	cfg.Database.SQLite.EventsPath = filepath.Join(elsewhere, "events.db")
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: archive}); err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archive, restored); err != nil {
		t.Fatalf("RestoreBackup(): %v", err)
	}
	restoredDB, err := store.Open(store.DefaultDatabaseConfig(restored), store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	if got, err := restoredDB.GetState("only-in-wal"); err != nil || got != "present" {
		t.Fatalf("restored state = %q, %v; what was in the write-ahead log is lost", got, err)
	}
}

// FND-0294: a configured database outside the config dir is archived under
// external-databases/, and a configured database that does not exist is not
// created by the backup.
func TestBackupArchivesDatabasesOutsideTheConfigDir(t *testing.T) {
	configDir := newBackupTestConfig(t)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLite.StatePath = filepath.Join(elsewhere, "state.db")
	cfg.Database.SQLite.MetricsPath = filepath.Join(elsewhere, "missing", "metrics.db")
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.Database, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutState("outside", "present"); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	result, err := Backup(configDir, BackupOptions{OutputPath: archive})
	if err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	if _, err := os.Stat(cfg.Database.SQLite.MetricsPath); !os.IsNotExist(err) {
		t.Fatalf("backup created the missing metrics database: %v", err)
	}
	if len(result.ExternalDatabases) != 1 || !strings.HasSuffix(result.ExternalDatabases[0], externalDatabaseDir+"/state.db") {
		t.Fatalf("ExternalDatabases = %v", result.ExternalDatabases)
	}
	if _, ok := readTarGzFiles(t, archive)[externalDatabaseDir+"/state.db"]; !ok {
		t.Fatal("the state database outside the config dir is not in the archive")
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archive, restored); err != nil {
		t.Fatalf("RestoreBackup(): %v", err)
	}
	dbCfg := store.DefaultDatabaseConfig(restored)
	dbCfg.SQLite.StatePath = filepath.Join(restored, externalDatabaseDir, "state.db")
	restoredDB, err := store.Open(dbCfg, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	if got, err := restoredDB.GetState("outside"); err != nil || got != "present" {
		t.Fatalf("restored external state = %q, %v", got, err)
	}

	// The restored dir (whose config still names the external database) backs
	// up again: its external-databases/ copy is superseded by the fresh
	// snapshot rather than archived twice, and anything else kept there stays.
	writeBackupTestFile(t, filepath.Join(restored, externalDatabaseDir, "notes.txt"), []byte("kept\n"))
	again := filepath.Join(t.TempDir(), "again.tar.gz")
	result, err = Backup(restored, BackupOptions{OutputPath: again})
	if err != nil {
		t.Fatalf("Backup() of the restored dir: %v", err)
	}
	// The restored config.toml still names the original dir's databases
	// (absolute paths), so they are external to the restored dir too.
	if !slices.ContainsFunc(result.ExternalDatabases, func(e string) bool { return strings.HasSuffix(e, externalDatabaseDir+"/state.db") }) {
		t.Fatalf("ExternalDatabases = %v", result.ExternalDatabases)
	}
	files := readTarGzFiles(t, again)
	if _, ok := files[externalDatabaseDir+"/state.db"]; !ok {
		t.Fatal("second backup lacks the external state database")
	}
	if string(files[externalDatabaseDir+"/notes.txt"]) != "kept\n" {
		t.Fatalf("second backup dropped %s/notes.txt", externalDatabaseDir)
	}
	if err := RestoreBackup(again, filepath.Join(t.TempDir(), "restored-again")); err != nil {
		t.Fatalf("RestoreBackup() of the second backup: %v", err)
	}
}

// FND-0296: a file that grows or shrinks while it is copied is archived as it
// was read instead of failing the whole backup.
func TestBackupToleratesFilesChangingWhileCopied(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	grow := filepath.Join(configDir, "logs", "grow.log")
	shrink := filepath.Join(configDir, "logs", "shrink.log")
	writeBackupTestFile(t, grow, []byte("start\n"))
	writeBackupTestFile(t, shrink, bytes.Repeat([]byte("x"), 4096))
	t.Cleanup(func() { backupBeforeCopy = nil })
	backupBeforeCopy = func(rel string) {
		switch filepath.ToSlash(rel) {
		case "logs/grow.log":
			f, err := os.OpenFile(grow, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = f.Write(bytes.Repeat([]byte("appended\n"), 1000))
			_ = f.Close()
		case "logs/shrink.log":
			if err := os.Truncate(shrink, 3); err != nil {
				t.Error(err)
			}
		}
	}
	output := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err != nil {
		t.Fatalf("Backup() with files changing under it: %v", err)
	}
	files := readTarGzFiles(t, output)
	wantGrow, _ := os.ReadFile(grow)
	if !bytes.Equal(files["logs/grow.log"], wantGrow) {
		t.Errorf("grow.log archived as %d bytes, want %d", len(files["logs/grow.log"]), len(wantGrow))
	}
	if string(files["logs/shrink.log"]) != "xxx" {
		t.Errorf("shrink.log archived as %q, want %q", files["logs/shrink.log"], "xxx")
	}
}

// FND-0297: keys/ and secrets.json are read together, under the lock every
// secrets.json write (Rekey included) takes, before anything else is read.
func TestBackupReadsKeysAndSecretsUnderTheKeyMaterialLock(t *testing.T) {
	configDir := newBackupTestConfig(t)
	writeBackupTestFile(t, SecretsPath(configDir), []byte("{}\n"))
	writeBackupTestFile(t, filepath.Join(configDir, "logs", "a.log"), []byte("log\n"))
	lockPath := SecretsPath(configDir) + ".lock"
	lockHeld := func() bool {
		f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
		if err != nil {
			return false
		}
		defer f.Close()
		acquired, err := fsx.TryLock(f)
		return err == nil && !acquired
	}
	type read struct {
		rel  string
		held bool
	}
	var reads []read
	t.Cleanup(func() { backupBeforeCopy = nil })
	backupBeforeCopy = func(rel string) {
		reads = append(reads, read{filepath.ToSlash(rel), lockHeld()})
	}
	output := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	keyMaterial := func(rel string) bool { return rel == "secrets.json" || strings.HasPrefix(rel, "keys/") }
	sawKeys, sawSecrets, sawOther := false, false, false
	for _, r := range reads {
		if !keyMaterial(r.rel) {
			sawOther = true
			continue
		}
		if sawOther {
			t.Errorf("%s was read after other files, not together with the rest of the key material", r.rel)
		}
		if !r.held {
			t.Errorf("%s was read without the key-material lock", r.rel)
		}
		sawKeys = sawKeys || strings.HasPrefix(r.rel, "keys/")
		sawSecrets = sawSecrets || r.rel == "secrets.json"
	}
	if !sawKeys || !sawSecrets {
		t.Fatalf("reads = %v; want keys/ and secrets.json", reads)
	}
	files := readTarGzFiles(t, output)
	if _, ok := files["secrets.json"]; !ok {
		t.Fatal("secrets.json missing from the archive")
	}
	if _, ok := files["keys/id_ed25519"]; !ok {
		t.Fatal("keys/id_ed25519 missing from the archive")
	}
}

// What a running Ansible run keeps, passwords among it, and the environment
// `fleet ansible install` made are not in a backup; the runs are.
func TestBackupLeavesOutAnsibleWorkFolders(t *testing.T) {
	for name, skipped := range map[string]bool{
		"data/ansible": false, "data/ansible/runs": false, "data/ansible/runs/20261226-101500-3fa9c1d2": false,
		"data/ansible/live": true, "data/ansible/env-123": true, "data/ansible/runs/20261226-101500-3fa9c1d2/project-1": true,
		"data/ansible/runs/20261226-101500-3fa9c1d2/requested": true, "data/playbooks/runs/20261226-101500-3fa9c1d2/requested": true,
		"data/playbooks/runs/20261226-101500-3fa9c1d2": false, "data/playbooks/runs/20261226-101500-3fa9c1d2/former": true,
		"live": false, "keys": false, "templates/env-1": false,
	} {
		if skipBackupDir(name) != skipped {
			t.Errorf("%s: skipped is %v", name, !skipped)
		}
	}
}
