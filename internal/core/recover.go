// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/version"
)

// RecoverOptions controls the recover operation.
type RecoverOptions struct {
	// FromDir is the existing fleet config directory to recover from (required).
	FromDir string
	// TargetConfigDir is where fleet is currently configured to look (from --config-dir).
	// If empty, the default config dir is used.
	TargetConfigDir string
	// DBBackend overrides the database backend detected from the existing
	// config, for this check only: config.toml is not changed.
	DBBackend string
	// DBDSN overrides the DSN for postgres/mysql/mariadb, for this check only.
	DBDSN string
	// SkipVersionCheck bypasses the version compatibility guard.
	SkipVersionCheck bool
}

// Recover re-attaches fleet to an existing config directory.
// It verifies version compatibility and that the database is there (SQLite: its
// files exist; others: a connection works), then reports what it found. It does
// NOT move, copy or change any files — it simply validates that the existing
// config dir is usable and prints next steps.
func Recover(opts RecoverOptions, out io.Writer) error {
	fromDir := absConfigDirOrClean(opts.FromDir)

	// 1. Verify the source directory has a valid config.
	if !IsInitialized(fromDir) {
		return fmt.Errorf(
			"no fleet configuration found at %s; make sure --from-dir points to a directory previously set up with 'fleet init' containing fleet.toml or config.toml",
			fromDir,
		)
	}

	oldCfg, err := LoadConfig(ConfigPath(fromDir))
	if err != nil {
		return fmt.Errorf("read config from %s: %w", fromDir, err)
	}

	// 2. Version compatibility check.
	currentVer := version.Version
	lastVer := strings.TrimSpace(oldCfg.LastSeenVersion)
	if !opts.SkipVersionCheck {
		if oldCfg.SchemaVersion > 1 {
			return fmt.Errorf(
				"config at %s has schema version %d but this fleet binary only supports schema version 1\n\n"+
					"You need a newer fleet binary to open this config.\n"+
					"  fleet update check\n\n"+
					"or download from https://github.com/cenvero/cenvero-fleet/releases",
				fromDir, oldCfg.SchemaVersion,
			)
		}
		// If we know which binary version last used this config, warn on mismatch.
		if lastVer != "" && lastVer != currentVer && isNewerVersion(currentVer, lastVer) {
			fmt.Fprintf(out,
				"⚠  This config was last used with fleet %s; you are now running fleet %s.\n\n"+
					"It is safer to first restore the old binary version, verify everything works,\n"+
					"then upgrade to %s:\n\n"+
					"  1. Install fleet %s (download from releases or use 'fleet update rollback')\n"+
					"  2. Run 'fleet --config-dir %s status' to verify\n"+
					"  3. Then upgrade to the new version\n\n"+
					"To skip this check and proceed anyway: fleet recover --skip-version-check\n\n",
				lastVer, currentVer, currentVer, lastVer, fromDir,
			)
			return fmt.Errorf("version mismatch: config was last used with fleet %s, current binary is %s", lastVer, currentVer)
		}
	}

	// 3. Check database files for SQLite; connectivity for others.
	backend := store.Backend(strings.TrimSpace(strings.ToLower(opts.DBBackend)))
	if backend == "" {
		backend = oldCfg.Database.Backend
	}
	if backend == "" {
		backend = store.BackendSQLite
	}
	switch backend {
	case store.BackendSQLite, store.BackendPostgres, store.BackendMySQL, store.BackendMariaDB:
	default:
		return fmt.Errorf("unknown database backend %q (want sqlite, postgres, mysql or mariadb)", backend)
	}

	warnings := recoverMovedPaths(oldCfg, fromDir, out)
	switch backend {
	case store.BackendSQLite:
		// The controller opens the database paths config.toml names, which
		// need not be under fromDir (a moved directory keeps the old paths),
		// so those are the ones checked.
		sqlite := oldCfg.Database.SQLite
		missing := []string{}
		for _, p := range []string{sqlite.StatePath, sqlite.MetricsPath, sqlite.EventsPath} {
			if _, err := os.Stat(p); os.IsNotExist(err) {
				missing = append(missing, p)
			}
		}
		if len(missing) > 0 {
			warnings++
			fmt.Fprintln(out, "Warning: these SQLite database files, which config.toml names and fleet will open, do not exist:")
			for _, m := range missing {
				fmt.Fprintf(out, "  - %s\n", m)
			}
			fmt.Fprintln(out, "\nFleet will create them fresh on first start. Server records and keys")
			fmt.Fprintln(out, "are preserved (stored in the servers/ directory), but metrics/events")
			fmt.Fprintln(out, "history from those files will be lost.")
			fmt.Fprintln(out)
		}
	case store.BackendPostgres, store.BackendMySQL, store.BackendMariaDB:
		dsn := opts.DBDSN
		if dsn == "" {
			switch backend {
			case store.BackendPostgres:
				dsn = oldCfg.Database.Postgres.DSN
			case store.BackendMySQL:
				dsn = oldCfg.Database.MySQL.DSN
			case store.BackendMariaDB:
				dsn = oldCfg.Database.MariaDB.DSN
			}
		}
		if dsn == "" {
			return fmt.Errorf(
				"database backend is %s but no DSN was found in the config.\n\n"+
					"Pass the DSN explicitly:\n\n"+
					"  fleet recover --from-dir %s --db-backend %s --db-dsn \"<your DSN>\"",
				backend, fromDir, backend,
			)
		}
		fmt.Fprintf(out, "Database backend : %s\n", backend)
		fmt.Fprintf(out, "DSN              : %s\n", redactDSN(dsn))
		if err := pingDatabase(backend, dsn); err != nil {
			return fmt.Errorf("the %s database could not be reached: %s\n\nStart it or correct the DSN, then run 'fleet recover' again", backend, strings.ReplaceAll(err.Error(), dsn, redactDSN(dsn)))
		}
		fmt.Fprintln(out, "Connection       : ok")
	}
	if (opts.DBBackend != "" && backend != oldCfg.Database.Backend) || opts.DBDSN != "" {
		warnings++
		fmt.Fprintf(out, "Warning: --db-backend and --db-dsn were used for this check only. config.toml still names the %s database it was saved with, and fleet uses that one; change its [database] section with 'fleet --config-dir %s config edit'.\n", oldCfg.Database.Backend, fromDir)
	}

	// 4. Print results and next steps.
	if warnings > 0 {
		fmt.Fprintf(out, "\nRecovery check finished with warnings for: %s (see above)\n\n", fromDir)
	} else {
		fmt.Fprintf(out, "\nRecovery check passed for: %s\n\n", fromDir)
	}
	fmt.Fprintf(out, "  Running version   : %s\n", currentVer)
	if lastVer != "" {
		fmt.Fprintf(out, "  Last used version : %s\n", lastVer)
	}
	fmt.Fprintf(out, "  Schema version    : %d\n", oldCfg.SchemaVersion)
	fmt.Fprintf(out, "  Database backend  : %s\n", backend)
	fmt.Fprintf(out, "  Default mode      : %s\n", oldCfg.DefaultMode)
	fmt.Fprintln(out)

	targetDir := opts.TargetConfigDir
	if targetDir == "" {
		targetDir = DefaultConfigDir("")
	}

	if filepath.Clean(targetDir) == fromDir {
		fmt.Fprintln(out, "The config directory is already at the default location.")
		fmt.Fprintln(out, "Run 'fleet status' to verify everything is working.")
	} else {
		fmt.Fprintln(out, "To use this config directory, pass --config-dir on every command:")
		fmt.Fprintf(out, "\n  fleet --config-dir %s status\n\n", fromDir)
		fmt.Fprintln(out, "Or set the FLEET_CONFIG_DIR environment variable:")
		fmt.Fprintf(out, "\n  export FLEET_CONFIG_DIR=%s\n", fromDir)
	}
	return nil
}

// recoverPingTimeout bounds the connection check of a database server.
const recoverPingTimeout = 15 * time.Second

// pingDatabase connects to a database server and disconnects again. Unlike
// store.Open it creates no tables. The drivers are the ones the store package
// registers.
func pingDatabase(backend store.Backend, dsn string) error {
	driver := "mysql"
	if backend == store.BackendPostgres {
		driver = "pgx"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), recoverPingTimeout)
	defer cancel()
	return db.PingContext(ctx)
}

// recoverMovedPaths warns about the paths config.toml stores when the config
// directory was moved (or copied) from where it was initialized: fleet uses
// those paths as stored, so they still point at the old location. It
// returns how many warnings it printed.
func recoverMovedPaths(cfg Config, fromDir string, out io.Writer) int {
	stored := absConfigDirOrClean(cfg.ConfigDir)
	if stored == fromDir {
		return 0
	}
	type storedPath struct{ setting, path string }
	paths := []storedPath{
		{"crypto.known_hosts_path", cfg.Crypto.KnownHostsPath},
		{"crypto.rotation_directory", cfg.Crypto.RotationDirectory},
		{"runtime.data_dir", cfg.Runtime.DataDir},
		{"runtime.log_dir", cfg.Runtime.LogDir},
		{"runtime.aggregated_log_dir", cfg.Runtime.AggregatedLogDir},
	}
	if cfg.Database.Backend == "" || cfg.Database.Backend == store.BackendSQLite {
		paths = append(paths,
			storedPath{"database.sqlite.state_path", cfg.Database.SQLite.StatePath},
			storedPath{"database.sqlite.metrics_path", cfg.Database.SQLite.MetricsPath},
			storedPath{"database.sqlite.events_path", cfg.Database.SQLite.EventsPath},
		)
	}
	var outside []storedPath
	for _, p := range paths {
		if p.path != "" && !pathWithinBase(fromDir, absConfigDirOrClean(p.path)) {
			outside = append(outside, p)
		}
	}
	fmt.Fprintf(out, "Warning: config.toml was written for %s (config_dir), not %s.\n", stored, fromDir)
	if len(outside) > 0 {
		fmt.Fprintln(out, "Fleet uses the paths config.toml stores, and these point outside the directory being recovered:")
		for _, p := range outside {
			fmt.Fprintf(out, "  - %s = %s\n", p.setting, p.path)
		}
		fmt.Fprintf(out, "Edit them (and config_dir) to point into %s before using it, or fleet will use the files at the old location.\n", fromDir)
	}
	fmt.Fprintln(out)
	return 1
}
