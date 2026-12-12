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
}

func defaultTrustSet() trustSet {
	return trustSet{minisign: TrustedMinisignPublicKeys()}
}

// withMinisignOverride replaces the minisign keys with key when key is set
// (ApplyOptions.SigningPublicKey: tests and explicit callers).
func (t trustSet) withMinisignOverride(key string) trustSet {
	if strings.TrimSpace(key) != "" {
		t.minisign = []string{key}
	}
	return t
}
