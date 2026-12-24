// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	_ "embed"
	"strings"
)

// embeddedSigningPublicKey hardcodes the CURRENT minisign release key into the
// binary so update verification does not depend on mutable runtime files.
// scripts/sync-signing-key.sh writes it at release time; its last line is the
// key itself.
//
//go:embed signing.pub
var embeddedSigningPublicKey string

// nextMinisignPublicKeys reserves the NEXT minisign release key(s). A release
// archive or manifest signed by any key here is accepted exactly like one
// signed by the current key, so the release key can be rotated without
// reinstalling every controller and agent by hand:
//
//  1. Generate the new minisign key pair and paste its public key text (the
//     two lines of its .pub file) into this list. Release as usual, still
//     signing with the current key.
//  2. Once the deployed controllers and agents run a release that has the new
//     key here, sign with the new key (MINISIGN_* secrets), sync it into
//     signing.pub, and move the old key's text here if old signatures must
//     still verify for a while; otherwise leave the list empty.
//
// After a key compromise, remove the compromised key from both places and
// release: the release signed by the next key is accepted by every client that
// already trusts it.
var nextMinisignPublicKeys = []string{}

// trustedMLDSA87Keys is the built-in list of post-quantum (ML-DSA-87) release
// public keys. To add one:
//
//  1. Run `go run ./tools/releasesign keygen -out <path outside the repo>`.
//     It writes the private key file (mode 0600, never printed) and prints
//     one line: a TrustedKey literal with the key id and public key.
//  2. Paste that line into this list (Status KeyStatusCurrent).
//  3. Store the private key file's content as the RELEASE_MLDSA87_SECRET_KEY
//     secret of the protected `release` GitHub environment, then delete or
//     archive the file offline.
//  4. For rotation, add the next key with Status KeyStatusNext one or more
//     releases before signing with it; a signature by any listed key verifies.
//
// While the list is empty a client does not require ML-DSA-87 signatures (dev
// builds and the release that first embeds a key keep working), and the
// release scripts refuse to build a release (validate-release-env.sh). Once a
// client embeds a key it refuses any release archive or manifest without a
// valid ML-DSA-87 signature by a listed key, in addition to minisign.
var trustedMLDSA87Keys = []TrustedKey{
	{ID: "ec33bc98886e5cb1", Algorithm: AlgorithmMLDSA87, Status: KeyStatusCurrent, PublicKey: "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"},
}

// TrustedMLDSA87Keys returns a copy of the built-in ML-DSA-87 key list.
func TrustedMLDSA87Keys() []TrustedKey {
	return append([]TrustedKey(nil), trustedMLDSA87Keys...)
}

// TrustedMinisignPublicKeys returns every minisign key a release signature may
// come from: the current key first, then the reserved next keys.
func TrustedMinisignPublicKeys() []string {
	keys := []string{embeddedSigningPublicKey}
	for _, key := range nextMinisignPublicKeys {
		if strings.TrimSpace(key) != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// trustSet is the set of public keys one verification trusts. Production code
// uses defaultTrustSet; tests pass their own through an unexported option
// instead of changing the package defaults.
type trustSet struct {
	minisign []string
	// mldsa87 empty means ML-DSA-87 signatures are not required.
	mldsa87 []TrustedKey
}

func defaultTrustSet() trustSet {
	return trustSet{minisign: TrustedMinisignPublicKeys(), mldsa87: TrustedMLDSA87Keys()}
}

// requiresPQ reports whether this trust set requires ML-DSA-87 signatures.
func (t trustSet) requiresPQ() bool { return len(t.mldsa87) > 0 }

// withMinisignOverride replaces the minisign keys with key when key is set
// (ApplyOptions.SigningPublicKey: tests and explicit callers).
func (t trustSet) withMinisignOverride(key string) trustSet {
	if strings.TrimSpace(key) != "" {
		t.minisign = []string{key}
	}
	return t
}
