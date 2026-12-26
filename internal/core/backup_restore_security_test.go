// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

func TestBackupOutputIsOwnerOnlyAndExclusive(t *testing.T) {
	configDir := newBackupTestConfig(t)
	output := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	info, err := os.Stat(output)
	if err != nil {
		t.Fatal(err)
	}
	if !testutil.PermIs(info, 0o600) {
		t.Fatalf("backup permissions = %o, want 0600", info.Mode().Perm())
	}
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err == nil {
		t.Fatal("second Backup() unexpectedly overwrote existing output")
	}
}

func TestBackupRefusesOutputSymlink(t *testing.T) {
	configDir := newBackupTestConfig(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "backup.tar.gz")
	if err := os.Symlink(victim, output); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err == nil {
		t.Fatal("Backup() unexpectedly followed output symlink")
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "unchanged" {
		t.Fatalf("symlink target changed to %q", got)
	}
}

func TestBackupRemovesPartialOutputOnSnapshotFailure(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(ConfigPath(configDir), []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "partial.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: output}); err == nil {
		t.Fatal("Backup() expected invalid-config error")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("partial output remains: %v", err)
	}
}

func TestBackupSQLiteWALCommittedDataRoundTrip(t *testing.T) {
	configDir := newBackupTestConfig(t)
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	stores := make(map[store.Workload]*store.Store)
	for _, workload := range []store.Workload{store.WorkloadState, store.WorkloadMetrics, store.WorkloadEvents} {
		st, err := store.Open(cfg.Database, workload)
		if err != nil {
			t.Fatalf("Open(%s): %v", workload, err)
		}
		stores[workload] = st
		defer st.Close()
	}
	if err := stores[store.WorkloadState].PutState("wal-state", "present"); err != nil {
		t.Fatal(err)
	}
	if err := stores[store.WorkloadMetrics].PutState("wal-metrics", "present"); err != nil {
		t.Fatal(err)
	}
	if err := stores[store.WorkloadEvents].AppendEvent(time.Now(), "wal-event", `{"present":true}`); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "wal.tar.gz")
	if _, err := Backup(configDir, BackupOptions{OutputPath: archive, SQLiteStores: stores}); err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archive, restored); err != nil {
		t.Fatalf("RestoreBackup(): %v", err)
	}
	restoredCfg := store.DefaultDatabaseConfig(restored)
	stateDB, err := store.Open(restoredCfg, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	if got, err := stateDB.GetState("wal-state"); err != nil || got != "present" {
		t.Fatalf("restored state = %q, %v", got, err)
	}
	metricsDB, err := store.Open(restoredCfg, store.WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer metricsDB.Close()
	if got, err := metricsDB.GetState("wal-metrics"); err != nil || got != "present" {
		t.Fatalf("restored metrics = %q, %v", got, err)
	}
	eventsDB, err := store.Open(restoredCfg, store.WorkloadEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer eventsDB.Close()
	events, err := eventsDB.ListEvents()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		found = found || event.Category == "wal-event"
	}
	if !found {
		t.Fatal("WAL-backed event missing from restored snapshot")
	}
}

func TestRestoreRejectsExcessiveDataAfterTarTerminator(t *testing.T) {
	archive := makeTestArchive(t, []testArchiveMember{{name: "config.toml", body: []byte("new")}})
	var extra bytes.Buffer
	gz := gzip.NewWriter(&extra)
	if _, err := gz.Write(make([]byte, maxRestoreTrailerSize+1)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive = append(archive, extra.Bytes()...)
	archivePath := filepath.Join(t.TempDir(), "excessive-tail.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	live := makeLiveConfig(t)
	if err := RestoreBackup(archivePath, live); err == nil {
		t.Fatal("RestoreBackup() accepted excessive post-tar decompressed data")
	}
	assertLiveMarker(t, live)
}
func TestRestoreRejectsLateCorruptionWithoutChangingLiveConfig(t *testing.T) {
	archive := makeTestArchive(t, []testArchiveMember{{name: "config.toml", body: []byte("new")}})
	archive[len(archive)-1] ^= 0xff // corrupt gzip trailer, after tar terminator
	archivePath := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	live := makeLiveConfig(t)
	if err := RestoreBackup(archivePath, live); err == nil {
		t.Fatal("RestoreBackup() accepted late gzip corruption")
	}
	assertLiveMarker(t, live)
}

func TestRestoreRejectsSymlinkMemberAndDestination(t *testing.T) {
	t.Run("archive member", func(t *testing.T) {
		archive := makeTestArchive(t, []testArchiveMember{{name: "link", typeflag: tar.TypeSymlink, linkname: "../victim"}})
		path := filepath.Join(t.TempDir(), "symlink.tar.gz")
		if err := os.WriteFile(path, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		live := makeLiveConfig(t)
		if err := RestoreBackup(path, live); err == nil {
			t.Fatal("RestoreBackup() accepted symlink member")
		}
		assertLiveMarker(t, live)
	})
	t.Run("live destination", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim")
		if err := os.Mkdir(victim, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(victim, "marker"), []byte("live"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "config")
		if err := os.Symlink(victim, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		archivePath := filepath.Join(dir, "valid.tar.gz")
		if err := os.WriteFile(archivePath, makeTestArchive(t, []testArchiveMember{{name: "config.toml", body: []byte("new")}}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RestoreBackup(archivePath, link); err == nil {
			t.Fatal("RestoreBackup() accepted symlink destination")
		}
		got, _ := os.ReadFile(filepath.Join(victim, "marker"))
		if string(got) != "live" {
			t.Fatalf("victim marker changed to %q", got)
		}
	})
}

func TestSafeRestoreMemberNameRequiresLocalPath(t *testing.T) {
	accept := map[string]string{
		"config.toml":          "config.toml",
		"servers/web-01.toml":  "servers/web-01.toml",
		"servers/./web.toml":   "servers/web.toml",
		"keys/nested/../id":    "keys/id",
		"data/state.db-wal":    "data/state.db-wal",
		"logs/audit.log.1.bak": "logs/audit.log.1.bak",
	}
	for name, want := range accept {
		got, err := safeRestoreMemberName(name)
		if err != nil || got != want {
			t.Errorf("safeRestoreMemberName(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	reject := []string{"", ".", "..", "../escape", "a/../../escape", "/etc/passwd", "a\x00b", `a\\b`}
	if runtime.GOOS == "windows" {
		// Only the controller's own path rules make these unsafe: rooted,
		// drive-relative and device names would not stay a plain entry under
		// the staging directory.
		reject = append(reject, `\escape`, `C:escape`, `C:\escape`, "NUL", "servers/COM1", "CONOUT$")
	}
	for _, name := range reject {
		if got, err := safeRestoreMemberName(name); err == nil {
			t.Errorf("safeRestoreMemberName(%q) = %q, want an error", name, got)
		}
	}
}

func TestRestoreRejectsTraversalMemberWithoutEscaping(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "traversal.tar.gz")
	archive := makeTestArchive(t, []testArchiveMember{
		{name: "config.toml", body: []byte("new")},
		{name: "../../escaped.toml", body: []byte("pwned")},
	})
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	live := makeLiveConfig(t)
	if err := RestoreBackup(archivePath, live); err == nil {
		t.Fatal("RestoreBackup() accepted a member that escapes the restore directory")
	}
	assertLiveMarker(t, live)
	for _, p := range []string{
		filepath.Join(filepath.Dir(live), "escaped.toml"),
		filepath.Join(filepath.Dir(filepath.Dir(live)), "escaped.toml"),
	} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("traversal member written outside the restore directory at %s (err %v)", p, err)
		}
	}
}

func TestRestoreAggregateLimitLeavesLiveConfigUntouched(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "large.tar.gz")
	archive := makeTestArchive(t, []testArchiveMember{{name: "one", body: []byte("12")}, {name: "two", body: []byte("34")}})
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	live := makeLiveConfig(t)
	limits := restoreLimits{fileSize: 4, totalSize: 3, members: 10}
	if _, err := restoreBackupWithLimits(archivePath, live, limits, os.Rename); err == nil {
		t.Fatal("restore unexpectedly accepted aggregate beyond limit")
	}
	assertLiveMarker(t, live)
}

func TestRestoreCommitFailureRollsBackLiveConfig(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "valid.tar.gz")
	if err := os.WriteFile(archivePath, makeTestArchive(t, []testArchiveMember{{name: "config.toml", body: testConfigTOML(t, nil)}}), 0o600); err != nil {
		t.Fatal(err)
	}
	live := makeLiveConfig(t)
	calls := 0
	rename := func(old, new string) error {
		calls++
		if calls == 2 {
			return errors.New("injected commit failure")
		}
		return os.Rename(old, new)
	}
	if _, err := restoreBackupWithLimits(archivePath, live, defaultRestoreLimits(), rename); err == nil {
		t.Fatal("restore unexpectedly succeeded")
	}
	if calls != 3 {
		t.Fatalf("rename calls = %d, want commit failure plus rollback", calls)
	}
	assertLiveMarker(t, live)
	if _, err := os.Stat(filepath.Join(live, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("new config leaked into live tree: %v", err)
	}
}

func newBackupTestConfig(t *testing.T) string {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	return configDir
}

type testArchiveMember struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
	mode     int64 // 0 means 0o600
}

func makeTestArchive(t *testing.T, members []testArchiveMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, member := range members {
		typeflag := member.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		mode := member.mode
		if mode == 0 {
			mode = 0o600
		}
		hdr := &tar.Header{Name: member.name, Mode: mode, Typeflag: typeflag, Linkname: member.linkname}
		if typeflag == tar.TypeReg {
			hdr.Size = int64(len(member.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(member.body) > 0 {
			if _, err := tw.Write(member.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testConfigTOML returns a config.toml that LoadConfig accepts, after mutate
// (if any) has changed it.
func testConfigTOML(t *testing.T, mutate func(*Config)) []byte {
	t.Helper()
	cfg := DefaultConfig(filepath.Join(t.TempDir(), "original"))
	if mutate != nil {
		mutate(&cfg)
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeLiveConfig(t *testing.T) string {
	t.Helper()
	live := filepath.Join(t.TempDir(), "live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "marker"), []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	return live
}

func assertLiveMarker(t *testing.T, live string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(live, "marker"))
	if err != nil {
		t.Fatalf("read live marker: %v", err)
	}
	if string(got) != "live" {
		t.Fatalf("live marker = %q, want live", got)
	}
}

// writeTestArchive writes members as a gzip tar archive and returns its path.
func writeTestArchive(t *testing.T, members []testArchiveMember) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := os.WriteFile(archivePath, makeTestArchive(t, members), 0o600); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

// preRestoreCopies lists the kept pre-restore copies of live.
func preRestoreCopies(t *testing.T, live string) []string {
	t.Helper()
	matches, err := filepath.Glob(live + ".pre-restore-*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// FND-0317: a successful restore keeps the directory it replaced.
func TestRestoreKeepsThePreviousConfigDir(t *testing.T) {
	archivePath := writeTestArchive(t, []testArchiveMember{{name: "config.toml", body: testConfigTOML(t, nil)}})
	live := makeLiveConfig(t)
	result, err := RestoreBackupKeepingPrevious(archivePath, live)
	if err != nil {
		t.Fatalf("RestoreBackupKeepingPrevious(): %v", err)
	}
	if _, err := os.Stat(filepath.Join(live, "config.toml")); err != nil {
		t.Fatalf("restored config.toml missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(live, "marker")); !os.IsNotExist(err) {
		t.Fatalf("previous tree still in the live dir: %v", err)
	}
	copies := preRestoreCopies(t, live)
	if len(copies) != 1 || result.PreviousDir != copies[0] {
		t.Fatalf("pre-restore copies = %v, result.PreviousDir = %q; want exactly the reported one", copies, result.PreviousDir)
	}
	assertLiveMarker(t, result.PreviousDir)

	// A restore into a directory that did not exist keeps nothing.
	fresh := filepath.Join(t.TempDir(), "fresh")
	result, err = RestoreBackupKeepingPrevious(archivePath, fresh)
	if err != nil {
		t.Fatalf("restore into a new dir: %v", err)
	}
	if result.PreviousDir != "" || len(preRestoreCopies(t, fresh)) != 0 {
		t.Fatalf("restore into a new dir kept %q", result.PreviousDir)
	}
}

// FND-0319: when the commit rename and its rollback both fail, the previous
// config survives and the error says where it is.
func TestRestoreDoubleRenameFailureKeepsThePreviousConfig(t *testing.T) {
	archivePath := writeTestArchive(t, []testArchiveMember{{name: "config.toml", body: testConfigTOML(t, nil)}})
	live := makeLiveConfig(t)
	calls := 0
	rename := func(old, new string) error {
		calls++
		if calls >= 2 {
			return errors.New("injected rename failure")
		}
		return os.Rename(old, new)
	}
	_, err := restoreBackupWithLimits(archivePath, live, defaultRestoreLimits(), rename)
	if err == nil {
		t.Fatal("restore unexpectedly succeeded")
	}
	copies := preRestoreCopies(t, live)
	if len(copies) != 1 {
		t.Fatalf("pre-restore copies = %v, want the previous config kept (error: %v)", copies, err)
	}
	assertLiveMarker(t, copies[0])
	if !strings.Contains(err.Error(), copies[0]) {
		t.Fatalf("error %q does not say where the previous config is (%s)", err, copies[0])
	}
}

// FND-0318: restore refuses an archive that is not a fleet config this binary
// can run, and leaves the live directory alone.
func TestRestoreRefusesArchivesWithoutALoadableConfig(t *testing.T) {
	cases := map[string][]testArchiveMember{
		"empty archive":      nil,
		"no config.toml":     {{name: "servers/", typeflag: tar.TypeDir}, {name: "notes.txt", body: []byte("hello")}},
		"invalid config":     {{name: "config.toml", body: []byte("new")}},
		"config is a dir":    {{name: "config.toml/", typeflag: tar.TypeDir}},
		"failing validation": {{name: "config.toml", body: testConfigTOML(t, func(c *Config) { c.Alias = "x" })}},
		"newer schema":       {{name: "config.toml", body: testConfigTOML(t, func(c *Config) { c.SchemaVersion = 2 })}},
	}
	for name, members := range cases {
		t.Run(name, func(t *testing.T) {
			archivePath := writeTestArchive(t, members)
			live := makeLiveConfig(t)
			if err := RestoreBackup(archivePath, live); err == nil {
				t.Fatal("RestoreBackup() accepted the archive")
			}
			assertLiveMarker(t, live)
			if copies := preRestoreCopies(t, live); len(copies) != 0 {
				t.Fatalf("refused restore left %v", copies)
			}
		})
	}
}

func TestCheckRestoreVersion(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	for _, tc := range []struct {
		lastSeen, binary string
		ok               bool
	}{
		{"", "v2.7.0", true},
		{"v2.6.0", "v2.7.0", true},
		{"v2.7.0", "v2.7.0", true},
		{"v2.8.0", "v2.7.0", false},
		{"v2.8.0", "dev", true}, // a development build is not compared
	} {
		cfg.LastSeenVersion = tc.lastSeen
		err := checkRestoreVersion(cfg, tc.binary)
		if (err == nil) != tc.ok {
			t.Errorf("checkRestoreVersion(last seen %q, binary %q) = %v, want ok=%v", tc.lastSeen, tc.binary, err, tc.ok)
		}
	}
	cfg.LastSeenVersion = ""
	cfg.SchemaVersion = 2
	if err := checkRestoreVersion(cfg, "v2.7.0"); err == nil {
		t.Error("checkRestoreVersion accepted schema version 2")
	}
}

// FND-0320 / FND-0561: restore refuses while a daemon, background console or
// background helper holds the directory, and holds their locks while it
// commits, so none of them can start (or be relaunched) under it.
func TestRestoreRefusesWhileAFleetProcessHoldsTheDir(t *testing.T) {
	old := restoreLockWait
	restoreLockWait = 100 * time.Millisecond
	t.Cleanup(func() { restoreLockWait = old })

	archivePath := writeTestArchive(t, []testArchiveMember{{name: "config.toml", body: testConfigTOML(t, nil)}})
	claims := map[string]struct {
		claim func(string) (func(), error)
		want  error
	}{
		"daemon": {func(dir string) (func(), error) {
			d, err := ClaimDaemon(dir)
			if err != nil {
				return nil, err
			}
			return d.Release, nil
		}, ErrDaemonRunning},
		"console": {func(dir string) (func(), error) {
			c, err := ClaimConsole(dir)
			if err != nil {
				return nil, err
			}
			return c.Release, nil
		}, ErrConsoleRunning},
		"helper": {func(dir string) (func(), error) {
			h, err := ClaimHelper(dir)
			if err != nil {
				return nil, err
			}
			return h.Release, nil
		}, ErrHelperRunning},
	}
	for name, tc := range claims {
		t.Run(name, func(t *testing.T) {
			live := makeLiveConfig(t)
			release, err := tc.claim(live)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			err = RestoreBackup(archivePath, live)
			if !errors.Is(err, tc.want) {
				t.Fatalf("RestoreBackup() = %v, want %v", err, tc.want)
			}
			assertLiveMarker(t, live)
			if copies := preRestoreCopies(t, live); len(copies) != 0 {
				t.Fatalf("refused restore left %v", copies)
			}
		})
	}

	t.Run("data dir is a symlink", func(t *testing.T) {
		live := makeLiveConfig(t)
		target := filepath.Join(t.TempDir(), "data-elsewhere")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(live, "data")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		d, err := ClaimDaemon(live)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Release()
		if err := RestoreBackup(archivePath, live); !errors.Is(err, ErrDaemonRunning) {
			t.Fatalf("RestoreBackup() = %v, want %v", err, ErrDaemonRunning)
		}
		assertLiveMarker(t, live)
	})

	if runtime.GOOS == "windows" {
		return // the locks are let go before the rename there; see restoreBackupWithLimits
	}
	t.Run("held while committing", func(t *testing.T) {
		live := makeLiveConfig(t)
		if err := os.Mkdir(filepath.Join(live, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		checked := false
		rename := func(old, new string) error {
			if !checked {
				checked = true
				if !HelperRunning(live) {
					t.Error("the helper lock is free during the restore, so the helper could be relaunched")
				}
				if d, err := ClaimDaemon(live); err == nil {
					d.Release()
					t.Error("a daemon could claim the directory during the restore")
				}
			}
			return os.Rename(old, new)
		}
		oldClaim := daemonClaimWait
		daemonClaimWait = 100 * time.Millisecond
		defer func() { daemonClaimWait = oldClaim }()
		if _, err := restoreBackupWithLimits(archivePath, live, defaultRestoreLimits(), rename); err != nil {
			t.Fatalf("restore: %v", err)
		}
		if !checked {
			t.Fatal("restore never renamed")
		}
	})
}

// FND-0321: chains of PAX meta headers count against the archive's stream
// budget instead of being decompressed without limit.
func TestRestoreBoundsMetaHeaderChains(t *testing.T) {
	config := testConfigTOML(t, nil)
	tarOf := func(pax map[string]string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		hdr := &tar.Header{Name: "config.toml", Mode: 0o600, Size: int64(len(config)), ModTime: time.Unix(1700000000, 0), PAXRecords: pax, Format: tar.FormatPAX}
		if pax == nil {
			hdr.Format = tar.FormatUnknown
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(config); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	plain := tarOf(nil)
	withPAX := tarOf(map[string]string{"comment": strings.Repeat("x", 512*1024)})
	if len(withPAX) <= len(plain) || !bytes.Equal(withPAX[len(withPAX)-len(plain):], plain) {
		t.Fatal("could not isolate the PAX meta header")
	}
	meta := withPAX[:len(withPAX)-len(plain)]

	gzipped := func(chain int) string {
		var raw bytes.Buffer
		for i := 0; i < chain; i++ {
			raw.Write(meta)
		}
		raw.Write(plain)
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(raw.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		archivePath := filepath.Join(t.TempDir(), "meta.tar.gz")
		if err := os.WriteFile(archivePath, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return archivePath
	}

	// One meta header in front of a member is ordinary.
	if err := RestoreBackup(gzipped(1), filepath.Join(t.TempDir(), "one")); err != nil {
		t.Fatalf("restore with one PAX header: %v", err)
	}
	// A chain of them is not.
	live := makeLiveConfig(t)
	err := RestoreBackup(gzipped(4), live)
	if !errors.Is(err, errRestoreStreamBudget) {
		t.Fatalf("RestoreBackup() with a PAX chain = %v, want %v", err, errRestoreStreamBudget)
	}
	assertLiveMarker(t, live)
}

// FND-0706: restored files keep only their owner permission bits, and
// directories are owner-only.
func TestRestoreMasksMemberPermissionsToOwnerBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not keep POSIX permission bits")
	}
	archivePath := writeTestArchive(t, []testArchiveMember{
		{name: "config.toml", body: testConfigTOML(t, nil), mode: 0o644},
		{name: "keys/", typeflag: tar.TypeDir, mode: 0o777},
		{name: "keys/id_ed25519", body: []byte("private"), mode: 0o777},
		{name: "keys/setuid", body: []byte("x"), mode: 0o4755},
		{name: "keys/setgid-sticky", body: []byte("x"), mode: 0o3777},
		{name: "secrets.json", body: []byte("{}"), mode: 0o066},
	})
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archivePath, restored); err != nil {
		t.Fatalf("RestoreBackup(): %v", err)
	}
	want := map[string]os.FileMode{
		"config.toml":        0o600,
		"keys":               os.ModeDir | 0o700,
		"keys/id_ed25519":    0o700,
		"keys/setuid":        0o700,
		"keys/setgid-sticky": 0o700,
		"secrets.json":       0o600, // no owner bits at all: owner read/write
	}
	for name, mode := range want {
		info, err := os.Lstat(filepath.Join(restored, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode() & (os.ModeDir | os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky); got != mode {
			t.Errorf("%s restored with mode %v, want %v", name, got, mode)
		}
	}
}

// FND-0706: a member name that appears twice (in any spelling) is refused, so
// a later member can never silently replace an earlier one.
func TestRestoreRefusesDuplicateMembers(t *testing.T) {
	config := testConfigTOML(t, nil)
	for name, members := range map[string][]testArchiveMember{
		"same name":        {{name: "config.toml", body: config}, {name: "config.toml", body: config}},
		"another spelling": {{name: "config.toml", body: config}, {name: "keys/id", body: []byte("a")}, {name: "keys/./id", body: []byte("b")}},
		"dir twice":        {{name: "config.toml", body: config}, {name: "keys/", typeflag: tar.TypeDir}, {name: "keys", typeflag: tar.TypeDir}},
	} {
		t.Run(name, func(t *testing.T) {
			live := makeLiveConfig(t)
			err := RestoreBackup(writeTestArchive(t, members), live)
			if err == nil || !strings.Contains(err.Error(), "duplicate member") {
				t.Fatalf("RestoreBackup() = %v, want a duplicate member error", err)
			}
			assertLiveMarker(t, live)
		})
	}
}
