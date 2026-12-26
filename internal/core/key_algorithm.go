// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// This file holds what the controller key algorithm decides: which key file
// plays which role, and the chooser the init wizard and the re-select path
// (`fleet adjust-init`, `fleet key migrate`) share.

// hostKeyName is the key file the controller presents as its SSH host key to
// reverse-mode agents. See CryptoConfig.HostKey.
func (c CryptoConfig) hostKeyName() string {
	if c.HostKey != "" {
		return c.HostKey
	}
	if c.PrimaryKey == fleetcrypto.KeyFileMLDSA44Ed25519 {
		return fleetcrypto.KeyFileEd25519
	}
	return c.PrimaryKey
}

// PostQuantumKey reports whether the controller authenticates to direct-mode
// agents with a post-quantum key.
func (c CryptoConfig) PostQuantumKey() bool {
	return fleetcrypto.Algorithm(c.Algorithm).PostQuantum()
}

// currentDiskCrypto returns the crypto section of config.toml as it is on
// disk now, re-reading the file only when it was replaced or changed. A
// long-running process (the daemon) keeps the config it started with, while
// another process (`fleet key migrate`, the background helper) may since have
// moved the controller to a new key or retired the previous one; the keys
// this process offers and installs must follow, or it would lock itself out
// of every direct-mode server until restarted. ok is false when the file
// cannot be read.
func (a *App) currentDiskCrypto() (CryptoConfig, bool) {
	cfg, ok := a.diskConfigNow()
	return cfg.Crypto, ok
}

// liveConfig is the configuration for what a setting decides anew each time. In
// the daemon it is config.toml as it is now, so that a change counts at once;
// everywhere else, and when the file cannot be read, the one this App was opened
// with.
func (a *App) liveConfig() Config {
	if _, daemon := daemonApps.Load(a); daemon {
		if cfg, ok := a.diskConfigNow(); ok {
			return cfg
		}
	}
	return a.Config
}

// diskConfigNow reads config.toml when it was changed since the last time.
func (a *App) diskConfigNow() (Config, bool) {
	if a.ConfigDir == "" {
		return Config{}, false
	}
	path := ConfigPath(a.ConfigDir)
	info, err := fsx.StatPinned(path)
	if err != nil {
		return Config{}, false
	}
	a.diskCryptoMu.Lock()
	defer a.diskCryptoMu.Unlock()
	if cached := a.diskCryptoFile; cached != nil && os.SameFile(cached, info) &&
		cached.ModTime().Equal(info.ModTime()) && cached.Size() == info.Size() {
		return a.diskConfig, true
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return Config{}, false
	}
	a.diskCryptoFile, a.diskConfig = info, cfg
	return cfg, true
}

// serverFallbackKeyPaths lists the keys offered to a direct-mode server after
// its normal key, in the same handshake: the previous controller key while
// the fleet is being moved to a new key algorithm, and the keys config.toml
// names now when they differ from the ones this process was started with
// (see currentDiskCrypto). A server with its own key_path never gets one.
func (a *App) serverFallbackKeyPaths(server ServerRecord) []string {
	if server.KeyPath != "" {
		return nil
	}
	// config.toml as it is now decides which previous key is still in use: a
	// previous key this process remembers but another process has retired
	// since is no longer authorized anywhere, so it is not offered.
	candidates := []string{a.Config.Crypto.PreviousPrimaryKey}
	if disk, ok := a.currentDiskCrypto(); ok {
		candidates = []string{disk.PrimaryKey, disk.PreviousPrimaryKey}
	}
	seen := map[string]bool{"": true, a.Config.Crypto.PrimaryKey: true}
	var paths []string
	for _, name := range candidates {
		if seen[name] {
			continue
		}
		seen[name] = true
		path := filepath.Join(a.ConfigDir, "keys", name)
		if _, err := os.Stat(path); err != nil {
			// The primary key must still get its chance if a fallback key
			// was removed by hand.
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// controllerAuthorizedKeys is the authorized_keys content installed on a
// direct-mode agent: the controller's primary public key and, while a move to
// a new key algorithm is in progress, the previous one after it. The second
// line keeps a freshly installed agent reachable even if its binary turns out
// to be too old to read the new key type; an agent skips a line it cannot
// parse when it authenticates a connection. The key names come from
// config.toml as it is now (see currentDiskCrypto), so a long-running process
// never installs a key that has since been retired.
func (a *App) controllerAuthorizedKeys() ([]byte, error) {
	cc := a.Config.Crypto
	if disk, ok := a.currentDiskCrypto(); ok {
		cc = disk
	}
	return authorizedKeysFor(filepath.Join(a.ConfigDir, "keys"), cc, false)
}

// authorizedKeysFor builds the authorized_keys content for cc: the primary
// public key, then the previous one while a move is in progress. With
// requirePrevious a previous key whose .pub is missing is an error instead of
// being left out: an agent install must never get the primary line alone when
// it was meant to get a key it can always read next to it.
func authorizedKeysFor(keysDir string, cc CryptoConfig, requirePrevious bool) ([]byte, error) {
	primary, err := os.ReadFile(filepath.Join(keysDir, cc.PrimaryKey+".pub")) // #nosec G304 -- fixed controller public key beneath the config dir
	if err != nil {
		return nil, err
	}
	previous := cc.PreviousPrimaryKey
	if previous == "" || previous == cc.PrimaryKey {
		return primary, nil
	}
	old, err := os.ReadFile(filepath.Join(keysDir, previous+".pub")) // #nosec G304 -- fixed controller public key beneath the config dir
	if err != nil {
		if os.IsNotExist(err) && !requirePrevious {
			return primary, nil
		}
		return nil, err
	}
	out := append(bytes.TrimSpace(primary), '\n')
	out = append(out, bytes.TrimSpace(old)...)
	return append(out, '\n'), nil
}

// primaryKeyIsPostQuantum reports whether the controller authenticates to
// direct-mode agents with the hybrid key, by algorithm or by key file name (a
// hand-edited config may have one without the other).
func primaryKeyIsPostQuantum(cc CryptoConfig) bool {
	return cc.PostQuantumKey() || cc.PrimaryKey == fleetcrypto.KeyFileMLDSA44Ed25519
}

// controllerKeyType is the SSH key type a controller key file of this name
// holds, or "" for a name this package does not generate.
func controllerKeyType(name string) string {
	switch name {
	case fleetcrypto.KeyFileMLDSA44Ed25519:
		return ssh.KeyAlgoMLDSA44Ed25519
	case fleetcrypto.KeyFileEd25519:
		return ssh.KeyAlgoED25519
	case fleetcrypto.KeyFileRSA4096:
		return ssh.KeyAlgoRSA
	}
	return ""
}

// readPublicKey parses the first key of an authorized_keys-format file.
func readPublicKey(path string) (ssh.PublicKey, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- controller or server key file chosen by the operator's config
	if err != nil {
		return nil, err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return nil, fmt.Errorf("parse public key %s: %w", path, err)
	}
	return key, nil
}

// sameKeyFile reports whether two key paths name the same file: the same
// path once made absolute and cleaned, or the same file on disk (a symlink or
// hard link to it).
func sameKeyFile(x, y string) bool {
	if x == "" || y == "" {
		return false
	}
	if x == y {
		return true
	}
	ax, errX := filepath.Abs(x)
	ay, errY := filepath.Abs(y)
	if errX == nil && errY == nil && ax == ay {
		return true
	}
	ix, errX := os.Stat(x)
	iy, errY := os.Stat(y)
	return errX == nil && errY == nil && os.SameFile(ix, iy)
}

// keyFileIdentity is the public key a private key file holds, marshalled, or
// "" when it cannot be loaded.
func keyFileIdentity(path string) string {
	signer, err := fleetcrypto.LoadPrivateKeySigner(path, nil)
	if err != nil {
		return ""
	}
	return string(signer.PublicKey().Marshal())
}

// sameControllerKey reports whether keyPath is the controller key at
// controllerKeyPath: the same file (see sameKeyFile) or a copy of it (the
// same public key).
func sameControllerKey(keyPath, controllerKeyPath string) bool {
	if sameKeyFile(keyPath, controllerKeyPath) {
		return true
	}
	if keyPath == "" || controllerKeyPath == "" {
		return false
	}
	id := keyFileIdentity(keyPath)
	return id != "" && id == keyFileIdentity(controllerKeyPath)
}

// previousKeyIsPrimary reports whether cc's previous key is the primary key
// itself, by name, by file or by public key. Retiring such a "previous" key
// would remove the controller's only key from every agent.
func previousKeyIsPrimary(keysDir string, cc CryptoConfig) bool {
	if cc.PreviousPrimaryKey == "" {
		return false
	}
	previous := filepath.Join(keysDir, cc.PreviousPrimaryKey)
	primary := filepath.Join(keysDir, cc.PrimaryKey)
	if cc.PreviousPrimaryKey == cc.PrimaryKey || sameKeyFile(previous, primary) {
		return true
	}
	oldPub, errOld := readPublicKey(previous + ".pub")
	newPub, errNew := readPublicKey(primary + ".pub")
	if errOld == nil && errNew == nil && bytes.Equal(oldPub.Marshal(), newPub.Marshal()) {
		return true
	}
	id := keyFileIdentity(previous)
	return id != "" && id == keyFileIdentity(primary)
}

// errPreviousKeyIsPrimary is the refusal for a config whose previous key is
// the primary key itself.
func errPreviousKeyIsPrimary(cc CryptoConfig) error {
	return fmt.Errorf("refused, nothing was changed: crypto.previous_primary_key (%q) is the same key as crypto.primary_key (%q), so retiring it would remove the controller's only key from every server; clear previous_primary_key in config.toml", cc.PreviousPrimaryKey, cc.PrimaryKey)
}

// classicalBridgeKey is the name of the classical controller key a
// direct-mode agent can always read, installed next to a post-quantum
// primary key on a new agent: the previous key while a move is in progress,
// otherwise the reverse-mode host key (Ed25519 on a post-quantum install).
// It is "" when the primary key is classical (every agent reads it) or no
// such key is named.
func classicalBridgeKey(cc CryptoConfig) string {
	if !primaryKeyIsPostQuantum(cc) {
		return ""
	}
	for _, name := range []string{cc.PreviousPrimaryKey, cc.hostKeyName()} {
		if name != "" && name != cc.PrimaryKey && name != fleetcrypto.KeyFileMLDSA44Ed25519 {
			return name
		}
	}
	return ""
}

// checkClassicalKeyFile proves keys/<name> is a usable classical key pair:
// the private key exists and its public key parses as a classical type.
func checkClassicalKeyFile(keysDir, name string) error {
	if _, err := os.Stat(filepath.Join(keysDir, name)); err != nil {
		return err
	}
	pub, err := readPublicKey(filepath.Join(keysDir, name+".pub"))
	if err != nil {
		return err
	}
	if pub.Type() == ssh.KeyAlgoMLDSA44Ed25519 {
		return fmt.Errorf("keys/%s is a post-quantum key", name)
	}
	return nil
}

// loginFallbackKeyPaths lists the controller keys offered, after loginKeyPath,
// to a target's own sshd for a bootstrap, install or teardown login with the
// controller's key. A stock sshd may not accept the hybrid post-quantum key
// type, so when loginKeyPath is the post-quantum primary key the classical
// controller keys (the previous key, the Ed25519 host key) are offered too,
// in the same handshake. A login key of the operator's own gets nothing.
func (a *App) loginFallbackKeyPaths(loginKeyPath string) []string {
	if loginKeyPath == "" {
		return nil
	}
	keysDir := filepath.Join(a.ConfigDir, "keys")
	configs := []CryptoConfig{a.Config.Crypto}
	if disk, ok := a.currentDiskCrypto(); ok {
		configs = append(configs, disk)
	}
	var paths []string
	seen := map[string]bool{}
	for _, cc := range configs {
		if !primaryKeyIsPostQuantum(cc) || !sameKeyFile(loginKeyPath, filepath.Join(keysDir, cc.PrimaryKey)) {
			continue
		}
		for _, name := range []string{cc.PreviousPrimaryKey, cc.hostKeyName()} {
			if name == "" || name == cc.PrimaryKey || seen[name] {
				continue
			}
			seen[name] = true
			if checkClassicalKeyFile(keysDir, name) != nil {
				continue
			}
			path := filepath.Join(keysDir, name)
			if !sameKeyFile(path, loginKeyPath) {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// agentInstallKeys is what an agent install puts into the new agent's
// authorized_keys.
type agentInstallKeys struct {
	// Content is the authorized_keys file.
	Content []byte
	// primary and bridge are the post-quantum primary key and the classical
	// key installed next to it ("" when the primary key is classical).
	primary, bridge string
}

// prepareAgentInstallKeys decides the authorized_keys content for a new
// agent. direct says the agent will be reached in direct mode, so the
// controller must be able to log in to it.
//
// The binary that ends up on the target (a local build, a fleet-agent found
// on PATH, a FIPS-only build) may be too old to read the hybrid post-quantum
// key type, and an agent skips a line it cannot parse: given the hybrid line
// alone it would authorize nothing and lock the controller out. So when the
// primary key is post-quantum the file always holds a classical key next to
// it — the previous key while a move is in progress, otherwise the Ed25519
// host key — and, for a direct-mode agent, that key is recorded as
// crypto.previous_primary_key. The controller then offers it to direct-mode
// agents after the primary key, and the ordinary migration takes over: a run
// (`fleet key migrate`, or the background helper hourly) proves which servers
// accept the post-quantum key alone, gives it to capable agents that do not,
// and retires the classical key from every agent once every server has the
// post-quantum one. The decision is made under the key-migration lock; the
// install itself runs without it (it can take minutes, or wait on a prompt),
// and keepAgentInstallBridgeKey re-asserts the record afterwards.
func (a *App) prepareAgentInstallKeys(ctx context.Context, direct bool) (*agentInstallKeys, error) {
	release, err := acquireKeyMigrationLockWait(ctx, a.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("an agent install changes which controller keys are authorized: %w", err)
	}
	defer release()
	path := ConfigPath(a.ConfigDir)
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	keysDir := filepath.Join(a.ConfigDir, "keys")
	cc := cfg.Crypto
	keys := &agentInstallKeys{}
	if primaryKeyIsPostQuantum(cc) {
		// A direct-mode agent gets a classical key that is recorded as
		// previous_primary_key and that a rotation would replace (it is the
		// host key); with a rotation unfinished, that leaves a state the
		// rotation may not be able to resume from. So the install is refused
		// here, before anything reaches the target. A classical controller
		// needs no bridge key: a rotation adopts a server installed meanwhile.
		if direct {
			if err := errRefusedDuringInterruptedRotation(a.ConfigDir, "installing a direct-mode agent on a post-quantum controller"); err != nil {
				return nil, err
			}
		}
		bridge := classicalBridgeKey(cc)
		if bridge == "" {
			return nil, errors.New("no classical controller key is configured to install next to the post-quantum key; an agent that cannot read ssh-mldsa44-ed25519 keys would be locked out, so nothing was installed")
		}
		if err := checkClassicalKeyFile(keysDir, bridge); err != nil {
			return nil, fmt.Errorf("the classical controller key %s cannot be installed next to the post-quantum key (an agent that cannot read ssh-mldsa44-ed25519 keys would be locked out), so nothing was installed: %w", bridge, err)
		}
		keys.primary, keys.bridge = cc.PrimaryKey, bridge
		if cc.PreviousPrimaryKey == "" {
			if direct {
				if err := a.recordInstallBridgeKey(path, cfg, bridge); err != nil {
					return nil, err
				}
			}
			cc.PreviousPrimaryKey = bridge
		}
	}
	keys.Content, err = authorizedKeysFor(keysDir, cc, keys.bridge != "")
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// recordInstallBridgeKey saves bridge as the previous key; the caller holds
// the key-migration lock and loaded cfg under it.
func (a *App) recordInstallBridgeKey(path string, cfg Config, bridge string) error {
	cfg.Crypto.PreviousPrimaryKey = bridge
	if err := SaveConfig(path, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.migrate.start",
		Target:   cfg.Crypto.PrimaryKey,
		Operator: a.operator(),
		Details:  fmt.Sprintf("trigger=agent-install previous=%s (installed next to the post-quantum key until the agent is proven to accept it alone)", bridge),
	})
	return nil
}

// keepAgentInstallBridgeKey runs after a direct-mode agent install (whether
// or not it reported success: the target may hold the new agent either way).
// A retirement that ran while the install did may have checked the server's
// previous agent, found it on the post-quantum key, and stopped offering the
// classical key the new agent was just given; if the new binary cannot read
// the post-quantum key, that would lock it out. So, with the same primary key
// still configured and no previous key, the classical key is recorded again,
// and the next migration run retires it once the agent is proven to accept
// the post-quantum key alone. This runs after the install, so it records the
// key even if a rotation was left unfinished meanwhile (refusing could lock
// the new agent out); `fleet key rotate` resumes across such a record as long
// as the resume leaves the key file as it is (see planRotationResume).
func (a *App) keepAgentInstallBridgeKey(ctx context.Context, keys *agentInstallKeys) error {
	if keys == nil || keys.bridge == "" {
		return nil
	}
	release, err := acquireKeyMigrationLockWait(ctx, a.ConfigDir)
	if err != nil {
		return fmt.Errorf("record the classical controller key installed on the agent: %w", err)
	}
	defer release()
	path := ConfigPath(a.ConfigDir)
	cfg, err := LoadConfig(path)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if cfg.Crypto.PrimaryKey != keys.primary || cfg.Crypto.PreviousPrimaryKey != "" {
		return nil
	}
	return a.recordInstallBridgeKey(path, cfg, keys.bridge)
}

// ensureControllerKeyFile makes sure the named controller key pair exists in
// keysDir, generating it when it does not. An existing private key is never
// replaced: it is loaded to prove it is usable and of the type its name
// promises, and its .pub is rewritten only if missing (a run interrupted
// between the two files); a .pub that names another key is refused. generated
// says whether a new key was made. Callers hold the key-migration lock (or
// own the config dir outright, as init does).
func ensureControllerKeyFile(keysDir, name string) (generated bool, err error) {
	privPath := filepath.Join(keysDir, name)
	if _, statErr := os.Lstat(privPath); statErr == nil {
		signer, err := fleetcrypto.LoadPrivateKeySigner(privPath, nil)
		if err != nil {
			return false, fmt.Errorf("the existing key %s cannot be used: %w", privPath, err)
		}
		if want := controllerKeyType(name); want != "" && signer.PublicKey().Type() != want {
			return false, fmt.Errorf("the existing key %s is a %s key, not %s; move it away and run this again", privPath, signer.PublicKey().Type(), want)
		}
		pubPath := privPath + ".pub"
		if _, err := os.Stat(pubPath); os.IsNotExist(err) {
			if err := os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o644); err != nil { // #nosec G306 -- public key is intentionally world-readable
				return false, fmt.Errorf("write public key %s: %w", pubPath, err)
			}
		} else if pub, err := readPublicKey(pubPath); err != nil {
			return false, fmt.Errorf("the existing public key %s cannot be used: %w", pubPath, err)
		} else if !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
			return false, fmt.Errorf("the existing public key %s does not belong to %s; move it away and run this again", pubPath, privPath)
		}
		return false, nil
	} else if !os.IsNotExist(statErr) {
		return false, statErr
	}
	// A .pub without its private key is a leftover; the exclusive key writer
	// would refuse to replace it.
	_ = os.Remove(privPath + ".pub")
	if err := fleetcrypto.GenerateKeyFile(keysDir, name, nil); err != nil {
		return false, err
	}
	return true, nil
}

// preparePostQuantumKey does the local half of moving a controller to the
// hybrid post-quantum key: it makes sure the new key exists and points cfg at
// it, keeping the current key as the reverse-mode host key and as the
// previous key that agents still accept. It never touches a server, never
// removes a key, and is safe to repeat. The caller holds the key-migration
// lock and saves cfg.
//
// The previous key is never set to the new key itself: a config whose
// primary key already is the post-quantum key (an algorithm edited back by
// hand) only gets its algorithm corrected, so a later retirement cannot
// remove the controller's only key from the agents.
func preparePostQuantumKey(configDir string, cfg *Config) (generated bool, err error) {
	if cfg.Crypto.PostQuantumKey() {
		return false, nil
	}
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		return false, errors.New("this build cannot create ssh-mldsa44-ed25519 keys (it needs Go 1.27 or newer, outside FIPS 140 mode)")
	}
	if cfg.Crypto.PrimaryKey == "" {
		return false, errors.New("crypto.primary_key is not set; run 'fleet adjust-init' first")
	}
	keysDir := filepath.Join(configDir, "keys")
	generated, err = ensureControllerKeyFile(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	if err != nil {
		return false, err
	}
	current := cfg.Crypto.PrimaryKey
	alreadyPrimary := current == fleetcrypto.KeyFileMLDSA44Ed25519 ||
		sameControllerKey(filepath.Join(keysDir, current), filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519))
	if alreadyPrimary {
		if cfg.Crypto.PreviousPrimaryKey == current || cfg.Crypto.PreviousPrimaryKey == fleetcrypto.KeyFileMLDSA44Ed25519 {
			cfg.Crypto.PreviousPrimaryKey = ""
		}
	} else {
		// Order matters: the host key is read from the still-classical config.
		cfg.Crypto.HostKey = cfg.Crypto.hostKeyName()
		cfg.Crypto.PreviousPrimaryKey = current
	}
	cfg.Crypto.PrimaryKey = fleetcrypto.KeyFileMLDSA44Ed25519
	cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmMLDSA44Ed25519)
	return generated, nil
}

// ─── chooser ─────────────────────────────────────────────────────────────────

// errNoKeyChoice means the input ended before a key algorithm was chosen.
var errNoKeyChoice = errors.New("no key algorithm was chosen (input ended); nothing was changed")

// errKeyChoiceNotInteractive means an empty answer came from input that is
// not a terminal, where it is not taken as the default: a script feeding
// blank lines to accept defaults must not start a key rotation.
var errKeyChoiceNotInteractive = errors.New("no key algorithm was chosen: the input is not a terminal, so an empty answer does not select the default; answer 1 or 2 explicitly (or use 'fleet key migrate --yes'); nothing was changed")

// inputIsTerminal reports whether in is an interactive terminal. Tests
// replace it.
var inputIsTerminal = func(in io.Reader) bool {
	file, ok := in.(*os.File)
	return ok && term.IsTerminal(int(file.Fd())) // #nosec G115 -- a file descriptor fits in int
}

type keyChooser struct {
	reader *bufio.Reader
	out    io.Writer
	// indent prefixes every line the chooser prints.
	indent string
	// current is the algorithm an existing install uses ("" in the wizard).
	// It is marked in the list, and only it or the post-quantum algorithm can
	// be chosen: any other change would need a key swap this release does not
	// perform.
	current fleetcrypto.Algorithm
	// requireAnswer makes input that ends without an answer an error instead
	// of the default. It is set wherever a choice starts a key rotation.
	requireAnswer bool
	// interactive says the input is a terminal. With requireAnswer, an empty
	// line selects the default only there; elsewhere it is an error.
	interactive bool
}

// readLine prints label and reads one line. eof is true when the input ended
// and the line is empty.
func (k keyChooser) readLine(label string) (line string, eof bool, err error) {
	fmt.Fprint(k.out, k.indent+label)
	line, err = k.reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", false, err
	}
	line = strings.TrimSpace(line)
	return line, err == io.EOF && line == "", nil
}

// confirm asks a yes/no question whose default — an empty line, the end of
// input, anything but an explicit yes — is no.
func (k keyChooser) confirm(question string) (bool, error) {
	line, _, err := k.readLine(question + " [y/N]: ")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(line) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

func (k keyChooser) mark(algo fleetcrypto.Algorithm) string {
	if k.current != "" && k.current == algo {
		return "  [current]"
	}
	return ""
}

// choose shows the numbered key-algorithm list and returns the selection.
// The post-quantum hybrid is first and is the default; the legacy algorithms
// sit behind a third entry that takes three separate confirmations.
func (k keyChooser) choose() (fleetcrypto.Algorithm, error) {
	pqAvailable := fleetcrypto.PostQuantumSignaturesAvailable()
	def := "1"
	if !pqAvailable {
		def = "2"
	}
	for {
		p := func(format string, args ...any) { fmt.Fprintf(k.out, k.indent+format+"\n", args...) }
		if pqAvailable {
			p("[1] ML-DSA-44 + Ed25519 hybrid  (post-quantum, recommended)%s", k.mark(fleetcrypto.AlgorithmMLDSA44Ed25519))
		} else {
			p("[1] ML-DSA-44 + Ed25519 hybrid  (unavailable in this build)")
		}
		p("[2] Ed25519                     (classical signature; post-quantum key exchange still protects session confidentiality)%s", k.mark(fleetcrypto.AlgorithmEd25519))
		legacyMark := ""
		if k.current.Legacy() {
			legacyMark = "  [current: " + string(k.current) + "]"
		}
		p("[3] Legacy algorithms...        (RSA; not quantum-safe, only for old peers)%s", legacyMark)
		line, eof, err := k.readLine("Choice [" + def + "]: ")
		if err != nil {
			return "", err
		}
		if eof && k.requireAnswer {
			return "", errNoKeyChoice
		}
		if line == "" {
			if k.requireAnswer && !k.interactive {
				return "", errKeyChoiceNotInteractive
			}
			line = def
		}
		var picked fleetcrypto.Algorithm
		switch line {
		case "1":
			if !pqAvailable {
				p("This build cannot create ML-DSA keys (it needs Go 1.27 or newer, outside FIPS 140 mode).")
				if eof {
					return "", errNoKeyChoice
				}
				continue
			}
			picked = fleetcrypto.AlgorithmMLDSA44Ed25519
		case "2":
			picked = fleetcrypto.AlgorithmEd25519
		case "3":
			picked, err = k.chooseLegacy()
			if err != nil {
				return "", err
			}
			if picked == "" {
				p("No legacy algorithm selected.")
				if eof {
					return "", errNoKeyChoice
				}
				fmt.Fprintln(k.out)
				continue
			}
		default:
			p("Please enter 1, 2 or 3.")
			if eof {
				return "", errNoKeyChoice
			}
			continue
		}
		if k.current != "" && picked != k.current && !picked.PostQuantum() {
			p("Changing an existing controller from %s to %s is not supported. Choose [1] to move to the post-quantum key, or keep %s.", k.current, picked, k.current)
			fmt.Fprintln(k.out)
			continue
		}
		return picked, nil
	}
}

// chooseLegacy guards the legacy algorithms: three warnings, each needing its
// own explicit yes, then a sub-choice with no default. It returns "" when the
// operator backs out at any point.
func (k keyChooser) chooseLegacy() (fleetcrypto.Algorithm, error) {
	warnings := []struct{ text, question string }{
		{
			"WARNING 1 of 3: legacy algorithms are NOT quantum-safe. An RSA signature key can be\n" +
				k.indent + "forged by an attacker with a large quantum computer, who could then log in to every\n" +
				k.indent + "server as this controller.",
			"Continue to the legacy algorithms?",
		},
		{
			"WARNING 2 of 3: RSA-4096 is slower. Generating the key takes seconds, and every\n" +
				k.indent + "connection to every server pays for a much slower signature.",
			"Still continue?",
		},
		{
			"WARNING 3 of 3: these algorithms are kept only for peers too old to accept anything\n" +
				k.indent + "else. Fleet agents accept the recommended algorithms; if you are not sure you need\n" +
				k.indent + "a legacy one, you do not.",
			"Use a legacy algorithm anyway?",
		},
	}
	for _, w := range warnings {
		fmt.Fprintln(k.out)
		fmt.Fprintln(k.out, k.indent+w.text)
		ok, err := k.confirm(w.question)
		if err != nil || !ok {
			return "", err
		}
	}
	fmt.Fprintln(k.out)
	fmt.Fprintf(k.out, "%s[1] RSA-4096%s\n", k.indent, k.mark(fleetcrypto.AlgorithmRSA4096))
	fmt.Fprintf(k.out, "%s[2] Ed25519 + RSA-4096  (Ed25519 primary, RSA-4096 generated alongside)%s\n", k.indent, k.mark(fleetcrypto.AlgorithmBoth))
	line, _, err := k.readLine("Legacy choice (Enter to go back): ")
	if err != nil {
		return "", err
	}
	switch line {
	case "1":
		return fleetcrypto.AlgorithmRSA4096, nil
	case "2":
		return fleetcrypto.AlgorithmBoth, nil
	}
	return "", nil
}

// ChooseKeyAlgorithmForExistingInstall asks the operator of an initialized
// controller which key algorithm to use. Only the current algorithm (keep) or
// the post-quantum one can come back; input that ends unanswered is an error,
// never a silent default, because the post-quantum answer starts a rotation.
// For the same reason an empty answer takes the default only at a terminal.
func ChooseKeyAlgorithmForExistingInstall(cfg Config, in io.Reader, out io.Writer) (string, error) {
	interactive := inputIsTerminal(in)
	reader, ok := in.(*bufio.Reader)
	if !ok {
		reader = bufio.NewReader(in)
	}
	algo, err := keyChooser{
		reader:        reader,
		out:           out,
		indent:        "  ",
		current:       fleetcrypto.Algorithm(cfg.Crypto.Algorithm),
		requireAnswer: true,
		interactive:   interactive,
	}.choose()
	return string(algo), err
}
