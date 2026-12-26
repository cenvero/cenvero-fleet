// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/hkdf"
	"golang.org/x/crypto/ssh"

	"github.com/cenvero/fleet/internal/fsx"
)

// secret_crypto.go holds the encryption-at-rest helpers for SecretStore. Secret
// values are sealed with AES-256-GCM under a 32-byte key derived once per store.
//
// Key-derivation choice (in priority order):
//
//  1. CONTROLLER KEY (preferred): if one of the controller's classical private
//     keys is present at <configDir>/keys/id_ed25519 (or id_rsa4096; never the
//     post-quantum key, see controllerPrimaryKeyNames) and loads WITHOUT a
//     passphrase, the AES key is derived from its raw private-key material via
//     HKDF-SHA256 with the fixed info string secretEncInfo. This needs no new key
//     file and binds the secrets to the controller identity — they cannot be
//     decrypted without that private key.
//
//  2. DEDICATED KEY FILE (fallback): if no usable controller private key is
//     present (a bare config dir, e.g. tests, or a passphrase-protected key that
//     core cannot unlock), a dedicated 32-byte random key is generated once at
//     <configDir>/keys/secret.key (0600) and reused thereafter.
//
// The fallback guarantees the store always has a stable key, so encryption never
// blocks a Set and a secret is never lost.

// secretEncInfo is the fixed HKDF info string binding the derived key to this
// purpose and version. Changing it would orphan existing ciphertexts.
const secretEncInfo = "cenvero-fleet:secret-encryption:v1" // #nosec G101 -- HKDF info label, not a credential

// secretEncMarker is the per-record format marker written alongside an encrypted
// value. Records without it are treated as legacy plaintext (see secret.go).
const secretEncMarker = "aesgcm-v1" // #nosec G101 -- on-disk format marker, not a credential

// secretBoundPrefix starts a sealed value that is bound to its secret's name
// (FND-0235). The record marker stays secretEncMarker, because the cipher is
// the same and key rotation (key_rotation.go) re-seals any record carrying
// that marker; the value itself says which form it is:
//
//	unbound (legacy):  base64(nonce||ciphertext), sealed with no associated data
//	bound:             "n1:" + name + ":" + base64(nonce||ciphertext), sealed
//	                   with associated data secretBoundAAD(name)
//
// ':' is not in the base64 alphabet, so the two forms cannot be confused. The
// name is carried in the value so a caller that does not know which record a
// value came from (decryptValue: key-source adoption and key rotation) can
// still open it; decryptSecretValue, which Get uses, also requires the carried
// name to be the record's own. A value moved to another name, or a carried name
// edited to match, therefore fails to open.
const secretBoundPrefix = "n1:"

// secretBoundAADLabel is the fixed part of a bound value's associated data. It
// names the format version as well as the purpose, so a later format cannot be
// confused with this one.
const secretBoundAADLabel = "cenvero-fleet:secret-value:n1" // #nosec G101 -- AEAD label, not a credential

// secretBoundAAD is the associated data a bound value for name is sealed with.
func secretBoundAAD(name string) []byte {
	return []byte(secretBoundAADLabel + "\x00" + name)
}

// secretKeyFile is the dedicated fallback key, relative to <configDir>/keys.
const secretKeyFile = "secret.key"

// secretKeySourceFile pins which source produced the secret-encryption key on
// first use. It records a stable source id (see controllerSourceID /
// dedicatedSourceID) alongside the keys so a later derivation can REQUIRE the
// same source instead of silently flipping to a different one (e.g. controller
// key -> dedicated file, or id_ed25519 -> id_rsa4096), which would derive a
// different key and brick decryption of every existing secret. It is relative to
// <configDir>/keys.
const secretKeySourceFile = "secret.keysource"

// controllerPrimaryKeyNames lists the on-disk private-key file names tried, in
// order, when deriving the encryption key from controller identity. id_ed25519
// is the configured PrimaryKey default (see DefaultConfig). The configured
// Config.Crypto.PrimaryKey (when a config is present in the dir) is moved to the
// front of this list — see controllerKeyOrder.
//
// The post-quantum controller key (id_mldsa44_ed25519) is deliberately not a
// source. A controller that has it also keeps one of the keys below (as its
// reverse-mode host key, and as the previous key after a migration), and the
// secret key goes on coming from that file: moving a controller to the
// post-quantum key therefore changes neither the pinned source nor the derived
// key, and no secret needs re-sealing. The configured PrimaryKey is still
// tried first, finds no usable material in a post-quantum key, and falls
// through to these.
var controllerPrimaryKeyNames = []string{"id_ed25519", "id_rsa4096"}

// controllerKeyOrder returns the controller key file names to try, in priority
// order, honoring Config.Crypto.PrimaryKey when a config is present in configDir.
// The configured primary key is tried FIRST; the remaining known names follow as
// fallbacks. When no config (or no PrimaryKey) is available — bare dirs, tests —
// the default order is used unchanged.
func controllerKeyOrder(configDir string) []string {
	order := append([]string(nil), controllerPrimaryKeyNames...)
	primary := configuredPrimaryKey(configDir)
	if primary == "" {
		return order
	}
	// Move the configured primary to the front, de-duplicating.
	out := []string{primary}
	for _, name := range order {
		if name != primary {
			out = append(out, name)
		}
	}
	return out
}

// configuredPrimaryKey reads Config.Crypto.PrimaryKey from the config file in
// configDir, if one exists. A missing/unreadable config yields "" so derivation
// falls back to the default key order. The name is validated to a bare key file
// name so it can never escape the keys dir.
func configuredPrimaryKey(configDir string) string {
	if configDir == "" {
		return ""
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(cfg.Crypto.PrimaryKey)
	if name == "" || validateSafeName(name) != nil {
		return ""
	}
	return name
}

// controllerSourceID / dedicatedSourceID are the pinned identifiers recorded for
// the source that produced the derived key. Controller-key sources are
// "controller:<keyfile>"; the dedicated fallback is "dedicated:secret.key". A
// change in this value between derivations means the underlying key would differ,
// so it is REQUIRED to match.
func controllerSourceID(name string) string { return "controller:" + name }

var dedicatedSourceID = "dedicated:" + secretKeyFile

// DeriveSecretKey is the exported form of deriveSecretKey, used by the controller
// key-rotation flow to capture the secret-encryption key BEFORE and AFTER the
// controller private key is replaced on disk. Because the derived key depends on
// the controller private-key material, callers must snapshot it at the right
// moment (old key before promotion, new key after) and pass both to
// SecretStore.Rekey.
func DeriveSecretKey(configDir string) ([]byte, error) {
	return deriveSecretKey(configDir)
}

// deriveSecretKey returns the stable 32-byte AES key for the store rooted at
// configDir, preferring the controller private key and falling back to a
// dedicated key file. It is deterministic for a given config dir AND PINNED to
// the source recorded on first use: once a source produced the key, a later
// derivation REQUIRES that same source. If the pinned source is unavailable it
// returns a clear error rather than silently deriving a different (wrong) key,
// which would make every existing secret undecryptable.
//
// Rotation note: the pin records the SOURCE (which key file / dedicated file),
// not the key material, so a controller key rotation that replaces id_ed25519 in
// place keeps the same pinned source ("controller:id_ed25519") and still derives
// a new key from the new material — exactly what SecretStore.Rekey re-seals
// across. Only a source FLIP (controller<->dedicated, or id_ed25519<->id_rsa4096)
// is blocked.
func deriveSecretKey(configDir string) ([]byte, error) {
	keysDir := filepath.Join(configDir, "keys")

	pinned, hasPin, err := readPinnedSource(keysDir)
	if err != nil {
		return nil, err
	}

	if hasPin {
		return deriveFromPinnedSource(keysDir, pinned)
	}

	// No pin, but secrets.json already holds sealed records: they were sealed
	// before the pin existed, or the pin was lost or left empty. Picking a
	// source by what loads now could pick one they were never sealed under,
	// and pinning it would lock them out for good. Pin only the source that
	// opens them.
	sealed, err := sealedSecretValues(configDir)
	if err != nil {
		return nil, fmt.Errorf("choose the secret key source: %w", err)
	}
	if len(sealed) > 0 {
		return adoptSourceOfSealedSecrets(keysDir, configDir, sealed)
	}

	// No pin yet: choose a source (controller key preferred, dedicated fallback),
	// derive, then record the chosen source so all later derivations must match.
	if seed, name, ok := loadControllerKeyMaterial(keysDir, configDir); ok {
		key := hkdfKey(seed, []byte("controller-private-key"))
		wipe(seed)
		if err := writePinnedSource(keysDir, controllerSourceID(name)); err != nil {
			return nil, err
		}
		return key, nil
	}

	raw, err := loadOrCreateSecretKeyFile(keysDir)
	if err != nil {
		return nil, err
	}
	if err := writePinnedSource(keysDir, dedicatedSourceID); err != nil {
		return nil, err
	}
	// The dedicated file already holds 32 random bytes; run it through HKDF too
	// so both paths share one derivation shape and info-string binding.
	key := hkdfKey(raw, []byte("dedicated-key-file"))
	// Defense-in-depth: zero the raw key-file bytes once the derived key is in hand.
	wipe(raw)
	return key, nil
}

// deriveFromPinnedSource derives the key from EXACTLY the recorded source, or
// returns a clear "source unavailable" error. It never falls back to a different
// source, since that would derive a different key and orphan existing secrets.
func deriveFromPinnedSource(keysDir, pinned string) ([]byte, error) {
	if pinned == dedicatedSourceID {
		// A missing dedicated key file must not be silently regenerated while
		// secrets sealed under it exist: a fresh random key would orphan every
		// one of them. Re-creating it is safe only when nothing is sealed yet.
		if _, statErr := os.Stat(filepath.Join(keysDir, secretKeyFile)); errors.Is(statErr, os.ErrNotExist) {
			if sealed, err := hasSealedSecrets(filepath.Dir(keysDir)); err != nil || sealed {
				return nil, fmt.Errorf("secret key source %q unavailable: %s is missing but secrets.json holds secrets sealed under it; restore it from a backup (fleet backup / fleet config restore) rather than letting a new key orphan them", pinned, filepath.Join(keysDir, secretKeyFile))
			}
		}
		raw, err := loadOrCreateSecretKeyFile(keysDir)
		if err != nil {
			return nil, fmt.Errorf("secret key source %q unavailable; cannot decrypt: %w", pinned, err)
		}
		key := hkdfKey(raw, []byte("dedicated-key-file"))
		// Defense-in-depth: zero the raw key-file bytes once derivation is done.
		wipe(raw)
		return key, nil
	}
	name, ok := strings.CutPrefix(pinned, "controller:")
	if !ok || validateSafeName(name) != nil {
		return nil, fmt.Errorf("secret key source %q is not a recognized source; cannot decrypt", pinned)
	}
	seed, ok := loadOneControllerKey(keysDir, name)
	if !ok {
		return nil, fmt.Errorf("secret key source %q unavailable; cannot decrypt (the pinned controller key is missing or no longer loadable without a passphrase)", pinned)
	}
	key := hkdfKey(seed, []byte("controller-private-key"))
	wipe(seed)
	return key, nil
}

// adoptSourceOfSealedSecrets finds the key source the sealed values in
// secrets.json were sealed under and pins it. It tries only sources that
// exist now (each loadable controller key, then an existing secret.key); it
// never creates secret.key and never pins a source that cannot open every
// sealed value.
func adoptSourceOfSealedSecrets(keysDir, configDir string, sealed []string) ([]byte, error) {
	type candidate struct {
		id  string
		key []byte
	}
	var candidates []candidate
	for _, name := range controllerKeyOrder(configDir) {
		if seed, ok := loadOneControllerKey(keysDir, name); ok {
			candidates = append(candidates, candidate{controllerSourceID(name), hkdfKey(seed, []byte("controller-private-key"))})
			wipe(seed)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(keysDir, secretKeyFile)); err == nil && len(raw) >= 32 { // #nosec G304 -- fixed filename beneath the controller keys directory
		candidates = append(candidates, candidate{dedicatedSourceID, hkdfKey(raw[:32], []byte("dedicated-key-file"))})
		wipe(raw)
	}
	var found []byte
	for _, c := range candidates {
		if found == nil && opensAll(c.key, sealed) {
			if err := writePinnedSource(keysDir, c.id); err != nil {
				wipe(c.key)
				return nil, err
			}
			found = c.key
			continue
		}
		wipe(c.key)
	}
	if found == nil {
		return nil, fmt.Errorf("secrets.json holds %d sealed secret(s) but no key source available now opens them (the secret key source pin %s is missing); restore keys/ from the backup taken with them (fleet backup / fleet config restore) — nothing was pinned or changed", len(sealed), filepath.Join(keysDir, secretKeySourceFile))
	}
	return found, nil
}

// opensAll reports whether key opens every sealed value.
func opensAll(key []byte, sealed []string) bool {
	for _, value := range sealed {
		if _, err := decryptValue(key, value); err != nil {
			return false
		}
	}
	return true
}

// sealedSecretValues returns the sealed values in secrets.json (records with
// the encryption marker). A missing or empty store has none; an unreadable or
// unparsable one is an error (fail closed).
func sealedSecretValues(configDir string) ([]string, error) {
	data, err := os.ReadFile(SecretsPath(configDir)) // #nosec G304 -- fixed filename beneath the controller config dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secrets: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var doc secretsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode secrets: %w", err)
	}
	var sealed []string
	for _, rec := range doc.Secrets {
		if rec.Enc != "" {
			sealed = append(sealed, rec.Value)
		}
	}
	return sealed, nil
}

// hasSealedSecrets reports whether secrets.json holds any encrypted record.
// An unreadable or unparsable store counts as holding some (fail closed).
func hasSealedSecrets(configDir string) (bool, error) {
	data, err := os.ReadFile(SecretsPath(configDir)) // #nosec G304 -- fixed filename beneath the controller config dir
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	var doc secretsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return true, err
	}
	for _, rec := range doc.Secrets {
		if rec.Enc != "" {
			return true, nil
		}
	}
	return false, nil
}

// wipe zeroes secret material once it is no longer needed.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// hkdfKey expands ikm into a 32-byte key with HKDF-SHA256 using the fixed
// secretEncInfo and a path-discriminating salt.
func hkdfKey(ikm, salt []byte) []byte {
	r := hkdf.New(sha256.New, ikm, salt, []byte(secretEncInfo))
	key := make([]byte, 32)
	// hkdf.Read never errors for a 32-byte read with SHA-256.
	_, _ = io.ReadFull(r, key)
	return key
}

// loadControllerKeyMaterial returns raw private-key bytes for the first
// controller key that exists and loads without a passphrase, honoring the
// configured PrimaryKey order. It also returns the file NAME of the key it used
// so the caller can pin that exact source. ok is false when no usable key is
// found, in which case the caller falls back to the dedicated key file.
func loadControllerKeyMaterial(keysDir, configDir string) (seed []byte, name string, ok bool) {
	for _, n := range controllerKeyOrder(configDir) {
		if material, ok := loadOneControllerKey(keysDir, n); ok {
			return material, n, true
		}
	}
	return nil, "", false
}

// loadOneControllerKey returns the raw private-key material for the single named
// controller key file if it exists and loads without a passphrase. It is the
// pin-respecting primitive: deriveFromPinnedSource uses it to load EXACTLY the
// recorded key and nothing else.
func loadOneControllerKey(keysDir, name string) (seed []byte, ok bool) {
	if validateSafeName(name) != nil {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(keysDir, name)) // #nosec G304 -- path is a fixed filename beneath the controller keys directory
	if err != nil {
		return nil, false
	}
	// Defense-in-depth: the file buffer holds the raw private-key material; zero it
	// once parsing is done. rawPrivateKeyBytes copies the bytes it needs, so the
	// returned seed is unaffected.
	defer wipe(data)
	raw, err := ssh.ParseRawPrivateKey(data)
	if err != nil {
		// Passphrase-protected or unparseable: core cannot unlock it here.
		return nil, false
	}
	return rawPrivateKeyBytes(raw)
}

// controllerSecretKey derives the secret-encryption key the controller key
// file name in dir gives, the way a "controller:<name>" pin does. Key
// rotation uses it on its archived old and new key sets.
func controllerSecretKey(dir, name string) ([]byte, bool) {
	seed, ok := loadOneControllerKey(dir, name)
	if !ok {
		return nil, false
	}
	defer wipe(seed)
	return hkdfKey(seed, []byte("controller-private-key")), true
}

// readPinnedSource returns the recorded source id from the pin file. hasPin is
// false (with a nil error) when no pin exists yet — the first-derivation case.
// A genuine read error (e.g. permissions) is returned so it is never mistaken
// for "no pin".
func readPinnedSource(keysDir string) (id string, hasPin bool, err error) {
	data, err := os.ReadFile(filepath.Join(keysDir, secretKeySourceFile)) // #nosec G304 -- path is a fixed filename beneath the controller keys directory
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read secret key source pin: %w", err)
	}
	id = strings.TrimSpace(string(data))
	if id == "" {
		// An empty pin file is treated as no pin so a corrupted/empty marker can
		// self-heal on the next derivation rather than wedging the store.
		return "", false, nil
	}
	return id, true, nil
}

// writePinnedSource records id as the pinned key source via an atomic
// temp+chmod 0600+rename. The keys dir is created 0700 if missing. Writing the
// same id again is harmless (idempotent), so callers may write unconditionally.
func writePinnedSource(keysDir, id string) error {
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return fmt.Errorf("create keys dir: %w", err)
	}
	path := filepath.Join(keysDir, secretKeySourceFile)
	tmp, err := os.CreateTemp(keysDir, ".secret-keysource-*")
	if err != nil {
		return fmt.Errorf("write secret key source pin: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write secret key source pin: %w", err)
	}
	if _, err := tmp.WriteString(id + "\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write secret key source pin: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write secret key source pin: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("write secret key source pin: %w", err)
	}
	return nil
}

// rawPrivateKeyBytes extracts stable secret bytes from a parsed private key for
// use as HKDF input keying material.
func rawPrivateKeyBytes(raw any) ([]byte, bool) {
	switch k := raw.(type) {
	case *ed25519.PrivateKey:
		return append([]byte(nil), (*k)...), true
	case ed25519.PrivateKey:
		return append([]byte(nil), k...), true
	case *rsa.PrivateKey:
		return append([]byte(nil), k.D.Bytes()...), true
	default:
		return nil, false
	}
}

// loadOrCreateSecretKeyFile returns the 32-byte dedicated key, generating it on
// first use. The file is 0600 and its parent dir 0700.
func loadOrCreateSecretKeyFile(keysDir string) ([]byte, error) {
	path := filepath.Join(keysDir, secretKeyFile)
	data, err := os.ReadFile(path) // #nosec G304 -- path is a fixed filename beneath the controller keys directory
	if err == nil {
		if len(data) < 32 {
			return nil, fmt.Errorf("secret key file %s is too short (%d bytes)", path, len(data))
		}
		return data[:32], nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read secret key: %w", err)
	}

	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return nil, fmt.Errorf("create keys dir: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate secret key: %w", err)
	}
	// Atomic create: temp file -> chmod 0600 -> rename, so a concurrent reader
	// never sees a partial key.
	tmp, err := os.CreateTemp(keysDir, ".secret-key-*")
	if err != nil {
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if _, err := tmp.Write(key); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		// A racing writer may have created it first; fall back to its contents.
		if existing, rerr := os.ReadFile(path); rerr == nil && len(existing) >= 32 { // #nosec G304 -- path is a fixed filename beneath the controller keys directory
			return existing[:32], nil
		}
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	return key, nil
}

// encryptValue seals plaintext with AES-256-GCM under key, returning the
// unbound base64(nonce||ciphertext) form, which any record can carry. Only key
// rotation (resealSecretsLocked) still writes it; SecretStore seals with
// sealSecretValue, which binds the value to its name.
//
// SECURITY — nonce strategy and its bound: this uses a fresh 96-bit RANDOM nonce
// (no monotonic counter). With random nonces under a single AES-GCM key, the
// birthday bound says a nonce collision becomes likely only after ~2^32 seals;
// NIST SP 800-38D therefore recommends staying well under 2^32 invocations per
// key. A repeated (nonce, key) pair is a real GCM break (it leaks the XOR of two
// plaintexts and the GHASH auth key), which is why this matters.
//
// Why a random nonce is acceptable HERE: the key is the controller's per-store
// HKDF-derived secret key, and seals happen only on a human-driven secret
// Set/Generate/Rotate or a full-store Rekey across a key rotation — on the order
// of hundreds to thousands of writes over a deployment's life, dozens of orders
// of magnitude below 2^32. The realistic collision probability is negligible.
//
// Why this was NOT changed to a per-record salted subkey: the obvious hardening
// (mix a fresh random salt into HKDF per record, store the salt in the record so
// a nonce collision across different records is harmless) would require adding a
// salt field to the on-disk secretRecord and threading it through sealRecord /
// openRecord / Rekey in secret.go. The existing on-disk format is exactly
// base64(nonce||ciphertext) with no salt, and decryptValue is handed only that
// blob (the marker lives on the record). Introducing a salt without a per-record
// format discriminator would be ambiguous against already-stored ciphertexts and
// risk bricking their decryption — so we keep AES-GCM with a random nonce and
// document the (comfortably-met) bound instead. If the write volume ever
// approached 2^32 per key, switch to salted per-record subkeys behind a new
// record marker so legacy records still decrypt under the old path.
func encryptValue(key []byte, plaintext string) (string, error) {
	return sealGCM(key, plaintext, nil)
}

// sealSecretValue seals plaintext for the secret called name: the value only
// opens as that name's (see secretBoundPrefix). SecretStore writes every value
// this way.
func sealSecretValue(key []byte, name, plaintext string) (string, error) {
	sealed, err := sealGCM(key, plaintext, secretBoundAAD(name))
	if err != nil {
		return "", err
	}
	return secretBoundPrefix + name + ":" + sealed, nil
}

// sealGCM seals plaintext with AES-256-GCM and a fresh random nonce, returning
// base64(nonce||ciphertext).
func sealGCM(key []byte, plaintext string, aad []byte) (string, error) {
	gcm, err := newSecretGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("read nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), aad)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// decryptValue opens a value sealed by encryptValue or sealSecretValue,
// whichever secret it was sealed for. Use decryptSecretValue when the record's
// name is known.
func decryptValue(key []byte, encoded string) (string, error) {
	if rest, ok := strings.CutPrefix(encoded, secretBoundPrefix); ok {
		i := strings.LastIndexByte(rest, ':')
		if i < 0 {
			return "", fmt.Errorf("decode secret: malformed sealed value")
		}
		return openGCM(key, rest[i+1:], secretBoundAAD(rest[:i]))
	}
	return openGCM(key, encoded, nil)
}

// decryptSecretValue opens the value stored as the secret called name. A bound
// value must have been sealed for name; a value sealed for another name (one
// record's value copied over another's) is refused. An unbound value, from
// before values were bound or re-sealed by a key rotation, opens as before.
func decryptSecretValue(key []byte, name, encoded string) (string, error) {
	if rest, ok := strings.CutPrefix(encoded, secretBoundPrefix); ok {
		i := strings.LastIndexByte(rest, ':')
		if i < 0 {
			return "", fmt.Errorf("decode secret: malformed sealed value")
		}
		if rest[:i] != name {
			return "", fmt.Errorf("decrypt secret %q: the stored value was sealed for a different secret; secrets.json was edited — set it again (fleet secret set %s)", name, name)
		}
		return openGCM(key, rest[i+1:], secretBoundAAD(name))
	}
	return openGCM(key, encoded, nil)
}

// secretValueBound reports whether a sealed value is bound to its name.
func secretValueBound(encoded string) bool {
	return strings.HasPrefix(encoded, secretBoundPrefix)
}

// openGCM opens base64(nonce||ciphertext) with AES-256-GCM.
func openGCM(key []byte, encoded string, aad []byte) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	gcm, err := newSecretGCM(key)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	nonce, ct := sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plaintext), nil
}

func newSecretGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return gcm, nil
}
