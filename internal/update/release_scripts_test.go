// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

// Tests for scripts/update-manifest.sh and scripts/validate-release-manifest.sh.
// They run against a fixture tree (FLEET_ROOT_DIR) with real minisign keys
// generated here; nothing is downloaded and no release key is involved.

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

const fixtureRepository = "cenvero/fleet"

var fixtureNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func newReleaseFixture(t *testing.T, currentStable string) releaseFixture {
	t.Helper()
	bash, path := releaseScriptTools(t)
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
	encrypted, err := minisign.EncryptKey("test-password", key.private)
	if err != nil {
		t.Fatal(err)
	}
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
// each with a minisign signature by signer (nil: an unverifiable fake).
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
	}
}

func (f releaseFixture) readManifest(t *testing.T) ([]byte, []byte) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(f.root, "public/manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(filepath.Join(f.root, "public/manifest.json.minisig"))
	if err != nil {
		t.Fatal(err)
	}
	return body, sig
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
	body, sig := f.readManifest(t)
	manifest, err := verifyManifestDocument(body, sig, trustSet{minisign: []string{f.key.public}}, fixtureNow, true)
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
	resign := map[string]string{"FLEET_MANIFEST_MINISIGN_KEY_FILE": f.keyFile, "MINISIGN_PASSWORD": "test-password",
		"FLEET_MANIFEST_NOW": strconv.FormatInt(fixtureNow.Add(7*24*time.Hour).Unix(), 10)}
	if out, err := f.run(t, "update-manifest.sh", resign, "--resign"); err != nil {
		t.Fatalf("update-manifest.sh --resign: %v\n%s", err, out)
	}
	resignedBody, resignedSig := f.readManifest(t)
	resigned, err := verifyManifestDocument(resignedBody, resignedSig, trustSet{minisign: []string{f.key.public}}, fixtureNow.Add(7*24*time.Hour), true)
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
