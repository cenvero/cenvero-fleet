// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// AppOptions describes the desktop app that asks for its own update. The apps
// have versions of their own, in the same signed manifest as fleet's.
type AppOptions struct {
	ManifestURL string
	// Channel is where to look; empty means the channels CurrentVersion follows.
	Channel string
	// CurrentVersion is the running app's version.
	CurrentVersion string
	// Target is what the app was built for: darwin-universal, windows-amd64 or
	// windows-arm64.
	Target string
	// StateDir is a private folder (0700) that remembers the newest manifest
	// seen, so that an old one cannot be passed off as current.
	StateDir string
	Stage    func(string)

	// prepare changes how the manifest and files are fetched; package tests only.
	prepare func(ApplyOptions) ApplyOptions
}

// AppRelease is the newest version of the app for its target.
type AppRelease struct {
	Version      string `json:"version"`
	Available    bool   `json:"available"`
	ReleaseNotes string `json:"release_notes,omitempty"`
}

// CheckApp looks up the newest app. Nothing is downloaded but the manifest.
func CheckApp(ctx context.Context, opts AppOptions) (AppRelease, error) {
	release, _, _, err := findApp(ctx, opts)
	return release, err
}

// DownloadApp returns the archive of the newest app. Both signatures, bound to
// this app, version and target, its hash and its size have been checked. Unlike
// for fleet itself nothing can turn that off.
func DownloadApp(ctx context.Context, opts AppOptions) (AppRelease, []byte, error) {
	release, binary, fetch, err := findApp(ctx, opts)
	if err != nil {
		return AppRelease{}, nil, err
	}
	if !release.Available {
		return release, nil, nil
	}
	if binary.Size <= 0 || binary.Size > maxArtifactBytes {
		return AppRelease{}, nil, fmt.Errorf("the manifest gives the app an invalid size of %d bytes", binary.Size)
	}
	want, err := hex.DecodeString(strings.TrimSpace(binary.SHA256))
	if err != nil || len(want) != sha256.Size {
		return AppRelease{}, nil, errors.New("the manifest has no valid SHA-256 for the app")
	}
	if strings.TrimSpace(binary.Signature) == "" {
		return AppRelease{}, nil, errors.New("the manifest has no signature for the app")
	}
	hosts := updateHostsFor(manifestURLOrDefault(opts.ManifestURL), binary.URL, binary.Signature, binary.PQSignature)
	download := func(what, rawURL string, limit int64) ([]byte, error) {
		var data []byte
		var err error
		if fetch.DownloadURL != nil {
			data, err = fetch.DownloadURL(ctx, rawURL)
		} else {
			data, err = downloadUpdateFile(ctx, rawURL, hosts, limit)
		}
		if err != nil {
			return nil, fmt.Errorf("download the app's %s: %w", what, err)
		}
		return data, nil
	}
	fetch.stage(StageDownload)
	archive, err := download("archive", binary.URL, binary.Size)
	if err != nil {
		return AppRelease{}, nil, err
	}
	fetch.stage(StageVerify)
	if int64(len(archive)) != binary.Size {
		return AppRelease{}, nil, fmt.Errorf("the app's archive has %d bytes, not %d", len(archive), binary.Size)
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != hex.EncodeToString(want) {
		return AppRelease{}, nil, errors.New("the app's archive does not have the SHA-256 of the manifest")
	}
	minisig, err := download("signature", binary.Signature, maxArtifactSignatureBytes)
	if err != nil {
		return AppRelease{}, nil, err
	}
	pqURL := strings.TrimSpace(binary.PQSignature)
	if pqURL == "" {
		parsed, err := url.Parse(strings.TrimSpace(binary.URL))
		if err != nil {
			return AppRelease{}, nil, fmt.Errorf("parse the app's address: %w", redactHTTPErrorURL(err))
		}
		pqURL = siblingURL(parsed, PQSignatureSuffix)
	}
	pqsig, err := download("post-quantum signature", pqURL, maxArtifactSignatureBytes)
	if err != nil {
		return AppRelease{}, nil, err
	}
	if err := verifyReleaseArchive(fetch.trustSet(), archive, minisig, pqsig, string(artifactRoleFleetApp), release.Version, opts.Target, true); err != nil {
		return AppRelease{}, nil, fmt.Errorf("verify the app: %w", err)
	}
	return release, archive, nil
}

func findApp(ctx context.Context, opts AppOptions) (AppRelease, BinaryInfo, ApplyOptions, error) {
	fail := func(err error) (AppRelease, BinaryInfo, ApplyOptions, error) {
		return AppRelease{}, BinaryInfo{}, ApplyOptions{}, err
	}
	current, err := canonicalSemVersion(opts.CurrentVersion)
	if err != nil {
		return fail(fmt.Errorf("invalid version of the app %q: %w", opts.CurrentVersion, err))
	}
	if opts.StateDir == "" {
		return fail(errors.New("a folder for the update state is required"))
	}
	fetch := ApplyOptions{ManifestURL: opts.ManifestURL, Channel: opts.Channel, ConfigDir: opts.StateDir, Now: time.Now, Stage: opts.Stage}
	if opts.prepare != nil {
		fetch = opts.prepare(fetch)
	}
	manifest, _, _, err := fetchApplyManifest(ctx, fetch, fetch.trustSet(), opts.StateDir)
	if err != nil {
		return fail(err)
	}
	if opts.Channel == "" {
		opts.Channel = newestChannel(manifest.AppChannels, followedChannels(current))
	}
	channel, ok := manifest.AppChannels[opts.Channel]
	if !ok || strings.TrimSpace(channel.Version) == "" {
		// Not published yet: nothing newer, and no mistake.
		return AppRelease{Version: opts.CurrentVersion}, BinaryInfo{}, fetch, nil
	}
	newest, err := canonicalSemVersion(channel.Version)
	if err != nil {
		return fail(fmt.Errorf("invalid version of the app in the manifest %q: %w", channel.Version, err))
	}
	release := AppRelease{Version: channel.Version, ReleaseNotes: channel.ReleaseNotes, Available: semver.Compare(newest, current) > 0}
	if !release.Available {
		return release, BinaryInfo{}, fetch, nil
	}
	binary, ok := manifest.Apps[channel.Version][opts.Target]
	if !ok {
		return fail(fmt.Errorf("version %s of the app is not available for %s", channel.Version, opts.Target))
	}
	return release, binary, fetch, nil
}

// followedChannels are the channels in which a version looks for newer ones. A
// trial version follows its own kind too, and goes back to stable as soon as
// that is the newest.
func followedChannels(version string) []string {
	canonical, err := canonicalSemVersion(version)
	pre := semver.Prerelease(canonical)
	switch {
	case err != nil || pre == "":
		return []string{"stable"}
	case strings.HasPrefix(pre, "-alpha"):
		return []string{"stable", "beta", "alpha"}
	default:
		return []string{"stable", "beta"}
	}
}

// newestChannel is the one of names that has the newest version. Of equals, and
// when none has a version, it is the first.
func newestChannel(channels map[string]ChannelInfo, names []string) string {
	best, newest := names[0], ""
	for _, name := range names {
		version, err := canonicalSemVersion(channels[name].Version)
		if err == nil && (newest == "" || semver.Compare(version, newest) > 0) {
			best, newest = name, version
		}
	}
	return best
}
