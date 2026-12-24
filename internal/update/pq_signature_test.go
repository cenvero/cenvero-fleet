// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

func newTestPQKey(t *testing.T, status KeyStatus) (*mldsa.PrivateKey, TrustedKey) {
	t.Helper()
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	public := key.PublicKey().Bytes()
	return key, TrustedKey{
		ID:        MLDSA87KeyID(public),
		Algorithm: AlgorithmMLDSA87,
		Status:    status,
		PublicKey: base64.StdEncoding.EncodeToString(public),
	}
}

// withArchivePQ signs archive, released as version, with a new ML-DSA-87 key
// that opts trusts, and serves the signature.
func withArchivePQ(t *testing.T, opts ApplyOptions, version string, archive []byte) ApplyOptions {
	t.Helper()
	key, trusted := newTestPQKey(t, KeyStatusCurrent)
	name, err := releaseArchiveName(artifactRoleFor(opts.AgentBinary), mustCanonicalTestVersion(t, version), runtimeUpdateTarget())
	if err != nil {
		t.Fatal(err)
	}
	signature, err := SignPQ(key, PurposeReleaseArchive, name, archive)
	if err != nil {
		t.Fatal(err)
	}
	download := opts.DownloadURL
	opts.SigningMLDSA87Keys = []TrustedKey{trusted}
	opts.DownloadURL = func(ctx context.Context, rawURL string) ([]byte, error) {
		if strings.HasSuffix(rawURL, PQSignatureSuffix) {
			return signature, nil
		}
		return download(ctx, rawURL)
	}
	return opts
}

// withPQ adds ML-DSA-87 signatures by key for the release archive and the
// manifest.
func (r testRelease) withPQ(t *testing.T, key *mldsa.PrivateKey, version string) testRelease {
	t.Helper()
	files := make(map[string][]byte, len(r.files)+2)
	for k, v := range r.files {
		files[k] = v
	}
	entry := r.manifest.Binaries[version][runtimeUpdateTarget()]
	name, err := releaseArchiveName(artifactRoleFleet, version, runtimeUpdateTarget())
	if err != nil {
		t.Fatal(err)
	}
	archiveSig, err := SignPQ(key, PurposeReleaseArchive, name, files[entry.URL])
	if err != nil {
		t.Fatal(err)
	}
	manifestSig, err := SignPQ(key, PurposeReleaseManifest, ManifestSignedName, r.body)
	if err != nil {
		t.Fatal(err)
	}
	files[entry.URL+PQSignatureSuffix] = archiveSig
	files[testManifestURL+PQSignatureSuffix] = manifestSig
	r.files = files
	return r
}

func TestPQSignatureRoundTripAndRejections(t *testing.T) {
	t.Parallel()
	key, trusted := newTestPQKey(t, KeyStatusCurrent)
	content := []byte("archive bytes")
	const name = "fleet_1.2.3_linux_amd64.tar.gz"
	sig, err := SignPQ(key, PurposeReleaseArchive, name, content)
	if err != nil {
		t.Fatal(err)
	}
	keys := []TrustedKey{trusted}
	if err := VerifyPQ(keys, PurposeReleaseArchive, name, content, sig); err != nil {
		t.Fatalf("valid signature: %v", err)
	}
	for _, tc := range []struct {
		name    string
		keys    []TrustedKey
		purpose string
		file    string
		content []byte
		sig     []byte
		want    string
	}{
		{"tampered content", keys, PurposeReleaseArchive, name, []byte("archive bytes!"), sig, "SHA-256 differs"},
		{"other file name (role or version swap)", keys, PurposeReleaseArchive, "fleet-agent_1.2.3_linux_amd64.tar.gz", content, sig, "not release-archive"},
		{"archive signature used as manifest", keys, PurposeReleaseManifest, ManifestSignedName, content, sig, "not release-manifest"},
		{"no trusted key", nil, PurposeReleaseArchive, name, content, sig, "no ML-DSA-87 public key"},
		{"garbage", keys, PurposeReleaseArchive, name, content, []byte("not a signature"), "not a"},
		{"oversized", keys, PurposeReleaseArchive, name, content, bytes.Repeat([]byte("a"), maxPQSignatureFileSize+1), "larger than"},
	} {
		if err := VerifyPQ(tc.keys, tc.purpose, tc.file, tc.content, tc.sig); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}

	_, other := newTestPQKey(t, KeyStatusCurrent)
	if err := VerifyPQ([]TrustedKey{other}, PurposeReleaseArchive, name, content, sig); err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("wrong key: %v", err)
	}

	// A signature whose bytes were altered (same key id) fails the ML-DSA check.
	parsed, err := ParsePQSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Signature[10] ^= 1
	forged, err := parsed.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPQ(keys, PurposeReleaseArchive, name, content, forged); err == nil || !strings.Contains(err.Error(), "verification failed") {
		t.Fatalf("altered signature: %v", err)
	}

	// A signature with a context other than ours is not accepted.
	sum := sha256.Sum256(content)
	raw, err := key.Sign(nil, PQSignedMessage(PurposeReleaseArchive, name, sum[:]), &mldsa.Options{Context: "other"})
	if err != nil {
		t.Fatal(err)
	}
	parsed.Signature = raw
	otherContext, _ := parsed.MarshalText()
	if err := VerifyPQ(keys, PurposeReleaseArchive, name, content, otherContext); err == nil {
		t.Fatal("signature with a foreign context accepted")
	}
}

// FND-0108 for the PQ list: a release signed by the reserved next key is
// accepted; trusted list entries are checked for a matching id and size.
func TestPQKeyRotationAndListValidation(t *testing.T) {
	t.Parallel()
	_, current := newTestPQKey(t, KeyStatusCurrent)
	nextKey, next := newTestPQKey(t, KeyStatusNext)
	sig, err := SignPQ(nextKey, PurposeReleaseManifest, ManifestSignedName, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPQ([]TrustedKey{current, next}, PurposeReleaseManifest, ManifestSignedName, []byte("{}"), sig); err != nil {
		t.Fatalf("signature by the next key: %v", err)
	}

	badID := current
	badID.ID = "0000000000000000"
	short := current
	short.PublicKey = base64.StdEncoding.EncodeToString([]byte("short"))
	badStatus := current
	badStatus.Status = "revoked"
	badAlg := current
	badAlg.Algorithm = "ML-DSA-44"
	for name, entry := range map[string]TrustedKey{"id": badID, "size": short, "status": badStatus, "algorithm": badAlg} {
		if _, err := ParseTrustedMLDSA87Key(entry); err == nil {
			t.Errorf("trusted key with a bad %s accepted", name)
		}
	}

	// The list built into this binary must be well formed.
	for _, entry := range TrustedMLDSA87Keys() {
		if _, err := ParseTrustedMLDSA87Key(entry); err != nil {
			t.Errorf("built-in ML-DSA-87 key: %v", err)
		}
	}
}

// Hybrid: with an ML-DSA-87 key trusted, apply needs BOTH signatures on the
// archive and on the manifest; with no ML-DSA-87 key trusted (releases
// up to v2.7.0) minisign alone is enough.
func TestApplyRequiresBothSignaturesWhenAPQKeyIsTrusted(t *testing.T) {
	t.Parallel()
	minisignKey := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	hybrid := trustSet{minisign: []string{minisignKey.public}, mldsa87: []TrustedKey{pqTrusted}}
	base := newTestRelease(t, minisignKey, "v1.2.3", 1, testManifestNow, time.Hour)
	full := base.withPQ(t, pqKey, "v1.2.3")
	archiveURL := base.manifest.Binaries["v1.2.3"][runtimeUpdateTarget()].URL

	result, err := applySignedRelease(t, trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), full, hybrid)
	if err != nil || !result.Applied || !result.SignatureVerified || !result.PostQuantumVerified {
		t.Fatalf("hybrid release: %+v %v", result, err)
	}

	without := func(urls ...string) testRelease {
		r := full
		r.files = map[string][]byte{}
		for k, v := range full.files {
			r.files[k] = v
		}
		for _, u := range urls {
			delete(r.files, u)
		}
		return r
	}
	for name, release := range map[string]testRelease{
		"archive without ML-DSA-87 signature":  without(archiveURL + PQSignatureSuffix),
		"manifest without ML-DSA-87 signature": without(testManifestURL + PQSignatureSuffix),
		"archive without minisign signature":   without(archiveURL + ".minisig"),
		"manifest without minisign signature":  without(testManifestURL + ".minisig"),
	} {
		if _, err := applySignedRelease(t, trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), release, hybrid); err == nil {
			t.Errorf("%s: applied", name)
		}
	}

	// An ML-DSA-87 signature of the agent archive does not verify as the
	// controller archive.
	swapped := without()
	agentName, _ := releaseArchiveName(artifactRoleFleetAgent, "v1.2.3", runtimeUpdateTarget())
	agentSig, err := SignPQ(pqKey, PurposeReleaseArchive, agentName, full.files[archiveURL])
	if err != nil {
		t.Fatal(err)
	}
	swapped.files[archiveURL+PQSignatureSuffix] = agentSig
	if _, err := applySignedRelease(t, trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), swapped, hybrid); err == nil {
		t.Fatal("an agent archive signature was accepted for the controller archive")
	}

	// Empty ML-DSA-87 list: no post-quantum signature needed.
	classic := trustSet{minisign: []string{minisignKey.public}}
	result, err = applySignedRelease(t, trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), base, classic)
	if err != nil || !result.Applied || result.PostQuantumVerified {
		t.Fatalf("classic release with an empty ML-DSA-87 list: %+v %v", result, err)
	}
}

// The verifier behind VerifyReleaseArchive (release tool): both signatures,
// bound to role/version/target, and requirePQ refuses an empty ML-DSA-87 list.
func TestVerifyReleaseArchiveBindsAndRequiresPQ(t *testing.T) {
	t.Parallel()
	minisignKey := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	archive := []byte("archive")
	minisig := minisign.SignWithComments(minisignKey.private, archive, "cenvero-fleet fleet-agent v1.2.3 linux-arm64", "test")
	pqSig, err := SignPQ(pqKey, PurposeReleaseArchive, "fleet-agent_1.2.3_linux_arm64.tar.gz", archive)
	if err != nil {
		t.Fatal(err)
	}
	hybrid := trustSet{minisign: []string{minisignKey.public}, mldsa87: []TrustedKey{pqTrusted}}
	if err := verifyReleaseArchive(hybrid, archive, minisig, pqSig, "fleet-agent", "1.2.3", "linux-arm64", true); err != nil {
		t.Fatalf("valid archive: %v", err)
	}
	if err := verifyReleaseArchive(hybrid, archive, minisig, pqSig, "fleet-agent", "1.2.3", "linux-amd64", true); err == nil {
		t.Fatal("archive accepted for another target")
	}
	if err := verifyReleaseArchive(hybrid, archive, minisig, nil, "fleet-agent", "1.2.3", "linux-arm64", true); err == nil {
		t.Fatal("archive accepted without its ML-DSA-87 signature")
	}
	classic := trustSet{minisign: []string{minisignKey.public}}
	if err := verifyReleaseArchive(classic, archive, minisig, nil, "fleet-agent", "1.2.3", "linux-arm64", false); err != nil {
		t.Fatalf("classic verification with an empty list: %v", err)
	}
	if err := verifyReleaseArchive(classic, archive, minisig, nil, "fleet-agent", "1.2.3", "linux-arm64", true); err == nil || !strings.Contains(err.Error(), "no ML-DSA-87 public key") {
		t.Fatalf("requirePQ with an empty list: %v", err)
	}
}
