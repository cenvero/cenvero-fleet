// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// configIn returns an SQLite configuration below dir, a directory name that
// may contain '?'.
func configIn(t *testing.T, dir string) DatabaseConfig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("'?' is not allowed in Windows file names")
	}
	return DefaultDatabaseConfig(filepath.Join(t.TempDir(), dir))
}

// The driver cuts a plain path at '?', so the three databases of a directory
// with one in its name were a single file with default permissions, outside it.
func TestSQLitePathWithQuestionMark(t *testing.T) {
	cfg := configIn(t, "fleet?a%3f#b")
	for _, workload := range []Workload{WorkloadState, WorkloadMetrics} {
		st, err := Open(cfg, workload)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutState("who", string(workload)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(cfg.PathFor(workload))
		if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s database at the configured path: %v, %v", workload, info, err)
		}
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(cfg.SQLite.StatePath)))
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("files outside the directory: %v, %v", entries, err)
	}
	st, err := Open(cfg, WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, err := st.GetState("who"); err != nil || v != "state" {
		t.Fatalf("after reopening: %q, %v", v, err)
	}
}

// What an older release wrote to the cut-off path must not be lost.
func TestSQLitePathWithQuestionMarkKeepsTheOldDatabase(t *testing.T) {
	cfg := configIn(t, "fleet?a")
	cut := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(cfg.SQLite.StatePath))), "fleet")
	oldCfg := cfg
	oldCfg.SQLite.StatePath = cut
	old, err := Open(oldCfg, WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.PutState("k", "kept"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cut, 0o644); err != nil {
		t.Fatal(err)
	}
	// The older release also left an empty file at the configured path.
	if err := os.MkdirAll(filepath.Dir(cfg.SQLite.StatePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := precreateSQLiteFiles(cfg.SQLite.StatePath); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		st, err := Open(cfg, WorkloadState)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := st.GetState("k"); err != nil || v != "kept" {
			t.Fatalf("GetState = %q, %v", v, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(cut); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("old database: %v, %v", info, err)
	}
	// It holds no events, so those start at the configured path.
	st, err := Open(cfg, WorkloadEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if info, err := os.Stat(cfg.SQLite.EventsPath); err != nil || info.Size() == 0 {
		t.Fatalf("events database: %v, %v", info, err)
	}
}

// Another program's file at the cut-off path is left alone.
func TestSQLitePathWithQuestionMarkIgnoresForeignFiles(t *testing.T) {
	cfg := configIn(t, "notes?a")
	foreign := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(cfg.SQLite.StatePath))), "notes")
	db, err := sql.Open("sqlite", foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE notes (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := sqliteFile(cfg.SQLite.StatePath, WorkloadState); got != cfg.SQLite.StatePath {
		t.Fatalf("sqliteFile = %s", got)
	}
	if err := os.WriteFile(foreign, []byte("plain text, no database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sqliteFile(cfg.SQLite.StatePath, WorkloadState); got != cfg.SQLite.StatePath {
		t.Fatalf("sqliteFile = %s", got)
	}
}

// A store retries on every use, so an open that fails half way must not leave
// its connection pool behind.
func TestFailedSQLiteSetupClosesThePool(t *testing.T) {
	failure := errors.New("the disk is full")
	var pool *sql.DB
	prepareSQLite = func(db *gorm.DB, _ string) error {
		var err error
		if pool, err = db.DB(); err != nil {
			t.Fatal(err)
		}
		return failure
	}
	t.Cleanup(func() { prepareSQLite = setUpSQLite })
	if _, err := Open(DefaultDatabaseConfig(t.TempDir()), WorkloadState); !errors.Is(err, failure) {
		t.Fatalf("Open = %v", err)
	}
	if err := pool.Ping(); err == nil {
		t.Fatal("the connection pool is still open")
	}
}

// A replay reads before it writes. With another connection writing again and
// again it used to fail at once with SQLITE_BUSY.
func TestAppendMetricSnapshotsWhileOthersWrite(t *testing.T) {
	cfg := DefaultDatabaseConfig(t.TempDir())
	poller, err := Open(cfg, WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer poller.Close()
	replay, err := Open(cfg, WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := poller.RecordMetricSnapshot("latest.web", "web", time.Now(), fmt.Sprint(i)); err != nil {
				t.Errorf("poller: %v", err)
				return
			}
			// SQLite does not queue its writers: without a pause this one can
			// keep the lock from the other for longer than the busy timeout.
			time.Sleep(time.Millisecond)
		}
	})
	start := time.Now().Add(-time.Hour)
	for batch := range 60 {
		entries := make([]MetricSnapshotEntry, 50)
		for i := range entries {
			entries[i] = MetricSnapshotEntry{Timestamp: start.Add(time.Duration(batch*50+i) * time.Second), Payload: fmt.Sprintf("replay-%d-%d", batch, i)}
		}
		if n, err := replay.AppendMetricSnapshots("web", entries, ""); err != nil || n != len(entries) {
			t.Errorf("batch %d: %d, %v", batch, n, err)
			break
		}
	}
	close(stop)
	wg.Wait()
}
