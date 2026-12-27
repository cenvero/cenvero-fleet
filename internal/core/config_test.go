// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

func TestInitializeCreatesLayoutAndConfig(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	result, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	})
	if err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	if result.Config.ConfigDir != configDir {
		t.Fatalf("unexpected config dir: %s", result.Config.ConfigDir)
	}

	for _, path := range []string{
		filepath.Join(configDir, "config.toml"),
		filepath.Join(configDir, "instance.id"),
		filepath.Join(configDir, "keys", "id_ed25519"),
		filepath.Join(configDir, "keys", "id_ed25519.pub"),
		filepath.Join(configDir, "data", "state.db"),
		filepath.Join(configDir, "data", "metrics.db"),
		filepath.Join(configDir, "data", "events.db"),
		filepath.Join(configDir, "logs", "_audit.log"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected %s to exist: %v", path, err)
		}
	}

	if result.Config.Database.Backend != "sqlite" {
		t.Fatalf("expected sqlite backend, got %q", result.Config.Database.Backend)
	}
}

func TestAddServerIsCreateOnly(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer app.Close()

	original := ServerRecord{Name: "web-01", Address: "192.0.2.10", Port: 2222, Mode: transport.ModeDirect, EnrollSecret: "original-secret"}
	if err := app.AddServer(original); err != nil {
		t.Fatalf("first AddServer: %v", err)
	}
	if err := app.AddServer(ServerRecord{Name: "web-01", Address: "203.0.113.99", Port: 22, Mode: transport.ModeDirect}); err == nil {
		t.Fatal("duplicate AddServer unexpectedly retargeted an existing name")
	} else if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate AddServer error = %q, want clear already-exists error", err)
	}
	got, err := app.GetServer("web-01")
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.Address != original.Address || got.Port != original.Port || got.EnrollSecret != original.EnrollSecret {
		t.Fatalf("duplicate add changed existing record: %+v", got)
	}

	got.Address = "198.51.100.7"
	if err := app.SaveServer(got); err != nil {
		t.Fatalf("explicit SaveServer: %v", err)
	}
	updated, err := app.GetServer("web-01")
	if err != nil {
		t.Fatalf("GetServer after SaveServer: %v", err)
	}
	if updated.Address != got.Address {
		t.Fatalf("SaveServer did not preserve intended update behavior: address=%q", updated.Address)
	}
}

func TestValidateAlias(t *testing.T) {
	t.Parallel()

	if err := ValidateAlias("fleet01"); err != nil {
		t.Fatalf("ValidateAlias(valid) error = %v", err)
	}
	if err := ValidateAlias("!"); err == nil {
		t.Fatalf("ValidateAlias(invalid) expected error")
	}
}

func TestDefaultConfigSetsRuntimePollingAndNotifications(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig("/tmp/fleet")
	if cfg.Runtime.MetricsPollInterval == "" {
		t.Fatalf("expected metrics poll interval to be set by default")
	}
	if cfg.Runtime.AggregatedLogDir == "" {
		t.Fatalf("expected aggregated log dir to be set by default")
	}
	if cfg.Runtime.AggregatedLogMaxSize <= 0 {
		t.Fatalf("expected aggregated log max size to be positive by default")
	}
	if cfg.Runtime.AggregatedLogMaxFiles <= 0 {
		t.Fatalf("expected aggregated log max files to be positive by default")
	}
	if cfg.Runtime.AggregatedLogMaxAge == "" {
		t.Fatalf("expected aggregated log max age to be set by default")
	}
	if cfg.Runtime.AlertNotifyCooldown == "" {
		t.Fatalf("expected alert notify cooldown to be set by default")
	}
}

func TestLoadConfigBackfillsAggregatedLogDefaults(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	cfg := DefaultConfig(configDir)
	cfg.Runtime.AggregatedLogDir = ""
	cfg.Runtime.AggregatedLogMaxSize = 0
	cfg.Runtime.AggregatedLogMaxFiles = 0
	cfg.Runtime.AggregatedLogMaxAge = ""
	cfg.Runtime.AlertNotifyCooldown = ""

	path := ConfigPath(configDir)
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := toml.NewEncoder(file).Encode(cfg); err != nil {
		file.Close()
		t.Fatalf("Encode() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if loaded.Runtime.AggregatedLogDir == "" {
		t.Fatalf("expected aggregated log dir to be backfilled")
	}
	if loaded.Runtime.AggregatedLogMaxSize <= 0 {
		t.Fatalf("expected aggregated log max size to be backfilled")
	}
	if loaded.Runtime.AggregatedLogMaxFiles <= 0 {
		t.Fatalf("expected aggregated log max files to be backfilled")
	}
	if loaded.Runtime.AggregatedLogMaxAge == "" {
		t.Fatalf("expected aggregated log max age to be backfilled")
	}
	if loaded.Runtime.AlertNotifyCooldown == "" {
		t.Fatalf("expected alert notify cooldown to be backfilled")
	}
}

func TestConfigValidateRejectsInvalidAggregatedLogMaxAge(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig("/tmp/fleet")
	cfg.Runtime.AggregatedLogMaxAge = "not-a-duration"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected invalid aggregated log max age to fail validation")
	}

	cfg = DefaultConfig("/tmp/fleet")
	cfg.Runtime.AggregatedLogMaxAge = "0s"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected non-positive aggregated log max age to fail validation")
	}
}

func TestReconnectServerUpdatesObservedState(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
	}
	clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
	defer clientConn.Close()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ServeConn(serverConn)
	}()
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		return clientConn, nil
	}

	if err := app.AddServer(ServerRecord{
		Name:    "loopback",
		Address: "127.0.0.1",
		Port:    2222,
		Mode:    transport.ModeDirect,
		User:    "cenvero-agent",
	}); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}

	if err := app.ReconnectServer("loopback", false); err != nil {
		t.Fatalf("ReconnectServer() error = %v", err)
	}

	record, err := app.GetServer("loopback")
	if err != nil {
		t.Fatalf("GetServer() error = %v", err)
	}
	if !record.Observed.Reachable {
		t.Fatalf("expected server to be reachable after reconnect")
	}
	if record.Observed.AgentVersion == "" {
		t.Fatalf("expected observed agent version to be populated")
	}
	if len(record.Capabilities) == 0 {
		t.Fatalf("expected capabilities to be populated")
	}

	// Connections are pooled and reused, so the agent's ServeConn loop only
	// returns once the controller lets go of them.
	app.DisconnectPooledSessions()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("agent server exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("agent server did not exit")
	}
}

// TestEnsureLayoutKeysDirPerms asserts the keys/ directory (which holds the
// controller private key AND the secret-encryption key) and its rotations/ subdir
// are created 0700 — owner-only — not 0750. Other layout dirs remain 0750.
func TestEnsureLayoutKeysDirPerms(t *testing.T) {
	dir := t.TempDir()
	if err := EnsureLayout(dir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	for _, rel := range []string{"keys", filepath.Join("keys", "rotations")} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if !testutil.PermIs(info, 0o700) {
			t.Errorf("%s perm = %o, want 0700", rel, info.Mode().Perm())
		}
	}
	// A non-key dir is still 0750.
	info, err := os.Stat(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatalf("stat logs: %v", err)
	}
	if !testutil.PermIs(info, 0o750) {
		t.Errorf("logs perm = %o, want 0750", info.Mode().Perm())
	}
}

// TestEnsureLayoutTightensExistingKeysDir confirms EnsureLayout fixes an existing
// keys/ that a prior version created 0750, re-securing it to 0700.
func TestEnsureLayoutTightensExistingKeysDir(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o750); err != nil {
		t.Fatalf("pre-create keys 0750: %v", err)
	}
	if err := os.Chmod(keys, 0o750); err != nil {
		t.Fatalf("chmod 0750: %v", err)
	}
	if err := EnsureLayout(dir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	info, err := os.Stat(keys)
	if err != nil {
		t.Fatalf("stat keys: %v", err)
	}
	if !testutil.PermIs(info, 0o700) {
		t.Errorf("existing keys/ not tightened: perm = %o, want 0700", info.Mode().Perm())
	}
}

func TestResolveConfigDirPrecedenceAndActiveLocator(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("FLEET_CONFIG_DIR", "")

	custom := filepath.Join(t.TempDir(), "custom-controller")
	if _, err := Initialize(InitOptions{
		ConfigDir: custom, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	if err := SaveActiveConfigDir(custom); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDir(""); got != custom {
		t.Fatalf("active config resolution = %q, want %q", got, custom)
	}

	envDir := filepath.Join(t.TempDir(), "from-env")
	t.Setenv("FLEET_CONFIG_DIR", envDir)
	if got := ResolveConfigDir(""); got != envDir {
		t.Fatalf("environment config resolution = %q, want %q", got, envDir)
	}
	explicit := filepath.Join(t.TempDir(), "explicit")
	if got := ResolveConfigDir(explicit); got != explicit {
		t.Fatalf("explicit config resolution = %q, want %q", got, explicit)
	}
	t.Setenv("FLEET_CONFIG_DIR", "")
	if err := ClearActiveConfigDir(custom); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDir(""); got == custom {
		t.Fatalf("cleared active config still resolved to %q", got)
	}
}

func TestResolveConfigDirDiscoversLegacyInstall(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux native and legacy controller directories are identical")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("FLEET_CONFIG_DIR", "")
	legacy := filepath.Join(home, ".cenvero-fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: legacy, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDir(""); got != legacy {
		t.Fatalf("legacy config resolution = %q, want %q", got, legacy)
	}
}

// desktop_notifications does nothing. New files do not have it; one that does is
// still read, and stays as it is.
func TestDesktopNotificationsAreOnlyRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SaveConfig(path, DefaultConfig(filepath.Dir(path))); err != nil {
		t.Fatal(err)
	}
	fresh, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(fresh), "desktop_notifications") {
		t.Fatalf("a new file, %v:\n%s", err, fresh)
	}
	for _, value := range []string{"true", "false"} {
		old := strings.Replace(string(fresh), "[runtime]\n", "[runtime]\ndesktop_notifications = "+value+"\n", 1)
		if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil || cfg.Validate() != nil || cfg.Runtime.DesktopNotifications != (value == "true") {
			t.Errorf("a file with %s: %v, %v", value, err, cfg.Validate())
		}
		if _, unknown, err := loadConfigFile(path); err != nil || len(unknown) != 0 {
			t.Errorf("a file with %s: unknown %v, %v", value, unknown, err)
		}
		if err := SaveConfig(path, cfg); err != nil {
			t.Errorf("a file with %s cannot be saved: %v", value, err)
		}
	}
}
