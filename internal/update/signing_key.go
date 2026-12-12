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
// public keys. It is EMPTY until the owner generates the release key:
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
var trustedMLDSA87Keys = []TrustedKey{}

// TrustedMLDSA87Keys returns a copy of the built-in ML-DSA-87 key list.
func TrustedMLDSA87Keys() []TrustedKey {
	return append([]TrustedKey(nil), trustedMLDSA87Keys...)
}

// SigningPublicKey returns the embedded current minisign release key. It is
// exposed for controller-side verification of fleet-agent archives before SSH
// upload.
func SigningPublicKey() string {
	return embeddedSigningPublicKey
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
