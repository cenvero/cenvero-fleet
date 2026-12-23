// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package crypto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/ssh"
)

type Algorithm string

const (
	// AlgorithmMLDSA44Ed25519 is the hybrid post-quantum signature key OpenSSH
	// calls ssh-mldsa44-ed25519: an ML-DSA-44 key and an Ed25519 key, both of
	// which must verify. It is the default for new installs.
	AlgorithmMLDSA44Ed25519 Algorithm = "mldsa44-ed25519"
	AlgorithmEd25519        Algorithm = "ed25519"
	AlgorithmRSA4096        Algorithm = "rsa-4096"
	AlgorithmBoth           Algorithm = "both"
)

// DefaultAlgorithm is the key algorithm a new install gets when none is chosen.
const DefaultAlgorithm = AlgorithmMLDSA44Ed25519

// Private-key file names under <configDir>/keys. The public half is the same
// name with ".pub" appended.
const (
	KeyFileMLDSA44Ed25519 = "id_mldsa44_ed25519"
	KeyFileEd25519        = "id_ed25519"
	KeyFileRSA4096        = "id_rsa4096"
)

// KeyFileNames lists every controller private-key file name this package can
// generate, newest algorithm first.
func KeyFileNames() []string {
	return []string{KeyFileMLDSA44Ed25519, KeyFileEd25519, KeyFileRSA4096}
}

// PostQuantum reports whether the controller key of this algorithm has a
// post-quantum signature.
func (a Algorithm) PostQuantum() bool { return a == AlgorithmMLDSA44Ed25519 }

// Legacy reports whether the algorithm is kept only for old peers and needs
// an explicit acknowledgement before it is used for a new key.
func (a Algorithm) Legacy() bool { return a == AlgorithmRSA4096 || a == AlgorithmBoth }

// PrimaryKeyFile is the private-key file the controller authenticates to
// direct-mode agents with.
func (a Algorithm) PrimaryKeyFile() string {
	switch a {
	case AlgorithmMLDSA44Ed25519:
		return KeyFileMLDSA44Ed25519
	case AlgorithmRSA4096:
		return KeyFileRSA4096
	default:
		return KeyFileEd25519
	}
}

// HostKeyFile is the private-key file the controller presents as its SSH host
// key to reverse-mode agents. Host keys stay classical: every agent pins the
// controller host key and accepts only Ed25519 or RSA for it, so the
// post-quantum algorithm keeps an Ed25519 key for this one role.
func (a Algorithm) HostKeyFile() string {
	if a == AlgorithmRSA4096 {
		return KeyFileRSA4096
	}
	return KeyFileEd25519
}

// KeyFiles lists the private-key files GenerateKeySet writes for the algorithm.
func (a Algorithm) KeyFiles() []string {
	switch a {
	case AlgorithmMLDSA44Ed25519:
		return []string{KeyFileMLDSA44Ed25519, KeyFileEd25519}
	case AlgorithmRSA4096:
		return []string{KeyFileRSA4096}
	case AlgorithmBoth:
		return []string{KeyFileEd25519, KeyFileRSA4096}
	default:
		return []string{KeyFileEd25519}
	}
}

// PostQuantumSignaturesAvailable reports whether this binary can create and
// verify ssh-mldsa44-ed25519 keys. golang.org/x/crypto/ssh implements them
// only when built with Go 1.27 or newer and outside FIPS 140 mode; elsewhere
// every such operation fails, so callers must not offer or advertise them.
func PostQuantumSignaturesAvailable() bool {
	pqOnce.Do(func() {
		_, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
		pqAvailable = err == nil
	})
	return pqAvailable
}

var (
	pqOnce      sync.Once
	pqAvailable bool
)

func ParseAlgorithm(v string) (Algorithm, error) {
	switch v {
	case string(AlgorithmMLDSA44Ed25519):
		return AlgorithmMLDSA44Ed25519, nil
	case string(AlgorithmEd25519):
		return AlgorithmEd25519, nil
	case string(AlgorithmRSA4096):
		return AlgorithmRSA4096, nil
	case string(AlgorithmBoth):
		return AlgorithmBoth, nil
	default:
		return "", fmt.Errorf("unknown key algorithm %q", v)
	}
}

// writeNewKeyFile writes a freshly generated key to path atomically and
// exclusively: it creates a temp file in the same directory, then publishes it
// with os.Link, which fails if path already exists. O_EXCL on the temp create
// and the Link-fails-on-exist guarantee mean we never follow or overwrite a
// pre-planted file or symlink at path — a local attacker cannot redirect a
// private-key write to clobber another file or trick us into trusting a planted
// key. Mirrors the temp+Link publish used by EnsureEd25519Signer in ssh.go.
//
// If path already exists the write fails (os.ErrExist), because key generation
// must never silently overwrite an existing key pair.
//
// The bytes are synced before the file gets its final name, so a power loss
// cannot leave an empty or short key there. A private key (perm without group
// or other bits) is also limited to its owner on Windows, where the mode does
// nothing.
func writeNewKeyFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".keygen-*")
	if err != nil {
		return fmt.Errorf("create key temp for %s: %w", path, err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() // no-op after a successful link
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod key temp for %s: %w", path, err)
	}
	if perm&0o077 == 0 {
		if err := restrictToOwner(tmpPath); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("restrict access to key temp for %s: %w", path, err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write key temp for %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync key temp for %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("flush key temp for %s: %w", path, err)
	}
	if err := os.Link(tmpPath, path); err != nil {
		return fmt.Errorf("publish key %s: %w", path, err)
	}
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir makes the names just added to dir survive a power loss. It is best
// effort: the keys are published already, and some file systems (and Windows)
// cannot sync a directory.
func syncDir(dir string) {
	d, err := os.Open(dir) // #nosec G304 -- the key directory the caller just wrote to
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// GenerateKeySet generates every key pair of the algorithm into dir. It is
// all or nothing: the keys are generated in a private staging directory
// inside dir and then published one file at a time, and if any file cannot be
// published (an existing file of that name, for one) every file this call
// already published is removed again. A failed call therefore leaves dir as
// it found it, and the same call can simply be retried. An algorithm that is
// not one of the known values (a hand-edited config) is an error.
func GenerateKeySet(dir string, algorithm Algorithm, passphrase []byte) error {
	if _, err := ParseAlgorithm(string(algorithm)); err != nil {
		return err
	}
	return generateAndPublish(dir, algorithm.KeyFiles(), passphrase)
}

// GenerateKeyFile generates one key pair, chosen by its file name (one of
// KeyFileNames), into dir. Like GenerateKeySet it never overwrites (an
// existing file of that name is an error, os.IsExist) and it publishes the
// private and public halves together or not at all.
func GenerateKeyFile(dir, name string, passphrase []byte) error {
	return generateAndPublish(dir, []string{name}, passphrase)
}

// generateAndPublish generates the named key pairs into a staging directory
// inside dir, then links each file into dir. os.Link refuses an existing
// target, so nothing is ever overwritten, and only files this call linked are
// removed when a later link fails.
func generateAndPublish(dir string, names []string, passphrase []byte) (retErr error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	for _, name := range names {
		if !knownKeyFile(name) {
			return fmt.Errorf("unknown controller key file %q", name)
		}
	}
	stage, err := os.MkdirTemp(dir, ".keyset-*")
	if err != nil {
		return fmt.Errorf("create key staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	for _, name := range names {
		if err := generateKeyPair(stage, name, passphrase); err != nil {
			return err
		}
	}
	var published []string
	defer func() {
		if retErr != nil {
			for _, path := range published {
				_ = os.Remove(path)
			}
		}
	}()
	for _, name := range names {
		for _, file := range []string{name, name + ".pub"} {
			target := filepath.Join(dir, file)
			if err := os.Link(filepath.Join(stage, file), target); err != nil {
				return fmt.Errorf("publish key %s: %w", target, err)
			}
			published = append(published, target)
		}
	}
	syncDir(dir)
	return nil
}

func knownKeyFile(name string) bool {
	for _, known := range KeyFileNames() {
		if name == known {
			return true
		}
	}
	return false
}

// generateKeyPair writes one key pair, chosen by its file name, into dir.
func generateKeyPair(dir, name string, passphrase []byte) error {
	switch name {
	case KeyFileMLDSA44Ed25519:
		return generateMLDSA44Ed25519(dir, passphrase)
	case KeyFileEd25519:
		return generateEd25519(dir, passphrase)
	case KeyFileRSA4096:
		return generateRSA4096(dir, passphrase)
	default:
		return fmt.Errorf("unknown controller key file %q", name)
	}
}

// publicKeyFiles maps the label Fingerprints and ExportPublicKeys report a key
// under to its public-key file name.
func publicKeyFiles(dir string) map[string]string {
	return map[string]string{
		"mldsa44-ed25519": filepath.Join(dir, KeyFileMLDSA44Ed25519+".pub"),
		"ed25519":         filepath.Join(dir, KeyFileEd25519+".pub"),
		"rsa4096":         filepath.Join(dir, KeyFileRSA4096+".pub"),
	}
}

// Fingerprints returns the SHA256 fingerprint of every controller public key
// in dir, by label. A .pub file that cannot be read or parsed does not hide
// the others: its value says what is wrong with it instead (it starts with
// "unavailable: "). The map is for display.
func Fingerprints(dir string) (map[string]string, error) {
	files := publicKeyFiles(dir)

	out := make(map[string]string)
	for key, path := range files {
		data, err := os.ReadFile(path) // #nosec G304 -- path is controller/operator-selected key material and is validated by the key loader
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			out[key] = fmt.Sprintf("unavailable: read public key %s: %v", path, err)
			continue
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey(bytes.TrimSpace(data))
		if err != nil {
			out[key] = fmt.Sprintf("unavailable: parse public key %s: %v", path, err)
			continue
		}
		out[key] = ssh.FingerprintSHA256(pub)
	}
	return out, nil
}

func ExportPublicKeys(dir string) (map[string]string, error) {
	files := publicKeyFiles(dir)

	out := make(map[string]string)
	for key, path := range files {
		data, err := os.ReadFile(path) // #nosec G304 -- path is controller/operator-selected key material and is validated by the key loader
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read public key %s: %w", path, err)
		}
		out[key] = string(bytes.TrimSpace(data))
	}
	return out, nil
}

// generateMLDSA44Ed25519 writes the hybrid post-quantum key pair in the
// OpenSSH private-key format, the only format defined for it. A passphrase
// encrypts it exactly as it does the Ed25519 key (bcrypt KDF + AES-CTR).
func generateMLDSA44Ed25519(dir string, passphrase []byte) error {
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		return fmt.Errorf("generate mldsa44-ed25519 key (needs a build with Go 1.27 or newer, outside FIPS 140 mode): %w", err)
	}
	var block *pem.Block
	if len(passphrase) > 0 {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", passphrase)
	} else {
		block, err = ssh.MarshalPrivateKey(priv, "")
	}
	if err != nil {
		return fmt.Errorf("marshal mldsa44-ed25519 private key: %w", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		return fmt.Errorf("create mldsa44-ed25519 public key: %w", err)
	}
	if err := writeNewKeyFile(filepath.Join(dir, KeyFileMLDSA44Ed25519), pem.EncodeToMemory(block), 0o600); err != nil {
		return fmt.Errorf("write mldsa44-ed25519 private key: %w", err)
	}
	if err := writeNewKeyFile(filepath.Join(dir, KeyFileMLDSA44Ed25519+".pub"), ssh.MarshalAuthorizedKey(pub), 0o644); err != nil { // #nosec G306 -- public key is intentionally world-readable
		return fmt.Errorf("write mldsa44-ed25519 public key: %w", err)
	}
	return nil
}

func generateEd25519(dir string, passphrase []byte) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate ed25519 key: %w", err)
	}
	var block *pem.Block
	if len(passphrase) > 0 {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", passphrase)
	} else {
		block, err = ssh.MarshalPrivateKey(priv, "")
	}
	if err != nil {
		return fmt.Errorf("marshal ed25519 private key: %w", err)
	}
	if err := writeNewKeyFile(filepath.Join(dir, "id_ed25519"), pem.EncodeToMemory(block), 0o600); err != nil {
		return fmt.Errorf("write ed25519 private key: %w", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		return fmt.Errorf("create ed25519 public key: %w", err)
	}
	if err := writeNewKeyFile(filepath.Join(dir, "id_ed25519.pub"), ssh.MarshalAuthorizedKey(pub), 0o644); err != nil { // #nosec G306 -- public key is intentionally world-readable
		return fmt.Errorf("write ed25519 public key: %w", err)
	}
	return nil
}

// NOTE: RSA-4096 is a legacy algorithm, offered only for interoperability with
// older systems. New deployments get mldsa44-ed25519 (see DefaultAlgorithm).
func generateRSA4096(dir string, passphrase []byte) error {
	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return fmt.Errorf("generate rsa key: %w", err)
	}
	var block *pem.Block
	if len(passphrase) > 0 {
		// Encrypt using the modern OpenSSH private-key format (bcrypt KDF +
		// AES-CTR), the same scheme used for passphrase-protected ed25519 keys.
		// This deliberately replaces the deprecated x509.EncryptPEMBlock, whose
		// PEM ("DEK-Info") encryption uses a weak MD5-based KDF and is
		// considered insecure. Existing on-disk keys in the old format still
		// load: ssh.ParsePrivateKeyWithPassphrase (used by LoadPrivateKeySigner)
		// transparently decrypts both the legacy and the OpenSSH formats.
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", passphrase)
		if err != nil {
			return fmt.Errorf("encrypt rsa private key: %w", err)
		}
	} else {
		block = &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)}
	}
	if err := writeNewKeyFile(filepath.Join(dir, "id_rsa4096"), pem.EncodeToMemory(block), 0o600); err != nil {
		return fmt.Errorf("write rsa private key: %w", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		return fmt.Errorf("create rsa public key: %w", err)
	}
	if err := writeNewKeyFile(filepath.Join(dir, "id_rsa4096.pub"), ssh.MarshalAuthorizedKey(pub), 0o644); err != nil { // #nosec G306 -- public key is intentionally world-readable
		return fmt.Errorf("write rsa public key: %w", err)
	}
	return nil
}
