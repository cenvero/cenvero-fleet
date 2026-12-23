// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package crypto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/crypto/ssh"
)

// checkPrivateKeyPerms refuses to load a private key that someone other than
// its owner can read or write, mirroring OpenSSH's "UNPROTECTED PRIVATE KEY
// FILE" check, or that belongs to another local user (see checkKeyOwner). Such
// a key may already be compromised, so we fail closed rather than silently
// trusting it.
//
// Permission bits are not meaningful on Windows, where Go reports synthetic
// modes, so the check is skipped there.
func checkPrivateKeyPerms(path string, info os.FileInfo) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf(
			"private key %s has insecure permissions %#o: it is accessible by group/others; "+
				"run `chmod 600 %s` (OpenSSH refuses such keys)",
			path, perm, path)
	}
	return checkKeyOwner(path, info)
}

// keyOwnerTrusted decides whether a private key owned by fileUID may be used
// by a process running as euid: its own keys and root's always may. Root may
// also use the key of the user who owns the directory it is in (`sudo fleet`
// on that user's config directory), but not a key somebody else put into a
// directory that is not theirs, whose private half that somebody knows.
func keyOwnerTrusted(fileUID, dirUID, euid int64) bool {
	return fileUID == euid || fileUID == 0 || (euid == 0 && fileUID == dirUID)
}

// restrictSigner limits an RSA signer to SHA-2 signatures. x/crypto otherwise
// falls back to ssh-rsa (SHA-1) with a peer that does not say which signature
// algorithms it accepts. Other key types have one algorithm and are returned
// as they are.
func restrictSigner(signer ssh.Signer) (ssh.Signer, error) {
	if signer.PublicKey().Type() != ssh.KeyAlgoRSA {
		return signer, nil
	}
	rsaSigner, ok := signer.(ssh.AlgorithmSigner)
	if !ok {
		return nil, errors.New("the RSA key cannot make SHA-2 signatures")
	}
	return ssh.NewSignerWithAlgorithms(rsaSigner, []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512})
}

// CheckHostKeyType reports whether signer can be the host key a fleet client
// is shown. Clients accept Ed25519 host keys, and RSA with SHA-2; with any
// other type every handshake fails with "no common algorithm for host key",
// which names neither the key nor the file.
func CheckHostKeyType(path string, signer ssh.Signer) error {
	switch keyType := signer.PublicKey().Type(); keyType {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoRSA:
		return nil
	default:
		return fmt.Errorf("host key %s is of type %s, which fleet controllers do not accept as a host key; "+
			"use an Ed25519 key, or point --host-key at a path that does not exist to have one generated", path, keyType)
	}
}

func LoadPrivateKeySigner(path string, passphrase []byte) (ssh.Signer, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat private key %s: %w", path, err)
	}
	if err := checkPrivateKeyPerms(path, info); err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path) // #nosec G304 -- path is controller/operator-selected key material and is validated by the key loader
	if err != nil {
		return nil, fmt.Errorf("read private key %s: %w", path, err)
	}

	signer, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return restrictSigner(signer)
	}

	var passphraseErr *ssh.PassphraseMissingError
	if errors.As(err, &passphraseErr) {
		if len(passphrase) == 0 {
			return nil, fmt.Errorf("private key %s requires a passphrase; passphrase-backed transport is not wired yet", path)
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, passphrase)
		if err != nil {
			return nil, fmt.Errorf("parse private key %s with passphrase: %w", path, err)
		}
		return restrictSigner(signer)
	}

	return nil, fmt.Errorf("parse private key %s: %w", path, err)
}

// EnsureEd25519Signer loads the private key at path, or generates an Ed25519
// key there when the file does not exist. A key that is already there is
// returned whatever its type (a reverse agent may identify itself with any);
// CheckHostKeyType tells whether it can serve as a host key.
func EnsureEd25519Signer(path string) (ssh.Signer, error) {
	switch _, err := os.Stat(path); {
	case err == nil:
		return LoadPrivateKeySigner(path, nil)
	case !os.IsNotExist(err):
		return nil, fmt.Errorf("stat private key %s: %w", path, err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create signer directory: %w", err)
	}

	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 host key: %w", err)
	}

	block, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		return nil, fmt.Errorf("marshal ed25519 host key: %w", err)
	}
	// The write fails if path exists by now: a concurrent process generated the
	// key first, and we load theirs instead of clobbering a live host key.
	if err := writeNewKeyFile(path, pem.EncodeToMemory(block), 0o600); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("write host key: %w", err)
	}
	return LoadPrivateKeySigner(path, nil)
}
