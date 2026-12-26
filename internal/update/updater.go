// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"aead.dev/minisign"
	"golang.org/x/mod/semver"
)

type ApplyOptions struct {
	ManifestURL      string
	Channel          string
	ConfigDir        string
	ExecutablePath   string
	CurrentVersion   string
	AgentBinary      bool
	SigningPublicKey string
	// SigningMLDSA87Keys replaces the built-in ML-DSA-87 keys, as
	// SigningPublicKey does for minisign; empty uses the built-in ones.
	SigningMLDSA87Keys []TrustedKey
	// AllowUnsigned is an explicit insecure-development opt-in that permits an
	// update with incomplete release verification metadata (signature, SHA-256,
	// or size). It defaults to false so production verification is FAIL-CLOSED.
	// It must only be set from an explicit operator action (the CLI's prominently
	// insecure --allow-unsigned flag) for local/ad-hoc development builds.
	AllowUnsigned bool
	// AllowDowngrade is an explicit opt-in that permits applying a target version
	// OLDER than the running version (or below the manifest's MinSupported floor).
	// It defaults to false so anti-rollback is enforced: a replayed/old signed
	// manifest cannot silently downgrade the binary to a known-vulnerable release.
	AllowDowngrade bool
	FetchManifest  func(context.Context, string) (Manifest, error)
	DownloadURL    func(context.Context, string) ([]byte, error)
	Now            func() time.Time
	// Stage, when set, is told what the apply does now: StageDownload,
	// StageVerify, StageInstall.
	Stage func(string)

	// fileOps is injected only by package tests to simulate platform-specific
	// replacement/state failures without depending on the host OS.
	fileOps *updateFileOps
	// trust replaces the built-in trusted keys; package tests only.
	trust *trustSet
	// stateLocator replaces where update state lives; package tests only.
	stateLocator *updateStateLocator
	// manifestBody replaces the HTTP download of the manifest when
	// FetchManifest is nil (the manifest is then still verified, and its
	// signatures come from DownloadURL); package tests only.
	manifestBody func(context.Context, string) ([]byte, error)
}

// The stages an apply reports, in this order.
const (
	StageDownload = "download"
	StageVerify   = "verify"
	StageInstall  = "install"
)

func (opts ApplyOptions) stage(name string) {
	if opts.Stage != nil {
		opts.Stage(name)
	}
}

// trustSet returns the keys this apply verifies against: the built-in lists,
// or SigningPublicKey and SigningMLDSA87Keys alone when they are set.
func (opts ApplyOptions) trustSet() trustSet {
	if opts.trust != nil {
		return *opts.trust
	}
	trust := defaultTrustSet().withMinisignOverride(opts.SigningPublicKey)
	if len(opts.SigningMLDSA87Keys) > 0 {
		trust.mldsa87 = opts.SigningMLDSA87Keys
	}
	return trust
}

type ApplyResult struct {
	Channel           string `json:"channel"`
	CurrentVersion    string `json:"current_version"`
	Version           string `json:"version"`
	ExecutablePath    string `json:"executable_path"`
	BackupPath        string `json:"backup_path"`
	RollbackState     string `json:"rollback_state"`
	ReleaseNotesURL   string `json:"release_notes_url,omitempty"`
	Note              string `json:"note,omitempty"`
	Applied           bool   `json:"applied"`
	SHA256Verified    bool   `json:"sha256_verified"`
	SignatureVerified bool   `json:"signature_verified"`
	// PostQuantumVerified is true when the archive's ML-DSA-87 signature
	// was verified too (always, once this build embeds an ML-DSA-87 key).
	PostQuantumVerified bool `json:"post_quantum_signature_verified"`
	// UnsignedOverride is true when --allow-unsigned accepted a manifest or
	// archive that an update without it refuses.
	UnsignedOverride bool `json:"unsigned_override,omitempty"`
	// DowngradeOverride is true when --allow-downgrade accepted a version
	// older than the installed one or below the manifest's minimum.
	DowngradeOverride bool `json:"downgrade_override,omitempty"`
}

// AuditDetails describes an applied update for the audit log: where the backup
// is, what was verified and which safety overrides were used.
func (r ApplyResult) AuditDetails() string {
	details := fmt.Sprintf("backup=%s from=%s signature=%t post_quantum=%t sha256=%t",
		r.BackupPath, r.CurrentVersion, r.SignatureVerified, r.PostQuantumVerified, r.SHA256Verified)
	if r.UnsignedOverride {
		details += " override=allow-unsigned"
	}
	if r.DowngradeOverride {
		details += " override=allow-downgrade"
	}
	return details
}

type RollbackResult struct {
	ExecutablePath string `json:"executable_path"`
	RestoredFrom   string `json:"restored_from"`
	Version        string `json:"version"`
	Restored       bool   `json:"restored"`
	Note           string `json:"note,omitempty"`
}

type rollbackState struct {
	ExecutablePath  string    `json:"executable_path"`
	BackupPath      string    `json:"backup_path"`
	PreviousVersion string    `json:"previous_version"`
	AppliedVersion  string    `json:"applied_version"`
	Channel         string    `json:"channel"`
	AppliedAt       time.Time `json:"applied_at"`
}

func Apply(ctx context.Context, opts ApplyOptions) (ApplyResult, error) {
	if strings.TrimSpace(opts.Channel) == "" {
		opts.Channel = "stable"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	trust := opts.trustSet()
	if strings.TrimSpace(opts.ExecutablePath) == "" {
		path, err := os.Executable()
		if err != nil {
			return ApplyResult{}, err
		}
		opts.ExecutablePath = path
	}
	opts.ExecutablePath = linkedExecutable(opts.ExecutablePath)
	if strings.TrimSpace(opts.ConfigDir) == "" {
		return ApplyResult{}, fmt.Errorf("config dir is required")
	}
	locator := defaultUpdateStateLocator()
	if opts.stateLocator != nil {
		locator = *opts.stateLocator
	}
	stateDir, redirected, err := locator.resolve(opts.ConfigDir)
	if err != nil {
		return ApplyResult{}, err
	}
	var notes []string
	if redirected {
		notes = append(notes, redirectedStateNote(opts.ConfigDir, stateDir))
	}
	ops := opts.fileOps
	if ops == nil {
		ops = defaultUpdateFileOps()
	}
	// Recovery restores only the executable this apply replaces.
	recoveryOps := *ops
	if recoveryOps.executablePath == "" {
		recoveryOps.executablePath = opts.ExecutablePath
	}
	cleanupReplacedExecutables(opts.ExecutablePath)
	recovered, err := recoverInterruptedUpdate(stateDir, &recoveryOps)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("recover interrupted update: %w", err)
	}
	if recovered != nil {
		notes = append(notes, recoveryNote(recovered))
	}

	manifest, manifestWarning, manifestNotes, err := fetchApplyManifest(ctx, opts, trust, stateDir)
	if err != nil {
		return ApplyResult{}, err
	}
	if manifestWarning != "" {
		notes = append(notes, manifestWarning)
	}
	notes = append(notes, manifestNotes...)
	version, binary, err := manifest.BinaryFor(opts.Channel, opts.AgentBinary)
	if err != nil {
		return ApplyResult{}, err
	}

	canonicalVersion, err := canonicalSemVersion(version)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("invalid manifest version %q: %w", version, err)
	}
	var canonicalCurrent string
	if strings.TrimSpace(opts.CurrentVersion) != "" {
		canonicalCurrent, err = canonicalSemVersion(opts.CurrentVersion)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("invalid current version %q: %w", opts.CurrentVersion, err)
		}
	}

	// The file on disk can be another release than the running process: an
	// update that still waits for a restart. The downgrade rule then holds for
	// both, and the file's version is the one a rollback restores.
	installed, canonicalInstalled := opts.CurrentVersion, canonicalCurrent
	if record, ok := installedUpdate(stateDir, opts.ExecutablePath); ok {
		if canonical, err := canonicalSemVersion(record.AppliedVersion); err == nil {
			installed, canonicalInstalled = record.AppliedVersion, canonical
		}
	}
	newest, canonicalNewest := installed, canonicalInstalled
	if canonicalCurrent != "" && semver.Compare(canonicalCurrent, canonicalNewest) > 0 {
		newest, canonicalNewest = opts.CurrentVersion, canonicalCurrent
	}

	var canonicalMin string
	if minV := strings.TrimSpace(manifest.Channels[opts.Channel].MinSupported); minV != "" {
		canonicalMin, err = canonicalSemVersion(minV)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("invalid minimum supported version %q: %w", minV, err)
		}
	}

	result := ApplyResult{
		Channel:         opts.Channel,
		CurrentVersion:  opts.CurrentVersion,
		Version:         version,
		ExecutablePath:  opts.ExecutablePath,
		ReleaseNotesURL: manifest.Channels[opts.Channel].ReleaseNotes,
		Note:            strings.Join(notes, "; "),
		// Only an override leaves a warning about the manifest.
		UnsignedOverride: manifestWarning != "",
	}
	if canonicalCurrent != "" && semver.Compare(canonicalVersion, canonicalCurrent) == 0 &&
		semver.Compare(canonicalVersion, canonicalInstalled) == 0 {
		return result, nil
	}

	// Anti-rollback / downgrade protection uses strict SemVer precedence,
	// including numeric/non-numeric prerelease identifiers. Invalid versions are
	// rejected above rather than being coerced to zero.
	isDowngrade := canonicalNewest != "" && semver.Compare(canonicalVersion, canonicalNewest) < 0
	belowMinimum := canonicalMin != "" && semver.Compare(canonicalVersion, canonicalMin) < 0
	if isDowngrade && !opts.AllowDowngrade {
		return ApplyResult{}, fmt.Errorf(
			"refusing to downgrade from %s to %s (anti-rollback); pass --allow-downgrade to override",
			newest, version)
	}
	if belowMinimum && !opts.AllowDowngrade {
		return ApplyResult{}, fmt.Errorf(
			"target version %s is below the manifest's minimum supported version %s; refusing (pass --allow-downgrade to override)",
			version, manifest.Channels[opts.Channel].MinSupported)
	}
	if isDowngrade {
		result.DowngradeOverride = true
		notes = append(notes, fmt.Sprintf("WARNING: downgraded from %s to %s (--allow-downgrade)", newest, version))
	} else if belowMinimum {
		result.DowngradeOverride = true
		notes = append(notes, fmt.Sprintf("WARNING: %s is below the minimum supported version %s (--allow-downgrade)", version, manifest.Channels[opts.Channel].MinSupported))
	}

	role := artifactRoleFor(opts.AgentBinary)
	hasSig := strings.TrimSpace(binary.Signature) != ""
	hashText := strings.TrimSpace(binary.SHA256)
	hasHash := hashText != ""
	hasSize := binary.Size > 0
	if hasHash {
		decoded, decodeErr := hex.DecodeString(hashText)
		if decodeErr != nil || len(decoded) != sha256.Size {
			return ApplyResult{}, fmt.Errorf("manifest entry for %s has an invalid SHA-256", binary.URL)
		}
	}
	if binary.Size < 0 || binary.Size > maxArtifactBytes {
		return ApplyResult{}, fmt.Errorf("manifest entry for %s has an invalid artifact size %d", binary.URL, binary.Size)
	}
	// --allow-unsigned is the explicit insecure development override. Production
	// updates require all three independent controls: signature, SHA-256, and size.
	if !opts.AllowUnsigned && (!hasHash || !hasSize) {
		return ApplyResult{}, fmt.Errorf("manifest entry for %s must include SHA-256 and size metadata", binary.URL)
	}
	if !hasSig && !opts.AllowUnsigned {
		return ApplyResult{}, fmt.Errorf(
			"manifest entry for %s has no minisign signature — refusing to apply (pass --allow-unsigned only for insecure development builds)",
			binary.URL,
		)
	}
	if opts.AllowUnsigned && (!hasSig || !hasHash || !hasSize) {
		result.UnsignedOverride = true
		notes = append(notes, "WARNING: insecure development override accepted incomplete release verification metadata (--allow-unsigned)")
	}

	// The archive may be as large as the manifest says, a signature only as
	// large as a signature is.
	archiveLimit := binary.Size
	if !hasSize {
		archiveLimit = maxArtifactBytes
	}
	hosts := updateHostsFor(manifestURLOrDefault(opts.ManifestURL), binary.URL, binary.Signature, binary.PQSignature)
	download := func(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
		if opts.DownloadURL != nil {
			return opts.DownloadURL(ctx, rawURL)
		}
		return downloadUpdateFile(ctx, rawURL, hosts, limit)
	}
	downloadSignature := func(ctx context.Context, rawURL string) ([]byte, error) {
		return download(ctx, rawURL, maxArtifactSignatureBytes)
	}

	opts.stage(StageDownload)
	archive, err := download(ctx, binary.URL, archiveLimit)
	if err != nil {
		return ApplyResult{}, err
	}
	opts.stage(StageVerify)
	if hasSize && int64(len(archive)) != binary.Size {
		return ApplyResult{}, fmt.Errorf("download size mismatch for %s: got %d bytes, want %d", binary.URL, len(archive), binary.Size)
	}
	if hasSig {
		signature, err := downloadSignature(ctx, binary.Signature)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("download signature: %w", err)
		}
		if err := verifyMinisignAny(trust.minisign, archive, signature); err != nil {
			return ApplyResult{}, fmt.Errorf("verify minisign signature: %w", err)
		}
		result.SignatureVerified = true
		if err := assertSignedComment(signature, role, canonicalVersion, runtimeUpdateTarget()); err != nil {
			return ApplyResult{}, fmt.Errorf("verify minisign signature binding: %w", err)
		}
	}
	// Hybrid: a build that embeds an ML-DSA-87 key also requires the
	// archive's post-quantum signature, bound to the canonical archive name
	// of this role, version and target.
	if trust.requiresPQ() {
		if err := verifyArchivePQ(ctx, downloadSignature, trust, binary, archive, role, canonicalVersion, runtimeUpdateTarget()); err != nil {
			if !opts.AllowUnsigned {
				return ApplyResult{}, err
			}
			result.UnsignedOverride = true
			notes = append(notes, fmt.Sprintf("WARNING: insecure development override accepted a release archive without a valid ML-DSA-87 signature (--allow-unsigned): %v", err))
		} else {
			result.PostQuantumVerified = true
		}
	}
	if hasHash {
		actual := sha256.Sum256(archive)
		if !strings.EqualFold(hex.EncodeToString(actual[:]), hashText) {
			return ApplyResult{}, fmt.Errorf("download sha256 mismatch for %s", binary.URL)
		}
		result.SHA256Verified = true
	}

	// The archive format comes from the verified bytes, not from the URL
	// (FND-0117), and anything that is not a recognised archive is refused.
	payload, mode, err := extractBinaryPayload(archive, canonicalRoleBinary(role))
	if err != nil {
		return ApplyResult{}, err
	}

	// The verified release is already the file on disk and only waits for a
	// restart. Installing it again would add a backup and make the release
	// itself the one a rollback restores.
	payloadSum := sha256.Sum256(payload)
	if current, err := fileSHA256(opts.ExecutablePath); err == nil && current == hex.EncodeToString(payloadSum[:]) {
		if record, ok := installedUpdate(stateDir, opts.ExecutablePath); ok {
			result.BackupPath = record.BackupPath
			result.RollbackState = rollbackStatePath(stateDir)
		}
		notes = append(notes, fmt.Sprintf("%s was already installed; restart to run it", version))
		result.Applied = true
		result.Note = strings.Join(notes, "; ")
		return result, nil
	}

	state := rollbackState{
		ExecutablePath:  opts.ExecutablePath,
		PreviousVersion: installed,
		AppliedVersion:  version,
		Channel:         opts.Channel,
		AppliedAt:       opts.Now().UTC(),
	}
	opts.stage(StageInstall)
	backupPath, statePath, installNotes, err := installUpdate(opts, stateDir, payload, mode, state)
	if err != nil {
		return ApplyResult{}, err
	}
	notes = append(notes, installNotes...)

	result.BackupPath = backupPath
	result.RollbackState = statePath
	result.Applied = true
	result.Note = strings.Join(notes, "; ")
	return result, nil
}

// fetchApplyManifest returns the manifest an apply uses. An injected
// FetchManifest is trusted as it is (callers and tests that verified it
// themselves). Otherwise the manifest is downloaded and its signature and
// validity window verified; a verified manifest must not be older than the
// newest one this installation accepted before (the floor in stateDir), and
// raises that floor. warning is set when --allow-unsigned accepted a manifest
// that failed verification.
func fetchApplyManifest(ctx context.Context, opts ApplyOptions, trust trustSet, stateDir string) (_ Manifest, warning string, notes []string, _ error) {
	if opts.FetchManifest != nil {
		manifest, err := opts.FetchManifest(ctx, opts.ManifestURL)
		return manifest, "", nil, err
	}
	check := manifestCheck{trust: trust, now: opts.Now, allowUnverified: opts.AllowUnsigned}
	var fetched manifestResult
	var err error
	if opts.manifestBody != nil {
		manifestURL := manifestURLOrDefault(opts.ManifestURL)
		parsed, parseErr := url.Parse(manifestURL)
		if parseErr != nil {
			return Manifest{}, "", nil, fmt.Errorf("parse manifest URL: %w", parseErr)
		}
		body, bodyErr := opts.manifestBody(ctx, manifestURL)
		if bodyErr != nil {
			return Manifest{}, "", nil, fmt.Errorf("fetch release manifest: %w", bodyErr)
		}
		check.fetchSignature = opts.DownloadURL
		fetched, err = verifyFetchedManifest(ctx, parsed, body, check)
	} else {
		fetched, err = fetchManifest(ctx, opts.ManifestURL, defaultHTTPGetRetryPolicy(), check)
	}
	if err != nil {
		return Manifest{}, "", nil, err
	}
	if fetched.verified {
		if err := checkManifestFloor(stateDir, fetched.manifest); err != nil {
			return Manifest{}, "", nil, err
		}
		if err := recordManifestFloor(stateDir, fetched.manifest); err != nil {
			notes = append(notes, fmt.Sprintf("warning: could not record the accepted release manifest (sequence %d): %v", fetched.manifest.Sequence, err))
		}
	}
	return fetched.manifest, fetched.warning, notes, nil
}

// installedUpdate returns the record of the last apply when the file at
// executablePath is still the binary that apply installed. A record that is
// missing, not trusted or about another file is ignored.
func installedUpdate(stateDir, executablePath string) (rollbackStateRecord, bool) {
	if checkTrustedUpdateDirs(stateDir) != nil {
		return rollbackStateRecord{}, false
	}
	data, err := readTrustedFile(rollbackStatePath(stateDir))
	if err != nil {
		return rollbackStateRecord{}, false
	}
	var record rollbackStateRecord
	if json.Unmarshal(data, &record) != nil || record.AppliedSHA256 == "" || !sameExecutablePath(record.ExecutablePath, executablePath) {
		return rollbackStateRecord{}, false
	}
	current, err := fileSHA256(executablePath)
	if err != nil || current != record.AppliedSHA256 {
		return rollbackStateRecord{}, false
	}
	return record, true
}

// linkedExecutable returns the file path names when path is itself a symlink
// (macOS reports the link a program was started through), so an update
// replaces the program and not the link. Any other path is returned as it is.
func linkedExecutable(path string) string {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func manifestURLOrDefault(manifestURL string) string {
	if manifestURL == "" {
		return DefaultManifestURL
	}
	return manifestURL
}

// verifyArchivePQ downloads and verifies the ML-DSA-87 signature of archive.
func verifyArchivePQ(ctx context.Context, download func(context.Context, string) ([]byte, error), trust trustSet, binary BinaryInfo, archive []byte, role artifactRole, version, target string) error {
	signatureURL := strings.TrimSpace(binary.PQSignature)
	if signatureURL == "" {
		parsed, err := url.Parse(strings.TrimSpace(binary.URL))
		if err != nil {
			return fmt.Errorf("parse archive URL: %w", redactHTTPErrorURL(err))
		}
		signatureURL = siblingURL(parsed, PQSignatureSuffix)
	}
	name, err := releaseArchiveName(role, version, target)
	if err != nil {
		return err
	}
	signature, err := download(ctx, signatureURL)
	if err != nil {
		return fmt.Errorf("download ML-DSA-87 signature: %w", err)
	}
	if err := VerifyPQ(trust.mldsa87, PurposeReleaseArchive, name, archive, signature); err != nil {
		return fmt.Errorf("verify ML-DSA-87 signature: %w", err)
	}
	return nil
}

// VerifyReleaseArchive verifies a release archive of role ("fleet",
// "fleet-agent" or "fleet-app") at version for target (e.g. "linux-amd64") with the keys
// built into this binary: the minisign signature and its trusted comment
// binding, and the ML-DSA-87 signature when an ML-DSA-87 key is built in.
// requirePQ makes a missing ML-DSA-87 key an error (release validation).
func VerifyReleaseArchive(archive, minisig, pqSig []byte, role, version, target string, requirePQ bool) error {
	return verifyReleaseArchive(defaultTrustSet(), archive, minisig, pqSig, role, version, target, requirePQ)
}

func verifyReleaseArchive(trust trustSet, archive, minisig, pqSig []byte, role, version, target string, requirePQ bool) error {
	artifact := artifactRole(role)
	if artifact != artifactRoleFleet && artifact != artifactRoleFleetAgent && artifact != artifactRoleFleetApp {
		return fmt.Errorf("unknown release role %q", role)
	}
	canonical, err := canonicalSemVersion(version)
	if err != nil {
		return err
	}
	if err := verifyMinisignAny(trust.minisign, archive, minisig); err != nil {
		return fmt.Errorf("minisign signature: %w", err)
	}
	if err := assertSignedComment(minisig, artifact, canonical, target); err != nil {
		return err
	}
	if !trust.requiresPQ() {
		if requirePQ {
			return fmt.Errorf("no ML-DSA-87 public key is built in (internal/update/signing_key.go)")
		}
		return nil
	}
	name, err := releaseArchiveName(artifact, canonical, target)
	if err != nil {
		return err
	}
	return VerifyPQ(trust.mldsa87, PurposeReleaseArchive, name, archive, pqSig)
}

// canonicalSemVersion accepts an optional lowercase v prefix, requires a complete
// SemVer core (major.minor.patch), and preserves prerelease/build identifiers.
// x/mod/semver implements SemVer 2.0 precedence, including numeric prerelease
// ordering. Any malformed input returns an error so security decisions fail closed.
func canonicalSemVersion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", fmt.Errorf("version is empty")
	}
	if strings.HasPrefix(v, "V") {
		return "", fmt.Errorf("uppercase V prefix is not canonical")
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	withoutPrefix := strings.TrimPrefix(v, "v")
	core := withoutPrefix
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("semantic version must contain major.minor.patch")
	}
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return "", fmt.Errorf("invalid semantic version core")
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return "", fmt.Errorf("invalid semantic version core")
			}
		}
	}
	if !semver.IsValid(v) {
		return "", fmt.Errorf("not a valid semantic version")
	}
	return v, nil
}

func CompareSemVer(a, b string) (int, error) {
	av, err := canonicalSemVersion(a)
	if err != nil {
		return 0, err
	}
	bv, err := canonicalSemVersion(b)
	if err != nil {
		return 0, err
	}
	return semver.Compare(av, bv), nil
}

func Rollback(configDir, executablePath string) (RollbackResult, error) {
	return rollbackAt(strings.TrimSpace(configDir), strings.TrimSpace(executablePath), defaultUpdateStateLocator(), defaultUpdateFileOps())
}

// rollbackAt rolls back the last apply recorded in the update state of
// configDir (see updateStateLocator).
func rollbackAt(configDir, executablePath string, locator updateStateLocator, ops *updateFileOps) (RollbackResult, error) {
	if configDir == "" {
		return RollbackResult{}, fmt.Errorf("config dir is required")
	}
	stateDir, redirected, err := locator.resolve(configDir)
	if err != nil {
		return RollbackResult{}, err
	}
	if executablePath != "" {
		executablePath = linkedExecutable(executablePath)
		cleanupReplacedExecutables(executablePath)
	}
	result, err := rollbackUpdate(stateDir, executablePath, ops)
	if !redirected {
		return result, err
	}
	note := redirectedStateNote(configDir, stateDir)
	if err != nil {
		return result, fmt.Errorf("%w (%s; an update applied by the config dir's owner is rolled back by running rollback as that user)", err, note)
	}
	if result.Note != "" {
		note = result.Note + "; " + note
	}
	result.Note = note
	return result, nil
}

func rollbackStatePath(configDir string) string {
	return filepath.Join(configDir, "data", "update-rollback.json")
}

func readRollbackState(path string) (rollbackState, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is derived from the configured executable/controller update transaction directory
	if err != nil {
		return rollbackState{}, fmt.Errorf("read rollback state: %w", err)
	}
	var state rollbackState
	if err := json.Unmarshal(data, &state); err != nil {
		return rollbackState{}, fmt.Errorf("decode rollback state: %w", err)
	}
	return state, nil
}

// maxArtifactBytes bounds an artifact the manifest gives no size for (only
// --allow-unsigned accepts one) and the size a manifest may give. Downloads
// are bounded BEFORE the signature is verified, so a malicious or misconfigured
// server cannot stream an unbounded body and OOM the host. 1 GiB is generous
// for any release archive while remaining safely bounded.
const maxArtifactBytes int64 = 1 << 30 // 1 GiB

// maxArtifactSignatureBytes bounds a release archive's minisign or ML-DSA-87
// signature file; both are a few KiB.
const maxArtifactSignatureBytes int64 = 64 << 10

const (
	minArtifactTimeout = 2 * time.Minute
	maxArtifactTimeout = 30 * time.Minute
	// minArtifactRate is the slowest download, in bytes per second, that
	// still fits the request timeout.
	minArtifactRate = 32 << 10
)

// artifactTimeout is the timeout of one download attempt of at most size
// bytes: long enough for a slow link, but always bounded.
func artifactTimeout(size int64) time.Duration {
	timeout := minArtifactTimeout + time.Duration(size/minArtifactRate)*time.Second
	return min(timeout, maxArtifactTimeout)
}

// downloadUpdateFile downloads at most limit bytes from rawURL. The URL and
// every redirect must name one of hosts, and every hop goes through the
// resolved-address SSRF policy and the DNS-pinned transport.
func downloadUpdateFile(ctx context.Context, rawURL string, hosts updateHosts, limit int64) ([]byte, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("parse download url: %w", redactHTTPErrorURL(err))
	}
	if err := validateDownloadScheme(parsed.String()); err != nil {
		return nil, err
	}
	if !hosts.allows(parsed.Hostname()) {
		return nil, fmt.Errorf("refusing unapproved download host %q", parsed.Hostname())
	}
	if err := validateUpdateDestination(ctx, net.DefaultResolver, parsed); err != nil {
		return nil, err
	}
	return getHTTPBodyWithRetry(
		ctx,
		parsed.String(),
		func() *http.Client { return newUpdateHTTPClient(artifactTimeout(limit), hosts) },
		limit,
		"artifact",
		defaultHTTPGetRetryPolicy(),
	)
}

var errBodyTooLarge = errors.New("exceeds maximum size")

func bodyTooLargeError(label string, limit int64) error {
	return fmt.Errorf("%s %w of %d bytes", label, errBodyTooLarge, limit)
}

func readBoundedHTTPBody(body io.Reader, limit int64, label string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s body: %w", label, err)
	}
	if int64(len(data)) > limit {
		return nil, bodyTooLargeError(label, limit)
	}
	return data, nil
}

// validateDownloadScheme applies the URL-level half of the update network policy.
// DNS/address validation is performed separately immediately before every hop.
func validateDownloadScheme(rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("parse download url: %w", redactHTTPErrorURL(err))
	}
	if !parsed.IsAbs() || parsed.Hostname() == "" {
		return fmt.Errorf("refusing download URL without an absolute scheme and host: %s", updateURLForError(parsed))
	}
	if parsed.User != nil {
		return fmt.Errorf("refusing download URL containing credentials: %s", updateURLForError(parsed))
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("refusing download URL with disallowed scheme %q (only https:// is allowed): %s", parsed.Scheme, updateURLForError(parsed))
	}
	return nil
}

// extractBinaryPayload returns the canonicalBinary member of a release
// archive. The format is recognised from the archive's own leading bytes; an
// archive that is neither zip nor gzip-compressed tar is refused rather than
// installed as the executable itself.
func extractBinaryPayload(archive []byte, canonicalBinary string) ([]byte, os.FileMode, error) {
	targets := []string{canonicalBinary}

	switch archiveFormat(archive) {
	case archiveZip:
		return extractZipBinary(archive, targets)
	case archiveTarGz:
		return extractTarGzBinary(archive, targets)
	default:
		return nil, 0, fmt.Errorf("release archive is neither a zip nor a gzip-compressed tar file; refusing to install it")
	}
}

const (
	archiveUnknown = ""
	archiveZip     = "zip"
	archiveTarGz   = "tar.gz"
)

// archiveFormat recognises a zip (local file or empty-archive header) or a
// gzip stream from its magic bytes.
func archiveFormat(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")), bytes.HasPrefix(data, []byte("PK\x05\x06")):
		return archiveZip
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		return archiveTarGz
	default:
		return archiveUnknown
	}
}

func extractZipBinary(archive []byte, targets []string) ([]byte, os.FileMode, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, 0, err
	}
	for _, target := range targets {
		for _, file := range reader.File {
			if !file.Mode().IsRegular() {
				continue
			}
			if filepath.Base(file.Name) != target {
				continue
			}
			rc, err := file.Open()
			if err != nil {
				return nil, 0, err
			}
			defer rc.Close()
			data, err := readBoundedBinary(rc)
			if err != nil {
				return nil, 0, err
			}
			return data, file.Mode(), nil
		}
	}
	return nil, 0, fmt.Errorf("binary payload not found in zip archive")
}

// maxExtractedBinaryBytes bounds a single decompressed archive member so a
// decompression bomb (a small artifact that inflates to gigabytes) can't exhaust
// memory during extraction. A controller/agent binary is well under this.
const maxExtractedBinaryBytes = 512 << 20 // 512 MiB

// readBoundedBinary reads r fully but refuses more than maxExtractedBinaryBytes.
func readBoundedBinary(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxExtractedBinaryBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxExtractedBinaryBytes {
		return nil, fmt.Errorf("extracted binary exceeds %d bytes (possible decompression bomb)", maxExtractedBinaryBytes)
	}
	return data, nil
}

func extractTarGzBinary(archive []byte, targets []string) ([]byte, os.FileMode, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != 0 {
			continue
		}
		for _, target := range targets {
			if filepath.Base(header.Name) != target {
				continue
			}
			data, err := readBoundedBinary(tr)
			if err != nil {
				return nil, 0, err
			}
			return data, fsMode(header.FileInfo().Mode()), nil
		}
	}
	return nil, 0, fmt.Errorf("binary payload not found in tar archive")
}

func runtimeExecutableName() string {
	if runtime.GOOS == "windows" {
		return "fleet.exe"
	}
	return "fleet"
}

// userBinaryInstallPath returns the recommended user-writable install location
// for the fleet binary on the current OS. This is shown when a system-path
// binary can't be updated due to missing write permission.
func userBinaryInstallPath() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			return filepath.Join(localAppData, "Programs", "fleet", "fleet.exe")
		}
		if home != "" {
			return filepath.Join(home, "AppData", "Local", "Programs", "fleet", "fleet.exe")
		}
		return `C:\Users\<you>\AppData\Local\Programs\fleet\fleet.exe`
	default:
		// Linux and macOS both use XDG_BIN_HOME or ~/.local/bin
		if xdgBin := os.Getenv("XDG_BIN_HOME"); xdgBin != "" {
			return filepath.Join(xdgBin, "fleet")
		}
		if home != "" {
			return filepath.Join(home, ".local", "bin", "fleet")
		}
		return "~/.local/bin/fleet"
	}
}

func normalizeMode(mode os.FileMode) os.FileMode {
	if mode == 0 {
		return 0o755
	}
	return mode.Perm()
}

func replaceFile(stagedPath, targetPath string) error {
	return replaceFilePlatform(stagedPath, targetPath)
}

func fsMode(mode os.FileMode) os.FileMode {
	if mode == 0 {
		return 0o755
	}
	return mode.Perm()
}

// verifyMinisignAny accepts signature when any of the trusted minisign keys
// verifies it over message (minisign itself matches the signature's key ID).
func verifyMinisignAny(publicKeyTexts []string, message, signature []byte) error {
	configured := 0
	for _, publicKeyText := range publicKeyTexts {
		if !hasConfiguredSigningKey(publicKeyText) {
			continue
		}
		var publicKey minisign.PublicKey
		if err := publicKey.UnmarshalText([]byte(strings.TrimSpace(publicKeyText))); err != nil {
			return fmt.Errorf("parse trusted minisign key: %w", err)
		}
		configured++
		if minisign.Verify(publicKey, message, signature) {
			return nil
		}
	}
	if configured == 0 {
		return fmt.Errorf("minisign public key is not configured")
	}
	return fmt.Errorf("signature verification failed")
}

func hasConfiguredSigningKey(publicKeyText string) bool {
	trimmed := strings.TrimSpace(publicKeyText)
	if trimmed == "" {
		return false
	}
	return !strings.Contains(trimmed, "REPLACE_WITH_MINISIGN_PUBLIC_KEY")
}

var (
	knownUpdateOS = map[string]bool{
		"linux": true, "darwin": true, "windows": true,
		"freebsd": true, "openbsd": true, "netbsd": true,
	}
	knownUpdateArch = map[string]bool{
		"amd64": true, "arm64": true, "armv7": true, "386": true,
		"ppc64le": true, "s390x": true, "riscv64": true,
		"universal": true, // the Mac app, for both kinds of Mac
	}
)

type artifactRole string

const (
	artifactRoleFleet      artifactRole = "fleet"
	artifactRoleFleetAgent artifactRole = "fleet-agent"
	artifactRoleFleetApp   artifactRole = "fleet-app"
)

func artifactRoleFor(agent bool) artifactRole {
	if agent {
		return artifactRoleFleetAgent
	}
	return artifactRoleFleet
}

func canonicalRoleBinary(role artifactRole) string {
	name := string(role)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// canonicalUpdateTarget names a release target. "armv7l", the name uname uses,
// is armv7; a bare "arm" names no release, since it does not say which ARM
// version the CPU has.
func canonicalUpdateTarget(goos, goarch string) string {
	goos = strings.ToLower(strings.TrimSpace(goos))
	goarch = strings.ToLower(strings.TrimSpace(goarch))
	if goarch == "armv7l" {
		goarch = "armv7"
	}
	return goos + "-" + goarch
}

// runtimeUpdateTarget is the release target of this build.
func runtimeUpdateTarget() string {
	return buildUpdateTarget(runtime.GOOS, runtime.GOARCH, buildGOARM())
}

// buildUpdateTarget names the release target of a build. The Go runtime of an
// armv7 release does not start on the older CPUs a GOARM=5 or 6 build is made
// for, so such a build is a target of its own (armv5, armv6), which updates
// only when the manifest has a release for it. An unknown GOARM is 7, the
// only one released.
func buildUpdateTarget(goos, goarch, goarm string) string {
	if goarch == "arm" {
		version, _, _ := strings.Cut(goarm, ",") // "6,softfloat"
		if version == "" {
			version = "7"
		}
		goarch = "armv" + version
	}
	return canonicalUpdateTarget(goos, goarch)
}

// buildGOARM returns the GOARM this binary was built with, "" when unknown.
func buildGOARM() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "GOARM" {
			return setting.Value
		}
	}
	return ""
}

// assertSignedComment requires exact equality with the one authenticated release
// identity trusted by the caller. No extra words, aliases, case folding, or
// manifest-controlled display names are accepted.
func assertSignedComment(signature []byte, role artifactRole, version, target string) error {
	if role != artifactRoleFleet && role != artifactRoleFleetAgent && role != artifactRoleFleetApp {
		return fmt.Errorf("invalid trusted artifact role %q", role)
	}
	canonicalVersion, err := canonicalSemVersion(version)
	if err != nil {
		return fmt.Errorf("invalid expected signed version: %w", err)
	}
	parts := strings.SplitN(target, "-", 2)
	if len(parts) != 2 || !knownUpdateOS[parts[0]] || !knownUpdateArch[parts[1]] || canonicalUpdateTarget(parts[0], parts[1]) != target {
		return fmt.Errorf("expected signed target %q is not canonical", target)
	}
	var sig minisign.Signature
	if err := sig.UnmarshalText(signature); err != nil {
		return fmt.Errorf("parse signature trusted comment: %w", err)
	}
	expected := fmt.Sprintf("cenvero-fleet %s %s %s", role, canonicalVersion, target)
	if sig.TrustedComment != expected {
		return fmt.Errorf("signed trusted comment %q does not exactly match %q", sig.TrustedComment, expected)
	}
	return nil
}
