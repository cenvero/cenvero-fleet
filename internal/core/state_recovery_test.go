// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/store"
)

// FND-0299: a config dir moved from where it was initialized keeps the old
// absolute paths in config.toml, and those are what fleet opens; recover must
// check (and name) them, not fromDir/data/*.db.
func TestRecoverChecksTheDatabasePathsTheConfigNames(t *testing.T) {
	original := filepath.Join(t.TempDir(), "old-place")
	moved := filepath.Join(t.TempDir(), "new-place")
	if err := os.MkdirAll(filepath.Join(moved, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The databases were moved along with the directory.
	for _, name := range []string{"state.db", "metrics.db", "events.db"} {
		if err := os.WriteFile(filepath.Join(moved, "data", name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveConfig(ConfigPath(moved), DefaultConfig(original)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Recover(RecoverOptions{FromDir: moved, TargetConfigDir: moved, SkipVersionCheck: true}, &out); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	report := out.String()
	if !strings.Contains(report, filepath.Join(original, "data", "state.db")) {
		t.Fatalf("recover did not name the database path fleet will open:\n%s", report)
	}
	if strings.Contains(report, "Recovery check passed") {
		t.Fatalf("recover reported a clean pass for a moved directory:\n%s", report)
	}
}

// FND-0461: a shift onto the database in use, named another way, must be
// refused before the target's metric history is cleared.
func TestShiftDatabaseRefusesTheSameDatabaseUnderAnotherName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a directory symlink")
	}
	configDir := initConfigDir(t)
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(configDir, "data-link")
	if err := os.Symlink(filepath.Join(configDir, "data"), link); err != nil {
		t.Fatal(err)
	}
	metrics, err := store.Open(cfg.Database, store.WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	if err := metrics.AppendMetricSnapshot("web-01", time.Now().UTC(), `{"cpu":1}`); err != nil {
		t.Fatal(err)
	}
	_ = metrics.Close()

	// The same three files, reached through the symlink.
	target := cfg.Database
	target.SQLite.StatePath = filepath.Join(link, "state.db")
	target.SQLite.MetricsPath = filepath.Join(link, "metrics.db")
	target.SQLite.EventsPath = filepath.Join(link, "events.db")
	_, err = shiftDatabaseToTarget(configDir, cfg, target)
	if !errors.Is(err, errSameDatabase) {
		t.Fatalf("shift onto the same database = %v, want errSameDatabase", err)
	}
	state, err := store.Open(cfg.Database, store.WorkloadState)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	entries, err := state.ListStateEntries()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Key, shiftProbePrefix) {
			t.Fatalf("the check left %q behind", entry.Key)
		}
	}
	metrics, err = store.Open(cfg.Database, store.WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer metrics.Close()
	if left, err := metrics.ListMetricSnapshots("web-01", 10); err != nil || len(left) != 1 {
		t.Fatalf("metric history after the refused shift = %d entries, %v; want it intact", len(left), err)
	}
}
