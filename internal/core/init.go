// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// ErrInitPassphraseUnsupported is init's refusal of a key passphrase (D15).
var ErrInitPassphraseUnsupported = errors.New("passphrase-protected controller keys are not supported yet; Fleet could not load such a key, so it could not connect to any server. Nothing was created; run init again without --passphrase")

// Initialize sets up a new config directory. config.toml, which is what makes
// a directory initialized, is written last: when any step before it fails,
// what that step needs corrected can be corrected and init run again.
func Initialize(opts InitOptions) (_ InitResult, retErr error) {
	if opts.ConfigDir == "" {
		opts.ConfigDir = DefaultConfigDir("")
	}
	// Every path written into config.toml is built from the config dir, so a
	// relative or "~/..." dir (typed at the custom-path prompt, or the default
	// when HOME is unset) is made absolute first.
	configDir, err := AbsConfigDir(opts.ConfigDir)
	if err != nil {
		return InitResult{}, err
	}
	opts.ConfigDir = configDir
	if opts.Alias == "" {
		opts.Alias = "fleet"
	}
	if opts.DefaultMode == "" {
		opts.DefaultMode = transport.ModeReverse
	}
	if opts.CryptoAlgorithm == "" {
		opts.CryptoAlgorithm = string(defaultInitAlgorithm())
	}
	if opts.UpdateChannel == "" {
		opts.UpdateChannel = "stable"
	}
	if opts.UpdatePolicy == "" {
		opts.UpdatePolicy = update.PolicyNotifyOnly
	}
	if opts.DatabaseBackend == "" {
		opts.DatabaseBackend = store.BackendSQLite
	}
	if opts.Operator == "" {
		if currentUser, err := user.Current(); err == nil {
			opts.Operator = currentUser.Username
		}
	}

	// D15: Fleet cannot load passphrase-protected controller keys yet, so an
	// install with one could never connect to a server.
	if opts.Passphrase != "" {
		return InitResult{}, ErrInitPassphraseUnsupported
	}

	configPath := ConfigPath(opts.ConfigDir)
	if _, err := os.Stat(configPath); err == nil {
		return InitResult{}, fmt.Errorf("configuration already exists at %s", configPath)
	}

	instanceID, err := generateInstanceID()
	if err != nil {
		return InitResult{}, err
	}

	cfg := DefaultConfig(opts.ConfigDir)
	cfg.Alias = opts.Alias
	cfg.InitVersion = CurrentInitVersion
	cfg.LastSeenVersion = version.Version
	cfg.InstanceID = instanceID
	cfg.DefaultMode = opts.DefaultMode
	cfg.Operator = opts.Operator
	cfg.Crypto.Algorithm = opts.CryptoAlgorithm
	cfg.Updates.Channel = opts.UpdateChannel
	cfg.Updates.Policy = opts.UpdatePolicy
	cfg.Database.Backend = opts.DatabaseBackend
	switch opts.DatabaseBackend {
	case store.BackendPostgres:
		cfg.Database.Postgres.DSN = opts.DatabaseDSN
	case store.BackendMySQL:
		cfg.Database.MySQL.DSN = opts.DatabaseDSN
	case store.BackendMariaDB:
		cfg.Database.MariaDB.DSN = opts.DatabaseDSN
	}
	cfg.Database = store.WithDefaults(cfg.Database, opts.ConfigDir)
	if opts.DefaultAgentPort > 0 {
		cfg.Runtime.DefaultAgentPort = opts.DefaultAgentPort
	}
	if opts.ListenAddress != "" {
		cfg.Runtime.ListenAddress = opts.ListenAddress
	}
	if opts.JobLogRetention != "" {
		cfg.Runtime.JobLogRetention = opts.JobLogRetention
	}
	if opts.SessionReconnectGrace != "" {
		cfg.Runtime.SessionReconnectGrace = opts.SessionReconnectGrace
	}

	algo, err := crypto.ParseAlgorithm(opts.CryptoAlgorithm)
	if err != nil {
		return InitResult{}, err
	}
	if algo.Legacy() && !opts.AcceptLegacyCrypto {
		return InitResult{}, fmt.Errorf("key algorithm %q is a legacy algorithm: it is not quantum-safe, is slower, and is kept only for old peers; pass --accept-legacy-crypto to use it anyway, or choose %s (recommended) or %s", algo, crypto.AlgorithmMLDSA44Ed25519, crypto.AlgorithmEd25519)
	}
	if algo.PostQuantum() && !crypto.PostQuantumSignaturesAvailable() {
		return InitResult{}, fmt.Errorf("key algorithm %q is not available in this build (it needs Go 1.27 or newer, outside FIPS 140 mode); choose %s", algo, crypto.AlgorithmEd25519)
	}
	cfg.Crypto.PrimaryKey = algo.PrimaryKeyFile()
	if algo.PostQuantum() {
		// Recorded explicitly so the role split is visible in config.toml.
		cfg.Crypto.HostKey = algo.HostKeyFile()
	}
	// Validate before anything is created (SaveConfig checks the same).
	if err := cfg.Validate(); err != nil {
		return InitResult{}, err
	}
	if err := EnsureLayout(opts.ConfigDir); err != nil {
		return InitResult{}, err
	}

	// The databases come first: a wrong DSN or path is the likeliest failure.
	stateStore, err := store.Open(cfg.Database, store.WorkloadState)
	if err != nil {
		return InitResult{}, err
	}
	defer stateStore.Close()
	metricsStore, err := store.Open(cfg.Database, store.WorkloadMetrics)
	if err != nil {
		return InitResult{}, err
	}
	defer metricsStore.Close()
	eventsStore, err := store.Open(cfg.Database, store.WorkloadEvents)
	if err != nil {
		return InitResult{}, err
	}
	defer eventsStore.Close()

	// GenerateKeySet never replaces a key, so a key set left behind by a
	// failed init would make every later one fail with "file exists".
	keysDir := filepath.Join(opts.ConfigDir, "keys")
	if err := crypto.GenerateKeySet(keysDir, algo, nil); err != nil {
		return InitResult{}, err
	}
	defer func() {
		if retErr == nil {
			return
		}
		for _, name := range algo.KeyFiles() {
			_ = os.Remove(filepath.Join(keysDir, name))
			_ = os.Remove(filepath.Join(keysDir, name+".pub"))
		}
	}()

	if err := os.WriteFile(filepath.Join(opts.ConfigDir, "instance.id"), []byte(instanceID+"\n"), 0o600); err != nil {
		return InitResult{}, fmt.Errorf("write instance id: %w", err)
	}

	_ = stateStore.PutState("instance_id", instanceID)
	_ = metricsStore.PutState("initialized", "true")
	_ = eventsStore.AppendEvent(time.Now().UTC(), "controller.init", fmt.Sprintf(`{"instance_id":%q}`, instanceID))

	audit := logs.NewAuditLog(filepath.Join(opts.ConfigDir, "logs", "_audit.log"))
	if err := audit.Append(logs.AuditEntry{
		Action:   "controller.init",
		Target:   opts.ConfigDir,
		Operator: opts.Operator,
		Details:  fmt.Sprintf("mode=%s channel=%s policy=%s", opts.DefaultMode, opts.UpdateChannel, opts.UpdatePolicy),
	}); err != nil {
		return InitResult{}, err
	}

	if err := SaveConfig(configPath, cfg); err != nil {
		return InitResult{}, err
	}

	if opts.Alias != "fleet" {
		_ = maybeCreateAlias(opts.ExecutablePath, opts.Alias)
	}

	keys := algo.KeyFiles()

	return InitResult{
		Config:     cfg,
		ConfigPath: configPath,
		Keys:       keys,
	}, nil
}

type initConfigChoice struct {
	Path        string
	Description string
}

// initConfigChoices returns controller-local configuration locations for a
// target operating system. It is deliberately pure so path presentation can be
// tested without running the tests on that operating system.
func initConfigChoices(goos string, env map[string]string, home string) []initConfigChoice {
	legacyDir := posixPathJoin(home, ".cenvero-fleet")
	switch goos {
	case "windows":
		legacyDir = windowsPathJoin(home, ".cenvero-fleet")
		localAppData := strings.TrimSpace(env["LOCALAPPDATA"])
		if localAppData == "" {
			localAppData = windowsPathJoin(home, "AppData", "Local")
		}
		programData := strings.TrimSpace(env["PROGRAMDATA"])
		if programData == "" {
			systemDrive := strings.TrimSpace(env["SystemDrive"])
			if systemDrive == "" {
				systemDrive = "C:"
			}
			programData = windowsPathJoin(systemDrive, "ProgramData")
		}
		return []initConfigChoice{
			{Path: windowsPathJoin(localAppData, "Cenvero Fleet"), Description: "recommended, per-user"},
			{Path: legacyDir, Description: "legacy per-user location"},
			{Path: windowsPathJoin(programData, "Cenvero Fleet"), Description: "system-wide, requires administrator"},
		}
	case "darwin":
		return []initConfigChoice{
			{Path: posixPathJoin(home, "Library", "Application Support", "Cenvero Fleet"), Description: "recommended, per-user"},
			{Path: legacyDir, Description: "legacy per-user location"},
			{Path: "/Library/Application Support/Cenvero Fleet", Description: "system-wide, requires administrator"},
		}
	default:
		return []initConfigChoice{
			{Path: legacyDir, Description: "recommended, per-user"},
			{Path: "/etc/cenvero-fleet", Description: "system-wide, requires sudo"},
			{Path: "/opt/cenvero-fleet"},
		}
	}
}

func posixPathJoin(base string, elements ...string) string {
	joined := strings.TrimRight(base, "/")
	if joined == "" && strings.HasPrefix(base, "/") {
		joined = "/"
	}
	for _, element := range elements {
		element = strings.Trim(element, "/")
		if element == "" {
			continue
		}
		switch joined {
		case "":
			joined = element
		case "/":
			joined += element
		default:
			joined += "/" + element
		}
	}
	return joined
}

func windowsPathJoin(base string, elements ...string) string {
	joined := strings.TrimRight(strings.ReplaceAll(base, "/", `\`), `\`)
	for _, element := range elements {
		element = strings.Trim(strings.ReplaceAll(element, "/", `\`), `\`)
		if element == "" {
			continue
		}
		if joined == "" {
			joined = element
		} else {
			joined += `\` + element
		}
	}
	return joined
}

func writeInitConfigChoices(out io.Writer, goos string, choices []initConfigChoice) {
	if goos != "windows" && goos != "darwin" {
		fmt.Fprintf(out, "  [1] %s              (recommended, per-user)\n", choices[0].Path)
		fmt.Fprintln(out, "  [2] /etc/cenvero-fleet            (system-wide, requires sudo)")
		fmt.Fprintln(out, "  [3] /opt/cenvero-fleet")
		fmt.Fprintln(out, "  [4] Custom path")
		return
	}
	for i, choice := range choices {
		fmt.Fprintf(out, "  [%d] %s  (%s)\n", i+1, choice.Path, choice.Description)
	}
	fmt.Fprintln(out, "  [4] Custom path")
}

// RunInitInteractive runs the init wizard.
func RunInitInteractive(in io.Reader, out io.Writer, executablePath string) (InitResult, error) {
	return RunInitInteractiveAt(in, out, executablePath, "")
}

// RunInitInteractiveAt is RunInitInteractive with the config directory already
// chosen, so step 1 is not asked. An empty presetDir asks.
func RunInitInteractiveAt(in io.Reader, out io.Writer, executablePath, presetDir string) (InitResult, error) {
	reader := bufio.NewReader(in)
	home, _ := os.UserHomeDir()
	env := map[string]string{
		"LOCALAPPDATA": os.Getenv("LOCALAPPDATA"),
		"PROGRAMDATA":  os.Getenv("PROGRAMDATA"),
		"SystemDrive":  os.Getenv("SystemDrive"),
	}
	configChoices := initConfigChoices(runtime.GOOS, env, home)
	defaultDir := configChoices[0].Path

	fmt.Fprintln(out, "┌─────────────────────────────────────────────────────────────┐")
	fmt.Fprintln(out, "│  Welcome to Cenvero Fleet v1.0                              │")
	fmt.Fprintln(out, "│  Command your fleet.                                        │")
	fmt.Fprintln(out, "│  https://fleet.cenvero.org                                  │")
	fmt.Fprintln(out, "└─────────────────────────────────────────────────────────────┘")
	fmt.Fprintln(out)

	fmt.Fprintln(out, "Step 1 of 7 — Configuration directory")
	fmt.Fprintln(out, "─────────────────────────────────────")
	configDir := presetDir
	if configDir != "" {
		fmt.Fprintf(out, "  %s\n", configDir)
	} else {
		writeInitConfigChoices(out, runtime.GOOS, configChoices)
		choice, err := prompt(reader, out, "  Choice [1]: ", "1")
		if err != nil {
			return InitResult{}, err
		}
		configDir = defaultDir
		switch choice {
		case "2", "3":
			index, _ := strconv.Atoi(choice)
			configDir = configChoices[index-1].Path
		case "4":
			configDir, err = prompt(reader, out, "  Custom path: ", defaultDir)
			if err != nil {
				return InitResult{}, err
			}
		}
	}
	// A relative or "~/..." answer is resolved now, so everything after this
	// (and config.toml) uses the directory the operator meant.
	configDir, err := AbsConfigDir(configDir)
	if err != nil {
		return InitResult{}, err
	}

	alias := "fleet"

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Step 2 of 7 — Default transport mode")
	fmt.Fprintln(out, "─────────────────────────────────────")
	fmt.Fprintln(out, "  [1] Reverse mode (agent connects to you — works behind NAT)")
	fmt.Fprintln(out, "  [2] Direct mode  (you SSH into the agent — agent must be reachable)")
	fmt.Fprintln(out, "  [3] Decide per server (no default)")
	modeChoice, err := prompt(reader, out, "  Choice [1]: ", "1")
	if err != nil {
		return InitResult{}, err
	}
	mode := transport.ModeReverse
	if modeChoice == "2" {
		mode = transport.ModeDirect
	}
	if modeChoice == "3" {
		mode = transport.ModePerNode
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Step 3 of 7 — Networking")
	fmt.Fprintln(out, "─────────────────────────────────────")
	defaultAgentPort := 0
	listenAddress := ""
	if mode == transport.ModeDirect || mode == transport.ModePerNode {
		fmt.Fprintln(out, "  Direct mode: the agent exposes an SSH port so this controller can connect.")
		agentPortStr, err := prompt(reader, out, "  Default agent SSH port [2222]: ", "2222")
		if err != nil {
			return InitResult{}, err
		}
		p, err := strconv.Atoi(strings.TrimSpace(agentPortStr))
		if err != nil || p < 1 || p > 65535 {
			return InitResult{}, fmt.Errorf("invalid agent port %q", agentPortStr)
		}
		defaultAgentPort = p
	}
	if mode == transport.ModeReverse || mode == transport.ModePerNode {
		fmt.Fprintln(out, "  Reverse mode: agents dial this controller — it must have a reachable static IP.")
		fmt.Fprintln(out, "  Use 0.0.0.0 to listen on all interfaces, or set a specific IP.")
		listenAddress, err = prompt(reader, out, "  Controller listen address [0.0.0.0:9443]: ", "0.0.0.0:9443")
		if err != nil {
			return InitResult{}, err
		}
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Step 4 of 7 — Cryptography")
	fmt.Fprintln(out, "─────────────────────────────────────")
	fmt.Fprintln(out, "  Controller key algorithm (sessions always use post-quantum key exchange):")
	chosenAlgo, err := keyChooser{reader: reader, out: out, indent: "    "}.choose()
	if err != nil {
		return InitResult{}, err
	}
	algo := string(chosenAlgo)

	channel := "stable"
	policy := update.PolicyNotifyOnly
	manager := DetectInstallManager(executablePath)
	if manager.ManagesController() {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Step 5 of 7 — Update policy")
		fmt.Fprintln(out, "─────────────────────────────────────")
		fmt.Fprintf(out, "  %s install detected — %s owns controller upgrades.\n", manager.DisplayName(), manager.DisplayName())
		fmt.Fprintf(out, "  Controller upgrade command: %s\n", manager.UpgradeCommand())
		fmt.Fprintln(out, "  Fleet's auto-update policy applies only to eligible managed agents (currently Linux).")
		fmt.Fprintln(out)
		fmt.Fprintln(out, "    [1] Notify only  (show controller and agent update reminders)")
		fmt.Fprintln(out, "    [2] Auto-update  (automatically update eligible Linux managed agents)")
		fmt.Fprintln(out, "    [3] Disabled     (no update checks)")
		policyChoice, err := prompt(reader, out, "  Choice [1]: ", "1")
		if err != nil {
			return InitResult{}, err
		}
		switch policyChoice {
		case "2":
			policy = update.PolicyAutoUpdate
		case "3":
			policy = update.PolicyDisabled
		}
	} else {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Step 5 of 7 — Update channel & policy")
		fmt.Fprintln(out, "─────────────────────────────────────")
		fmt.Fprintln(out, "  Channel:")
		fmt.Fprintln(out, "    [1] stable (recommended)")
		fmt.Fprintln(out, "    [2] beta   (early features)")
		channelChoice, err := prompt(reader, out, "  Choice [1]: ", "1")
		if err != nil {
			return InitResult{}, err
		}
		if channelChoice == "2" {
			channel = "beta"
		}
		fmt.Fprintln(out, "  Policy:")
		fmt.Fprintln(out, "    [1] Auto-update  (automatically update eligible Linux managed agents)")
		fmt.Fprintln(out, "    [2] Notify only  (tell you when an update is available, you apply it)")
		fmt.Fprintln(out, "    [3] Disabled     (no update checks)")
		policyChoice, err := prompt(reader, out, "  Choice [2]: ", "2")
		if err != nil {
			return InitResult{}, err
		}
		switch policyChoice {
		case "1":
			policy = update.PolicyAutoUpdate
		case "3":
			policy = update.PolicyDisabled
		}
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Step 6 of 7 — Database backend")
	fmt.Fprintln(out, "─────────────────────────────────────")
	fmt.Fprintln(out, "  [1] SQLite   (recommended, separate local files)")
	fmt.Fprintln(out, "  [2] PostgreSQL")
	fmt.Fprintln(out, "  [3] MySQL")
	fmt.Fprintln(out, "  [4] MariaDB")
	backendChoice, err := prompt(reader, out, "  Choice [1]: ", "1")
	if err != nil {
		return InitResult{}, err
	}
	backend := store.BackendSQLite
	dsn := ""
	switch backendChoice {
	case "2":
		backend = store.BackendPostgres
	case "3":
		backend = store.BackendMySQL
	case "4":
		backend = store.BackendMariaDB
	}
	if backend != store.BackendSQLite {
		dsn, err = prompt(reader, out, "  DSN: ", "")
		if err != nil {
			return InitResult{}, err
		}
		if dsn == "" {
			return InitResult{}, fmt.Errorf("dsn is required for %s", backend)
		}
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Step 7 of 7 — Retention & sessions")
	fmt.Fprintln(out, "─────────────────────────────────────")
	fmt.Fprintln(out, "  How long should detached job logs be kept before they're auto-deleted")
	fmt.Fprintln(out, "  (on the controller AND on each server)?")
	fmt.Fprintln(out, "  Examples: 7d, 30d, 90d, 12h — or 0 to never prune.")
	jobLogRetention, err := prompt(reader, out, "  Job log retention ["+DefaultJobLogRetention+"]: ", DefaultJobLogRetention)
	if err != nil {
		return InitResult{}, err
	}
	if err := validateRetentionInput(jobLogRetention); err != nil {
		return InitResult{}, fmt.Errorf("invalid job log retention: %w", err)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  If a connection drops unexpectedly (internet gone, crash), how long")
	fmt.Fprintln(out, "  should a session stay alive on the server so you can reconnect?")
	fmt.Fprintln(out, "  Examples: 10m, 5m, 1h.")
	sessionGrace, err := prompt(reader, out, "  Session reconnect grace ["+DefaultSessionReconnectGrace+"]: ", DefaultSessionReconnectGrace)
	if err != nil {
		return InitResult{}, err
	}
	if _, perr := ParseFlexDuration(sessionGrace); perr != nil {
		return InitResult{}, fmt.Errorf("invalid session reconnect grace: %w", perr)
	}

	result, err := Initialize(InitOptions{
		ConfigDir:             configDir,
		Alias:                 alias,
		DefaultMode:           mode,
		CryptoAlgorithm:       algo,
		AcceptLegacyCrypto:    chosenAlgo.Legacy(), // confirmed three times in the chooser
		UpdateChannel:         channel,
		UpdatePolicy:          policy,
		DatabaseBackend:       backend,
		DatabaseDSN:           dsn,
		ExecutablePath:        executablePath,
		DefaultAgentPort:      defaultAgentPort,
		ListenAddress:         listenAddress,
		JobLogRetention:       jobLogRetention,
		SessionReconnectGrace: sessionGrace,
	})
	if err != nil {
		return InitResult{}, err
	}
	if err := SaveActiveConfigDir(result.Config.ConfigDir); err != nil {
		return result, fmt.Errorf("save active config directory: %w", err)
	}
	return result, nil
}

// validateRetentionInput accepts the disabled sentinels ("0"/"off"/"never"/
// "disabled") or any value ParseFlexDuration understands.
func validateRetentionInput(v string) error {
	return ValidateRetention(v)
}

// defaultInitAlgorithm is the key algorithm of a new install that names none:
// the post-quantum hybrid, or Ed25519 in a build that cannot create it.
func defaultInitAlgorithm() crypto.Algorithm {
	if crypto.PostQuantumSignaturesAvailable() {
		return crypto.DefaultAlgorithm
	}
	return crypto.AlgorithmEd25519
}

func prompt(reader *bufio.Reader, out io.Writer, label, fallback string) (string, error) {
	fmt.Fprint(out, label)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		line = fallback
	}
	return line, nil
}

func generateInstanceID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate instance id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func maybeCreateAlias(executablePath, alias string) error {
	if executablePath == "" {
		return nil
	}
	if _, err := os.Stat(executablePath); err != nil {
		return err
	}
	targetDir := filepath.Dir(executablePath)
	linkPath := filepath.Join(targetDir, alias)
	if _, err := os.Lstat(linkPath); err == nil {
		return nil
	}
	return os.Symlink(executablePath, linkPath)
}
