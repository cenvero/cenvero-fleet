// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"aead.dev/minisign"
)

const DefaultManifestURL = "https://fleet.cenvero.org/manifest.json"

// maxManifestBytes bounds how much of the manifest body we will read/decode.
// The manifest is a small JSON document; 8 MiB is far more than any legitimate
// release manifest needs while preventing a malicious or misconfigured server
// from streaming an unbounded body and exhausting memory.
const maxManifestBytes = 8 << 20 // 8 MiB

type Policy string

const (
	PolicyAutoUpdate Policy = "auto-update"
	PolicyNotifyOnly Policy = "notify-only"
	PolicyDisabled   Policy = "disabled"
)

// Validate refuses anything but the three policies above, spelled exactly:
// every consumer compares for equality, so a misspelled "disabled" would
// otherwise keep checking for updates.
func (p Policy) Validate() error {
	switch p {
	case PolicyAutoUpdate, PolicyNotifyOnly, PolicyDisabled:
		return nil
	default:
		return fmt.Errorf("unknown update policy %q (use %s, %s or %s)", string(p), PolicyAutoUpdate, PolicyNotifyOnly, PolicyDisabled)
	}
}

type ChannelInfo struct {
	Version      string `json:"version"`
	ReleaseDate  string `json:"release_date"`
	MinSupported string `json:"min_supported"`
	ReleaseNotes string `json:"release_notes_url"`
}

type BinaryInfo struct {
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature_url"`
	// PQSignature is the URL of the archive's ML-DSA-87 signature
	// (<url>.mldsa87.sig when empty). Clients that embed an ML-DSA-87 key
	// require it.
	PQSignature string `json:"mldsa87_signature_url,omitempty"`
	Size        int64  `json:"size"`
	DisplayName string `json:"display_name,omitempty"`
}

type Manifest struct {
	Channels      map[string]ChannelInfo           `json:"channels"`
	Binaries      map[string]map[string]BinaryInfo `json:"binaries"`
	AgentBinaries map[string]map[string]BinaryInfo `json:"agent_binaries"`
	// AppChannels and Apps are the desktop apps, by channel, and by version and
	// target. They have versions of their own (see app.go).
	AppChannels map[string]ChannelInfo           `json:"app_channels,omitempty"`
	Apps        map[string]map[string]BinaryInfo `json:"apps,omitempty"`
	GeneratedAt string                           `json:"generated_at,omitempty"`
	// IssuedAt and ExpiresAt (RFC 3339, UTC) bound when the signed manifest
	// may be used; Sequence grows with every signing. All three are covered by
	// the manifest signature: an expired manifest is refused, and a client
	// refuses a manifest with a lower Sequence than one it already accepted.
	IssuedAt  string `json:"issued_at,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Sequence  int64  `json:"sequence,omitempty"`
}

// The manifest is published with detached signatures next to it:
// <manifest URL>.minisig, a minisign signature by a trusted release key whose
// trusted comment is exactly manifestTrustedComment, and
// <manifest URL>.mldsa87.sig, an ML-DSA-87 signature (see pq_signature.go)
// for purpose PurposeReleaseManifest and name ManifestSignedName, which a
// client requires when it embeds an ML-DSA-87 key.
const (
	manifestTrustedComment   = "cenvero-fleet manifest"
	manifestMinisignSuffix   = ".minisig"
	maxManifestSignatureSize = 64 << 10
)

// manifestCheck says how a fetched manifest is verified.
type manifestCheck struct {
	trust trustSet
	now   func() time.Time
	// allowUnverified turns a verification failure into a warning
	// (the explicit --allow-unsigned development override).
	allowUnverified bool
	// fetchSignature downloads a signature next to the manifest; nil uses
	// the manifest's own HTTP policy.
	fetchSignature func(context.Context, string) ([]byte, error)
}

func defaultManifestCheck() manifestCheck {
	return manifestCheck{trust: defaultTrustSet(), now: time.Now}
}

// manifestResult is a fetched manifest and how it was verified.
type manifestResult struct {
	manifest Manifest
	verified bool
	warning  string
}

func ReadFile(path string) (Manifest, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- reading an explicitly operator-selected local manifest is the function contract
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest: %w", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	return manifest, nil
}

// Fetch downloads the release manifest and verifies its signature and
// validity window against the keys built into this binary.
func Fetch(ctx context.Context, manifestURL string) (Manifest, error) {
	result, err := fetchManifest(ctx, manifestURL, defaultHTTPGetRetryPolicy(), defaultManifestCheck())
	return result.manifest, err
}

// FetchOnce is Fetch with exactly one HTTP attempt and no retry back-off, for
// latency-sensitive callers (the CLI's update notice) that bound the call with
// a short context deadline and would rather skip than wait. The same URL,
// destination, size and signature policies apply.
func FetchOnce(ctx context.Context, manifestURL string) (Manifest, error) {
	policy := defaultHTTPGetRetryPolicy()
	policy.attempts = 1
	result, err := fetchManifest(ctx, manifestURL, policy, defaultManifestCheck())
	return result.manifest, err
}

func fetchManifest(ctx context.Context, manifestURL string, policy httpGetRetryPolicy, check manifestCheck) (manifestResult, error) {
	if manifestURL == "" {
		manifestURL = DefaultManifestURL
	}
	parsed, err := url.Parse(manifestURL)
	if err != nil {
		return manifestResult{}, fmt.Errorf("parse manifest URL: %w", redactHTTPErrorURL(err))
	}
	if err := validateUpdateDestination(ctx, net.DefaultResolver, parsed); err != nil {
		return manifestResult{}, err
	}
	// The manifest and its signatures come from the configured host only.
	hosts := updateHostsFor(manifestURL)
	get := func(ctx context.Context, rawURL string, limit int64, label string) ([]byte, error) {
		return getHTTPBodyWithRetry(ctx, rawURL, func() *http.Client { return newUpdateHTTPClient(30*time.Second, hosts) }, limit, label, policy)
	}

	body, err := get(ctx, parsed.String(), maxManifestBytes, "manifest")
	if err != nil {
		return manifestResult{}, fmt.Errorf("fetch release manifest: %w", err)
	}
	if check.fetchSignature == nil {
		check.fetchSignature = func(ctx context.Context, rawURL string) ([]byte, error) {
			return get(ctx, rawURL, maxManifestSignatureSize, "manifest signature")
		}
	}
	return verifyFetchedManifest(ctx, parsed, body, check)
}

// verifyFetchedManifest downloads the manifest's signatures, verifies them
// and the validity window, and decodes the manifest. With allowUnverified a
// failure is returned as a warning together with the undecoded-as-trusted
// manifest.
func verifyFetchedManifest(ctx context.Context, manifestURL *url.URL, body []byte, check manifestCheck) (manifestResult, error) {
	if check.now == nil {
		check.now = time.Now
	}
	manifest, err := func() (Manifest, error) {
		minisig, err := check.fetchSignature(ctx, siblingURL(manifestURL, manifestMinisignSuffix))
		if err != nil {
			return Manifest{}, fmt.Errorf("download manifest signature: %w", err)
		}
		var pqSig []byte
		if check.trust.requiresPQ() {
			pqSig, err = check.fetchSignature(ctx, siblingURL(manifestURL, PQSignatureSuffix))
			if err != nil {
				return Manifest{}, fmt.Errorf("download manifest ML-DSA-87 signature: %w", err)
			}
		}
		return verifyManifestDocument(body, minisig, pqSig, check.trust, check.now(), true)
	}()
	if err == nil {
		return manifestResult{manifest: manifest, verified: true}, nil
	}
	if !check.allowUnverified {
		return manifestResult{}, fmt.Errorf("verify release manifest: %w", err)
	}
	var unverified Manifest
	if decodeErr := json.Unmarshal(body, &unverified); decodeErr != nil {
		return manifestResult{}, fmt.Errorf("decode manifest: %w", decodeErr)
	}
	return manifestResult{
		manifest: unverified,
		warning:  fmt.Sprintf("WARNING: insecure development override accepted a release manifest that failed verification (--allow-unsigned): %v", err),
	}, nil
}

// VerifyManifest verifies a release manifest with the keys built into this
// binary: the minisign signature, the ML-DSA-87 signature when an ML-DSA-87
// key is built in, the signed freshness fields and, when checkExpiry is set,
// that now is inside the validity window. It returns the decoded manifest.
func VerifyManifest(body, minisig, pqSig []byte, now time.Time, checkExpiry bool) (Manifest, error) {
	return verifyManifestDocument(body, minisig, pqSig, defaultTrustSet(), now, checkExpiry)
}

// verifyManifestDocument checks the signatures over the exact manifest bytes
// (ML-DSA-87 only when trust requires it) and, when checkExpiry is set, its
// validity window at now, and returns the decoded manifest.
func verifyManifestDocument(body, minisig, pqSig []byte, trust trustSet, now time.Time, checkExpiry bool) (Manifest, error) {
	if trust.requiresPQ() {
		if err := VerifyPQ(trust.mldsa87, PurposeReleaseManifest, ManifestSignedName, body, pqSig); err != nil {
			return Manifest{}, fmt.Errorf("manifest ML-DSA-87 signature: %w", err)
		}
	}
	if err := verifyMinisignAny(trust.minisign, body, minisig); err != nil {
		return Manifest{}, fmt.Errorf("manifest minisign signature: %w", err)
	}
	var sig minisign.Signature
	if err := sig.UnmarshalText(minisig); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest signature: %w", err)
	}
	if sig.TrustedComment != manifestTrustedComment {
		return Manifest{}, fmt.Errorf("manifest signature trusted comment %q is not %q", sig.TrustedComment, manifestTrustedComment)
	}
	var manifest Manifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	if err := manifest.checkValidity(now, checkExpiry); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// checkValidity requires the signed freshness fields and, when checkExpiry is
// set, that now is not past ExpiresAt.
func (m Manifest) checkValidity(now time.Time, checkExpiry bool) error {
	if m.Sequence <= 0 {
		return fmt.Errorf("signed manifest has no sequence number")
	}
	issued, err := time.Parse(time.RFC3339, m.IssuedAt)
	if err != nil {
		return fmt.Errorf("signed manifest has an invalid issued_at %q", m.IssuedAt)
	}
	expires, err := time.Parse(time.RFC3339, m.ExpiresAt)
	if err != nil {
		return fmt.Errorf("signed manifest has an invalid expires_at %q", m.ExpiresAt)
	}
	if !expires.After(issued) {
		return fmt.Errorf("signed manifest expires (%s) before it was issued (%s)", m.ExpiresAt, m.IssuedAt)
	}
	if checkExpiry && now.After(expires) {
		return fmt.Errorf("release manifest expired at %s (issued %s); the release server has not published a freshly signed manifest", m.ExpiresAt, m.IssuedAt)
	}
	return nil
}

// siblingURL returns base with suffix appended to its path (query and
// fragment dropped), the URL of a file published next to base.
func siblingURL(base *url.URL, suffix string) string {
	sibling := *base
	sibling.Path = base.Path + suffix
	sibling.RawPath = ""
	sibling.RawQuery = ""
	sibling.Fragment = ""
	sibling.RawFragment = ""
	return sibling.String()
}

func (m Manifest) BinaryFor(channel string, agent bool) (string, BinaryInfo, error) {
	return m.binaryForUpdateTarget(channel, agent, runtimeUpdateTarget())
}

// BinaryForTarget selects the release for goos and goarch. 32-bit ARM must be
// given as "armv7": a bare "arm" does not say which ARM version the CPU has.
func (m Manifest) BinaryForTarget(channel string, agent bool, goos, goarch string) (string, BinaryInfo, error) {
	return m.binaryForUpdateTarget(channel, agent, canonicalUpdateTarget(goos, goarch))
}

func (m Manifest) binaryForUpdateTarget(channel string, agent bool, target string) (string, BinaryInfo, error) {
	ch, ok := m.Channels[channel]
	if !ok {
		return "", BinaryInfo{}, fmt.Errorf("channel %q not found", channel)
	}

	binaries := m.Binaries
	if agent {
		binaries = m.AgentBinaries
	}
	versions, ok := binaries[ch.Version]
	if !ok {
		return ch.Version, BinaryInfo{}, fmt.Errorf("version %q not found for channel %q", ch.Version, channel)
	}
	binary, ok := versions[target]
	if !ok {
		return ch.Version, BinaryInfo{}, fmt.Errorf("target %q not found for version %q", target, ch.Version)
	}
	return ch.Version, binary, nil
}
