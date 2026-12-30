// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

var aliasPattern = regexp.MustCompile(`^[a-zA-Z0-9]{2,8}$`)

// safeNamePattern allows alphanumeric characters, hyphens, underscores, and dots
// but not sequences that could escape a directory (no "..", no slashes).
var safeNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

// validateSafeName returns an error if name could be used for directory traversal
// or filesystem injection when embedded in a file path.
func validateSafeName(name string) error {
	if !safeNamePattern.MatchString(name) {
		return fmt.Errorf("%q contains characters not allowed in names (use letters, digits, hyphens, underscores, dots; max 63 chars)", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("%q contains '..' which is not allowed", name)
	}
	return nil
}

const activeConfigFileName = ".active-config"

// platformDefaultConfigDir returns the native per-user controller directory
// without consulting filesystem state. Linux preserves the historical location.
func platformDefaultConfigDir(goos, home string, getenv func(string) string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ".cenvero-fleet"
	}
	switch goos {
	case "windows":
		if getenv != nil {
			if local := strings.TrimSpace(getenv("LOCALAPPDATA")); local != "" {
				return filepath.Join(local, "Cenvero Fleet")
			}
		}
		return filepath.Join(home, "AppData", "Local", "Cenvero Fleet")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Cenvero Fleet")
	default:
		return filepath.Join(home, ".cenvero-fleet")
	}
}

func legacyConfigDir(home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ".cenvero-fleet"
	}
	return filepath.Join(home, ".cenvero-fleet")
}

// DefaultConfigDir returns the platform-native per-user location. Call
// ResolveConfigDir at command boundaries to include environment, locator, and
// legacy-install discovery.
func DefaultConfigDir(home string) string {
	return platformDefaultConfigDir(runtime.GOOS, home, os.Getenv)
}

// AbsConfigDir returns dir as an absolute, clean path. A leading "~" (alone
// or followed by a path separator) is the user's home directory, as a shell
// would expand it; a relative path is taken from the current directory. Every
// path fleet stores in config.toml is built from the config dir, and the
// background helper starts inside it, so it must never stay relative: a
// command run from another directory would otherwise find (or create) a
// different controller.
func AbsConfigDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New("the config directory is empty")
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(dir, `~\`)) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", fmt.Errorf("cannot expand %q: the home directory is not known; give an absolute path", dir)
		}
		dir = filepath.Join(home, dir[1:])
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve the config directory %q: %w", dir, err)
	}
	return filepath.Clean(abs), nil
}

// absConfigDirOrClean is AbsConfigDir for callers that cannot fail: when the
// path cannot be made absolute it is only cleaned, as before.
func absConfigDirOrClean(dir string) string {
	if abs, err := AbsConfigDir(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

// ResolveConfigDir applies controller directory precedence for a command:
// explicit flag, FLEET_CONFIG_DIR, saved active selection, initialized native
// default, initialized legacy directory, then the native default. The result
// is absolute (see AbsConfigDir).
func ResolveConfigDir(explicit string) string {
	return resolveConfigDir(runtime.GOOS, explicit)
}

// resolveConfigDir is ResolveConfigDir with goos's native directory.
func resolveConfigDir(goos, explicit string) string {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return absConfigDirOrClean(explicit)
	}
	if env := strings.TrimSpace(os.Getenv("FLEET_CONFIG_DIR")); env != "" {
		return absConfigDirOrClean(env)
	}
	native := absConfigDirOrClean(platformDefaultConfigDir(goos, "", os.Getenv))
	locator := filepath.Join(native, activeConfigFileName)
	if data, err := fsx.ReadFile(locator); err == nil { // locator is a fixed filename under the resolved user-native config directory
		active := strings.TrimSpace(string(data))
		if filepath.IsAbs(active) && IsInitialized(active) {
			return filepath.Clean(active)
		}
	}
	if IsInitialized(native) {
		return native
	}
	legacy := absConfigDirOrClean(legacyConfigDir(""))
	if legacy != native && IsInitialized(legacy) {
		return legacy
	}
	return native
}

// SaveActiveConfigDir records an interactive non-default choice under the
// native user directory. The locator contains one absolute path and is written
// atomically with user-only permissions.
func SaveActiveConfigDir(configDir string) error {
	absolute, err := filepath.Abs(configDir)
	if err != nil {
		return err
	}
	absolute = filepath.Clean(absolute)
	native := filepath.Clean(DefaultConfigDir(""))
	locator := filepath.Join(native, activeConfigFileName)
	if absolute == native {
		if err := os.Remove(locator); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(native, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(native, ".active-config-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.WriteString(tmp, absolute+"\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsx.Replace(tmpName, locator)
}

// ClearActiveConfigDir removes the locator only when it names configDir.
func ClearActiveConfigDir(configDir string) error {
	locator := filepath.Join(DefaultConfigDir(""), activeConfigFileName)
	data, err := fsx.ReadFile(locator) // locator is a fixed filename under the resolved user-native config directory
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	active := strings.TrimSpace(string(data))
	if filepath.Clean(active) != filepath.Clean(configDir) {
		return nil
	}
	return os.Remove(locator)
}

func DefaultConfig(configDir string) Config {
	return Config{
		SchemaVersion: 1,
		ProductName:   version.ProductName,
		Domain:        version.Domain,
		Alias:         version.BinaryName,
		ConfigDir:     configDir,
		DefaultMode:   "reverse",
		ManifestURL:   update.DefaultManifestURL,
		InitializedAt: time.Now().UTC(),
		Crypto: CryptoConfig{
			Algorithm:         "ed25519",
			PrimaryKey:        "id_ed25519",
			KnownHostsPath:    filepath.Join(configDir, "keys", "known_hosts"),
			RotationDirectory: filepath.Join(configDir, "keys", "rotations"),
		},
		Updates: UpdateConfig{
			Channel: "stable",
			Policy:  update.PolicyNotifyOnly,
		},
		Database: store.DefaultDatabaseConfig(configDir),
		Runtime: RuntimeConfig{
			ListenAddress:         "127.0.0.1:9443",
			ControlAddress:        "127.0.0.1:9444",
			DataDir:               filepath.Join(configDir, "data"),
			LogDir:                filepath.Join(configDir, "logs"),
			AggregatedLogDir:      filepath.Join(configDir, "logs", "_aggregated"),
			AggregatedLogMaxSize:  logs.DefaultAggregatedLogMaxSize,
			AggregatedLogMaxFiles: logs.DefaultAggregatedLogMaxFiles,
			AggregatedLogMaxAge:   logs.DefaultAggregatedLogMaxAge.String(),
			AlertNotifyCooldown:   "6h",
			MetricsPollInterval:   "1m",
			JobLogRetention:       DefaultJobLogRetention,
			SessionReconnectGrace: DefaultSessionReconnectGrace,
			FileTransfer: FileTransferDefaults{
				ParallelStreams: DefaultParallelStreams,
				ChunkSizeBytes:  DefaultChunkSizeBytes,
			},
		},
	}
}

// LoadConfig reads config.toml. A key or table fleet does not know (most
// often a misspelling, which would otherwise silently fall back to the
// default) is reported on stderr, once per process, and otherwise ignored, so
// an old or hand-edited config never stops fleet from running. An update
// policy it does not know is reported the same way and read as notify-only. Use
// LoadConfigStrict where a config is being checked before it is saved.
func LoadConfig(path string) (Config, error) {
	cfg, unknown, err := loadConfigFile(path)
	if err != nil {
		return cfg, err
	}
	warnUnknownConfigKeys(path, unknown)
	// A policy fleet does not know was accepted (and acted on like none of the
	// known ones) by earlier releases, so it must not stop fleet now.
	if policy := cfg.Updates.Policy; policy != "" && policy.Validate() != nil {
		warnConfigOnce(path+"\x00policy\x00"+string(policy), "fleet: %s has the unknown update policy %q; using %s (choose %s, %s or %s)\n",
			safetext.Terminal(path, false), safetext.Bound(string(policy), 100), update.PolicyNotifyOnly, update.PolicyAutoUpdate, update.PolicyNotifyOnly, update.PolicyDisabled)
		cfg.Updates.Policy = update.PolicyNotifyOnly
	}
	if err := cfg.Validate(); err != nil {
		if len(configStructuralIssues(&cfg, RuntimeInstallManager())) > 0 {
			err = fmt.Errorf("%w (run 'fleet adjust-init' to set what is missing)", err)
		}
		return cfg, err
	}
	return cfg, nil
}

// LoadConfigStrict is LoadConfig for checking a config before it is saved
// (`fleet config edit`): an unknown key, table or update policy is an error.
func LoadConfigStrict(path string) (Config, error) {
	cfg, unknown, err := loadConfigFile(path)
	if err != nil {
		return cfg, err
	}
	if len(unknown) > 0 {
		return cfg, fmt.Errorf("unknown setting(s) in %s: %s (misspelled, or not a fleet setting)", path, strings.Join(unknown, ", "))
	}
	return cfg, cfg.Validate()
}

// loadConfigFile decodes path and fills in defaults. unknown lists the keys
// the decoder did not use, made safe to print.
func loadConfigFile(path string) (cfg Config, unknown []string, err error) {
	md, err := decodeTOMLFile(path, &cfg)
	if err != nil {
		return Config{}, nil, fmt.Errorf("decode config: %w", err)
	}
	for _, key := range md.Undecoded() {
		unknown = append(unknown, safetext.Bound(safetext.Terminal(key.String(), false), 200))
	}
	if cfg.ConfigDir == "" {
		cfg.ConfigDir = filepath.Dir(path)
	}
	cfg.Database = store.WithDefaults(cfg.Database, cfg.ConfigDir)
	cfg.Runtime = withRuntimeDefaults(cfg.Runtime, DefaultConfig(cfg.ConfigDir).Runtime)
	return cfg, unknown, nil
}

// configWarnings receives the warnings about config.toml; a variable so tests can
// capture it.
var (
	configWarnings      io.Writer = os.Stderr
	configWarnedMu      sync.Mutex
	configWarnedUnknown = map[string]bool{}
)

func warnUnknownConfigKeys(path string, unknown []string) {
	if len(unknown) == 0 {
		return
	}
	warnConfigOnce(path+"\x00"+strings.Join(unknown, "\x00"), "fleet: ignoring unknown setting(s) in %s: %s (misspelled? those settings keep their defaults)\n",
		safetext.Terminal(path, false), strings.Join(unknown, ", "))
}

// warnConfigOnce prints a warning about config.toml the first time this
// process meets it; key tells the warnings apart.
func warnConfigOnce(key, format string, args ...any) {
	configWarnedMu.Lock()
	defer configWarnedMu.Unlock()
	if configWarnedUnknown[key] {
		return
	}
	configWarnedUnknown[key] = true
	fmt.Fprintf(configWarnings, format, args...)
}

func withRuntimeDefaults(cfg RuntimeConfig, defaults RuntimeConfig) RuntimeConfig {
	if cfg.ListenAddress == "" {
		cfg.ListenAddress = defaults.ListenAddress
	}
	if cfg.ControlAddress == "" {
		cfg.ControlAddress = defaults.ControlAddress
	}
	if cfg.DataDir == "" {
		cfg.DataDir = defaults.DataDir
	}
	if cfg.LogDir == "" {
		cfg.LogDir = defaults.LogDir
	}
	if cfg.AggregatedLogDir == "" {
		cfg.AggregatedLogDir = defaults.AggregatedLogDir
	}
	if cfg.AggregatedLogMaxSize == 0 {
		cfg.AggregatedLogMaxSize = defaults.AggregatedLogMaxSize
	}
	if cfg.AggregatedLogMaxFiles == 0 {
		cfg.AggregatedLogMaxFiles = defaults.AggregatedLogMaxFiles
	}
	if cfg.AggregatedLogMaxAge == "" {
		cfg.AggregatedLogMaxAge = defaults.AggregatedLogMaxAge
	}
	if cfg.AlertNotifyCooldown == "" {
		cfg.AlertNotifyCooldown = defaults.AlertNotifyCooldown
	}
	if cfg.MetricsPollInterval == "" {
		cfg.MetricsPollInterval = defaults.MetricsPollInterval
	}
	if cfg.JobLogRetention == "" {
		cfg.JobLogRetention = defaults.JobLogRetention
	}
	if cfg.SessionReconnectGrace == "" {
		cfg.SessionReconnectGrace = defaults.SessionReconnectGrace
	}
	return cfg
}

func (c Config) Validate() error {
	if c.ProductName == "" {
		return fmt.Errorf("product name is required")
	}
	if c.ConfigDir == "" {
		return fmt.Errorf("config dir is required")
	}
	if !aliasPattern.MatchString(c.Alias) {
		return fmt.Errorf("alias must be 2-8 alphanumeric characters")
	}
	if c.DefaultMode == "" {
		return fmt.Errorf("default transport mode is required")
	}
	if c.Crypto.Algorithm == "" {
		return fmt.Errorf("crypto algorithm is required")
	}
	if c.Updates.Channel == "" {
		return fmt.Errorf("update channel is required")
	}
	if c.Updates.Policy == "" {
		return fmt.Errorf("update policy is required")
	}
	if err := c.Updates.Policy.Validate(); err != nil {
		return err
	}
	if c.Runtime.ListenAddress == "" {
		return fmt.Errorf("runtime listen address is required")
	}
	if c.Runtime.ControlAddress == "" {
		return fmt.Errorf("runtime control address is required")
	}
	if c.Runtime.AggregatedLogDir == "" {
		return fmt.Errorf("runtime aggregated log dir is required")
	}
	if c.Runtime.AggregatedLogMaxSize <= 0 {
		return fmt.Errorf("runtime aggregated log max size must be positive")
	}
	if c.Runtime.AggregatedLogMaxFiles <= 0 {
		return fmt.Errorf("runtime aggregated log max files must be positive")
	}
	if c.Runtime.AggregatedLogMaxAge != "" {
		duration, err := time.ParseDuration(c.Runtime.AggregatedLogMaxAge)
		if err != nil {
			return fmt.Errorf("runtime aggregated log max age: %w", err)
		}
		if duration <= 0 {
			return fmt.Errorf("runtime aggregated log max age must be positive")
		}
	}
	if c.Runtime.AlertNotifyCooldown != "" {
		if _, err := time.ParseDuration(c.Runtime.AlertNotifyCooldown); err != nil {
			return fmt.Errorf("runtime alert notify cooldown: %w", err)
		}
	}
	if c.Runtime.MetricsPollInterval != "" {
		if _, err := time.ParseDuration(c.Runtime.MetricsPollInterval); err != nil {
			return fmt.Errorf("runtime metrics poll interval: %w", err)
		}
	}
	if err := c.Alerts.Validate(); err != nil {
		return fmt.Errorf("alerts: %w", err)
	}
	if err := c.Runtime.FileEdit.Validate(); err != nil {
		return fmt.Errorf("runtime file edit: %w", err)
	}
	if v := strings.TrimSpace(c.Runtime.JobLogRetention); v != "" {
		switch strings.ToLower(v) {
		case "0", "off", "never", "disabled": // explicit "no pruning" — valid
		default:
			if _, err := parseStoredDuration(v, maxFlexDuration); err != nil {
				return fmt.Errorf("runtime job log retention: %w", err)
			}
		}
	}
	if c.Runtime.SessionReconnectGrace != "" {
		if _, err := parseStoredDuration(c.Runtime.SessionReconnectGrace, MaxSessionReconnectGrace); err != nil {
			return fmt.Errorf("runtime session reconnect grace: %w", err)
		}
	}
	if err := c.Database.Validate(); err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	return nil
}

func SaveConfig(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	var data bytes.Buffer
	if err := toml.NewEncoder(&data).Encode(cfg); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return writeConfigFile(path, data.Bytes())
}

func writeConfigFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	// Atomic write: temp file → rename so a crash never leaves a partial config.
	// Explicit 0o600 regardless of umask — config.toml may contain database DSNs.
	tmp, err := os.CreateTemp(dir, ".config.*.toml")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("flush config file: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("replace config file: %w", err)
	}
	return nil
}

func ConfigPath(configDir string) string {
	return filepath.Join(configDir, "config.toml")
}

// errConfigUnchanged is returned by a ModifyConfig mutation that found nothing
// to change; nothing is written.
var errConfigUnchanged = errors.New("config unchanged")

// ModifyConfig changes config.toml as it is on disk now: it takes the
// key-migration lock (which every writer of the crypto section holds), loads
// the file, applies mutate and saves the result. A caller that saved a copy
// it loaded earlier could write back a crypto section a key migration or
// retirement has since replaced, and put the controller back on a key no
// agent authorizes any more; it would also undo any other change made since.
// mutate changes only the fields its caller owns.
func ModifyConfig(configDir string, mutate func(*Config) error) (Config, error) {
	release, err := acquireKeyMigrationLockWait(context.Background(), configDir)
	if err != nil {
		return Config{}, fmt.Errorf("lock config.toml: %w", err)
	}
	defer release()
	return modifyConfigLocked(configDir, mutate)
}

// modifyConfigLocked is ModifyConfig for a caller that holds the
// key-migration lock.
func modifyConfigLocked(configDir string, mutate func(*Config) error) (Config, error) {
	path := ConfigPath(configDir)
	cfg, err := LoadConfig(path)
	if err != nil {
		return Config{}, err
	}
	if err := mutate(&cfg); err != nil {
		if errors.Is(err, errConfigUnchanged) {
			return cfg, nil
		}
		return Config{}, err
	}
	if err := SaveConfig(path, cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// StampLastSeenVersion writes the running binary's version into the config file
// so that 'fleet recover' can detect version mismatches later.
// It is a best-effort write — errors are silently ignored to avoid disrupting
// normal command execution. Only that one line is written, into the file as it
// is on disk now: re-encoding the config here, on the first command after every
// upgrade or downgrade, would drop its comments and the settings of a newer
// release. When a key migration holds the config's lock the stamp is left for
// a later command rather than waiting.
func StampLastSeenVersion(configPath string, cfg Config) {
	if cfg.LastSeenVersion == version.Version {
		return // already up to date, avoid a pointless write
	}
	configDir := filepath.Dir(configPath)
	release, err := acquireKeyMigrationLock(configDir)
	if err != nil {
		return
	}
	defer release()
	data, err := fsx.ReadFile(configPath) // the controller's own config file
	if err != nil {
		return
	}
	if stamped, err := withLastSeenVersion(data, version.Version); err == nil && !bytes.Equal(stamped, data) {
		_ = writeConfigFile(configPath, stamped)
	}
}

// lastSeenVersionLine is a last_seen_version setting; the groups are what
// comes before and after its value.
var lastSeenVersionLine = regexp.MustCompile(`^(\s*last_seen_version\s*=\s*)(?:"[^"]*"|'[^']*')(.*)$`)

// withLastSeenVersion returns the config.toml text data with last_seen_version
// set to v and everything else as it is. It fails, for the caller to leave the
// file alone, if the edited text does not decode to exactly that.
func withLastSeenVersion(data []byte, v string) ([]byte, error) {
	var want map[string]any
	if err := toml.Unmarshal(data, &want); err != nil {
		return nil, err
	}
	want["last_seen_version"] = v

	setting := strconv.Quote(v)
	lines := strings.SplitAfter(string(data), "\n")
	at := 0 // after the last top-level setting; those end at the first table
	done := false
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "[") {
			break
		}
		if text != "" && !strings.HasPrefix(text, "#") {
			at = i + 1
		}
		body := strings.TrimRight(line, "\r\n")
		if m := lastSeenVersionLine.FindStringSubmatch(body); m != nil {
			lines[i] = m[1] + setting + m[2] + line[len(body):]
			done = true
			break
		}
	}
	if !done {
		added := "last_seen_version = " + setting + "\n"
		if at > 0 && !strings.HasSuffix(lines[at-1], "\n") {
			added = "\n" + added
		}
		lines = slices.Insert(lines, at, added)
	}
	edited := []byte(strings.Join(lines, ""))
	var got map[string]any
	if err := toml.Unmarshal(edited, &got); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(got, want) {
		return nil, errors.New("last_seen_version could not be set without changing another setting")
	}
	return edited, nil
}

// IsInitialized reports whether the config directory has been set up by `fleet init`.
func IsInitialized(configDir string) bool {
	_, err := os.Stat(ConfigPath(configDir))
	return err == nil
}

func EnsureLayout(configDir string) error {
	// keys/ (and its rotations/ subdir) hold the controller PRIVATE key and the
	// secret-encryption key, so they are created 0700 — owner-only, never group/
	// world traversable. The remaining layout dirs are 0750.
	keyDirs := []string{
		filepath.Join(configDir, "keys"),
		filepath.Join(configDir, "keys", "rotations"),
	}
	for _, dir := range keyDirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
		// MkdirAll is a no-op on an already-existing dir, so tighten an existing
		// keys/ that a prior version created 0750.
		if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- directory needs the owner execute bit
			return fmt.Errorf("secure directory %s: %w", dir, err)
		}
	}
	dirs := []string{
		filepath.Join(configDir, "servers"),
		filepath.Join(configDir, "templates"),
		filepath.Join(configDir, "logs"),
		filepath.Join(configDir, "logs", "_aggregated"),
		filepath.Join(configDir, "alerts"),
		filepath.Join(configDir, "data"),
		filepath.Join(configDir, "backups"),
		filepath.Join(configDir, "tmp"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}
	knownHosts := filepath.Join(configDir, "keys", "known_hosts")
	if _, err := os.Stat(knownHosts); os.IsNotExist(err) {
		if err := os.WriteFile(knownHosts, nil, 0o600); err != nil {
			return fmt.Errorf("create known_hosts: %w", err)
		}
	}
	return nil
}

func BackupDir(sourceDir, outputPath string) (string, error) {
	if outputPath == "" {
		outputPath = filepath.Join(sourceDir, "backups", "fleet-backup-"+time.Now().UTC().Format("20060102T150405Z")+".tar.gz")
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o750); err != nil {
		return "", fmt.Errorf("create backup output directory: %w", err)
	}
	result, err := Backup(sourceDir, BackupOptions{OutputPath: outputPath})
	if err != nil {
		return "", err
	}
	return result.OutputPath, nil
}

// Archive limits. Restore enforces them on every archive it reads, and Backup
// enforces the same values on every archive it writes, so a backup that
// completes can always be restored.
const (
	maxRestoreFileSize    int64 = 512 * 1024 * 1024
	maxRestoreTotalSize   int64 = 2 * 1024 * 1024 * 1024
	maxRestoreTrailerSize int64 = 1 * 1024 * 1024
	maxRestoreMembers           = 100_000

	// restoreMemberOverhead is the tar framing (header block, PAX/GNU
	// long-name records, padding) allowed per member, and restoreStreamSlack
	// the framing allowed once per archive (the terminator and a first
	// member's headers). Meta headers are consumed inside tar.Reader.Next and
	// never reach the member and size checks, so the decompressed stream as a
	// whole is held to archiveStreamBudget.
	restoreMemberOverhead int64 = 8 * 1024
	restoreStreamSlack    int64 = 1 * 1024 * 1024
)

type restoreLimits struct {
	fileSize  int64
	totalSize int64
	members   int
}

func defaultRestoreLimits() restoreLimits {
	return restoreLimits{
		fileSize:  maxRestoreFileSize,
		totalSize: maxRestoreTotalSize,
		members:   maxRestoreMembers,
	}
}

// archiveStreamBudget is how many uncompressed tar bytes an archive may hold
// for members members whose regular files add up to total bytes.
func archiveStreamBudget(total int64, members int) int64 {
	return total + int64(members)*restoreMemberOverhead + restoreStreamSlack
}

// errRestoreStreamBudget reports an archive whose tar stream holds far more
// framing (meta headers) than its members need.
var errRestoreStreamBudget = errors.New("backup archive holds more tar metadata than its members need")

// restoreStreamReader passes the decompressed tar stream through until limit
// bytes have been read, then fails every read.
type restoreStreamReader struct {
	r     io.Reader
	read  int64
	limit int64
}

func (s *restoreStreamReader) Read(p []byte) (int, error) {
	if s.read >= s.limit {
		return 0, errRestoreStreamBudget
	}
	if remaining := s.limit - s.read; int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := s.r.Read(p)
	s.read += int64(n)
	return n, err
}

// RestoreResult describes a completed restore.
type RestoreResult struct {
	ConfigDir string `json:"config_dir"`
	// PreviousDir is where the config directory that the restore replaced was
	// kept; empty when there was none.
	PreviousDir string `json:"previous_dir,omitempty"`
	// MadeFor is the config directory the backup was made of, when it is another
	// one: the paths in the configuration lead to ConfigDir now.
	MadeFor string `json:"made_for,omitempty"`
	// Paused is what the daemon would have gone on with by itself. It was stopped,
	// as nothing here shows that the backup is of this controller.
	Paused []RestoredItem `json:"paused,omitempty"`
	// Outside is what leads out of ConfigDir, and what other programs run of it.
	Outside []RestoredItem `json:"outside,omitempty"`
}

// RestoreBackup replaces outputDir with the contents of the backup archive at
// inputPath; see RestoreBackupKeepingPrevious.
func RestoreBackup(inputPath, outputDir string) error {
	_, err := RestoreBackupKeepingPrevious(inputPath, outputDir)
	return err
}

// RestoreBackupKeepingPrevious replaces outputDir with the contents of the
// backup archive at inputPath. The archive is extracted and checked in a
// private staging directory first: it must hold a config.toml that LoadConfig
// accepts and that this binary is new enough for. What would do something by itself
// is left out or paused, see restore_check.go. The restore refuses to run
// while a daemon, background console or background helper holds the
// directory, and holds their locks while it works so none can start. The
// directory it replaces is renamed to <outputDir>.pre-restore-<time> and
// kept; the result names it.
func RestoreBackupKeepingPrevious(inputPath, outputDir string) (RestoreResult, error) {
	return restoreBackupWithLimits(inputPath, outputDir, defaultRestoreLimits(), os.Rename)
}

func restoreBackupWithLimits(inputPath, outputDir string, limits restoreLimits, rename func(string, string) error) (RestoreResult, error) {
	if limits.fileSize <= 0 || limits.totalSize <= 0 || limits.members <= 0 {
		return RestoreResult{}, fmt.Errorf("restore limits must be positive")
	}
	absOutput, err := filepath.Abs(outputDir)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("resolve restore directory: %w", err)
	}
	absOutput = filepath.Clean(absOutput)
	if absOutput == filepath.Clean(filepath.VolumeName(absOutput)+string(filepath.Separator)) {
		return RestoreResult{}, fmt.Errorf("refusing to restore over filesystem root")
	}
	if info, err := os.Lstat(absOutput); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return RestoreResult{}, fmt.Errorf("restore destination must not be a symlink")
		}
		if !info.IsDir() {
			return RestoreResult{}, fmt.Errorf("restore destination is not a directory")
		}
	} else if !os.IsNotExist(err) {
		return RestoreResult{}, fmt.Errorf("inspect restore destination: %w", err)
	}

	// Refuse while another fleet process runs against the directory, and
	// keep those processes from starting until the restore is done.
	locks, err := claimRestoreLocks(absOutput)
	if err != nil {
		return RestoreResult{}, err
	}
	defer locks.release()

	parent := filepath.Dir(absOutput)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("create restore parent: %w", err)
	}
	txnDir, err := os.MkdirTemp(parent, restoreStageBeginning+"*")
	if err != nil {
		return RestoreResult{}, fmt.Errorf("create restore staging directory: %w", err)
	}
	if err := os.Chmod(txnDir, 0o700); err != nil { // #nosec G302 -- directory is private but requires the owner execute bit for traversal
		_ = os.RemoveAll(txnDir)
		return RestoreResult{}, fmt.Errorf("secure restore staging directory: %w", err)
	}
	// txnDir only ever holds the staged (restored) tree: the directory being
	// replaced is kept beside outputDir, never in here, so removing txnDir
	// cannot remove the previous config.
	defer os.RemoveAll(txnDir)
	stage := filepath.Join(txnDir, "new")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("create restore staging tree: %w", err)
	}
	if err := extractBackupToStage(inputPath, stage, limits); err != nil {
		return RestoreResult{}, err
	}
	if err := validateRestoredTree(stage, version.Version); err != nil {
		return RestoreResult{}, err
	}
	madeFor, err := moveStoredPaths(stage, absOutput)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("prepare the restored configuration (nothing was changed): %w", err)
	}
	result := RestoreResult{ConfigDir: absOutput, MadeFor: madeFor}
	if err := dropWorkOf(stage); err != nil {
		return RestoreResult{}, fmt.Errorf("prepare the restored configuration (nothing was changed): %w", err)
	}
	if !sameController(absOutput, stage) {
		if result.Paused, err = pauseWork(stage, absOutput); err != nil {
			return RestoreResult{}, fmt.Errorf("prepare the restored configuration (nothing was changed): %w", err)
		}
	}
	if result.Outside, err = leadsOutside(stage, absOutput); err != nil {
		return RestoreResult{}, fmt.Errorf("prepare the restored configuration (nothing was changed): %w", err)
	}
	if err := syncRestoreTree(stage); err != nil {
		return RestoreResult{}, fmt.Errorf("sync restore staging tree: %w", err)
	}
	previous, err := preRestorePath(absOutput, time.Now().UTC())
	if err != nil {
		return RestoreResult{}, err
	}
	if runtime.GOOS == "windows" {
		// Windows cannot rename a directory while a handle inside it is
		// open. A process that starts in this gap holds files open too, so
		// the rename then fails and the commit rolls back.
		locks.release()
	}
	keptPrevious, err := commitRestore(stage, absOutput, previous, rename)
	if err != nil {
		return RestoreResult{}, err
	}
	if keptPrevious {
		result.PreviousDir = previous
		keepBackupList(previous, absOutput)
	}
	return result, nil
}

// validateRestoredTree refuses a staged tree that is not a fleet config
// directory this binary can run: one without a loadable config.toml, or one
// written by a newer release.
func validateRestoredTree(stage, binaryVersion string) error {
	cfgPath := ConfigPath(stage)
	info, err := os.Lstat(cfgPath)
	if os.IsNotExist(err) {
		return errors.New("backup archive has no config.toml, so it is not a fleet config backup; nothing was changed")
	}
	if err != nil {
		return fmt.Errorf("inspect restored config.toml: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("backup archive's config.toml is not a regular file; nothing was changed")
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("backup archive's config.toml is not a valid fleet config (nothing was changed): %w", err)
	}
	return checkRestoreVersion(cfg, binaryVersion)
}

// checkRestoreVersion refuses a config this binary is too old for: a newer
// schema, or one last used by a newer release (whose settings this binary
// would silently drop). A development build, or a config with no recorded
// version, is not compared.
func checkRestoreVersion(cfg Config, binaryVersion string) error {
	if cfg.SchemaVersion > 1 {
		return fmt.Errorf("backup config has schema version %d but this fleet binary supports only schema version 1; restore it with a newer fleet (nothing was changed)", cfg.SchemaVersion)
	}
	last := strings.TrimSpace(cfg.LastSeenVersion)
	if last != "" && isNewerVersion(last, binaryVersion) {
		return fmt.Errorf("backup was last used with fleet %s, which is newer than this binary (%s); restore it with fleet %s or later (nothing was changed)", last, binaryVersion, last)
	}
	return nil
}

// preRestoreMark comes between the name of the config directory and the time in
// the name of a copy that a restore keeps; a new one is unpacked in a folder
// whose name begins with restoreStageBeginning.
const (
	preRestoreMark        = ".pre-restore-"
	restoreStageBeginning = ".fleet-restore-"
)

// preRestorePath picks the free sibling name the replaced config directory
// is kept under: <output>.pre-restore-<UTC time>, with a counter if a restore
// in the same second already used it.
func preRestorePath(output string, now time.Time) (string, error) {
	base := output + preRestoreMark + now.Format("20060102T150405Z")
	for i := 0; i < 100; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate, nil
		} else if err != nil {
			return "", fmt.Errorf("inspect %s: %w", candidate, err)
		}
	}
	return "", fmt.Errorf("no free name for the pre-restore copy of %s; remove old %s.pre-restore-* directories", output, output)
}

// restoreLockWait bounds how long restore retries a lock that another fleet
// command may be probing for an instant (status checks take it briefly).
var restoreLockWait = time.Second

// restoreLocks are the daemon, console, helper and key-migration locks of the
// directory being replaced, held by the restore.
type restoreLocks struct {
	files []*os.File
}

func (l *restoreLocks) release() {
	for _, f := range l.files {
		_ = fsx.Unlock(f)
	}
	l.files = nil
}

// claimRestoreLocks takes the daemon, console, helper and key-migration locks
// of configDir, or reports which of them a running process holds. While the
// restore holds them a daemon or console cannot claim the directory, the
// helper is not relaunched (EnsureHelper sees its lock held), and no key
// migration, retirement, agent install or config write can change which
// controller keys are in use underneath it. The lock files are created
// only inside an existing data/ directory: a directory without one has never
// run any of these processes, and the restore must not add to a directory it
// is about to move aside. data/ is followed if it is a symlink, as those
// processes follow it.
func claimRestoreLocks(configDir string) (*restoreLocks, error) {
	locks := &restoreLocks{}
	dataDir := filepath.Join(configDir, "data")
	info, err := os.Stat(dataDir)
	if os.IsNotExist(err) {
		return locks, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", dataDir, err)
	}
	if !info.IsDir() {
		return locks, nil
	}
	busy := []struct {
		path    string
		refusal func() error
	}{
		{daemonLockPath(configDir), func() error {
			// The apps start the daemon again as soon as it is gone.
			const how = "nothing was changed. Quit the Fleet app if it is open, stop the daemon (`fleet stop`), then run the restore again"
			if pid, err := ReadDaemonPID(configDir); err == nil {
				return fmt.Errorf("%w for %s (pid %d); %s", ErrDaemonRunning, configDir, pid, how)
			}
			return fmt.Errorf("%w for %s; %s", ErrDaemonRunning, configDir, how)
		}},
		{consolePath(configDir, consoleLockFile), func() error {
			return fmt.Errorf("%w for %s; stop it first (`fleet console stop`), then run the restore again", ErrConsoleRunning, configDir)
		}},
		{HelperLockPath(configDir), func() error {
			if pid, err := ReadHelperPID(configDir); err == nil {
				return fmt.Errorf("%w for %s (pid %d) and could not be stopped; wait for it to exit, then run the restore again", ErrHelperRunning, configDir, pid)
			}
			return fmt.Errorf("%w for %s and could not be stopped; wait for it to exit, then run the restore again", ErrHelperRunning, configDir)
		}},
		{keyMigrationLockPath(configDir), func() error {
			return fmt.Errorf("%w (for %s); nothing was changed", ErrKeyMigrationBusy, configDir)
		}},
	}
	for _, lock := range busy {
		file, acquired, err := tryRestoreLock(lock.path)
		if err != nil {
			locks.release()
			return nil, err
		}
		if !acquired {
			locks.release()
			return nil, lock.refusal()
		}
		locks.files = append(locks.files, file)
	}
	return locks, nil
}

func tryRestoreLock(path string) (*os.File, bool, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|oNoFollow, 0o600) // #nosec G304 -- fixed lock file inside the controller's own data directory
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", path, err)
	}
	deadline := time.Now().Add(restoreLockWait)
	for {
		acquired, err := fsx.TryLock(file)
		if err != nil {
			_ = file.Close()
			return nil, false, fmt.Errorf("lock %s: %w", path, err)
		}
		if acquired {
			return file, true, nil
		}
		if !time.Now().Before(deadline) {
			_ = file.Close()
			return nil, false, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func extractBackupToStage(inputPath, stage string, limits restoreLimits) error {
	f, err := os.Open(inputPath) // #nosec G304 -- operator-selected backup input
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	defer f.Close()
	return readBackup(f, limits, func(cleanName string, header *tar.Header, content io.Reader) error {
		target := filepath.Join(stage, filepath.FromSlash(cleanName))
		if !pathWithinBase(stage, target) {
			return fmt.Errorf("backup archive entry %q escapes the restore directory", header.Name)
		}
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return fmt.Errorf("create staged restore directory: %w", err)
			}
			if err := os.Chmod(target, 0o700); err != nil { // #nosec G302 -- directory is private but requires the owner execute bit for traversal
				return fmt.Errorf("secure staged restore directory: %w", err)
			}
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("create staged restore parent: %w", err)
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600) // #nosec G304 -- target is validated within private staging
		if err != nil {
			return fmt.Errorf("create staged restore file %q: %w", header.Name, err)
		}
		_, copyErr := io.CopyN(out, content, header.Size)
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeErr := out.Close()
		if copyErr != nil {
			return fmt.Errorf("restore file %q contents: %w", header.Name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close staged restore file %q: %w", header.Name, closeErr)
		}
		mode := os.FileMode(header.Mode & 0o700) // #nosec G115 -- masked to three owner permission bits before conversion
		if mode == 0 {
			mode = 0o600
		}
		if err := os.Chmod(target, mode); err != nil {
			return fmt.Errorf("set staged restore file mode %q: %w", header.Name, err)
		}
		return nil
	})
}

// readBackup reads a backup archive to its end, within the limits, and calls
// each with every folder and file in it. name is safe to be used below a folder.
func readBackup(f io.Reader, limits restoreLimits, each func(name string, header *tar.Header, content io.Reader) error) error {
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip backup: %w", err)
	}
	defer gz.Close()
	stream := &restoreStreamReader{r: gz}
	tr := tar.NewReader(stream)
	seen := make(map[string]struct{})
	var total int64
	members := 0

	for {
		// Next may read any number of meta headers before it returns a
		// member; they are paid for out of the budget of the members read
		// so far plus the one being read.
		stream.limit = archiveStreamBudget(total, members+1)
		// header.Name is untrusted: safeRestoreMemberName (filepath.IsLocal)
		// confines every member to the folder it is unpacked into.
		header, err := tr.Next()
		if err == io.EOF {
			// tar.Reader stops at the tar terminator. Drain a bounded tail so the
			// gzip trailer and late corruption are validated without allowing a
			// concatenated-stream decompression bomb.
			drained, drainErr := io.Copy(io.Discard, io.LimitReader(gz, maxRestoreTrailerSize+1))
			if drainErr != nil {
				return fmt.Errorf("validate backup gzip trailer: %w", drainErr)
			}
			if drained > maxRestoreTrailerSize {
				return fmt.Errorf("backup gzip contains excessive data after tar terminator")
			}
			if err := gz.Close(); err != nil {
				return fmt.Errorf("close gzip backup: %w", err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read backup archive: %w", err)
		}
		members++
		if members > limits.members {
			return fmt.Errorf("backup archive exceeds %d member limit", limits.members)
		}
		cleanName, err := safeRestoreMemberName(header.Name)
		if err != nil {
			return err
		}
		if _, duplicate := seen[cleanName]; duplicate {
			return fmt.Errorf("backup archive contains duplicate member %q", header.Name)
		}
		seen[cleanName] = struct{}{}

		switch header.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if header.Size < 0 || header.Size > limits.fileSize {
				return fmt.Errorf("backup archive entry %q exceeds %d byte file limit", header.Name, limits.fileSize)
			}
			if header.Size > limits.totalSize-total {
				return fmt.Errorf("backup archive exceeds %d byte aggregate limit", limits.totalSize)
			}
			total += header.Size
			stream.limit = archiveStreamBudget(total, members)
		default:
			// In particular, reject symlink and hard-link members rather than
			// attempting to validate or follow their targets.
			return fmt.Errorf("backup archive entry %q has unsupported type %d", header.Name, header.Typeflag)
		}
		if err := each(cleanName, header, tr); err != nil {
			return err
		}
	}
}

func safeRestoreMemberName(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, `\\`) {
		return "", fmt.Errorf("backup archive contains unsafe path %q", name)
	}
	clean := path.Clean(name)
	if clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(name) {
		return "", fmt.Errorf("backup archive contains unsafe path %q", name)
	}
	// The lexical checks above are POSIX-shaped. filepath.IsLocal applies the
	// controller's own rules as well, so on Windows a rooted ("\x"),
	// drive-relative ("C:x") or reserved device name ("NUL", "COM1") member is
	// refused instead of being opened beneath the staging directory.
	if !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("backup archive contains unsafe path %q", name)
	}
	return clean, nil
}

func pathWithinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func syncRestoreTree(root string) error {
	var dirs []string
	if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDirectory(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func syncDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir) // #nosec G304 -- path is an operator-selected export or verified controller directory
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// commitRestore swaps the staged tree into output. An existing output is
// renamed to previous first and is never deleted: after a successful commit
// it is the kept pre-restore copy, and when a rename fails it is put back, or,
// if that fails too, the error says where it is. It reports whether there was
// an output to keep.
func commitRestore(stage, output, previous string, rename func(string, string) error) (bool, error) {
	_, statErr := os.Lstat(output)
	hadOld := statErr == nil
	if statErr != nil && !os.IsNotExist(statErr) {
		return false, fmt.Errorf("inspect live config before commit: %w", statErr)
	}
	if hadOld {
		if err := rename(output, previous); err != nil {
			if runtime.GOOS == "windows" { // which keeps a folder whose files are open
				return false, fmt.Errorf("move the present configuration aside: %w; nothing was changed. Close every other Fleet program, and every window that shows this folder, then run the restore again", err)
			}
			return false, fmt.Errorf("move live config aside for rollback: %w", err)
		}
	}
	if err := rename(stage, output); err != nil {
		if hadOld {
			if rollbackErr := rename(previous, output); rollbackErr != nil {
				return false, fmt.Errorf("commit restored config: %v; rollback failed: %w; the previous config is intact at %s: move it back to %s", err, rollbackErr, previous, output)
			}
		}
		return false, fmt.Errorf("commit restored config: %w", err)
	}
	if err := syncDirectory(filepath.Dir(output)); err != nil {
		// Keep the reported-failure contract transactional: put the complete new
		// tree back in staging and restore the untouched old directory.
		if moveErr := rename(output, stage); moveErr != nil {
			if hadOld {
				return false, fmt.Errorf("sync restored config parent: %v; prepare rollback failed: %w; the restored config is at %s and the previous config is intact at %s", err, moveErr, output, previous)
			}
			return false, fmt.Errorf("sync restored config parent: %v; prepare rollback failed: %w", err, moveErr)
		}
		if hadOld {
			if rollbackErr := rename(previous, output); rollbackErr != nil {
				return false, fmt.Errorf("sync restored config parent: %v; rollback failed: %w; the previous config is intact at %s: move it back to %s", err, rollbackErr, previous, output)
			}
		}
		return false, fmt.Errorf("sync restored config parent: %w", err)
	}
	return hadOld, nil
}

func WriteExport(path string, export ConfigExport) error {
	data, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config export: %w", err)
	}
	if path == "" || path == "-" {
		_, err = os.Stdout.Write(append(data, '\n'))
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func ReadExport(path string) (ConfigExport, error) {
	data, err := fsx.ReadFile(path) // path is an operator-selected export or verified controller directory
	if err != nil {
		return ConfigExport{}, fmt.Errorf("read config export: %w", err)
	}
	var export ConfigExport
	if err := json.Unmarshal(data, &export); err != nil {
		return ConfigExport{}, fmt.Errorf("decode config export: %w", err)
	}
	return export, nil
}

func ValidateAlias(alias string) error {
	if !aliasPattern.MatchString(strings.TrimSpace(alias)) {
		return fmt.Errorf("alias must be 2-8 alphanumeric characters")
	}
	return nil
}
