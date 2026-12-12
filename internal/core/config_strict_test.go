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

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// initConfigDir initialises a classical-key controller in a fresh directory.
func initConfigDir(t *testing.T) string {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	return configDir
}

// captureConfigWarnings collects the unknown-key warnings for the test.
func captureConfigWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	configWarnedMu.Lock()
	orig := configWarnings
	configWarnings = &buf
	configWarnedUnknown = map[string]bool{}
	configWarnedMu.Unlock()
	t.Cleanup(func() {
		configWarnedMu.Lock()
		configWarnings = orig
		configWarnedMu.Unlock()
	})
	return &buf
}

// FND-0322: a misspelled key must not be silently ignored. Loading warns (and
// keeps working); the strict load used to check an edited config refuses it.
func TestLoadConfigReportsUnknownKeys(t *testing.T) {
	warnings := captureConfigWarnings(t)
	configDir := initConfigDir(t)
	path := ConfigPath(configDir)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// require_hash misspelled: the protective setting would silently stay off.
	data = append(data, []byte("\n[runtime.file_edit_typo]\nrequire_hsah = true\n")...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig() must keep working with an unknown key: %v", err)
	}
	if !strings.Contains(warnings.String(), "require_hsah") {
		t.Fatalf("LoadConfig() did not report the unknown key; warnings: %q", warnings.String())
	}
	_, err = LoadConfigStrict(path)
	if err == nil || !strings.Contains(err.Error(), "require_hsah") {
		t.Fatalf("LoadConfigStrict() = %v; want an error naming the unknown key", err)
	}
}

// FND-0457, FND-0467: a relative or "~/..." config dir is made absolute, so the
// helper started inside it and commands run elsewhere find the same directory.
func TestResolveConfigDirIsAbsolute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("FLEET_CONFIG_DIR", "")
	work := t.TempDir()
	t.Chdir(work)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if got, want := ResolveConfigDir("rel/fleet"), filepath.Join(wd, "rel", "fleet"); got != want {
		t.Fatalf("ResolveConfigDir(relative) = %q, want %q", got, want)
	}
	if got := ResolveConfigDir("~/fleet-dir"); got != filepath.Join(home, "fleet-dir") {
		t.Fatalf("ResolveConfigDir(~/...) = %q, want %q", got, filepath.Join(home, "fleet-dir"))
	}
	t.Setenv("FLEET_CONFIG_DIR", "env-rel")
	if got := ResolveConfigDir(""); !filepath.IsAbs(got) {
		t.Fatalf("ResolveConfigDir(FLEET_CONFIG_DIR relative) = %q, want an absolute path", got)
	}
}

// FND-0457: Initialize with a relative dir stores absolute paths in config.toml.
func TestInitializeStoresAbsolutePaths(t *testing.T) {
	t.Chdir(t.TempDir())
	result, err := Initialize(InitOptions{
		ConfigDir: "relative-fleet", Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	})
	if err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	cfg := result.Config
	for label, p := range map[string]string{
		"config_dir":       cfg.ConfigDir,
		"known_hosts_path": cfg.Crypto.KnownHostsPath,
		"state_path":       cfg.Database.SQLite.StatePath,
		"data_dir":         cfg.Runtime.DataDir,
	} {
		if !filepath.IsAbs(p) {
			t.Errorf("%s = %q, want an absolute path", label, p)
		}
	}
}

// writeDiskCrypto replaces config.toml's crypto section on disk, as a key
// migration in another process would.
func writeDiskCrypto(t *testing.T, configDir string, mutate func(*CryptoConfig)) {
	t.Helper()
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	mutate(&cfg.Crypto)
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
}

// FND-0324 class: a writer holding an older copy of the config must not write
// its crypto section back over a key migration done since.
func TestWholeConfigWritersKeepTheDiskCryptoSection(t *testing.T) {
	configDir := initConfigDir(t)
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	stale := app.Config // loaded before the "migration"
	writeDiskCrypto(t, configDir, func(c *CryptoConfig) { c.PrimaryKey = "id_migrated"; c.PreviousPrimaryKey = "" })

	stale.LastSeenVersion = "v0.0.1"
	orig := version.Version
	version.Version = "v9.9.9"
	t.Cleanup(func() { version.Version = orig })
	StampLastSeenVersion(ConfigPath(configDir), stale)
	disk, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if disk.Crypto.PrimaryKey != "id_migrated" {
		t.Fatalf("StampLastSeenVersion wrote back the stale crypto section: primary key %q", disk.Crypto.PrimaryKey)
	}
	if disk.LastSeenVersion != "v9.9.9" {
		t.Fatalf("LastSeenVersion = %q, want v9.9.9", disk.LastSeenVersion)
	}

	if err := app.UpdateChannel("beta"); err != nil {
		t.Fatal(err)
	}
	disk, err = LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if disk.Crypto.PrimaryKey != "id_migrated" || disk.Updates.Channel != "beta" {
		t.Fatalf("UpdateChannel: primary key %q channel %q; want id_migrated, beta", disk.Crypto.PrimaryKey, disk.Updates.Channel)
	}
}

// A restore must not replace the config dir while a key migration (or another
// holder of data/key-migration.lock) is changing which keys are in use.
func TestRestoreRefusesWhileKeyMigrationLockIsHeld(t *testing.T) {
	configDir := initConfigDir(t)
	orig := restoreLockWait
	restoreLockWait = 50 * time.Millisecond
	t.Cleanup(func() { restoreLockWait = orig })
	release, err := acquireKeyMigrationLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = RestoreBackupKeepingPrevious(filepath.Join(t.TempDir(), "missing.tar.gz"), configDir)
	if !errors.Is(err, ErrKeyMigrationBusy) {
		t.Fatalf("restore while the key-migration lock is held = %v, want ErrKeyMigrationBusy", err)
	}
}

func TestRedactDSN(t *testing.T) {
	for dsn, secret := range map[string]string{
		"postgres://fleet:s3cret@db.example:5432/fleet?sslmode=require": "s3cret",
		"host=db port=5432 user=fleet password=s3cret dbname=fleet":     "s3cret",
		"host=db password='s3 cret' dbname=fleet":                       "s3 cret",
		"fleet:s3cret@tcp(db.example:3306)/fleet?parseTime=true":        "s3cret",
		"mysql://fleet:s3cret@db/fleet":                                 "s3cret",
	} {
		got := redactDSN(dsn)
		if strings.Contains(got, secret) || !strings.Contains(got, redactedSecret) {
			t.Errorf("redactDSN(%q) = %q; the password must be replaced", dsn, got)
		}
		if redactDSN(got) != got {
			t.Errorf("redactDSN is not stable on %q", got)
		}
	}
	if got := redactDSN("host=db dbname=fleet"); got != "host=db dbname=fleet" {
		t.Errorf("redactDSN without a password = %q", got)
	}
}

// `config export` must not print DSN passwords or enrollment tokens, and
// importing that export must keep the controller's own ones (and its crypto
// section), not break them.
func TestExportRedactsSecretsAndImportKeepsThem(t *testing.T) {
	configDir := initConfigDir(t)
	const dsn = "postgres://fleet:s3cret@db.example:5432/fleet"
	if _, err := ModifyConfig(configDir, func(cfg *Config) error {
		cfg.Database.Postgres.DSN = dsn
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef.4102444800"
	if err := app.AddServer(ServerRecord{Name: "edge", Address: "192.0.2.10", Mode: transport.ModeReverse, EnrollSecret: token}); err != nil {
		t.Fatal(err)
	}
	export, err := app.Export()
	if err != nil {
		t.Fatal(err)
	}
	exportPath := filepath.Join(t.TempDir(), "export.json")
	if err := WriteExport(exportPath, export); err != nil {
		t.Fatal(err)
	}
	printed, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(printed), "s3cret") || strings.Contains(string(printed), token[:48]) {
		t.Fatalf("export holds a secret:\n%s", printed)
	}

	// A key migration since the export: the import must not undo it.
	writeDiskCrypto(t, configDir, func(c *CryptoConfig) { c.PrimaryKey = "id_migrated" })
	if err := app.Import(export); err != nil {
		t.Fatalf("Import(own export) error = %v", err)
	}
	disk, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if disk.Database.Postgres.DSN != dsn {
		t.Fatalf("after import the DSN is %q, want the controller's own %q", disk.Database.Postgres.DSN, dsn)
	}
	if disk.Crypto.PrimaryKey != "id_migrated" {
		t.Fatalf("import replaced the crypto section: primary key %q", disk.Crypto.PrimaryKey)
	}
	server, err := app.GetServer("edge")
	if err != nil {
		t.Fatal(err)
	}
	if server.EnrollSecret != token {
		t.Fatalf("import dropped the pending enrollment token: %q", server.EnrollSecret)
	}
}

// Import applies AddServer's address and user checks.
func TestImportValidatesServerTargets(t *testing.T) {
	configDir := initConfigDir(t)
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	export := ConfigExport{Config: app.Config, Servers: []ServerRecord{{Name: "bad", Address: "host name\x1b[2J", Mode: transport.ModeDirect, Port: 2222}}}
	if err := app.Import(export); err == nil || !strings.Contains(err.Error(), "invalid server address") {
		t.Fatalf("Import(bad address) = %v, want an invalid address refusal", err)
	}
	export.Servers[0] = ServerRecord{Name: "bad", Address: "192.0.2.1", User: "-oProxyCommand=x", Mode: transport.ModeDirect, Port: 2222}
	if err := app.Import(export); err == nil || !strings.Contains(err.Error(), "invalid server user") {
		t.Fatalf("Import(bad user) = %v, want an invalid user refusal", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "servers", "bad.toml")); !os.IsNotExist(err) {
		t.Fatal("a refused import wrote a server record")
	}
}
