// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// CurrentInitVersion is the init schema version shipped with this binary.
// Bump this whenever the init wizard gains or loses options so that existing
// installs know to run 'fleet adjust-init'.
const CurrentInitVersion = 4

// keyAlgorithmInitVersion is the init version whose migration asks an
// existing install to re-select its controller key algorithm. A config below
// it has never been asked.
const keyAlgorithmInitVersion = 4

// ─── version-based migration table ──────────────────────────────────────────

// initChange describes one change made to the init wizard between two versions.
type initChange struct {
	Field       string // config field name, for display
	Kind        string // "removed" or "added"
	Description string
	// Prompt is called for changes that need user input. interactive says
	// whether the input is a terminal.
	// nil means the change is informational / auto-applied.
	Prompt func(cfg *Config, reader *bufio.Reader, out io.Writer, interactive bool) error
}

type initMigration struct {
	FromVersion int
	Changes     []initChange
}

// initMigrations is the ordered history of init-wizard schema changes.
// Add a new entry here whenever the wizard changes; bump CurrentInitVersion.
var initMigrations = []initMigration{
	{
		// v1 → v2: removed the "short alias" step.
		// The alias field still exists in the config but is no longer prompted
		// during init. If the user had set a custom alias, offer to reset it.
		FromVersion: 1,
		Changes: []initChange{
			{
				Field: "alias",
				Kind:  "removed",
				Description: "'fleet' is now always the binary name — " +
					"the custom-alias step has been removed from the wizard.",
				Prompt: func(cfg *Config, reader *bufio.Reader, out io.Writer, _ bool) error {
					if cfg.Alias == "" || cfg.Alias == "fleet" {
						return nil
					}
					fmt.Fprintf(out, "  Your config has alias=%q.\n", cfg.Alias)
					fmt.Fprintln(out, "  The alias symlink is no longer created automatically.")
					ans, err := prompt(reader, out, "  Reset alias to 'fleet'? [Y/n]: ", "y")
					if err != nil {
						return err
					}
					if strings.ToLower(strings.TrimSpace(ans)) != "n" {
						cfg.Alias = "fleet"
					}
					return nil
				},
			},
		},
	},
	{
		// v2 → v3: added job-log retention + session reconnect-grace settings.
		FromVersion: 2,
		Changes: []initChange{
			{
				Field:       "runtime.job_log_retention",
				Kind:        "added",
				Description: "How long detached job logs are kept before auto-deletion (controller + servers).",
				Prompt: func(cfg *Config, reader *bufio.Reader, out io.Writer, _ bool) error {
					def := cfg.Runtime.JobLogRetention
					if def == "" {
						def = DefaultJobLogRetention
					}
					fmt.Fprintln(out, "  Examples: 7d, 30d, 90d, 12h — or 0 to never prune.")
					v, err := prompt(reader, out, "  Job log retention ["+def+"]: ", def)
					if err != nil {
						return err
					}
					if err := validateRetentionInput(v); err != nil {
						return fmt.Errorf("invalid job log retention: %w", err)
					}
					cfg.Runtime.JobLogRetention = v
					return nil
				},
			},
			{
				Field:       "runtime.session_reconnect_grace",
				Kind:        "added",
				Description: "How long a session stays alive after an unexpected disconnect so you can reconnect.",
				Prompt: func(cfg *Config, reader *bufio.Reader, out io.Writer, _ bool) error {
					def := cfg.Runtime.SessionReconnectGrace
					if def == "" {
						def = DefaultSessionReconnectGrace
					}
					fmt.Fprintln(out, "  Examples: 10m, 5m, 1h.")
					v, err := prompt(reader, out, "  Session reconnect grace ["+def+"]: ", def)
					if err != nil {
						return err
					}
					if perr := ValidateSessionGrace(v); perr != nil {
						return fmt.Errorf("invalid session reconnect grace: %w", perr)
					}
					cfg.Runtime.SessionReconnectGrace = v
					return nil
				},
			},
		},
	},
	{
		// v3 → v4: the controller key algorithm gained a post-quantum option,
		// which is now the default. Existing installs re-select; choosing it
		// generates the new key and starts a key rotation (see AdjustInit and
		// App.MigrateToPostQuantumKey). Keeping the current key changes nothing.
		FromVersion: 3,
		Changes: []initChange{
			{
				Field: "crypto.algorithm",
				Kind:  "changed",
				Description: "A post-quantum controller key (ML-DSA-44 + Ed25519 hybrid) is now available and is\n" +
					"      the default. Re-select the key algorithm for this controller.",
				Prompt: func(cfg *Config, reader *bufio.Reader, out io.Writer, interactive bool) error {
					current := fleetcrypto.Algorithm(cfg.Crypto.Algorithm)
					if current.PostQuantum() {
						fmt.Fprintln(out, "  This controller already uses the post-quantum key — nothing to do.")
						return nil
					}
					fmt.Fprintf(out, "  The controller key is %s, a classical algorithm: a future quantum computer could forge it.\n", current)
					fmt.Fprintln(out, "  Choosing [1] generates a new key next to the current one and starts a key rotation:")
					fmt.Fprintln(out, "  the new key is added to every direct-mode server whose agent supports it. The current")
					fmt.Fprintln(out, "  key is kept and stays valid, so servers with an older agent keep working. Once every")
					fmt.Fprintln(out, "  server has the new key, the current one is retired from the servers automatically")
					fmt.Fprintln(out, "  (its file stays: it still protects stored secrets).")
					fmt.Fprintln(out)
					algo, err := keyChooser{reader: reader, out: out, indent: "  ", current: current, requireAnswer: true, interactive: interactive}.choose()
					if err != nil {
						return err
					}
					if algo.PostQuantum() {
						cfg.pendingPostQuantumKey = true
						return nil
					}
					fmt.Fprintf(out, "  Keeping %s. You can move to the post-quantum key later with 'fleet key migrate'.\n", algo)
					return nil
				},
			},
		},
	},
}

// ─── structural integrity check ──────────────────────────────────────────────

// structuralIssue describes a required config field that is missing or
// incorrect, independent of the migration version.
type structuralIssue struct {
	Field       string
	Description string
	// Fix is called to repair the field interactively.
	// If Fix is nil the field is auto-corrected without user input.
	Fix func(cfg *Config, reader *bufio.Reader, out io.Writer) error
}

// configStructuralIssues returns every required config field that is either
// missing or set to an invalid/inconsistent value. This runs independently of
// the version-migration table so configs that were hand-edited or very old also
// get caught.
func configStructuralIssues(cfg *Config, manager InstallManager) []structuralIssue {
	var issues []structuralIssue

	// 1. Default transport mode
	if cfg.DefaultMode == "" {
		issues = append(issues, structuralIssue{
			Field:       "default_transport_mode",
			Description: "Missing — the default transport mode was not set.",
			Fix: func(cfg *Config, reader *bufio.Reader, out io.Writer) error {
				fmt.Fprintln(out, "  [1] reverse  (agent dials the controller — works behind NAT) [default]")
				fmt.Fprintln(out, "  [2] direct   (controller SSHes into the agent)")
				fmt.Fprintln(out, "  [3] per-node (decide per server)")
				choice, err := prompt(reader, out, "  Choice [1]: ", "1")
				if err != nil {
					return err
				}
				switch choice {
				case "2":
					cfg.DefaultMode = transport.ModeDirect
				case "3":
					cfg.DefaultMode = transport.ModePerNode
				default:
					cfg.DefaultMode = transport.ModeReverse
				}
				return nil
			},
		})
	}

	// 2. Crypto algorithm
	if cfg.Crypto.Algorithm == "" {
		issues = append(issues, structuralIssue{
			Field:       "crypto.algorithm",
			Description: "Missing — key algorithm was not recorded.",
			Fix: func(cfg *Config, reader *bufio.Reader, out io.Writer) error {
				if algorithm, ok := algorithmOfKeys(cfg.ConfigDir, cfg.Crypto.PrimaryKey); ok {
					cfg.Crypto.Algorithm = string(algorithm)
					if cfg.Crypto.PrimaryKey == "" {
						cfg.Crypto.PrimaryKey = algorithm.PrimaryKeyFile()
					}
					fmt.Fprintf(out, "  Set to %s, from the controller key in %s.\n", algorithm, filepath.Join(cfg.ConfigDir, "keys"))
					return nil
				}
				fmt.Fprintln(out, "  [1] ed25519  (recommended) [default]")
				fmt.Fprintln(out, "  [2] rsa-4096 (legacy)")
				fmt.Fprintln(out, "  [3] both     (Ed25519 primary, RSA-4096 fallback)")
				choice, err := prompt(reader, out, "  Choice [1]: ", "1")
				if err != nil {
					return err
				}
				switch choice {
				case "2":
					cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmRSA4096)
					cfg.Crypto.PrimaryKey = "id_rsa4096"
				case "3":
					cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmBoth)
					cfg.Crypto.PrimaryKey = "id_ed25519"
				default:
					cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmEd25519)
					cfg.Crypto.PrimaryKey = "id_ed25519"
				}
				return nil
			},
		})
	}

	// 3. Primary key name
	if cfg.Crypto.PrimaryKey == "" {
		issues = append(issues, structuralIssue{
			Field:       "crypto.primary_key",
			Description: "Missing — auto-corrected from algorithm setting.",
			Fix: func(cfg *Config, _ *bufio.Reader, _ io.Writer) error {
				cfg.Crypto.PrimaryKey = fleetcrypto.Algorithm(cfg.Crypto.Algorithm).PrimaryKeyFile()
				return nil
			},
		})
	}

	// 4. Update channel
	if cfg.Updates.Channel == "" {
		issues = append(issues, structuralIssue{
			Field:       "updates.channel",
			Description: "Missing — defaulting to 'stable'.",
			Fix: func(cfg *Config, _ *bufio.Reader, _ io.Writer) error {
				cfg.Updates.Channel = "stable"
				return nil
			},
		})
	}

	// 5. Update policy
	if cfg.Updates.Policy == "" {
		issues = append(issues, structuralIssue{
			Field:       "updates.policy",
			Description: "Missing, or not a policy fleet knows — will be set now.",
			Fix: func(cfg *Config, reader *bufio.Reader, out io.Writer) error {
				if manager.ManagesController() {
					fmt.Fprintf(out, "  %s manages controller upgrades; this policy controls reminders and managed-agent updates.\n", manager.DisplayName())
				}
				fmt.Fprintln(out, "  [1] notify-only  (show a reminder, you apply manually) [default]")
				fmt.Fprintln(out, "  [2] auto-update  (automatically update eligible Linux managed agents)")
				fmt.Fprintln(out, "  [3] disabled     (no update checks)")
				choice, err := prompt(reader, out, "  Choice [1]: ", "1")
				if err != nil {
					return err
				}
				switch choice {
				case "2":
					cfg.Updates.Policy = update.PolicyAutoUpdate
				case "3":
					cfg.Updates.Policy = update.PolicyDisabled
				default:
					cfg.Updates.Policy = update.PolicyNotifyOnly
				}
				return nil
			},
		})
	}

	// 6. Database backend
	if cfg.Database.Backend == "" {
		issues = append(issues, structuralIssue{
			Field:       "database.backend",
			Description: "Missing — defaulting to 'sqlite'.",
			Fix: func(cfg *Config, _ *bufio.Reader, _ io.Writer) error {
				cfg.Database.Backend = store.BackendSQLite
				return nil
			},
		})
	}

	// 7. Reverse-mode controller needs a listen address.
	if (cfg.DefaultMode == transport.ModeReverse || cfg.DefaultMode == transport.ModePerNode) &&
		cfg.Runtime.ListenAddress == "" {
		issues = append(issues, structuralIssue{
			Field:       "runtime.listen_address",
			Description: "Missing — reverse-mode agents need to know where to dial the controller.",
			Fix: func(cfg *Config, reader *bufio.Reader, out io.Writer) error {
				fmt.Fprint(out, "  Controller listen address [0.0.0.0:9443]: ")
				fallback := "0.0.0.0:9443"
				if _, err := reader.Peek(1); err != nil {
					// Nobody can answer: keep the address used until now rather
					// than start listening on every interface.
					fallback = DefaultConfig(cfg.ConfigDir).Runtime.ListenAddress
				}
				addr, err := prompt(reader, out, "", fallback)
				if err != nil {
					return err
				}
				cfg.Runtime.ListenAddress = strings.TrimSpace(addr)
				return nil
			},
		})
	}

	return issues
}

// ─── public API ──────────────────────────────────────────────────────────────

// algorithmOfKeys returns the algorithm setting that matches the controller
// keys in configDir: that of primary when config.toml names it, else that of
// the strongest key there. Asking instead could record an algorithm whose key
// does not exist. ok is false when there is no key to go by.
func algorithmOfKeys(configDir, primary string) (algorithm fleetcrypto.Algorithm, ok bool) {
	has := func(name string) bool {
		info, err := os.Stat(filepath.Join(configDir, "keys", name))
		return err == nil && info.Mode().IsRegular()
	}
	ed, rsa := has(fleetcrypto.KeyFileEd25519), has(fleetcrypto.KeyFileRSA4096)
	switch {
	case has(fleetcrypto.KeyFileMLDSA44Ed25519) && (primary == "" || primary == fleetcrypto.KeyFileMLDSA44Ed25519):
		return fleetcrypto.AlgorithmMLDSA44Ed25519, true
	case ed && rsa && (primary == "" || primary == fleetcrypto.KeyFileEd25519):
		return fleetcrypto.AlgorithmBoth, true
	case ed && (primary == "" || primary == fleetcrypto.KeyFileEd25519):
		return fleetcrypto.AlgorithmEd25519, true
	case rsa && (primary == "" || primary == fleetcrypto.KeyFileRSA4096):
		return fleetcrypto.AlgorithmRSA4096, true
	}
	return "", false
}

// NeedsAdjustInit returns true when the config either has a lower InitVersion
// than the current binary OR has structural issues (missing required fields).
func NeedsAdjustInit(cfg Config) bool {
	if cfg.InitVersion < CurrentInitVersion {
		return true
	}
	manager := RuntimeInstallManager()
	return len(configStructuralIssues(&cfg, manager)) > 0
}

// AdjustInitHint returns a one-line hint to show after every command when the
// config needs attention. Returns "" when everything is up to date.
func AdjustInitHint(cfg Config) string {
	manager := RuntimeInstallManager()
	structural := configStructuralIssues(&cfg, manager)
	versionBehind := cfg.InitVersion < CurrentInitVersion

	switch {
	case versionBehind && len(structural) > 0:
		return fmt.Sprintf(
			"Config needs updates (init_version %d → %d, %d field(s) missing/incorrect). "+
				"Run 'fleet adjust-init' to fix.",
			cfg.InitVersion, CurrentInitVersion, len(structural),
		)
	case versionBehind:
		return fmt.Sprintf(
			"Config (init_version=%d) is behind this binary (init_version=%d). "+
				"Run 'fleet adjust-init' to apply changes.",
			cfg.InitVersion, CurrentInitVersion,
		)
	case len(structural) > 0:
		return fmt.Sprintf(
			"%d required config field(s) are missing or incorrect. "+
				"Run 'fleet adjust-init' to fix them.",
			len(structural),
		)
	}
	return ""
}

// AdjustInitOutcome says what AdjustInit left for its caller to do.
type AdjustInitOutcome struct {
	// StartKeyMigration is true when the operator chose the post-quantum
	// controller key. The key has been generated and the config points at it;
	// the caller must now roll it out with App.MigrateToPostQuantumKey. Until
	// that has run for every server the previous key keeps everything working.
	StartKeyMigration bool
}

// AdjustInit interactively applies every pending version migration and fixes
// every structural issue, then saves the updated config.
func AdjustInit(configDir string, in io.Reader, out io.Writer) error {
	_, err := AdjustInitWithOutcome(configDir, in, out)
	return err
}

// AdjustInitWithOutcome is AdjustInit, also reporting follow-up work. It never
// removes anything from the config directory and never touches a server.
func AdjustInitWithOutcome(configDir string, in io.Reader, out io.Writer) (AdjustInitOutcome, error) {
	var outcome AdjustInitOutcome
	err := adjustInit(configDir, in, out, &outcome)
	return outcome, err
}

// loadConfigToAdjust reads config.toml for adjust-init. Unlike LoadConfig it
// accepts a config with required settings missing, and leaves those that
// loading otherwise fills in with a default (the database backend, the listen
// address) empty, so configStructuralIssues sees what is missing. An update
// policy fleet does not know counts as missing.
func loadConfigToAdjust(path string) (Config, error) {
	cfg, unknown, err := loadConfigFile(path)
	if err != nil {
		return Config{}, err
	}
	warnUnknownConfigKeys(path, unknown)
	var written struct {
		Database struct {
			Backend store.Backend `toml:"backend"`
		} `toml:"database"`
		Runtime struct {
			ListenAddress string `toml:"listen_address"`
		} `toml:"runtime"`
	}
	if _, err := toml.DecodeFile(path, &written); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if cfg.Updates.Policy.Validate() != nil {
		cfg.Updates.Policy = ""
	}
	cfg.Database.Backend = written.Database.Backend
	cfg.Runtime.ListenAddress = written.Runtime.ListenAddress
	return cfg, nil
}

// keepAdjusted is one setting as adjust-init saves it: its own answer, unless
// another command changed the setting while adjust-init was asking.
func keepAdjusted[T comparable](loaded, adjusted, disk T) T {
	if disk != loaded {
		return disk
	}
	return adjusted
}

// mergeAdjustedConfig is the config adjust-init saves: the one on disk now
// with the settings adjust-init may change, and nothing else, taken from its
// own copy. loaded is that copy before the prompts, adjusted after them.
func mergeAdjustedConfig(loaded, adjusted, disk Config) Config {
	merged := disk
	merged.InitVersion = keepAdjusted(loaded.InitVersion, adjusted.InitVersion, disk.InitVersion)
	merged.Alias = keepAdjusted(loaded.Alias, adjusted.Alias, disk.Alias)
	merged.DefaultMode = keepAdjusted(loaded.DefaultMode, adjusted.DefaultMode, disk.DefaultMode)
	merged.Updates.Channel = keepAdjusted(loaded.Updates.Channel, adjusted.Updates.Channel, disk.Updates.Channel)
	merged.Updates.Policy = keepAdjusted(loaded.Updates.Policy, adjusted.Updates.Policy, disk.Updates.Policy)
	merged.Database.Backend = keepAdjusted(loaded.Database.Backend, adjusted.Database.Backend, disk.Database.Backend)
	merged.Runtime.ListenAddress = keepAdjusted(loaded.Runtime.ListenAddress, adjusted.Runtime.ListenAddress, disk.Runtime.ListenAddress)
	merged.Runtime.JobLogRetention = keepAdjusted(loaded.Runtime.JobLogRetention, adjusted.Runtime.JobLogRetention, disk.Runtime.JobLogRetention)
	merged.Runtime.SessionReconnectGrace = keepAdjusted(loaded.Runtime.SessionReconnectGrace, adjusted.Runtime.SessionReconnectGrace, disk.Runtime.SessionReconnectGrace)
	merged.Crypto = mergeAdjustedCrypto(loaded.Crypto, adjusted.Crypto, disk.Crypto)
	merged.pendingPostQuantumKey = adjusted.pendingPostQuantumKey
	return merged
}

func adjustInit(configDir string, in io.Reader, out io.Writer, outcome *AdjustInitOutcome) error {
	configPath := ConfigPath(configDir)
	cfg, err := loadConfigToAdjust(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	loaded := cfg
	interactive := inputIsTerminal(in)

	manager := RuntimeInstallManager()
	structural := configStructuralIssues(&cfg, manager)
	versionBehind := cfg.InitVersion < CurrentInitVersion

	if !versionBehind && len(structural) == 0 {
		// Something adjust-init does not repair may still be wrong.
		if _, err := LoadConfig(configPath); err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		fmt.Fprintln(out, "Your config is fully up to date — nothing to do.")
		return nil
	}

	reader := bufio.NewReader(in)

	fmt.Fprintln(out, "┌─────────────────────────────────────────────────────────────┐")
	fmt.Fprintln(out, "│  fleet adjust-init                                          │")
	fmt.Fprintln(out, "│  Bringing your config up to date with this fleet version.   │")
	fmt.Fprintln(out, "└─────────────────────────────────────────────────────────────┘")
	fmt.Fprintln(out)

	changed := false

	// ── Pass 1: structural integrity ────────────────────────────────────────
	if len(structural) > 0 {
		fmt.Fprintf(out, "── Structural issues (%d) ──\n\n", len(structural))
		asked := map[string]bool{}
		for len(structural) > 0 {
			issue := structural[0]
			asked[issue.Field] = true
			fmt.Fprintf(out, "  [!] %s\n", issue.Field)
			fmt.Fprintf(out, "      %s\n\n", issue.Description)
			if issue.Fix != nil {
				if err := issue.Fix(&cfg, reader, out); err != nil {
					return err
				}
				fmt.Fprintln(out)
			}
			changed = true
			// An answer can raise another one: a transport mode that needs a
			// listen address.
			structural = slices.DeleteFunc(configStructuralIssues(&cfg, manager), func(i structuralIssue) bool { return asked[i.Field] })
		}
	}

	// ── Pass 2: version-based migrations ────────────────────────────────────
	if versionBehind {
		for _, migration := range initMigrations {
			if cfg.InitVersion > migration.FromVersion {
				continue
			}
			fmt.Fprintf(out, "── init v%d → v%d ──\n\n", migration.FromVersion, migration.FromVersion+1)
			for _, ch := range migration.Changes {
				icon := "✕"
				switch ch.Kind {
				case "added":
					icon = "+"
				case "changed":
					icon = "~"
				}
				fmt.Fprintf(out, "  [%s] %s (%s)\n", icon, ch.Field, ch.Kind)
				fmt.Fprintf(out, "      %s\n\n", ch.Description)
				if ch.Prompt != nil {
					if err := ch.Prompt(&cfg, reader, out, interactive); err != nil {
						return err
					}
					fmt.Fprintln(out)
				}
				changed = true
			}
		}
		cfg.InitVersion = CurrentInitVersion
	}

	// The prompts above may have waited a long time on the operator, and a
	// key migration may have run meanwhile (`fleet key migrate`, the
	// background helper): it may have switched the controller key, or retired
	// the previous one from every agent. Any other command may have changed
	// another setting. So only the settings adjust-init asks about are written,
	// onto the config as it is on disk now, and the crypto section is never
	// written from the copy loaded before the prompts. The key switch and the
	// save happen under the key-migration lock, on the crypto section as it is
	// on disk now: an answer of "keep" leaves whatever is there, an answer of
	// "post-quantum" switches only a controller that is still classical, and
	// a structural fix of a crypto field applies only if the field is still
	// missing.
	release, err := acquireKeyMigrationLockWait(context.Background(), configDir)
	if err != nil {
		return fmt.Errorf("save the updated config (nothing was changed): %w", err)
	}
	defer release()
	disk, err := loadConfigToAdjust(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	cfg = mergeAdjustedConfig(loaded, cfg, disk)
	if cfg.Runtime.ListenAddress == "" { // direct mode: not asked about
		cfg.Runtime.ListenAddress = DefaultConfig(cfg.ConfigDir).Runtime.ListenAddress
	}

	startedHere := false
	if cfg.pendingPostQuantumKey {
		if cfg.Crypto.PostQuantumKey() {
			fmt.Fprintln(out, "The controller already uses the post-quantum key (another run switched it meanwhile).")
		} else {
			// The switch records the current key as previous_primary_key, and
			// an unfinished rotation can then be neither finished nor rolled
			// back. Checked under the lock (a rotation holds it while it runs),
			// before a key is generated; nothing is saved.
			if err := errRefusedDuringInterruptedRotation(configDir, "the switch to the post-quantum controller key"); err != nil {
				return err
			}
			generated, err := preparePostQuantumKey(configDir, &cfg)
			if err != nil {
				return fmt.Errorf("prepare the post-quantum controller key: %w", err)
			}
			if generated {
				fmt.Fprintf(out, "Generated the post-quantum controller key keys/%s.\n", cfg.Crypto.PrimaryKey)
			}
			startedHere = true
		}
		outcome.StartKeyMigration = true
	}

	if err := SaveConfig(configPath, cfg); err != nil {
		return fmt.Errorf("save updated config: %w", err)
	}
	if startedHere {
		auditKeyMigrationStart(configDir, cfg, "adjust-init")
	}

	if changed {
		fmt.Fprintln(out, "Config saved successfully.")
	}
	fmt.Fprintf(out, "init_version is now %d — all checks passed.\n", CurrentInitVersion)
	return nil
}

// mergeAdjustedCrypto is the crypto section adjust-init saves: the one on
// disk now (current), with adjust-init's own fixes of crypto fields that were
// missing when it loaded the config (loaded) applied only where they are
// still missing. adjusted is the loaded copy after the prompts and fixes.
func mergeAdjustedCrypto(loaded, adjusted, current CryptoConfig) CryptoConfig {
	merged := current
	if merged.Algorithm == "" && loaded.Algorithm == "" && adjusted.Algorithm != "" {
		merged.Algorithm = adjusted.Algorithm
		if merged.PrimaryKey == "" && loaded.PrimaryKey == "" {
			merged.PrimaryKey = adjusted.PrimaryKey
		}
	}
	if merged.PrimaryKey == "" && loaded.PrimaryKey == "" && adjusted.PrimaryKey != "" {
		merged.PrimaryKey = fleetcrypto.Algorithm(merged.Algorithm).PrimaryKeyFile()
	}
	return merged
}

// auditKeyMigrationStart records that adjust-init switched the controller to
// the post-quantum key, as a migration run does for its own switch.
func auditKeyMigrationStart(configDir string, cfg Config, trigger string) {
	operator := cfg.Operator
	if operator == "" {
		operator = localOperator()
	}
	_ = logs.NewAuditLog(filepath.Join(configDir, "logs", "_audit.log")).Append(logs.AuditEntry{
		Action:   "key.migrate.start",
		Target:   cfg.Crypto.PrimaryKey,
		Operator: operator,
		Details:  fmt.Sprintf("trigger=%s previous=%s host_key=%s", trigger, cfg.Crypto.PreviousPrimaryKey, cfg.Crypto.HostKey),
	})
}
