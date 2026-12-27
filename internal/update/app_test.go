// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"aead.dev/minisign"
)

const testAppTarget = "darwin-universal"

// appRelease is a signed manifest that offers version of the app, and how to
// fetch it. change can alter what the server delivers, by URL.
func appRelease(t *testing.T, version string, archive []byte, change func(files map[string][]byte, archiveURL string)) func(ApplyOptions) ApplyOptions {
	t.Helper()
	return appReleaseIn(t, "stable", version, archive, change)
}

func appReleaseIn(t *testing.T, channel, version string, archive []byte, change func(files map[string][]byte, archiveURL string)) func(ApplyOptions) ApplyOptions {
	t.Helper()
	key := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	canonical := mustCanonicalTestVersion(t, version)
	sign := func(purpose, name string, content []byte) []byte {
		signature, err := SignPQ(pqKey, purpose, name, content)
		if err != nil {
			t.Fatal(err)
		}
		return signature
	}
	name, err := releaseArchiveName(artifactRoleFleetApp, canonical, testAppTarget)
	if err != nil {
		t.Fatal(err)
	}
	archiveURL := "https://example.invalid/app/" + name
	sum := sha256.Sum256(archive)
	body, err := json.Marshal(Manifest{
		Channels:    map[string]ChannelInfo{"stable": {Version: "v3.0.0"}},
		AppChannels: map[string]ChannelInfo{channel: {Version: version, ReleaseNotes: "https://example.invalid/notes"}},
		Apps: map[string]map[string]BinaryInfo{version: {testAppTarget: {
			URL: archiveURL, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(archive)), Signature: archiveURL + ".minisig",
		}}},
		IssuedAt: testManifestNow.Format(time.RFC3339), ExpiresAt: testManifestNow.Add(time.Hour).Format(time.RFC3339), Sequence: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		archiveURL:                          archive,
		archiveURL + ".minisig":             minisign.SignWithComments(key.private, archive, "cenvero-fleet fleet-app "+canonical+" "+testAppTarget, "test"),
		archiveURL + PQSignatureSuffix:      sign(PurposeReleaseArchive, name, archive),
		testManifestURL + ".minisig":        minisign.SignWithComments(key.private, body, manifestTrustedComment, "test"),
		testManifestURL + PQSignatureSuffix: sign(PurposeReleaseManifest, ManifestSignedName, body),
	}
	if change != nil {
		change(files, archiveURL)
	}
	release := testRelease{body: body, files: files}
	return func(opts ApplyOptions) ApplyOptions {
		opts.DownloadURL, opts.manifestBody = release.download, release.manifestBody
		opts.Now = func() time.Time { return testManifestNow }
		opts.trust = &trustSet{minisign: []string{key.public}, mldsa87: []TrustedKey{pqTrusted}}
		return opts
	}
}

func appOptions(t *testing.T, current string, prepare func(ApplyOptions) ApplyOptions) AppOptions {
	t.Helper()
	return AppOptions{ManifestURL: testManifestURL, CurrentVersion: current, Target: testAppTarget, StateDir: trustedTestConfigDir(t), prepare: prepare}
}

func TestTheAppFindsAndChecksItsOwnUpdate(t *testing.T) {
	t.Parallel()
	archive := []byte("an app")
	prepare := appRelease(t, "v1.2.0", archive, nil)
	release, got, err := DownloadApp(context.Background(), appOptions(t, "1.1.9", prepare))
	if err != nil || !release.Available || release.Version != "v1.2.0" || !bytes.Equal(got, archive) {
		t.Fatalf("update from 1.1.9: %+v %q %v", release, got, err)
	}
	for _, current := range []string{"1.2.0", "1.3.0-beta.1"} { // never the same again, never back
		release, got, err := DownloadApp(context.Background(), appOptions(t, current, prepare))
		if err != nil || release.Available || got != nil {
			t.Errorf("from %s: %+v, %d bytes, %v", current, release, len(got), err)
		}
	}
	opts := appOptions(t, "1.0.0", prepare)
	opts.Target = "windows-arm64"
	if _, err := CheckApp(context.Background(), opts); err == nil {
		t.Error("an app for another system was offered")
	}
}

// A manifest from before the apps offers none, and that is no error.
func TestAManifestWithoutAppsOffersNone(t *testing.T) {
	t.Parallel()
	minisignKey := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	old := newTestRelease(t, minisignKey, "v3.0.0", 1, testManifestNow, time.Hour).withPQ(t, pqKey, "v3.0.0")
	release, err := CheckApp(context.Background(), appOptions(t, "1.0.0", func(opts ApplyOptions) ApplyOptions {
		opts.DownloadURL, opts.manifestBody = old.download, old.manifestBody
		opts.Now = func() time.Time { return testManifestNow }
		opts.trust = &trustSet{minisign: []string{minisignKey.public}, mldsa87: []TrustedKey{pqTrusted}}
		return opts
	}))
	if err != nil || release.Available {
		t.Fatalf("release = %+v, %v", release, err)
	}
}

func TestAnAppThatIsNotSignedTwiceIsRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(files map[string][]byte, url string){
		"changed archive":           func(files map[string][]byte, url string) { files[url] = []byte("an ape") },
		"no minisign signature":     func(files map[string][]byte, url string) { delete(files, url+".minisig") },
		"no post-quantum signature": func(files map[string][]byte, url string) { delete(files, url+PQSignatureSuffix) },
		"unsigned manifest":         func(files map[string][]byte, _ string) { delete(files, testManifestURL+PQSignatureSuffix) },
		"signature of the manifest": func(files map[string][]byte, url string) {
			files[url+PQSignatureSuffix] = files[testManifestURL+PQSignatureSuffix]
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prepare := appRelease(t, "v1.2.0", []byte("an app"), change)
			if _, got, err := DownloadApp(context.Background(), appOptions(t, "1.0.0", prepare)); err == nil {
				t.Errorf("accepted: %q", got)
			}
		})
	}
}

// The archive of fleet itself cannot be passed off as the app, although the
// same keys signed it.
func TestAnotherSignedArchiveIsNotTheApp(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	trust := trustSet{minisign: []string{key.public}, mldsa87: []TrustedKey{pqTrusted}}
	archive := []byte("fleet")
	name, err := releaseArchiveName(artifactRoleFleet, "v1.2.0", "windows-amd64")
	if err != nil {
		t.Fatal(err)
	}
	pq, err := SignPQ(pqKey, PurposeReleaseArchive, name, archive)
	if err != nil {
		t.Fatal(err)
	}
	minisig := minisign.SignWithComments(key.private, archive, "cenvero-fleet fleet v1.2.0 windows-amd64", "test")
	if err := verifyReleaseArchive(trust, archive, minisig, pq, "fleet", "v1.2.0", "windows-amd64", true); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleaseArchive(trust, archive, minisig, pq, "fleet-app", "v1.2.0", "windows-amd64", true); err == nil {
		t.Error("fleet's archive was accepted as the app")
	}
}

func TestAVersionFollowsItsChannels(t *testing.T) {
	t.Parallel()
	channels := func(stable, beta, alpha string) map[string]ChannelInfo {
		return map[string]ChannelInfo{"stable": {Version: stable}, "beta": {Version: beta}, "alpha": {Version: alpha}}
	}
	for _, test := range []struct {
		current  string
		channels map[string]ChannelInfo
		want     string
	}{
		{"1.0.0", channels("v1.0.0", "v1.1.0-beta.1", "v1.2.0-alpha.1"), "stable"}, // nobody gets a trial version unasked
		{"1.1.0-beta.1", channels("v1.0.0", "v1.1.0-beta.2", "v1.2.0-alpha.1"), "beta"},
		{"1.1.0-rc.1", channels("v1.0.0", "v1.1.0-rc.2", ""), "beta"},
		{"1.1.0-beta.2", channels("v1.1.0", "v1.1.0-beta.2", ""), "stable"}, // and back when that is newer
		{"1.2.0-alpha.1", channels("v1.0.0", "v1.1.0-beta.2", "v1.2.0-alpha.2"), "alpha"},
		{"1.1.0-beta.1", channels("", "", ""), "stable"},
		{"", channels("v1.0.0", "v1.1.0-beta.2", ""), "stable"},
		{"1.1.0-beta.1", nil, "stable"},
	} {
		if got := newestChannel(test.channels, followedChannels(test.current)); got != test.want {
			t.Errorf("%q looks into %s, want %s", test.current, got, test.want)
		}
	}
}

func TestATrialVersionOfTheAppFindsTheNextOne(t *testing.T) {
	t.Parallel()
	prepare := appReleaseIn(t, "beta", "v1.2.0-beta.2", []byte("an app"), nil)
	release, got, err := DownloadApp(context.Background(), appOptions(t, "1.2.0-beta.1", prepare))
	if err != nil || !release.Available || release.Version != "v1.2.0-beta.2" || string(got) != "an app" {
		t.Errorf("from a beta: %+v %q %v", release, got, err)
	}
	if release, err := CheckApp(context.Background(), appOptions(t, "1.1.0", prepare)); err != nil || release.Available {
		t.Errorf("a stable version was offered a beta: %+v %v", release, err)
	}
}
