// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"aead.dev/minisign"
)

// testInstall installs a release of version, signed with both keys, into dir.
// change can alter what the server delivers, by URL.
func testInstall(t *testing.T, dir, version string, change func(files map[string][]byte, archiveURL string)) (InstallResult, []string, error) {
	t.Helper()
	minisignKey := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	release := newTestRelease(t, minisignKey, version, 1, testManifestNow, time.Hour).withPQ(t, pqKey, version)
	if change != nil {
		release.files = maps.Clone(release.files)
		change(release.files, release.manifest.Binaries[version][runtimeUpdateTarget()].URL)
	}
	var stages []string
	result, err := Install(context.Background(), InstallOptions{
		ManifestURL: testManifestURL,
		Dir:         dir,
		Stage:       func(s string) { stages = append(stages, s) },
		prepare: func(opts ApplyOptions) ApplyOptions {
			opts.DownloadURL, opts.manifestBody = release.download, release.manifestBody
			opts.Now = func() time.Time { return testManifestNow }
			opts.trust = &trustSet{minisign: []string{minisignKey.public}, mldsa87: []TrustedKey{pqTrusted}}
			return opts
		},
	})
	return result, stages, err
}

func TestInstallPutsAVerifiedProgramInPlace(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "new", "bin")
	for _, version := range []string{"v3.0.0", "v3.0.1"} { // the second time over the first
		result, stages, err := testInstall(t, dir, version, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dir, runtimeExecutableName()); result.Path != want || result.Version != version || result.InPath {
			t.Fatalf("result = %+v, want %s %s", result, want, version)
		}
		if want := []string{StageDownload, StageVerify, StageInstall}; !slices.Equal(stages, want) {
			t.Errorf("stages = %q, want %q", stages, want)
		}
		assertFileContent(t, result.Path, []byte("new-binary "+version), "installed program")
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("left in the folder: %v, %v", entries, err)
		}
	}
}

func TestInstallRefusesWhatIsNotSignedTwice(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(map[string][]byte, string){
		"changed archive":              func(files map[string][]byte, url string) { files[url] = append(slices.Clone(files[url]), 0) },
		"no minisign signature":        func(files map[string][]byte, url string) { delete(files, url+".minisig") },
		"no post-quantum signature":    func(files map[string][]byte, url string) { delete(files, url+PQSignatureSuffix) },
		"manifest without a signature": func(files map[string][]byte, _ string) { delete(files, testManifestURL+PQSignatureSuffix) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			target := filepath.Join(dir, runtimeExecutableName())
			if err := os.WriteFile(target, []byte("mine"), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, _, err := testInstall(t, dir, "v3.0.0", change); err == nil {
				t.Error("it was installed")
			}
			assertFileContent(t, target, []byte("mine"), "after a refused installation")
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Errorf("left in the folder: %v, %v", entries, err)
			}
		})
	}
}

func TestInstallRefusesARelativeFolder(t *testing.T) {
	t.Parallel()
	if _, err := Install(context.Background(), InstallOptions{Dir: "bin"}); err == nil {
		t.Fatal("a relative folder was accepted")
	}
}

// Before fleet v3 is stable only its beta knows the app, so a trial version of
// the app installs that, and any other app never does.
func TestATrialVersionOfTheAppInstallsATrialFleet(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	pqKey, pqTrusted := newTestPQKey(t, KeyStatusCurrent)
	const beta = "v3.0.0-beta.2"
	release := newTestRelease(t, key, beta, 1, testManifestNow, time.Hour)
	release.manifest.Channels = map[string]ChannelInfo{"stable": {Version: "v2.7.0"}, "beta": {Version: beta}}
	var err error
	if release.body, err = json.Marshal(release.manifest); err != nil {
		t.Fatal(err)
	}
	release.files[testManifestURL+".minisig"] = minisign.SignWithComments(key.private, release.body, manifestTrustedComment, "test")
	release = release.withPQ(t, pqKey, beta)
	install := func(app string) (InstallResult, error) {
		return Install(context.Background(), InstallOptions{
			ManifestURL: testManifestURL, Dir: t.TempDir(), For: app,
			prepare: func(opts ApplyOptions) ApplyOptions {
				opts.DownloadURL, opts.manifestBody = release.download, release.manifestBody
				opts.Now = func() time.Time { return testManifestNow }
				opts.trust = &trustSet{minisign: []string{key.public}, mldsa87: []TrustedKey{pqTrusted}}
				return opts
			},
		})
	}
	if result, err := install("1.0.0-beta.1"); err != nil || result.Version != beta {
		t.Errorf("for a beta of the app: %+v, %v", result, err)
	}
	if result, err := install("1.0.0"); err == nil { // this manifest has no files of v2.7.0
		t.Errorf("for a stable app %s was installed", result.Version)
	}
}
