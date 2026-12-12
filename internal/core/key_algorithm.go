// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"golang.org/x/crypto/ssh"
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
	if a.ConfigDir == "" {
		return CryptoConfig{}, false
	}
	path := ConfigPath(a.ConfigDir)
	info, err := os.Stat(path)
	if err != nil {
		return CryptoConfig{}, false
	}
	a.diskCryptoMu.Lock()
	defer a.diskCryptoMu.Unlock()
	if cached := a.diskCryptoFile; cached != nil && os.SameFile(cached, info) &&
		cached.ModTime().Equal(info.ModTime()) && cached.Size() == info.Size() {
		return a.diskCrypto, true
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return CryptoConfig{}, false
	}
	a.diskCryptoFile, a.diskCrypto = info, cfg.Crypto
	return cfg.Crypto, true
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
	candidates := []string{a.Config.Crypto.PreviousPrimaryKey}
	if disk, ok := a.currentDiskCrypto(); ok {
		candidates = append(candidates, disk.PrimaryKey, disk.PreviousPrimaryKey)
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
	keysDir := filepath.Join(a.ConfigDir, "keys")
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
		if os.IsNotExist(err) {
			return primary, nil
		}
		return nil, err
	}
	out := append(bytes.TrimSpace(primary), '\n')
	out = append(out, bytes.TrimSpace(old)...)
	return append(out, '\n'), nil
}

// ensureControllerKeyFile makes sure the named controller key pair exists in
// keysDir, generating it when it does not. An existing private key is never
// replaced: it is loaded to prove it is usable, and its .pub is rewritten
// only if missing (a run interrupted between the two files). generated says
// whether a new key was made.
func ensureControllerKeyFile(keysDir, name string) (generated bool, err error) {
	privPath := filepath.Join(keysDir, name)
	if _, statErr := os.Lstat(privPath); statErr == nil {
		signer, err := fleetcrypto.LoadPrivateKeySigner(privPath, nil)
		if err != nil {
			return false, fmt.Errorf("the existing key %s cannot be used: %w", privPath, err)
		}
		pubPath := privPath + ".pub"
		if _, err := os.Stat(pubPath); os.IsNotExist(err) {
			if err := os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o644); err != nil { // #nosec G306 -- public key is intentionally world-readable
				return false, fmt.Errorf("write public key %s: %w", pubPath, err)
			}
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
// removes a key, and is safe to repeat. The caller saves cfg.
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
	generated, err = ensureControllerKeyFile(filepath.Join(configDir, "keys"), fleetcrypto.KeyFileMLDSA44Ed25519)
	if err != nil {
		return false, err
	}
	// Order matters: the host key is read from the still-classical config.
	cfg.Crypto.HostKey = cfg.Crypto.hostKeyName()
	cfg.Crypto.PreviousPrimaryKey = cfg.Crypto.PrimaryKey
	cfg.Crypto.PrimaryKey = fleetcrypto.KeyFileMLDSA44Ed25519
	cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmMLDSA44Ed25519)
	return generated, nil
}

// ─── chooser ─────────────────────────────────────────────────────────────────

// errNoKeyChoice means the input ended before a key algorithm was chosen.
var errNoKeyChoice = errors.New("no key algorithm was chosen (input ended); nothing was changed")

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
func ChooseKeyAlgorithmForExistingInstall(cfg Config, in io.Reader, out io.Writer) (string, error) {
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
	}.choose()
	return string(algo), err
}
