// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
)

// writeControllerKey generates a fresh controller ed25519 key set under
// <configDir>/keys, which is the HKDF input for the derived secret-encryption
// key (see secret_crypto.go). Returns the keys dir.
func writeControllerKey(t *testing.T, configDir string) string {
	t.Helper()
	keysDir := filepath.Join(configDir, "keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatalf("GenerateKeySet: %v", err)
	}
	return keysDir
}

// promoteFreshControllerKey simulates the controller key promotion performed by
// RotateKeys: it generates a brand-new ed25519 key set in a temp dir and copies
// id_ed25519/id_ed25519.pub over the active ones, changing the HKDF input and
// therefore the derived secret-encryption key.
func promoteFreshControllerKey(t *testing.T, keysDir string) {
	t.Helper()
	tmp := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(tmp, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatalf("GenerateKeySet (new): %v", err)
	}
	for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
		data, err := os.ReadFile(filepath.Join(tmp, name))
		if err != nil {
			t.Fatalf("read new key %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(keysDir, name), data, 0o600); err != nil {
			t.Fatalf("promote key %s: %v", name, err)
		}
	}
}

// TestSecretStoreRekeyAcrossControllerKeyRotation is the regression test for the
// HIGH data-loss bug: the secret-encryption AES key is HKDF-derived from the
// controller private key, so rotating that key would orphan every ciphertext
// unless secrets are re-sealed. It mirrors the RotateKeys ordering: snapshot the
// old derived key, promote a new controller key, derive the new key, Rekey, then
// confirm Get still returns the original plaintext.
func TestSecretStoreRekeyAcrossControllerKeyRotation(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)

	store := NewSecretStore(dir)
	const (
		name  = "db_password"
		value = "correct horse battery staple"
	)
	if err := store.Set(name, value); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// 1. Snapshot the pre-rotation derived key (controller key still active).
	oldKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatalf("DeriveSecretKey (old): %v", err)
	}

	// 2. Promote a new controller key — this is what would break decryption.
	promoteFreshControllerKey(t, keysDir)

	// 3. Derive the new key (now reads the promoted controller key).
	newKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatalf("DeriveSecretKey (new): %v", err)
	}
	if string(oldKey) == string(newKey) {
		t.Fatal("derived secret key did not change across controller key rotation; test would not exercise the bug")
	}

	// 4. Re-seal under the new key.
	if err := store.Rekey(oldKey, newKey); err != nil {
		t.Fatalf("Rekey: %v", err)
	}

	// 5. A FRESH store (cold read, new derived key from disk) must still decrypt.
	got, err := NewSecretStore(dir).Get(name)
	if err != nil {
		t.Fatalf("Get after rotation+Rekey: %v", err)
	}
	if got != value {
		t.Fatalf("Get after rotation = %q, want %q", got, value)
	}
}

// TestSecretStoreRotationWithoutRekeyOrphansSecrets documents the bug the fix
// guards against: promoting a new controller key WITHOUT a Rekey makes every
// secret undecryptable.
func TestSecretStoreRotationWithoutRekeyOrphansSecrets(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)

	if err := NewSecretStore(dir).Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	promoteFreshControllerKey(t, keysDir)

	// Without Rekey, a fresh store derives the NEW key and cannot open the old
	// ciphertext.
	if _, err := NewSecretStore(dir).Get("k"); err == nil {
		t.Fatal("expected Get to fail after controller key rotation without Rekey (orphaned ciphertext)")
	}
}

// TestSecretStoreRekeyNoSecrets is a no-op safety check: rekeying an empty store
// must not error.
func TestSecretStoreRekeyNoSecrets(t *testing.T) {
	dir := t.TempDir()
	writeControllerKey(t, dir)
	store := NewSecretStore(dir)
	oldKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatalf("DeriveSecretKey: %v", err)
	}
	if err := store.Rekey(oldKey, oldKey); err != nil {
		t.Fatalf("Rekey on empty store: %v", err)
	}
}

// TestSecretStoreRekeyWrongOldKeyAborts confirms Rekey fails cleanly (no write)
// when the old key cannot decrypt the existing ciphertext, so a bad key can never
// corrupt the store.
func TestSecretStoreRekeyWrongOldKeyAborts(t *testing.T) {
	dir := t.TempDir()
	writeControllerKey(t, dir)
	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	correctKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatalf("DeriveSecretKey: %v", err)
	}
	wrongOld := make([]byte, 32) // all-zero key, will not decrypt
	newKey := make([]byte, 32)
	for i := range newKey {
		newKey[i] = 0xAB
	}
	if err := store.Rekey(wrongOld, newKey); err == nil {
		t.Fatal("Rekey with wrong old key should fail")
	}
	// The store must be untouched: the original (correct-key) value still opens.
	got, err := NewSecretStore(dir).Get("k")
	if err != nil {
		t.Fatalf("Get after failed Rekey: %v", err)
	}
	if got != "v" {
		t.Fatalf("Get after failed Rekey = %q, want %q", got, "v")
	}
	_ = correctKey
}

func TestSecretStoreSetGet(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)

	if err := store.Set("api_key", "s3cr3t-value"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := store.Get("api_key")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "s3cr3t-value" {
		t.Fatalf("Get returned %q, want %q", got, "s3cr3t-value")
	}

	// Replacing keeps the value updated.
	if err := store.Set("api_key", "rotated-manually"); err != nil {
		t.Fatalf("Set replace: %v", err)
	}
	got, err = store.Get("api_key")
	if err != nil {
		t.Fatalf("Get after replace: %v", err)
	}
	if got != "rotated-manually" {
		t.Fatalf("Get after replace returned %q", got)
	}

	// Getting an unknown secret is an error.
	if _, err := store.Get("missing"); err == nil {
		t.Fatal("Get(missing) should error")
	}
}

func TestSecretStoreFilePermissions(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !testutil.PermIs(info, 0o600) {
		t.Fatalf("secrets.json perm = %o, want 0600", info.Mode().Perm())
	}
}

func TestSecretStoreList(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	for _, n := range []string{"zeta", "alpha", "mid"} {
		if err := store.Set(n, "value-for-"+n); err != nil {
			t.Fatalf("Set %s: %v", n, err)
		}
	}
	metas, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 3 {
		t.Fatalf("List returned %d entries, want 3", len(metas))
	}
	// Sorted by name.
	want := []string{"alpha", "mid", "zeta"}
	for i, m := range metas {
		if m.Name != want[i] {
			t.Fatalf("List[%d].Name = %q, want %q", i, m.Name, want[i])
		}
		if m.Created.IsZero() {
			t.Fatalf("List[%d].Created is zero", i)
		}
	}
}

// TestSecretStoreListNeverExposesValue asserts the value-free invariant: neither
// the SecretMeta struct nor the on-disk-derived metadata leaks a secret value.
func TestSecretStoreListNeverExposesValue(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	const secret = "TOP-SECRET-LEAK-CANARY"
	if err := store.Set("canary", secret); err != nil {
		t.Fatalf("Set: %v", err)
	}
	metas, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 1 {
		t.Fatalf("List returned %d entries, want 1", len(metas))
	}
	m := metas[0]
	if m.Name != "canary" {
		t.Fatalf("meta name = %q", m.Name)
	}
	// The meta struct must not carry the value anywhere a caller could read it.
	if strings.Contains(m.Name, secret) {
		t.Fatal("List meta name exposed the secret value")
	}
	// Render every field of the metadata, however it is printed (FND-0724): a
	// field added to SecretMeta and filled with the value must fail here, not
	// only Name and Created.
	asJSON, err := json.Marshal(metas)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{string(asJSON), fmt.Sprintf("%+v", metas), fmt.Sprintf("%#v", metas)} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("List metadata exposed the secret value: %s", rendered)
		}
	}
}

func TestSecretStoreGenerateLength(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	for _, length := range []int{1, 8, 40, 100} {
		name := "gen"
		if err := store.Generate(name, length); err != nil {
			t.Fatalf("Generate(%d): %v", length, err)
		}
		v, err := store.Get(name)
		if err != nil {
			t.Fatalf("Get after Generate: %v", err)
		}
		if len(v) != length {
			t.Fatalf("Generate(%d) produced %d chars", length, len(v))
		}
		// Alphanumeric only.
		for _, r := range v {
			ok := (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
			if !ok {
				t.Fatalf("Generate produced non-alphanumeric char %q", string(r))
			}
		}
	}
	// Two generations differ (overwhelmingly likely with 40 chars).
	if err := store.Generate("a", 40); err != nil {
		t.Fatal(err)
	}
	first, _ := store.Get("a")
	if err := store.Generate("b", 40); err != nil {
		t.Fatal(err)
	}
	second, _ := store.Get("b")
	if first == second {
		t.Fatal("two 40-char generations were identical")
	}

	// Non-positive length is rejected.
	if err := store.Generate("bad", 0); err == nil {
		t.Fatal("Generate(0) should error")
	}
}

func TestSecretStoreRotate(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("db", "original"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Rotate("db", 32); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	v, err := store.Get("db")
	if err != nil {
		t.Fatalf("Get after Rotate: %v", err)
	}
	if v == "original" {
		t.Fatal("Rotate did not change the value")
	}
	if len(v) != 32 {
		t.Fatalf("Rotate produced %d chars, want 32", len(v))
	}
	// Rotating an unknown secret is an error.
	if err := store.Rotate("nope", 16); err == nil {
		t.Fatal("Rotate(unknown) should error")
	}
}

func TestSecretStoreRemove(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("temp", "value"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Remove("temp"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := store.Get("temp"); err == nil {
		t.Fatal("Get after Remove should error")
	}
	// Removing an unknown secret is an error.
	if err := store.Remove("temp"); err == nil {
		t.Fatal("Remove(unknown) should error")
	}
}

func TestValidateSecretName(t *testing.T) {
	valid := []string{"api_key", "DB-PASSWORD", "token.v2", "a", "A1._-"}
	for _, n := range valid {
		if err := ValidateSecretName(n); err != nil {
			t.Errorf("ValidateSecretName(%q) = %v, want nil", n, err)
		}
	}
	invalid := []string{
		"",           // empty
		"..",         // traversal + leading dot
		".hidden",    // leading dot
		"a/b",        // path separator
		"a\\b",       // backslash
		"a b",        // space
		"a$b",        // shell metachar
		"name=value", // equals
		"with..dots", // traversal substring
		"héllo",      // non-ascii
		"../escape",  // traversal
	}
	for _, n := range invalid {
		if err := ValidateSecretName(n); err == nil {
			t.Errorf("ValidateSecretName(%q) = nil, want error", n)
		}
	}

	// Validation is enforced by the store entrypoints too.
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("bad/name", "v"); err == nil {
		t.Fatal("Set with invalid name should error")
	}
	if _, err := store.Get(".."); err == nil {
		t.Fatal("Get with invalid name should error")
	}
}

// TestSecretStoreEncryptedAtRest asserts that after Set, the raw on-disk bytes
// of secrets.json never contain the plaintext value, carry the aesgcm-v1 marker,
// and that Get round-trips back to the exact original value.
func TestSecretStoreEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)

	const plaintext = "PLAINTEXT-CANARY-do-not-store-on-disk-12345"
	if err := store.Set("api_key", plaintext); err != nil {
		t.Fatalf("Set: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatalf("read secrets.json: %v", err)
	}
	if strings.Contains(string(raw), plaintext) {
		t.Fatal("secrets.json contains the plaintext secret value at rest")
	}
	if !strings.Contains(string(raw), "aesgcm-v1") {
		t.Fatalf("secrets.json missing encryption marker; got:\n%s", raw)
	}

	// Get returns the exact original value (decrypts correctly).
	got, err := store.Get("api_key")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != plaintext {
		t.Fatalf("Get returned %q, want %q", got, plaintext)
	}

	// A fresh store over the same dir derives the same key and decrypts too.
	fresh := NewSecretStore(dir)
	got, err = fresh.Get("api_key")
	if err != nil {
		t.Fatalf("Get from fresh store: %v", err)
	}
	if got != plaintext {
		t.Fatalf("fresh store Get returned %q, want %q", got, plaintext)
	}
}

// TestSecretStoreRotateEncrypted asserts a rotated value is stored encrypted
// (not present in plaintext on disk) and round-trips through Get.
func TestSecretStoreRotateEncrypted(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("db", "original"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Rotate("db", 48); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	rotated, err := store.Get("db")
	if err != nil {
		t.Fatalf("Get after Rotate: %v", err)
	}
	if rotated == "original" || len(rotated) != 48 {
		t.Fatalf("Rotate produced unexpected value %q (len %d)", rotated, len(rotated))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatalf("read secrets.json: %v", err)
	}
	if strings.Contains(string(raw), rotated) {
		t.Fatal("secrets.json contains the rotated plaintext value at rest")
	}
}

// TestSecretStoreLegacyPlaintextMigration writes a legacy plaintext secrets.json
// (no encryption marker), confirms it is read back correctly for back-compat,
// and confirms the next write transparently re-encrypts every value with no loss.
func TestSecretStoreLegacyPlaintextMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")

	// Hand-craft a legacy document: records carry only value+created, no "enc".
	legacy := map[string]any{
		"secrets": map[string]any{
			"legacy_a": map[string]any{"value": "legacy-value-A", "created": time.Now().UTC()},
			"legacy_b": map[string]any{"value": "legacy-value-B", "created": time.Now().UTC()},
		},
	}
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	// Sanity: the legacy file really is plaintext.
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "legacy-value-A") {
		t.Fatal("test setup: legacy file is not plaintext as expected")
	}

	var warnings strings.Builder
	captureSecretWarnings(t, &warnings)
	store := NewSecretStore(dir)

	// Back-compat: legacy plaintext reads correctly.
	if got, err := store.Get("legacy_a"); err != nil || got != "legacy-value-A" {
		t.Fatalf("Get(legacy_a) = %q, %v; want legacy-value-A, nil", got, err)
	}
	if got, err := store.Get("legacy_b"); err != nil || got != "legacy-value-B" {
		t.Fatalf("Get(legacy_b) = %q, %v; want legacy-value-B, nil", got, err)
	}

	// The next mutating write must upgrade EVERY record, including the untouched
	// legacy_b, not just the one being added.
	if err := store.Set("new_c", "new-value-C"); err != nil {
		t.Fatalf("Set new_c: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read upgraded file: %v", err)
	}
	for _, plaintext := range []string{"legacy-value-A", "legacy-value-B", "new-value-C"} {
		if strings.Contains(string(raw), plaintext) {
			t.Fatalf("after upgrade, secrets.json still contains plaintext %q", plaintext)
		}
	}
	// Every record must now be encrypted: confirm via the marker count.
	if n := strings.Count(string(raw), "aesgcm-v1"); n != 3 {
		t.Fatalf("expected 3 encrypted records after upgrade, found %d markers", n)
	}
	// All values still readable after the upgrade — nothing lost.
	for name, want := range map[string]string{
		"legacy_a": "legacy-value-A",
		"legacy_b": "legacy-value-B",
		"new_c":    "new-value-C",
	} {
		if got, err := store.Get(name); err != nil || got != want {
			t.Fatalf("after upgrade Get(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
}

// TestSecretKeySourcePinnedToControllerKey is the regression for the MED finding:
// once the secret key is derived from the controller key, the SOURCE is pinned.
// Deleting the controller key (so derivation would otherwise silently fall back
// to a fresh dedicated key file and a DIFFERENT key) must instead fail with a
// clear "source unavailable" error rather than bricking decryption silently.
func TestSecretKeySourcePinnedToControllerKey(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)

	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// The pin file must now record the controller source.
	pin, err := os.ReadFile(filepath.Join(keysDir, secretKeySourceFile))
	if err != nil {
		t.Fatalf("read pin: %v", err)
	}
	if got := strings.TrimSpace(string(pin)); got != "controller:id_ed25519" {
		t.Fatalf("pinned source = %q, want controller:id_ed25519", got)
	}

	// Remove the controller private key. A fresh derivation must NOT silently flip
	// to the dedicated key file; it must error clearly.
	if err := os.Remove(filepath.Join(keysDir, "id_ed25519")); err != nil {
		t.Fatalf("remove controller key: %v", err)
	}
	_, err = deriveSecretKey(dir)
	if err == nil {
		t.Fatal("deriveSecretKey should fail when the pinned controller key is gone")
	}
	if !strings.Contains(err.Error(), "unavailable") || !strings.Contains(err.Error(), "controller:id_ed25519") {
		t.Fatalf("error = %q, want a clear 'source unavailable' for controller:id_ed25519", err)
	}
}

// TestSecretKeySourcePinnedToDedicatedFile asserts the pin also covers the
// dedicated-file path: a bare dir (no controller key) pins to the dedicated file,
// and the recorded source is honored on later reads.
// TestDeriveSecretKeyStableAfterWipe is a regression guard for the
// defense-in-depth zeroization added to the derivation paths: zeroing the raw
// key-file / private-key buffers after HKDF must NOT change the derived key.
// Repeated derivations from the same dir must return byte-identical keys, and a
// round-trip seal/open under those keys must succeed, for BOTH the dedicated-file
// and controller-key sources.
func TestDeriveSecretKeyStableAfterWipe(t *testing.T) {
	t.Run("dedicated", func(t *testing.T) {
		dir := t.TempDir() // no controller key => dedicated fallback
		k1, err := deriveSecretKey(dir)
		if err != nil {
			t.Fatalf("derive #1: %v", err)
		}
		k2, err := deriveSecretKey(dir)
		if err != nil {
			t.Fatalf("derive #2: %v", err)
		}
		if string(k1) != string(k2) {
			t.Fatal("dedicated derivation not stable across calls after wipe")
		}
		enc, err := encryptValue(k1, "payload")
		if err != nil {
			t.Fatalf("encrypt: %v", err)
		}
		if got, err := decryptValue(k2, enc); err != nil || got != "payload" {
			t.Fatalf("round-trip across derivations = %q, %v; want payload, nil", got, err)
		}
	})

	t.Run("controller", func(t *testing.T) {
		dir := t.TempDir()
		writeControllerKey(t, dir)
		k1, err := deriveSecretKey(dir)
		if err != nil {
			t.Fatalf("derive #1: %v", err)
		}
		k2, err := deriveSecretKey(dir)
		if err != nil {
			t.Fatalf("derive #2: %v", err)
		}
		if string(k1) != string(k2) {
			t.Fatal("controller derivation not stable across calls after wipe")
		}
	})
}

func TestSecretKeySourcePinnedToDedicatedFile(t *testing.T) {
	dir := t.TempDir() // no controller key present
	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	pin, err := os.ReadFile(filepath.Join(dir, "keys", secretKeySourceFile))
	if err != nil {
		t.Fatalf("read pin: %v", err)
	}
	if got := strings.TrimSpace(string(pin)); got != "dedicated:secret.key" {
		t.Fatalf("pinned source = %q, want dedicated:secret.key", got)
	}
	// A fresh store still reads it back (dedicated key file is stable).
	if got, err := NewSecretStore(dir).Get("k"); err != nil || got != "v" {
		t.Fatalf("Get from fresh store = %q, %v; want v, nil", got, err)
	}
}

// A deleted dedicated key file must not be replaced by a fresh random key while
// secrets sealed under it exist: that would orphan them silently. With nothing
// sealed, re-creating it is harmless and still works.
func TestSecretKeyMissingDedicatedFileFailsClosed(t *testing.T) {
	dir := t.TempDir() // no controller key present
	if err := NewSecretStore(dir).Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	keyPath := filepath.Join(dir, "keys", secretKeyFile)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSecretStore(dir).Get("k"); err == nil || !strings.Contains(err.Error(), "restore it from a backup") {
		t.Fatalf("Get with the dedicated key file gone = %v, want a fail-closed error", err)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("a new dedicated key file was created: %v", err)
	}

	// An unreadable secret can still be removed (no decryption needed). Once
	// nothing is sealed, the key file is simply re-created on demand.
	if err := NewSecretStore(dir).Remove("k"); err != nil {
		t.Fatalf("Remove of an unreadable secret: %v", err)
	}
	if err := NewSecretStore(dir).Set("k2", "v2"); err != nil {
		t.Fatalf("Set with no sealed secrets left: %v", err)
	}
	if got, err := NewSecretStore(dir).Get("k2"); err != nil || got != "v2" {
		t.Fatalf("Get k2 = %q, %v", got, err)
	}
}

// TestSecretKeyPinBlocksControllerToDedicatedFlip proves the exact silent-flip
// the finding warns about is now blocked: with secrets pinned to the controller
// key, even if a dedicated secret.key is ALSO present on disk, removing the
// controller key must error rather than decrypt-with-the-wrong-(dedicated)-key.
func TestSecretKeyPinBlocksControllerToDedicatedFlip(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)

	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// Stage a dedicated key file too, so a naive fallback WOULD find a usable key.
	if _, err := loadOrCreateSecretKeyFile(keysDir); err != nil {
		t.Fatalf("stage dedicated key: %v", err)
	}
	// Remove the pinned controller key.
	if err := os.Remove(filepath.Join(keysDir, "id_ed25519")); err != nil {
		t.Fatalf("remove controller key: %v", err)
	}

	// Get must fail clearly, NOT silently return garbage from the dedicated key.
	if _, err := NewSecretStore(dir).Get("k"); err == nil {
		t.Fatal("Get should fail (pinned source gone), not flip to the dedicated key file")
	}
}

// TestSecretKeyHonorsConfigPrimaryKey covers the LOW finding: derivation must
// honor Config.Crypto.PrimaryKey when choosing the controller key source. With a
// config that names id_rsa4096 as primary AND both key types present, the pinned
// source must be id_rsa4096, not the hard-coded id_ed25519 default.
func TestSecretKeyHonorsConfigPrimaryKey(t *testing.T) {
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	// Generate BOTH an ed25519 and an rsa4096 controller key set.
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatalf("GenerateKeySet ed25519: %v", err)
	}
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmRSA4096, nil); err != nil {
		t.Fatalf("GenerateKeySet rsa: %v", err)
	}
	// Write a config that selects id_rsa4096 as the primary key.
	cfg := DefaultConfig(dir)
	cfg.Crypto.PrimaryKey = "id_rsa4096"
	cfg.Crypto.Algorithm = "rsa"
	if err := SaveConfig(ConfigPath(dir), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	if order := controllerKeyOrder(dir); len(order) == 0 || order[0] != "id_rsa4096" {
		t.Fatalf("controllerKeyOrder = %v, want id_rsa4096 first", order)
	}

	store := NewSecretStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	pin, err := os.ReadFile(filepath.Join(keysDir, secretKeySourceFile))
	if err != nil {
		t.Fatalf("read pin: %v", err)
	}
	if got := strings.TrimSpace(string(pin)); got != "controller:id_rsa4096" {
		t.Fatalf("pinned source = %q, want controller:id_rsa4096 (PrimaryKey honored)", got)
	}
}

// With the pin missing (or empty) while secrets.json already holds sealed
// records, the source that opens them is adopted and pinned, even when another
// source would be preferred for a fresh store (FND-0234).
func TestSecretKeyMissingPinAdoptsTheSourceThatOpensTheSecrets(t *testing.T) {
	for _, emptyPin := range []bool{false, true} {
		dir := t.TempDir() // no controller key: the secret is sealed under secret.key
		if err := NewSecretStore(dir).Set("k", "v"); err != nil {
			t.Fatalf("Set: %v", err)
		}
		keysDir := filepath.Join(dir, "keys")
		pinPath := filepath.Join(keysDir, secretKeySourceFile)
		if emptyPin {
			if err := os.WriteFile(pinPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(pinPath); err != nil {
			t.Fatal(err)
		}
		// A controller key appears: a fresh store would prefer it.
		writeControllerKey(t, dir)

		if got, err := NewSecretStore(dir).Get("k"); err != nil || got != "v" {
			t.Fatalf("emptyPin=%v: Get = %q, %v; want the secret sealed before the pin was lost", emptyPin, got, err)
		}
		pin, err := os.ReadFile(pinPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(pin)); got != dedicatedSourceID {
			t.Fatalf("emptyPin=%v: pinned %q, want %q (the source the secrets were sealed under)", emptyPin, got, dedicatedSourceID)
		}
	}
}

// When no source available now opens the sealed records, derivation fails and
// pins nothing, and it does not create a dedicated key file either.
func TestSecretKeyMissingPinWithNoMatchingSourceFailsClosed(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)
	if err := NewSecretStore(dir).Set("k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := os.Remove(filepath.Join(keysDir, secretKeySourceFile)); err != nil {
		t.Fatal(err)
	}
	// The controller key the secret was sealed under is replaced by another.
	for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
		if err := os.Remove(filepath.Join(keysDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeControllerKey(t, dir)

	if _, err := NewSecretStore(dir).Get("k"); err == nil || !strings.Contains(err.Error(), "no key source available now opens them") {
		t.Fatalf("Get = %v, want a fail-closed error", err)
	}
	for _, name := range []string{secretKeySourceFile, secretKeyFile} {
		if _, err := os.Stat(filepath.Join(keysDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was written although no source opens the secrets (stat err = %v)", name, err)
		}
	}
}

// captureSecretWarnings sends the store's warnings to w for the test.
func captureSecretWarnings(t *testing.T, w io.Writer) {
	t.Helper()
	orig := secretWarnings
	secretWarnings = w
	t.Cleanup(func() { secretWarnings = orig })
}

// writeLegacySecrets writes a secrets.json from before encryption at rest:
// records with only a value and a creation time.
func writeLegacySecrets(t *testing.T, dir string, values map[string]string) {
	t.Helper()
	doc := secretsDocument{Secrets: map[string]secretRecord{}}
	for name, value := range values {
		doc.Secrets[name] = secretRecord{Value: value, Created: time.Now().UTC()}
	}
	if err := NewSecretStore(dir).write(doc); err != nil {
		t.Fatal(err)
	}
}

// editSecrets rewrites secrets.json through fn, the way someone with write
// access to the file could.
func editSecrets(t *testing.T, dir string, fn func(doc *secretsDocument)) {
	t.Helper()
	store := NewSecretStore(dir)
	doc, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	fn(&doc)
	if err := store.write(doc); err != nil {
		t.Fatal(err)
	}
}

// FND-0236: a legacy plaintext store stayed plaintext until a mutating secret
// command ran. The first Get now encrypts the whole store and warns.
func TestSecretStoreGetEncryptsLegacyPlaintextStore(t *testing.T) {
	dir := t.TempDir()
	writeLegacySecrets(t, dir, map[string]string{"a": "legacy-value-A", "b": "legacy-value-B"})
	var warnings strings.Builder
	captureSecretWarnings(t, &warnings)

	if got, err := NewSecretStore(dir).Get("a"); err != nil || got != "legacy-value-A" {
		t.Fatalf("Get(a) = %q, %v", got, err)
	}
	raw, err := os.ReadFile(SecretsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"legacy-value-A", "legacy-value-B"} {
		if strings.Contains(string(raw), plain) {
			t.Fatalf("after Get, secrets.json still holds %q in plain text:\n%s", plain, raw)
		}
	}
	if !strings.Contains(warnings.String(), "2 secret(s) unencrypted") || !strings.Contains(warnings.String(), "now encrypted") {
		t.Fatalf("warning = %q, want one saying 2 secrets were encrypted", warnings.String())
	}
	warnings.Reset()
	for name, want := range map[string]string{"a": "legacy-value-A", "b": "legacy-value-B"} {
		if got, err := NewSecretStore(dir).Get(name); err != nil || got != want {
			t.Fatalf("after migration Get(%s) = %q, %v", name, got, err)
		}
	}
	if warnings.Len() != 0 {
		t.Fatalf("an encrypted store warned again: %q", warnings.String())
	}
}

// Encrypting a legacy store on read is best effort: when it cannot be written
// the value is still returned, with a warning.
func TestSecretStoreGetLegacyStoreMigrationFailureStillReturnsValue(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test user cannot write to")
	}
	dir := t.TempDir()
	writeLegacySecrets(t, dir, map[string]string{"a": "legacy-value-A"})
	var warnings strings.Builder
	captureSecretWarnings(t, &warnings)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if got, err := NewSecretStore(dir).Get("a"); err != nil || got != "legacy-value-A" {
		t.Fatalf("Get(a) = %q, %v; want the value despite the failed migration", got, err)
	}
	if !strings.Contains(warnings.String(), "could not be encrypted now") {
		t.Fatalf("warning = %q, want one saying the store is still unencrypted", warnings.String())
	}
}

// FND-0236: fleet never writes a plaintext record next to encrypted ones, so
// one there was put in by editing the file. Get refuses its value, and a
// write of another secret does not seal it into a trusted one.
func TestSecretStoreRefusesPlaintextRecordInEncryptedStore(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("real", "real-value"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("target", "target-value"); err != nil {
		t.Fatal(err)
	}
	editSecrets(t, dir, func(doc *secretsDocument) {
		doc.Secrets["target"] = secretRecord{Value: "injected-value", Created: time.Now().UTC()}
	})

	if got, err := NewSecretStore(dir).Get("target"); err == nil || !strings.Contains(err.Error(), "stored unencrypted") {
		t.Fatalf("Get(target) = %q, %v; want a refusal of the injected plaintext record", got, err)
	}
	if err := NewSecretStore(dir).Set("other", "other-value"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSecretStore(dir).Get("target"); err == nil {
		t.Fatal("a write of another secret sealed the injected plaintext record into a trusted value")
	}
	if got, err := NewSecretStore(dir).Get("real"); err != nil || got != "real-value" {
		t.Fatalf("Get(real) = %q, %v", got, err)
	}
	// Setting the secret again replaces the injected record.
	if err := NewSecretStore(dir).Set("target", "fresh-value"); err != nil {
		t.Fatal(err)
	}
	if got, err := NewSecretStore(dir).Get("target"); err != nil || got != "fresh-value" {
		t.Fatalf("after set again Get(target) = %q, %v", got, err)
	}
}

// FND-0235 / FND-0725: a sealed value is bound to its secret's name. Copying
// one record's value onto another name, putting back an older value of
// another secret, editing the name the value carries, or flipping a byte of
// the ciphertext all fail to open instead of returning the wrong plaintext.
func TestSecretStoreSealedValuesAreBoundToTheirName(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	for name, value := range map[string]string{"a": "value-of-a", "b": "value-of-b"} {
		if err := store.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	original := doc.Secrets
	if !secretValueBound(original["a"].Value) || !secretValueBound(original["b"].Value) {
		t.Fatalf("Set wrote unbound values: %+v", original)
	}
	if err := store.Rotate("b", 32); err != nil {
		t.Fatal(err)
	}
	oldB := original["b"]

	cases := map[string]func(doc *secretsDocument){
		"swap b onto a": func(doc *secretsDocument) { doc.Secrets["a"] = doc.Secrets["b"] },
		"old b onto a":  func(doc *secretsDocument) { doc.Secrets["a"] = oldB },
		"carried name edited": func(doc *secretsDocument) {
			rec := doc.Secrets["b"]
			rec.Value = secretBoundPrefix + "a" + strings.TrimPrefix(rec.Value, secretBoundPrefix+"b")
			doc.Secrets["a"] = rec
		},
		"ciphertext byte flipped": func(doc *secretsDocument) {
			rec := original["a"]
			i := strings.LastIndexByte(rec.Value, ':')
			sealed, err := base64.StdEncoding.DecodeString(rec.Value[i+1:])
			if err != nil {
				t.Fatal(err)
			}
			sealed[len(sealed)-1] ^= 0x01
			rec.Value = rec.Value[:i+1] + base64.StdEncoding.EncodeToString(sealed)
			doc.Secrets["a"] = rec
		},
	}
	for label, edit := range cases {
		t.Run(label, func(t *testing.T) {
			editSecrets(t, dir, func(doc *secretsDocument) {
				doc.Secrets["a"] = original["a"]
				edit(doc)
			})
			got, err := NewSecretStore(dir).Get("a")
			if err == nil {
				t.Fatalf("Get(a) = %q, want an error", got)
			}
			if strings.Contains(err.Error(), "value-of-") {
				t.Fatalf("error carries a secret value: %v", err)
			}
		})
	}
	editSecrets(t, dir, func(doc *secretsDocument) { doc.Secrets["a"] = original["a"] })
	if got, err := NewSecretStore(dir).Get("a"); err != nil || got != "value-of-a" {
		t.Fatalf("restored Get(a) = %q, %v", got, err)
	}
}

// Values sealed before name binding (and those a controller key rotation
// re-seals) carry no name. They still open, and the next write binds them.
func TestSecretStoreUnboundValuesStillOpenAndAreBoundOnWrite(t *testing.T) {
	dir := t.TempDir()
	store := NewSecretStore(dir)
	if err := store.Set("a", "placeholder"); err != nil {
		t.Fatal(err)
	}
	key, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	editSecrets(t, dir, func(doc *secretsDocument) {
		for name, value := range map[string]string{"a": "value-of-a", "b": "value-of-b"} {
			enc, err := encryptValue(key, value)
			if err != nil {
				t.Fatal(err)
			}
			doc.Secrets[name] = secretRecord{Value: enc, Enc: secretEncMarker, Created: time.Now().UTC()}
		}
	})
	for name, want := range map[string]string{"a": "value-of-a", "b": "value-of-b"} {
		if got, err := NewSecretStore(dir).Get(name); err != nil || got != want {
			t.Fatalf("unbound Get(%s) = %q, %v", name, got, err)
		}
	}
	if err := NewSecretStore(dir).Set("c", "value-of-c"); err != nil {
		t.Fatal(err)
	}
	doc, err := NewSecretStore(dir).read()
	if err != nil {
		t.Fatal(err)
	}
	for name, rec := range doc.Secrets {
		if !secretValueBound(rec.Value) {
			t.Fatalf("after a write %s is still unbound", name)
		}
	}
	for name, want := range map[string]string{"a": "value-of-a", "b": "value-of-b", "c": "value-of-c"} {
		if got, err := NewSecretStore(dir).Get(name); err != nil || got != want {
			t.Fatalf("after binding Get(%s) = %q, %v", name, got, err)
		}
	}
}

// Key rotation (key_rotation.go) re-seals records with the name-less
// helpers. It must still open name-bound values, and what it writes must
// still open.
func TestSecretStoreBoundValuesSurviveKeyRotationReseal(t *testing.T) {
	dir := t.TempDir()
	keysDir := writeControllerKey(t, dir)
	store := NewSecretStore(dir)
	for name, value := range map[string]string{"a": "value-of-a", "b": "value-of-b"} {
		if err := store.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	oldKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	promoteFreshControllerKey(t, keysDir)
	if err := resealSecretsForKeyOnDisk(dir, [][]byte{oldKey}); err != nil {
		t.Fatalf("re-seal after rotation: %v", err)
	}
	for name, want := range map[string]string{"a": "value-of-a", "b": "value-of-b"} {
		if got, err := NewSecretStore(dir).Get(name); err != nil || got != want {
			t.Fatalf("after re-seal Get(%s) = %q, %v", name, got, err)
		}
	}
	// SecretStore.Rekey binds what it re-seals.
	newKey, err := DeriveSecretKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewSecretStore(dir).Rekey(newKey, newKey); err != nil {
		t.Fatalf("Rekey: %v", err)
	}
	doc, err := NewSecretStore(dir).read()
	if err != nil {
		t.Fatal(err)
	}
	for name, rec := range doc.Secrets {
		if !secretValueBound(rec.Value) {
			t.Fatalf("Rekey left %s unbound", name)
		}
	}
}
