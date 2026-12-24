// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

const testManifestURL = "https://example.invalid/manifest.json"

var testManifestNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

type testMinisignKey struct {
	public  string
	private minisign.PrivateKey
}

func newTestMinisignKey(t *testing.T) testMinisignKey {
	t.Helper()
	pub, priv, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	text, err := pub.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	return testMinisignKey{public: string(text), private: priv}
}

// testRelease is a signed release of one fleet binary for this platform and
// the manifest that advertises it.
type testRelease struct {
	manifest Manifest
	body     []byte
	files    map[string][]byte
}

func (r testRelease) download(_ context.Context, rawURL string) ([]byte, error) {
	data, ok := r.files[rawURL]
	if !ok {
		return nil, fmt.Errorf("404 %s", rawURL)
	}
	return data, nil
}

func (r testRelease) manifestBody(context.Context, string) ([]byte, error) { return r.body, nil }

// newTestRelease builds a release of version with a manifest of sequence seq
// valid from issued for lifetime, all signed by key.
func newTestRelease(t *testing.T, key testMinisignKey, version string, seq int64, issued time.Time, lifetime time.Duration) testRelease {
	t.Helper()
	archive := tarGzArchive(t, runtimeExecutableName(), []byte("new-binary "+version), 0o755)
	sum := sha256.Sum256(archive)
	archiveURL := "https://example.invalid/" + version + "/fleet.tar.gz"
	canonical := mustCanonicalTestVersion(t, version)
	manifest := Manifest{
		Channels: map[string]ChannelInfo{"stable": {Version: version}},
		Binaries: map[string]map[string]BinaryInfo{version: {runtimeUpdateTarget(): {
			URL: archiveURL, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(archive)), Signature: archiveURL + ".minisig",
		}}},
		IssuedAt:  issued.UTC().Format(time.RFC3339),
		ExpiresAt: issued.Add(lifetime).UTC().Format(time.RFC3339),
		Sequence:  seq,
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return testRelease{
		manifest: manifest,
		body:     body,
		files: map[string][]byte{
			archiveURL:                   archive,
			archiveURL + ".minisig":      minisign.SignWithComments(key.private, archive, "cenvero-fleet fleet "+canonical+" "+runtimeUpdateTarget(), "test"),
			testManifestURL + ".minisig": minisign.SignWithComments(key.private, body, manifestTrustedComment, "test"),
		},
	}
}

func applySignedRelease(t *testing.T, configDir, executablePath string, release testRelease, trust trustSet) (ApplyResult, error) {
	t.Helper()
	return Apply(context.Background(), ApplyOptions{
		ManifestURL:    testManifestURL,
		Channel:        "stable",
		ConfigDir:      configDir,
		ExecutablePath: executablePath,
		CurrentVersion: "v1.0.0",
		DownloadURL:    release.download,
		Now:            func() time.Time { return testManifestNow },
		trust:          &trust,
		manifestBody:   release.manifestBody,
	})
}

func verifyTestManifest(t *testing.T, release testRelease, trust trustSet, now time.Time) (manifestResult, error) {
	t.Helper()
	parsed, err := url.Parse(testManifestURL)
	if err != nil {
		t.Fatal(err)
	}
	return verifyFetchedManifest(context.Background(), parsed, release.body, manifestCheck{
		trust: trust, now: func() time.Time { return now }, fetchSignature: release.download,
	})
}

// FND-0102/FND-0363: the manifest is only trusted with a valid signature by a
// trusted key over its exact bytes, the manifest trusted comment and a current
// validity window.
func TestManifestSignatureIsRequired(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	trust := trustSet{minisign: []string{key.public}}
	good := newTestRelease(t, key, "v1.2.3", 5, testManifestNow.Add(-time.Hour), 30*24*time.Hour)

	if result, err := verifyTestManifest(t, good, trust, testManifestNow); err != nil || !result.verified || result.manifest.Sequence != 5 {
		t.Fatalf("valid signed manifest: verified=%v err=%v", result.verified, err)
	}

	tampered := good
	tampered.body = []byte(strings.Replace(string(good.body), "v1.2.3", "v1.2.4", 1))
	if _, err := verifyTestManifest(t, tampered, trust, testManifestNow); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("tampered manifest accepted: %v", err)
	}

	other := newTestMinisignKey(t)
	if _, err := verifyTestManifest(t, good, trustSet{minisign: []string{other.public}}, testManifestNow); err == nil {
		t.Fatal("manifest signed by an untrusted key accepted")
	}

	missing := testRelease{body: good.body, files: map[string][]byte{}}
	if _, err := verifyTestManifest(t, missing, trust, testManifestNow); err == nil || !strings.Contains(err.Error(), "download manifest signature") {
		t.Fatalf("unsigned manifest accepted: %v", err)
	}

	// An archive signature (different trusted comment) is not a manifest
	// signature, even over the same bytes.
	wrongComment := testRelease{body: good.body, files: map[string][]byte{
		testManifestURL + ".minisig": minisign.SignWithComments(key.private, good.body, "cenvero-fleet fleet v1.2.3 "+runtimeUpdateTarget(), "test"),
	}}
	if _, err := verifyTestManifest(t, wrongComment, trust, testManifestNow); err == nil || !strings.Contains(err.Error(), "trusted comment") {
		t.Fatalf("manifest with an archive trusted comment accepted: %v", err)
	}

	if _, err := verifyTestManifest(t, good, trust, testManifestNow.Add(31*24*time.Hour)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired manifest accepted: %v", err)
	}

	unstamped := newTestRelease(t, key, "v1.2.3", 0, testManifestNow, time.Hour)
	if _, err := verifyTestManifest(t, unstamped, trust, testManifestNow); err == nil || !strings.Contains(err.Error(), "sequence") {
		t.Fatalf("signed manifest without a sequence accepted: %v", err)
	}
}

// FND-0108: a signature by the reserved next key is accepted like one by the
// current key, so the release key can rotate.
func TestManifestAndArchiveAcceptTheNextKey(t *testing.T) {
	t.Parallel()
	current := newTestMinisignKey(t)
	next := newTestMinisignKey(t)
	release := newTestRelease(t, next, "v1.2.3", 1, testManifestNow, 30*24*time.Hour)
	trust := trustSet{minisign: []string{current.public, next.public}}

	executablePath := writeTestExecutable(t, []byte("old-binary"), 0o755)
	result, err := applySignedRelease(t, trustedTestConfigDir(t), executablePath, release, trust)
	if err != nil || !result.Applied || !result.SignatureVerified {
		t.Fatalf("release signed by the next key: result=%+v err=%v", result, err)
	}
	if _, err := applySignedRelease(t, trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), release, trustSet{minisign: []string{current.public}}); err == nil {
		t.Fatal("release signed by a key that is not trusted was applied")
	}
}

// D11: a client refuses a manifest older than one it already accepted, and
// accepts the same manifest again.
func TestApplyRefusesARolledBackManifest(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	trust := trustSet{minisign: []string{key.public}}
	configDir := trustedTestConfigDir(t)

	newer := newTestRelease(t, key, "v1.2.3", 7, testManifestNow.Add(-time.Hour), 30*24*time.Hour)
	if _, err := applySignedRelease(t, configDir, writeTestExecutable(t, []byte("old"), 0o755), newer, trust); err != nil {
		t.Fatalf("apply sequence 7: %v", err)
	}
	if _, err := os.Stat(manifestFloorPath(configDir)); err != nil {
		t.Fatalf("accepted manifest was not recorded: %v", err)
	}
	if _, err := applySignedRelease(t, configDir, writeTestExecutable(t, []byte("old"), 0o755), newer, trust); err != nil {
		t.Fatalf("the same manifest again was refused: %v", err)
	}
	older := newTestRelease(t, key, "v1.2.2", 6, testManifestNow.Add(-2*time.Hour), 30*24*time.Hour)
	_, err := applySignedRelease(t, configDir, writeTestExecutable(t, []byte("old"), 0o755), older, trust)
	if err == nil || !strings.Contains(err.Error(), "rolled-back manifest") {
		t.Fatalf("older signed manifest accepted: %v", err)
	}
}

// --allow-unsigned (the explicit insecure development override) accepts a
// manifest that fails verification, with a warning, and records no floor.
func TestApplyAllowUnsignedAcceptsUnverifiedManifestWithWarning(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	release := newTestRelease(t, key, "v1.2.3", 3, testManifestNow, time.Hour)
	delete(release.files, testManifestURL+".minisig")
	configDir := trustedTestConfigDir(t)
	trust := trustSet{minisign: []string{key.public}}

	if _, err := applySignedRelease(t, configDir, writeTestExecutable(t, []byte("old"), 0o755), release, trust); err == nil {
		t.Fatal("unsigned manifest accepted without --allow-unsigned")
	}
	result, err := Apply(context.Background(), ApplyOptions{
		ManifestURL: testManifestURL, Channel: "stable", ConfigDir: configDir,
		ExecutablePath: writeTestExecutable(t, []byte("old"), 0o755), CurrentVersion: "v1.0.0",
		AllowUnsigned: true, DownloadURL: release.download, Now: func() time.Time { return testManifestNow },
		trust: &trust, manifestBody: release.manifestBody,
	})
	if err != nil || !result.Applied || !strings.Contains(result.Note, "failed verification") {
		t.Fatalf("--allow-unsigned: result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(manifestFloorPath(configDir)); !os.IsNotExist(err) {
		t.Fatalf("an unverified manifest raised the floor: %v", err)
	}
}

// The manifest's signature is fetched next to the manifest itself, never by
// appending to a raw URL string that may carry a query or fragment.
func TestSiblingURLAppendsToThePath(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://fleet.example/manifest.json":            "https://fleet.example/manifest.json.minisig",
		"https://fleet.example/manifest.json?x=1#frag":   "https://fleet.example/manifest.json.minisig",
		"https://fleet.example/a%20b/manifest.json#frag": "https://fleet.example/a%20b/manifest.json.minisig",
	} {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := siblingURL(parsed, ".minisig"); got != want {
			t.Errorf("siblingURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// FND-0117: the archive format comes from the verified bytes. A manifest URL
// with a fragment still installs the binary inside the archive, and bytes
// that are not an archive are never installed as the executable.
func TestArchiveFormatComesFromTheBytes(t *testing.T) {
	t.Parallel()
	archive := tarGzArchive(t, runtimeExecutableName(), []byte("inner"), 0o755)
	payload, _, err := extractBinaryPayload(archive, runtimeExecutableName())
	if err != nil || string(payload) != "inner" {
		t.Fatalf("tar.gz payload = %q, %v", payload, err)
	}
	if _, _, err := extractBinaryPayload([]byte("#!/bin/sh\necho not an archive\n"), runtimeExecutableName()); err == nil {
		t.Fatal("non-archive bytes were accepted as the executable")
	}

	key := newTestMinisignKey(t)
	release := newTestRelease(t, key, "v1.2.3", 1, testManifestNow, time.Hour)
	entry := release.manifest.Binaries["v1.2.3"][runtimeUpdateTarget()]
	archiveBytes := release.files[entry.URL]
	signature := release.files[entry.Signature]
	entry.URL += "#x"
	release.manifest.Binaries["v1.2.3"][runtimeUpdateTarget()] = entry
	executablePath := writeTestExecutable(t, []byte("old"), 0o755)
	result, err := Apply(context.Background(), withArchivePQ(t, ApplyOptions{
		Channel: "stable", ConfigDir: trustedTestConfigDir(t), ExecutablePath: executablePath, CurrentVersion: "v1.0.0",
		SigningPublicKey: key.public,
		FetchManifest:    func(context.Context, string) (Manifest, error) { return release.manifest, nil },
		DownloadURL: func(_ context.Context, rawURL string) ([]byte, error) {
			if strings.HasSuffix(rawURL, ".minisig") {
				return signature, nil
			}
			return archiveBytes, nil
		},
	}, "v1.2.3", archiveBytes))
	if err != nil || !result.Applied {
		t.Fatalf("apply with a fragment URL: %+v %v", result, err)
	}
	assertFileContent(t, executablePath, []byte("new-binary v1.2.3"), "installed binary")
}

// U103 follow-up: Apply reports an interrupted transaction it undid.
func TestApplyReportsRecoveredTransaction(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	original := []byte("original")
	executablePath := writeTestExecutable(t, original, 0o755)
	backup := writeTestUpdateBackup(t, configDir, filepath.Base(executablePath)+".20260101T000000.000000000Z.bak", original)
	sum := sha256.Sum256(original)
	if err := os.WriteFile(executablePath, []byte("half-installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), updateJournal{
		Operation: transactionApply, ExecutablePath: executablePath, RecoveryPath: backup,
		StagedPath: executablePath + ".new", RollbackStatePath: rollbackStatePath(configDir),
		AppliedVersion: "v1.0.0", RecoverySHA256: hex.EncodeToString(sum[:]), ExecutableMode: 0o755,
	}, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := applyTestBinary(t, configDir, executablePath, "v1.0.0", []byte("unused"), testManifestNow, nil)
	if err != nil {
		t.Fatalf("Apply after an interrupted apply: %v", err)
	}
	if !strings.Contains(result.Note, "interrupted update apply was found and undone") {
		t.Fatalf("Apply did not report the recovery: note=%q", result.Note)
	}
	// The apply then went ahead from the recovered executable.
	assertFileContent(t, executablePath, []byte("unused"), "executable after recovery and apply")
}
