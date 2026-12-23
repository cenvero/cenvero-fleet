// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestLoadPrivateKeyRejectsInsecurePerms verifies a group/world-accessible
// private key is refused, mirroring OpenSSH's unprotected-key-file check.
func TestLoadPrivateKeyRejectsInsecurePerms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permissions are not enforced on Windows")
	}
	t.Parallel()
	dir := t.TempDir()
	if err := GenerateKeySet(dir, AlgorithmEd25519, nil); err != nil {
		t.Fatalf("GenerateKeySet: %v", err)
	}
	keyPath := filepath.Join(dir, "id_ed25519")

	// 0600 must load fine (sanity check of the happy path).
	if _, err := LoadPrivateKeySigner(keyPath, nil); err != nil {
		t.Fatalf("0600 key should load, got: %v", err)
	}

	// Loosen perms to group-readable and confirm it is now rejected.
	if err := os.Chmod(keyPath, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	_, err := LoadPrivateKeySigner(keyPath, nil)
	if err == nil {
		t.Fatal("group-readable private key must be rejected")
	}
	if !strings.Contains(err.Error(), "insecure permissions") {
		t.Fatalf("error %q should mention insecure permissions", err)
	}

	// World-writable must also be rejected.
	if err := os.Chmod(keyPath, 0o602); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if _, err := LoadPrivateKeySigner(keyPath, nil); err == nil {
		t.Fatal("world-writable private key must be rejected")
	}
}

// TestRSAPassphraseRoundTrip verifies the modern OpenSSH-format encryption used
// for passphrase-protected RSA keys can be generated and loaded back. This is
// the replacement for the deprecated x509.EncryptPEMBlock path.
func TestRSAPassphraseRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pass := []byte("correct horse battery staple")
	if err := GenerateKeySet(dir, AlgorithmRSA4096, pass); err != nil {
		t.Fatalf("GenerateKeySet(rsa, passphrase): %v", err)
	}
	keyPath := filepath.Join(dir, "id_rsa4096")

	// Sanity: the on-disk key is the modern OpenSSH format, not the legacy
	// "DEK-Info" PEM encryption that x509.EncryptPEMBlock produced.
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read rsa key: %v", err)
	}
	if strings.Contains(string(data), "DEK-Info") {
		t.Fatal("RSA key should not use the deprecated DEK-Info PEM encryption")
	}
	if !strings.Contains(string(data), "OPENSSH PRIVATE KEY") {
		t.Fatalf("RSA key should use the OpenSSH private-key format, got:\n%s", data)
	}

	// Wrong passphrase must fail; correct passphrase must load.
	if _, err := LoadPrivateKeySigner(keyPath, []byte("wrong")); err == nil {
		t.Fatal("loading with wrong passphrase should fail")
	}
	if _, err := LoadPrivateKeySigner(keyPath, pass); err != nil {
		t.Fatalf("loading with correct passphrase should succeed, got: %v", err)
	}
}

// TestRSAUnencryptedStillPKCS1 confirms the unencrypted RSA path is unchanged
// (legacy PKCS#1 PEM) and still loads.
func TestRSAUnencryptedStillPKCS1(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := GenerateKeySet(dir, AlgorithmRSA4096, nil); err != nil {
		t.Fatalf("GenerateKeySet(rsa): %v", err)
	}
	keyPath := filepath.Join(dir, "id_rsa4096")
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read rsa key: %v", err)
	}
	if !strings.Contains(string(data), "RSA PRIVATE KEY") {
		t.Fatalf("unencrypted RSA key should be PKCS#1 PEM, got:\n%s", data)
	}
	if _, err := LoadPrivateKeySigner(keyPath, nil); err != nil {
		t.Fatalf("unencrypted RSA key should load, got: %v", err)
	}
}

// TestMLDSA44Ed25519RoundTrip: the hybrid post-quantum key set is written in
// the OpenSSH format, loads back (with and without a passphrase), carries the
// OpenSSH key type on both halves, and produces signatures its own public key
// verifies. It also generates the Ed25519 key the controller keeps as its
// host key.
func TestMLDSA44Ed25519RoundTrip(t *testing.T) {
	if !PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	for _, passphrase := range [][]byte{nil, []byte("correct horse")} {
		dir := t.TempDir()
		if err := GenerateKeySet(dir, AlgorithmMLDSA44Ed25519, passphrase); err != nil {
			t.Fatalf("GenerateKeySet() error = %v", err)
		}
		for _, name := range []string{KeyFileMLDSA44Ed25519, KeyFileMLDSA44Ed25519 + ".pub", KeyFileEd25519, KeyFileEd25519 + ".pub"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Fatalf("expected %s to be generated: %v", name, err)
			}
		}
		privPath := filepath.Join(dir, KeyFileMLDSA44Ed25519)
		data, err := os.ReadFile(privPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(data), "-----BEGIN OPENSSH PRIVATE KEY-----") {
			t.Fatalf("private key is not in the OpenSSH format: %.40q", data)
		}
		if len(passphrase) > 0 {
			if _, err := LoadPrivateKeySigner(privPath, nil); err == nil {
				t.Fatal("a passphrase-protected key loaded without its passphrase")
			}
		}
		signer, err := LoadPrivateKeySigner(privPath, passphrase)
		if err != nil {
			t.Fatalf("LoadPrivateKeySigner() error = %v", err)
		}
		if got := signer.PublicKey().Type(); got != ssh.KeyAlgoMLDSA44Ed25519 {
			t.Fatalf("signer key type = %q, want %q", got, ssh.KeyAlgoMLDSA44Ed25519)
		}
		pubData, err := os.ReadFile(privPath + ".pub")
		if err != nil {
			t.Fatal(err)
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey(pubData)
		if err != nil {
			t.Fatalf("ParseAuthorizedKey(.pub) error = %v", err)
		}
		if string(pub.Marshal()) != string(signer.PublicKey().Marshal()) {
			t.Fatal("the .pub file does not match the private key")
		}
		msg := []byte("fleet")
		sig, err := signer.Sign(rand.Reader, msg)
		if err != nil {
			t.Fatalf("Sign() error = %v", err)
		}
		if err := pub.Verify(msg, sig); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
		if err := pub.Verify([]byte("other"), sig); err == nil {
			t.Fatal("signature verified against a different message")
		}
		fingerprints, err := Fingerprints(dir)
		if err != nil {
			t.Fatalf("Fingerprints() error = %v", err)
		}
		if fingerprints["mldsa44-ed25519"] != ssh.FingerprintSHA256(pub) || fingerprints["ed25519"] == "" {
			t.Fatalf("unexpected fingerprints %#v", fingerprints)
		}
		// Generation never overwrites an existing key.
		if err := GenerateKeyFile(dir, KeyFileMLDSA44Ed25519, passphrase); err == nil {
			t.Fatal("GenerateKeyFile overwrote an existing key")
		}
	}
}

func TestAlgorithmKeyFiles(t *testing.T) {
	if DefaultAlgorithm != AlgorithmMLDSA44Ed25519 || !DefaultAlgorithm.PostQuantum() {
		t.Fatalf("default algorithm %q is not the post-quantum one", DefaultAlgorithm)
	}
	cases := []struct {
		algo             Algorithm
		primary, hostKey string
		legacy           bool
	}{
		{AlgorithmMLDSA44Ed25519, KeyFileMLDSA44Ed25519, KeyFileEd25519, false},
		{AlgorithmEd25519, KeyFileEd25519, KeyFileEd25519, false},
		{AlgorithmRSA4096, KeyFileRSA4096, KeyFileRSA4096, true},
		{AlgorithmBoth, KeyFileEd25519, KeyFileEd25519, true},
	}
	for _, c := range cases {
		parsed, err := ParseAlgorithm(string(c.algo))
		if err != nil || parsed != c.algo {
			t.Fatalf("ParseAlgorithm(%q) = %q, %v", c.algo, parsed, err)
		}
		if c.algo.PrimaryKeyFile() != c.primary || c.algo.HostKeyFile() != c.hostKey || c.algo.Legacy() != c.legacy {
			t.Fatalf("%s: primary=%s host=%s legacy=%v", c.algo, c.algo.PrimaryKeyFile(), c.algo.HostKeyFile(), c.algo.Legacy())
		}
	}
	if _, err := ParseAlgorithm("ssh-mldsa-44"); err == nil {
		t.Fatal("a pure ML-DSA algorithm must not be offered")
	}
}

// A GenerateKeySet that fails part way publishes nothing, so the retry
// succeeds instead of failing with "file exists" on the half it left behind
// (FND-0067).
func TestGenerateKeySetFailureLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, KeyFileEd25519+".pub")
	if err := os.WriteFile(blocker, []byte("not mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateKeySet(dir, AlgorithmEd25519, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("GenerateKeySet() error = %v, want a file-exists error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, KeyFileEd25519)); !os.IsNotExist(err) {
		t.Fatalf("a failed GenerateKeySet left the private key behind (stat err = %v)", err)
	}
	if data, err := os.ReadFile(blocker); err != nil || string(data) != "not mine\n" {
		t.Fatalf("a failed GenerateKeySet touched a file it did not create: %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("a failed GenerateKeySet left files behind: %v", entries)
	}

	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := GenerateKeySet(dir, AlgorithmEd25519, nil); err != nil {
		t.Fatalf("retrying GenerateKeySet() error = %v", err)
	}
	for _, name := range []string{KeyFileEd25519, KeyFileEd25519 + ".pub"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("retry did not publish %s: %v", name, err)
		}
	}
	if err := GenerateKeyFile(dir, "id_unknown", nil); err == nil {
		t.Fatal("GenerateKeyFile accepted an unknown key file name")
	}
}

// Generated files carry the modes the rest of fleet relies on: a private
// directory, private keys only their owner can read, readable public keys.
func TestGeneratedKeyFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permissions are not enforced on Windows")
	}
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "keys")
	if err := GenerateKeySet(dir, AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(t.TempDir(), "agent", "host_key")
	if _, err := EnsureEd25519Signer(host); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		dir:                                0o700,
		filepath.Join(dir, KeyFileEd25519): 0o600,
		filepath.Join(dir, KeyFileEd25519+".pub"): 0o644,
		filepath.Dir(host):                        0o700,
		host:                                      0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %#o, want %#o", path, got, want)
		}
	}
}

func TestEd25519PassphraseIsApplied(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := GenerateKeySet(dir, AlgorithmEd25519, []byte("correct horse")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, KeyFileEd25519)
	for _, wrong := range [][]byte{nil, []byte("wrong")} {
		if _, err := LoadPrivateKeySigner(path, wrong); err == nil {
			t.Fatalf("the protected key loaded with passphrase %q", wrong)
		}
	}
	if _, err := LoadPrivateKeySigner(path, []byte("correct horse")); err != nil {
		t.Fatal(err)
	}
}

// FND-0068: an algorithm fleet does not know (a hand-edited config) is an
// error that names it, not a silent nothing or a key of another type.
func TestGenerateKeySetRejectsUnknownAlgorithm(t *testing.T) {
	t.Parallel()
	for _, algorithm := range []Algorithm{"rsa", ""} {
		dir := filepath.Join(t.TempDir(), "keys")
		err := GenerateKeySet(dir, algorithm, nil)
		if err == nil || !strings.Contains(err.Error(), "unknown key algorithm") {
			t.Fatalf("GenerateKeySet(%q) error = %v, want an unknown-algorithm error", algorithm, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("GenerateKeySet(%q) touched the key directory (stat err = %v)", algorithm, err)
		}
	}
}

// FND-0071: one damaged .pub file must not hide the other fingerprints.
func TestFingerprintsReportsADamagedKeyAlongsideTheOthers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := GenerateKeySet(dir, AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeyFileRSA4096+".pub"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Fingerprints(dir)
	if err != nil {
		t.Fatalf("Fingerprints() error = %v", err)
	}
	if !strings.HasPrefix(got["ed25519"], "SHA256:") {
		t.Errorf("ed25519 fingerprint = %q", got["ed25519"])
	}
	if !strings.HasPrefix(got["rsa4096"], "unavailable: ") {
		t.Errorf("damaged key is reported as %q, want an explanation", got["rsa4096"])
	}
	if _, listed := got["mldsa44-ed25519"]; listed {
		t.Error("a key that does not exist is listed")
	}
}

// FND-0074: an RSA key signs with SHA-2 only, encrypted on disk or not.
func TestRSASignerNeverUsesSHA1(t *testing.T) {
	t.Parallel()
	for _, passphrase := range [][]byte{nil, []byte("secret")} {
		dir := t.TempDir()
		if err := GenerateKeySet(dir, AlgorithmRSA4096, passphrase); err != nil {
			t.Fatal(err)
		}
		signer, err := LoadPrivateKeySigner(filepath.Join(dir, KeyFileRSA4096), passphrase)
		if err != nil {
			t.Fatal(err)
		}
		limited, ok := signer.(ssh.MultiAlgorithmSigner)
		if !ok {
			t.Fatalf("RSA signer %T does not say which algorithms it uses, so SHA-1 is among them", signer)
		}
		if got := limited.Algorithms(); !slices.Equal(got, []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512}) {
			t.Fatalf("RSA signature algorithms = %v", got)
		}
		if _, err := limited.SignWithAlgorithm(rand.Reader, []byte("m"), ssh.KeyAlgoRSA); err == nil {
			t.Fatal("the RSA signer made a SHA-1 signature")
		}
	}
}

// FND-0073: the owner of a private key counts as well as its mode.
func TestKeyOwnerTrusted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		file, dir, euid int64
		want            bool
	}{
		{"own key", 1000, 1000, 1000, true},
		{"root's key", 0, 0, 1000, true},
		{"root running, root's key", 0, 0, 0, true},
		{"sudo on a user's own key directory", 1000, 1000, 0, true},
		{"root running, a key planted in a shared directory", 1000, 0, 0, false},
		{"root running, a key planted in another user's directory", 1001, 1000, 0, false},
		{"another user's key", 1001, 1001, 1000, false},
		{"root running, directory owner unknown", 1000, -1, 0, false},
	} {
		if got := keyOwnerTrusted(c.file, c.dir, c.euid); got != c.want {
			t.Errorf("%s: trusted = %v, want %v", c.name, got, c.want)
		}
	}
}

// FND-0072: a host key no fleet client accepts is recognised by type.
func TestCheckHostKeyType(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	signer, err := EnsureEd25519Signer(filepath.Join(dir, "host"))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHostKeyType("host", signer); err != nil {
		t.Errorf("Ed25519 host key refused: %v", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ecdsa")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, err = EnsureEd25519Signer(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHostKeyType(path, signer); err == nil || !strings.Contains(err.Error(), "ecdsa-sha2-nistp256") || !strings.Contains(err.Error(), path) {
		t.Errorf("ECDSA host key: error = %v, want one naming the type and the file", err)
	}
}
