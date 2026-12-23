// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/store"
)

type DatabaseShiftResult struct {
	FromBackend    store.Backend `json:"from_backend"`
	ToBackend      store.Backend `json:"to_backend"`
	StateEntries   int           `json:"state_entries"`
	MetricsEntries int           `json:"metrics_entries"`
	// MetricSnapshots is how many history samples (the dashboard sparklines)
	// were copied.
	MetricSnapshots int `json:"metric_snapshots"`
	EventEntries    int `json:"event_entries"`
}

// ShiftDatabase copies the controller's databases to another backend and
// switches config.toml to it. It refuses while a daemon or background console
// runs, and keeps both from starting until it is done: they opened the current
// database when they started, and what they went on writing there would be
// left behind.
func ShiftDatabase(configDir string, backend store.Backend, dsn string) (DatabaseShiftResult, error) {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DatabaseShiftResult{}, ErrNotInitialized
		}
		return DatabaseShiftResult{}, err
	}

	target, err := ResolveTargetDatabaseConfig(configDir, cfg.Database, backend, dsn)
	if err != nil {
		return DatabaseShiftResult{}, err
	}
	locks, err := claimShiftLocks(configDir)
	if err != nil {
		return DatabaseShiftResult{}, err
	}
	defer locks.release()
	return shiftDatabaseToTarget(configDir, cfg, target)
}

// claimShiftLocks takes the daemon and console locks, or says which of the two
// is running.
func claimShiftLocks(configDir string) (*restoreLocks, error) {
	if err := os.MkdirAll(filepath.Join(configDir, "data"), 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	locks := &restoreLocks{}
	for _, lock := range []struct {
		path    string
		running error
		stop    string
	}{
		{daemonLockPath(configDir), ErrDaemonRunning, "fleet stop"},
		{consolePath(configDir, consoleLockFile), ErrConsoleRunning, "fleet console stop"},
	} {
		file, acquired, err := tryRestoreLock(lock.path)
		if err != nil {
			locks.release()
			return nil, err
		}
		if !acquired {
			locks.release()
			return nil, fmt.Errorf("%w for %s, and it would go on writing to the database in use now; stop it first (`%s`), shift the database, then start it again", lock.running, configDir, lock.stop)
		}
		locks.files = append(locks.files, file)
	}
	return locks, nil
}

func ResolveTargetDatabaseConfig(configDir string, current store.DatabaseConfig, backend store.Backend, dsn string) (store.DatabaseConfig, error) {
	current = store.WithDefaults(current, configDir)
	target := current
	target.Backend = backend

	switch backend {
	case store.BackendSQLite:
		target.SQLite = store.DefaultDatabaseConfig(configDir).SQLite
	case store.BackendPostgres:
		if dsn == "" {
			dsn = current.Postgres.DSN
		}
		target.Postgres.DSN = dsn
	case store.BackendMySQL:
		if dsn == "" {
			dsn = current.MySQL.DSN
		}
		target.MySQL.DSN = dsn
	case store.BackendMariaDB:
		if dsn == "" {
			dsn = current.MariaDB.DSN
		}
		target.MariaDB.DSN = dsn
	default:
		return store.DatabaseConfig{}, fmt.Errorf("unsupported database backend %q", backend)
	}

	target = store.WithDefaults(target, configDir)
	if err := target.Validate(); err != nil {
		return store.DatabaseConfig{}, fmt.Errorf("target database config: %w", err)
	}
	if equivalentDatabaseConfig(current, target) {
		return store.DatabaseConfig{}, fmt.Errorf("database is already using backend %q with the same target settings", backend)
	}
	return target, nil
}

func shiftDatabaseToTarget(configDir string, cfg Config, target store.DatabaseConfig) (DatabaseShiftResult, error) {
	cfg.Database = store.WithDefaults(cfg.Database, configDir)
	target = store.WithDefaults(target, configDir)

	// The shift replaces the target's contents. Settings that differ as text
	// can still name the database in use (the same Postgres database with
	// another password or sslmode, a DSN in another form, an SQLite path
	// through a symlink), and replacing it would first delete what is to be
	// copied. So the two are compared by what they hold, before anything is
	// written to the target.
	if err := refuseSameDatabase(cfg.Database, target); err != nil {
		return DatabaseShiftResult{}, err
	}

	stateEntries, err := migrateStateWorkload(cfg.Database, target, store.WorkloadState)
	if err != nil {
		return DatabaseShiftResult{}, fmt.Errorf("migrate state workload: %w", err)
	}
	metricsEntries, err := migrateStateWorkload(cfg.Database, target, store.WorkloadMetrics)
	if err != nil {
		return DatabaseShiftResult{}, fmt.Errorf("migrate metrics workload: %w", err)
	}
	snapshots, err := migrateMetricSnapshots(cfg.Database, target)
	if err != nil {
		return DatabaseShiftResult{}, fmt.Errorf("migrate metric history: %w", err)
	}
	eventEntries, err := migrateEventWorkload(cfg.Database, target)
	if err != nil {
		return DatabaseShiftResult{}, fmt.Errorf("migrate events workload: %w", err)
	}

	previous := cfg.Database.Backend
	// Only the database section is written, into config.toml as it is now
	// (see ModifyConfig): the copy loaded before the migration may be stale.
	if _, err := ModifyConfig(configDir, func(disk *Config) error {
		disk.Database = target
		return nil
	}); err != nil {
		return DatabaseShiftResult{}, fmt.Errorf("save shifted database config: %w", err)
	}

	// Best-effort: migration is done; don't fail on audit log error.
	audit := logs.NewAuditLog(filepath.Join(configDir, "logs", "_audit.log"))
	_ = audit.Append(logs.AuditEntry{
		Action:   "database.shift",
		Target:   string(target.Backend),
		Operator: cfg.Operator,
		Details:  fmt.Sprintf("from=%s state=%d metrics=%d metric_snapshots=%d events=%d", previous, stateEntries, metricsEntries, snapshots, eventEntries),
	})

	return DatabaseShiftResult{
		FromBackend:     previous,
		ToBackend:       target.Backend,
		StateEntries:    stateEntries,
		MetricsEntries:  metricsEntries,
		MetricSnapshots: snapshots,
		EventEntries:    eventEntries,
	}, nil
}

// migrateMetricSnapshots copies the metric history (metric_snapshots, which
// backs the dashboard sparklines) page by page. The target's history is
// replaced, like the other workloads. The config only switches after every
// workload has copied, so a failure here leaves the source in charge.
func migrateMetricSnapshots(sourceCfg, targetCfg store.DatabaseConfig) (int, error) {
	source, err := store.Open(sourceCfg, store.WorkloadMetrics)
	if err != nil {
		return 0, err
	}
	defer source.Close()

	target, err := store.Open(targetCfg, store.WorkloadMetrics)
	if err != nil {
		return 0, err
	}
	defer target.Close()

	if err := target.ClearMetricSnapshots(); err != nil {
		return 0, err
	}
	copied := 0
	err = source.ForEachMetricSnapshot(1000, func(page []store.MetricSnapshotEntry) error {
		if err := target.InsertMetricSnapshots(page); err != nil {
			return err
		}
		copied += len(page)
		return nil
	})
	return copied, err
}

func migrateStateWorkload(sourceCfg, targetCfg store.DatabaseConfig, workload store.Workload) (int, error) {
	source, err := store.Open(sourceCfg, workload)
	if err != nil {
		return 0, err
	}
	defer source.Close()

	target, err := store.Open(targetCfg, workload)
	if err != nil {
		return 0, err
	}
	defer target.Close()

	all, err := source.ListStateEntries()
	if err != nil {
		return 0, err
	}
	entries := all[:0:0]
	for _, entry := range all {
		if !strings.HasPrefix(entry.Key, shiftProbePrefix) {
			entries = append(entries, entry)
		}
	}
	if err := target.ReplaceStateEntries(entries); err != nil {
		return 0, err
	}
	return len(entries), nil
}

func migrateEventWorkload(sourceCfg, targetCfg store.DatabaseConfig) (int, error) {
	source, err := store.Open(sourceCfg, store.WorkloadEvents)
	if err != nil {
		return 0, err
	}
	defer source.Close()

	target, err := store.Open(targetCfg, store.WorkloadEvents)
	if err != nil {
		return 0, err
	}
	defer target.Close()

	entries, err := source.ListEvents()
	if err != nil {
		return 0, err
	}
	if err := target.ReplaceEvents(entries); err != nil {
		return 0, err
	}
	return len(entries), nil
}

// shiftProbePrefix names the state keys refuseSameDatabase writes. They are
// never copied by a shift.
const shiftProbePrefix = "fleet.shift-probe."

// errSameDatabase refuses a shift whose target is the database in use.
var errSameDatabase = errors.New("the target database is the one fleet uses now (the settings differ only in how they name it); nothing was changed")

// refuseSameDatabase fails with errSameDatabase when target names a database
// source already uses. For each state-like workload it writes a random value
// under a probe key through the source and looks for it through the target;
// SQLite files are also compared as files, which covers the events database.
func refuseSameDatabase(source, target store.DatabaseConfig) error {
	if source.Backend == store.BackendSQLite && target.Backend == store.BackendSQLite {
		for _, pair := range [][2]string{
			{source.SQLite.StatePath, target.SQLite.StatePath},
			{source.SQLite.MetricsPath, target.SQLite.MetricsPath},
			{source.SQLite.EventsPath, target.SQLite.EventsPath},
		} {
			if sameExistingFile(pair[0], pair[1]) {
				return errSameDatabase
			}
		}
	}
	for _, workload := range []store.Workload{store.WorkloadState, store.WorkloadMetrics} {
		same, err := sameStateDatabase(source, target, workload)
		if err != nil {
			return fmt.Errorf("compare the source and target databases: %w", err)
		}
		if same {
			return errSameDatabase
		}
	}
	return nil
}

func sameExistingFile(a, b string) bool {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

// sameStateDatabase reports whether the source's and target's stores for a
// state-like workload are one database.
func sameStateDatabase(sourceCfg, targetCfg store.DatabaseConfig, workload store.Workload) (bool, error) {
	source, err := store.Open(sourceCfg, workload)
	if err != nil {
		return false, err
	}
	defer source.Close()
	target, err := store.Open(targetCfg, workload)
	if err != nil {
		return false, err
	}
	defer target.Close()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return false, err
	}
	token := hex.EncodeToString(raw)
	key := shiftProbePrefix + token
	if err := source.PutState(key, token); err != nil {
		return false, err
	}
	// The store has no delete; an emptied probe is skipped by every shift.
	defer func() { _ = source.PutState(key, "") }()
	value, err := target.GetState(key)
	return err == nil && value == token, nil
}

func equivalentDatabaseConfig(a, b store.DatabaseConfig) bool {
	a = store.WithDefaults(a, "")
	b = store.WithDefaults(b, "")
	if a.Backend != b.Backend {
		return false
	}
	switch a.Backend {
	case store.BackendSQLite:
		return a.SQLite.StatePath == b.SQLite.StatePath &&
			a.SQLite.MetricsPath == b.SQLite.MetricsPath &&
			a.SQLite.EventsPath == b.SQLite.EventsPath
	case store.BackendPostgres:
		return a.Postgres.DSN == b.Postgres.DSN
	case store.BackendMySQL:
		return a.MySQL.DSN == b.MySQL.DSN
	case store.BackendMariaDB:
		return a.MariaDB.DSN == b.MariaDB.DSN
	default:
		return false
	}
}
