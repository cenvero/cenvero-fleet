// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aead.dev/minisign"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/scrypt"
)

// Tests for scripts/update-manifest.sh, scripts/validate-release-manifest.sh
// and scripts/validate-release-env.sh. They run against a fixture tree
// (FLEET_ROOT_DIR) with real minisign and ML-DSA-87 keys generated here;
// nothing is downloaded and no release key is involved. tools/releasesign is
// built twice: once trusting the test ML-DSA-87 key (through the test-only
// -ldflags hook) and once exactly as the release workflow builds it.

func TestMain(m *testing.M) {
	code := m.Run()
	if releaseToolDir != "" {
		_ = os.RemoveAll(releaseToolDir)
	}
	os.Exit(code)
}

var (
	releaseToolOnce sync.Once
	releaseToolDir  string
	releaseTools    struct {
		trusted, plain string
		pqKey          *mldsa.PrivateKey
		pqTrusted      TrustedKey
		pqKeyFile      string
		err            error
	}
)

// releaseSignTools builds tools/releasesign (trusting a fresh test ML-DSA-87
// key, and plain) and writes that key in the tool's private key format.
func releaseSignTools(t *testing.T) {
	t.Helper()
	releaseToolOnce.Do(func() {
		dir, err := os.MkdirTemp("", "releasesign-test-")
		if err != nil {
			releaseTools.err = err
			return
		}
		releaseToolDir = dir
		key, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			releaseTools.err = err
			return
		}
		public := key.PublicKey().Bytes()
		id := MLDSA87KeyID(public)
		releaseTools.pqKey = key
		releaseTools.pqTrusted = TrustedKey{ID: id, Algorithm: AlgorithmMLDSA87, Status: KeyStatusCurrent, PublicKey: base64.StdEncoding.EncodeToString(public)}
		releaseTools.pqKeyFile = filepath.Join(dir, "mldsa87.key")
		keyText := "cenvero-fleet-mldsa87-private-key v1\nkey-id: " + id + "\nseed: " + base64.StdEncoding.EncodeToString(key.Bytes()) + "\n"
		if err := os.WriteFile(releaseTools.pqKeyFile, []byte(keyText), 0o600); err != nil {
			releaseTools.err = err
			return
		}
		build := func(out string, ldflags ...string) error {
			args := append([]string{"build"}, ldflags...)
			args = append(args, "-o", out, "./tools/releasesign")
			cmd := exec.Command("go", args...) // #nosec G204 -- builds this repository's release tool
			cmd.Dir = filepath.Join("..", "..")
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("go build releasesign: %v\n%s", err, out)
			}
			return nil
		}
		releaseTools.trusted = filepath.Join(dir, "releasesign-trusted")
		releaseTools.plain = filepath.Join(dir, "releasesign-plain")
		if err := build(releaseTools.trusted, "-ldflags", "-X main.extraTrustedMLDSA87="+releaseTools.pqTrusted.PublicKey); err != nil {
			releaseTools.err = err
			return
		}
		releaseTools.err = build(releaseTools.plain)
	})
	if releaseTools.err != nil {
		t.Fatalf("prepare tools/releasesign: %v", releaseTools.err)
	}
}

// releaseScriptTools returns a bash 4 or later and the PATH to run the
// release scripts with (that bash first, plus jq and minisign). It skips the
// test when any is missing.
func releaseScriptTools(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("release scripts run on Linux and macOS")
	}
	var bash string
	for _, candidate := range []string{"bash", "/opt/homebrew/bin/bash", "/usr/local/bin/bash", "/bin/bash"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		out, err := exec.Command(path, "-c", "echo ${BASH_VERSINFO[0]}").Output() // #nosec G204 -- probing a local bash
		if major, convErr := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && convErr == nil && major >= 4 {
			bash = path
			break
		}
	}
	if bash == "" {
		t.Skip("bash 4 or later is required by the release scripts")
	}
	for _, tool := range []string{"jq", "minisign"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required by the release scripts", tool)
		}
	}
	return bash, filepath.Dir(bash) + string(os.PathListSeparator) + os.Getenv("PATH")
}

type releaseFixture struct {
	root    string
	bash    string
	path    string
	key     testMinisignKey
	keyFile string
}

// trust is what a client built with this fixture's keys trusts.
func (f releaseFixture) trust() trustSet {
	return trustSet{minisign: []string{f.key.public}, mldsa87: []TrustedKey{releaseTools.pqTrusted}}
}

const fixtureRepository = "cenvero/cenvero-fleet"

var fixtureNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// lockedMinisignKey is a secret key file that password unlocks, like
// minisign.EncryptKey writes it, but with the smallest cost there is: that one takes
// 1 GiB of memory to lock a key, and minisign as much for each signature. The file
// says what its cost is, so minisign reads both alike.
func lockedMinisignKey(t *testing.T, key minisign.PrivateKey, password string) []byte {
	t.Helper()
	const ops, mem = 1 << 15, 1 << 24 // for scrypt: N = 1024, r = 8, p = 1, which takes 1 MiB
	// Without a password the file holds the key as it is.
	plain, err := key.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	_, encoded, _ := strings.Cut(string(plain), "\n")
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != 158 {
		t.Fatalf("a secret key of %d bytes, %v", len(raw), err)
	}
	// "Ed", "Sc", "B2", the salt, ops, mem, and then, locked, the ID, the key and
	// the BLAKE2b-256 of "Ed" and both.
	secret := raw[54:]
	sum := blake2b.Sum256(append([]byte("Ed"), secret[:72]...))
	copy(secret[72:], sum[:])
	copy(raw[2:], "Sc")
	salt := raw[6:38]
	_, _ = rand.Read(salt)
	binary.LittleEndian.PutUint64(raw[38:], ops)
	binary.LittleEndian.PutUint64(raw[46:], mem)
	stream, err := scrypt.Key([]byte(password), salt, 1024, 8, 1, len(secret))
	if err != nil {
		t.Fatal(err)
	}
	subtle.XORBytes(secret, secret, stream)
	locked := []byte("untrusted comment: minisign encrypted secret key\n" + base64.StdEncoding.EncodeToString(raw) + "\n")
	if opened, err := minisign.DecryptKey(password, locked); err != nil || !opened.Equal(key) {
		t.Fatalf("the locked key does not open: %v", err)
	}
	return locked
}

func newReleaseFixture(t *testing.T, currentStable string) releaseFixture {
	t.Helper()
	bash, path := releaseScriptTools(t)
	releaseSignTools(t)
	root := t.TempDir()
	for _, dir := range []string{"public", "internal/update", "dist"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	key := newTestMinisignKey(t)
	if err := os.WriteFile(filepath.Join(root, "internal/update/signing.pub"), []byte(key.public+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	encrypted := lockedMinisignKey(t, key.private, "test-password")
	keyFile := filepath.Join(t.TempDir(), "minisign.key")
	if err := os.WriteFile(keyFile, encrypted, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"generated_at":"2026-04-13T00:00:00Z","channels":{"stable":{"version":%q,"history":[%q]},"beta":{"version":"v0.1.0-beta.1","history":["v0.1.0-beta.1"]},"alpha":{"version":"v0.1.0-alpha.1","history":["v0.1.0-alpha.1"]}},"binaries":{},"agent_binaries":{}}`, currentStable, currentStable)
	if err := os.WriteFile(filepath.Join(root, "public/manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return releaseFixture{root: root, bash: bash, path: path, key: key, keyFile: keyFile}
}

// writeArtifacts writes the 14-archive release matrix of version into dist,
// each with a minisign signature by signer and an ML-DSA-87 signature by the
// test key (signer nil: an unverifiable fake minisign signature and no
// ML-DSA-87 signature).
func (f releaseFixture) writeArtifacts(t *testing.T, version string, signer *minisign.PrivateKey) {
	t.Helper()
	var artifacts []map[string]any
	plain := strings.TrimPrefix(version, "v")
	for _, binary := range []string{"fleet", "fleet-agent"} {
		for _, spec := range []string{"darwin:amd64:", "darwin:arm64:", "linux:amd64:", "linux:arm64:", "linux:arm:7", "windows:amd64:", "windows:arm64:"} {
			parts := strings.Split(spec, ":")
			goos, goarch, goarm := parts[0], parts[1], parts[2]
			arch := goarch
			if goarch == "arm" {
				arch = "armv7"
			}
			ext, kind := "tar.gz", "Archive"
			if goos == "windows" {
				ext, kind = "zip", "Zip"
			}
			name := fmt.Sprintf("%s_%s_%s_%s.%s", binary, plain, goos, arch, ext)
			path := filepath.Join(f.root, "dist", name)
			content := []byte(binary + "-" + goos + "-" + arch + "\n")
			if err := os.WriteFile(path, content, 0o644); err != nil {
				t.Fatal(err)
			}
			signature := []byte("untrusted comment: fake\nAAAA\ntrusted comment: cenvero-fleet " + binary + " " + version + " " + goos + "-" + arch + "\nBBBB\n")
			if signer != nil {
				signature = minisign.SignWithComments(*signer, content, "cenvero-fleet "+binary+" "+version+" "+goos+"-"+arch, "test")
			}
			if err := os.WriteFile(path+".minisig", signature, 0o644); err != nil {
				t.Fatal(err)
			}
			if signer != nil {
				pqSig, err := SignPQ(releaseTools.pqKey, PurposeReleaseArchive, name, content)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+PQSignatureSuffix, pqSig, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sum := sha256.Sum256(content)
			artifacts = append(artifacts, map[string]any{
				"name": name, "path": path, "goos": goos, "goarch": goarch, "goarm": goarm, "type": kind,
				"extra": map[string]any{"Binary": binary, "Checksum": "sha256:" + hex.EncodeToString(sum[:])},
			})
		}
	}
	data, err := json.Marshal(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "dist/artifacts.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f releaseFixture) run(t *testing.T, script string, env map[string]string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(f.bash, append([]string{filepath.Join("..", "..", "scripts", script)}, args...)...) // #nosec G204 -- repository script with test arguments
	cmd.Env = []string{
		"PATH=" + f.path,
		"HOME=" + t.TempDir(),
		"FLEET_ROOT_DIR=" + f.root,
		"FLEET_DIST_DIR=" + filepath.Join(f.root, "dist"),
		"FLEET_MANIFEST_NOW=" + strconv.FormatInt(fixtureNow.Unix(), 10),
		"FLEET_RELEASESIGN=" + releaseTools.trusted,
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f releaseFixture) releaseEnv(version, channel string) map[string]string {
	return map[string]string{
		"FLEET_VERSION":                    version,
		"FLEET_CHANNEL":                    channel,
		"FLEET_RELEASE_DATE":               "2026-12-12T12:00:00Z",
		"FLEET_RELEASE_NOTES_URL":          "https://github.com/" + fixtureRepository + "/releases/tag/" + version,
		"FLEET_REPOSITORY":                 fixtureRepository,
		"FLEET_MANIFEST_MINISIGN_KEY_FILE": f.keyFile,
		"MINISIGN_PASSWORD":                "test-password",
		"FLEET_MANIFEST_MLDSA87_KEY_FILE":  releaseTools.pqKeyFile,
	}
}

func (f releaseFixture) resignEnv(now time.Time) map[string]string {
	return map[string]string{
		"FLEET_MANIFEST_MINISIGN_KEY_FILE": f.keyFile,
		"MINISIGN_PASSWORD":                "test-password",
		"FLEET_MANIFEST_MLDSA87_KEY_FILE":  releaseTools.pqKeyFile,
		"FLEET_MANIFEST_NOW":               strconv.FormatInt(now.Unix(), 10),
	}
}

func (f releaseFixture) readManifest(t *testing.T) ([]byte, []byte, []byte) {
	t.Helper()
	var files [3][]byte
	for i, name := range []string{"manifest.json", "manifest.json.minisig", "manifest.json" + PQSignatureSuffix} {
		data, err := os.ReadFile(filepath.Join(f.root, "public", name))
		if err != nil {
			t.Fatal(err)
		}
		files[i] = data
	}
	return files[0], files[1], files[2]
}

// D11 + FND-0363: update-manifest.sh stamps a validity window and sequence
// and signs the manifest; the client's own verifier accepts it; the validator
// verifies every signature cryptographically and the validity window.
func TestUpdateManifestSignsAndValidatorVerifies(t *testing.T) {
	t.Parallel()
	f := newReleaseFixture(t, "v1.0.0")
	f.writeArtifacts(t, "v1.2.3", &f.key.private)
	if out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable")); err != nil {
		t.Fatalf("update-manifest.sh: %v\n%s", err, out)
	}
	body, sig, pqSig := f.readManifest(t)
	manifest, err := verifyManifestDocument(body, sig, pqSig, f.trust(), fixtureNow, true)
	if err != nil {
		t.Fatalf("client rejects the generated manifest: %v", err)
	}
	if manifest.Sequence != 1 || manifest.IssuedAt != "2026-12-12T12:00:00Z" || manifest.ExpiresAt != "2027-01-11T12:00:00Z" {
		t.Fatalf("validity fields: seq=%d issued=%s expires=%s", manifest.Sequence, manifest.IssuedAt, manifest.ExpiresAt)
	}
	validate := map[string]string{"FLEET_VERSION": "v1.2.3", "FLEET_REPOSITORY": fixtureRepository}
	if out, err := f.run(t, "validate-release-manifest.sh", validate); err != nil {
		t.Fatalf("validate-release-manifest.sh: %v\n%s", err, out)
	}

	// Expired: the validator refuses it.
	late := map[string]string{"FLEET_VERSION": "v1.2.3", "FLEET_REPOSITORY": fixtureRepository,
		"FLEET_MANIFEST_NOW": strconv.FormatInt(fixtureNow.Add(31*24*time.Hour).Unix(), 10)}
	if out, err := f.run(t, "validate-release-manifest.sh", late); err == nil {
		t.Fatalf("validator accepted an expired manifest:\n%s", out)
	}

	// Re-sign: only the validity window and sequence change.
	resign := f.resignEnv(fixtureNow.Add(7 * 24 * time.Hour))
	if out, err := f.run(t, "update-manifest.sh", resign, "--resign"); err != nil {
		t.Fatalf("update-manifest.sh --resign: %v\n%s", err, out)
	}
	resignedBody, resignedSig, resignedPQ := f.readManifest(t)
	resigned, err := verifyManifestDocument(resignedBody, resignedSig, resignedPQ, f.trust(), fixtureNow.Add(7*24*time.Hour), true)
	if err != nil || resigned.Sequence != 2 || resigned.Channels["stable"].Version != "v1.2.3" {
		t.Fatalf("re-signed manifest: %+v %v", resigned, err)
	}
	var before, after map[string]any
	_ = json.Unmarshal(body, &before)
	_ = json.Unmarshal(resignedBody, &after)
	for _, field := range []string{"issued_at", "expires_at", "sequence"} {
		delete(before, field)
		delete(after, field)
	}
	beforeJSON, _ := json.Marshal(before)
	afterJSON, _ := json.Marshal(after)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("re-signing changed more than the validity window:\n%s\n%s", beforeJSON, afterJSON)
	}

	// A manifest edited after signing is neither validated nor re-signed.
	if err := os.WriteFile(filepath.Join(f.root, "public/manifest.json"), []byte(strings.Replace(string(resignedBody), "v1.2.3", "v1.2.4", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "validate-release-manifest.sh", nil, "--manifest-only"); err == nil {
		t.Fatalf("validator accepted a tampered manifest:\n%s", out)
	}
	if out, err := f.run(t, "update-manifest.sh", resign, "--resign"); err == nil || !strings.Contains(out, "does not verify") {
		t.Fatalf("re-sign laundered a tampered manifest: %v\n%s", err, out)
	}
}

// FND-0359: a channel never moves to an older release, and a pre-release
// never lands on stable.
func TestUpdateManifestRefusesBackwardsAndMisplacedReleases(t *testing.T) {
	t.Parallel()
	f := newReleaseFixture(t, "v2.0.0")
	f.writeArtifacts(t, "v1.2.3", &f.key.private)
	out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable"))
	if err == nil || !strings.Contains(out, "refusing to move stable back from v2.0.0 to v1.2.3") {
		t.Fatalf("stable moved backwards: %v\n%s", err, out)
	}

	f.writeArtifacts(t, "v2.1.0-rc.1", &f.key.private)
	out, err = f.run(t, "update-manifest.sh", f.releaseEnv("v2.1.0-rc.1", "stable"))
	if err == nil || !strings.Contains(out, "belongs on beta") {
		t.Fatalf("pre-release published on stable: %v\n%s", err, out)
	}

	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"v1.0.0", "v1.0.0-rc.1", 1}, {"v1.0.0-rc.2", "v1.0.0-rc.10", -1}, {"v1.0.0-alpha", "v1.0.0-alpha.1", -1},
		{"v1.0.0-alpha.beta", "v1.0.0-alpha.1", 1}, {"v1.10.0", "v1.9.0", 1}, {"v2.0.0", "v2.0.0", 0},
	} {
		cmd := exec.Command(f.bash, "-c", `source <(sed -n '/^semver_cmp()/,/^}/p' "$0"); semver_cmp "$1" "$2"`, filepath.Join("..", "..", "scripts", "update-manifest.sh"), tc.a, tc.b) // #nosec G204 -- repository script function with test arguments
		cmd.Env = []string{"PATH=" + f.path}
		got, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(got)) != strconv.Itoa(tc.want) {
			t.Errorf("semver_cmp %s %s = %q (%v), want %d", tc.a, tc.b, got, err, tc.want)
		}
	}
}

// FND-0363: signatures are always verified; fake or missing signatures and a
// missing signing key fail.
func TestReleaseScriptsFailClosed(t *testing.T) {
	t.Parallel()
	f := newReleaseFixture(t, "v1.0.0")
	f.writeArtifacts(t, "v1.2.3", nil)
	out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable"))
	if err == nil || !strings.Contains(out, "does not verify") {
		t.Fatalf("update-manifest accepted fake archive signatures: %v\n%s", err, out)
	}

	f.writeArtifacts(t, "v1.2.3", &f.key.private)
	env := f.releaseEnv("v1.2.3", "stable")
	delete(env, "FLEET_MANIFEST_MINISIGN_KEY_FILE")
	if out, err := f.run(t, "update-manifest.sh", env); err == nil || !strings.Contains(out, "always signed") {
		t.Fatalf("update-manifest ran without a signing key: %v\n%s", err, out)
	}

	if out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable")); err != nil {
		t.Fatalf("update-manifest.sh: %v\n%s", err, out)
	}
	other := newTestMinisignKey(t)
	validate := map[string]string{"FLEET_VERSION": "v1.2.3", "FLEET_REPOSITORY": fixtureRepository, "FLEET_MINISIGN_PUBLIC_KEY": other.public}
	if out, err := f.run(t, "validate-release-manifest.sh", validate); err == nil || !strings.Contains(out, "not the committed key") {
		t.Fatalf("validator accepted a key that is not the committed one: %v\n%s", err, out)
	}
	// A fake signature on one archive fails validation even though its
	// plaintext trusted comment is right.
	fake := filepath.Join(f.root, "dist", "fleet_1.2.3_linux_amd64.tar.gz.minisig")
	if err := os.WriteFile(fake, []byte("untrusted comment: fake\nAAAA\ntrusted comment: cenvero-fleet fleet v1.2.3 linux-amd64\nBBBB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "validate-release-manifest.sh", map[string]string{"FLEET_VERSION": "v1.2.3", "FLEET_REPOSITORY": fixtureRepository}); err == nil {
		t.Fatalf("validator accepted a fake archive signature:\n%s", out)
	}
	if err := os.Remove(filepath.Join(f.root, "public/manifest.json.minisig")); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "validate-release-manifest.sh", nil, "--manifest-only"); err == nil {
		t.Fatalf("validator accepted an unsigned manifest:\n%s", out)
	}
}

// Hybrid release signing: every archive and the manifest need a valid
// ML-DSA-87 signature by a built-in key besides the minisign one; the release
// environment check refuses a build with no built-in ML-DSA-87 key.
func TestReleaseScriptsRequireMLDSA87(t *testing.T) {
	t.Parallel()
	f := newReleaseFixture(t, "v1.0.0")
	f.writeArtifacts(t, "v1.2.3", &f.key.private)

	missing := filepath.Join(f.root, "dist", "fleet-agent_1.2.3_windows_arm64.zip"+PQSignatureSuffix)
	saved, err := os.ReadFile(missing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable")); err == nil || !strings.Contains(out, "ML-DSA-87 signature missing") {
		t.Fatalf("update-manifest accepted an archive without its ML-DSA-87 signature: %v\n%s", err, out)
	}
	if err := os.WriteFile(missing, saved, 0o644); err != nil {
		t.Fatal(err)
	}

	env := f.releaseEnv("v1.2.3", "stable")
	delete(env, "FLEET_MANIFEST_MLDSA87_KEY_FILE")
	if out, err := f.run(t, "update-manifest.sh", env); err == nil || !strings.Contains(out, "FLEET_MANIFEST_MLDSA87_KEY_FILE is required") {
		t.Fatalf("update-manifest ran without the ML-DSA-87 key: %v\n%s", err, out)
	}
	env = f.releaseEnv("v1.2.3", "stable")
	env["FLEET_RELEASESIGN"] = releaseTools.plain
	if out, err := f.run(t, "update-manifest.sh", env); err == nil || !strings.Contains(out, "does not verify with a built-in key") {
		t.Fatalf("update-manifest trusted a key that is not built in: %v\n%s", err, out)
	}

	if out, err := f.run(t, "update-manifest.sh", f.releaseEnv("v1.2.3", "stable")); err != nil {
		t.Fatalf("update-manifest.sh: %v\n%s", err, out)
	}
	var manifest Manifest
	body, _, _ := f.readManifest(t)
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	entry := manifest.AgentBinaries["v1.2.3"]["linux-armv7"]
	if entry.PQSignature != entry.URL+PQSignatureSuffix {
		t.Fatalf("manifest entry has no ML-DSA-87 signature URL: %+v", entry)
	}
	if err := os.Remove(filepath.Join(f.root, "public", "manifest.json"+PQSignatureSuffix)); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "validate-release-manifest.sh", nil, "--manifest-only"); err == nil || !strings.Contains(out, "ML-DSA-87 signature missing") {
		t.Fatalf("validator accepted a manifest without its ML-DSA-87 signature: %v\n%s", err, out)
	}

	keyText, err := os.ReadFile(releaseTools.pqKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	secretKey, err := os.ReadFile(f.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	releaseEnv := map[string]string{
		"MINISIGN_SECRET_KEY":        base64.StdEncoding.EncodeToString(secretKey),
		"MINISIGN_PASSWORD":          "test-password",
		"MINISIGN_PUBLIC_KEY":        f.key.public,
		"RELEASE_MLDSA87_SECRET_KEY": string(keyText),
	}
	if out, err := f.run(t, "validate-release-env.sh", releaseEnv); err != nil {
		t.Fatalf("validate-release-env.sh with a built-in key: %v\n%s", err, out)
	}
	for name, value := range map[string]string{
		"MINISIGN_SECRET_KEY": base64.StdEncoding.EncodeToString([]byte("test-secret")),
		"MINISIGN_PASSWORD":   "wrong-password",
		"MINISIGN_PUBLIC_KEY": newTestMinisignKey(t).public,
	} {
		wrong := maps.Clone(releaseEnv)
		wrong[name] = value
		if out, err := f.run(t, "validate-release-env.sh", wrong); err == nil || !strings.Contains(out, name) {
			t.Fatalf("validate-release-env.sh passed with a wrong %s: %v\n%s", name, err, out)
		}
	}
	releaseEnv["FLEET_RELEASESIGN"] = releaseTools.plain
	if out, err := f.run(t, "validate-release-env.sh", releaseEnv); err == nil || !strings.Contains(out, "is not in the built-in trusted list") {
		t.Fatalf("validate-release-env.sh passed with an ML-DSA-87 key that is not built in: %v\n%s", err, out)
	}
	delete(releaseEnv, "FLEET_RELEASESIGN")
	delete(releaseEnv, "RELEASE_MLDSA87_SECRET_KEY")
	if out, err := f.run(t, "validate-release-env.sh", releaseEnv); err == nil || !strings.Contains(out, "RELEASE_MLDSA87_SECRET_KEY is required") {
		t.Fatalf("validate-release-env.sh passed without the ML-DSA-87 secret: %v\n%s", err, out)
	}
}
