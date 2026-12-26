// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/update"
)

type toolResult struct {
	code           int
	stdout, stderr string
}

func runTool(trusted []update.TrustedKey, env map[string]string, args ...string) toolResult {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, func(name string) string { return env[name] }, trusted)
	return toolResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

var keyLine = regexp.MustCompile(`\{ID: "([0-9a-f]{16})", Algorithm: AlgorithmMLDSA87, Status: (KeyStatusCurrent|KeyStatusNext), PublicKey: "([A-Za-z0-9+/=]+)"\},`)

// newKey runs keygen and returns the key file and the trusted entry built from
// the printed line.
func newKey(t *testing.T) (string, update.TrustedKey) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mldsa87.key")
	res := runTool(nil, nil, "keygen", "-out", path)
	if res.code != 0 {
		t.Fatalf("keygen: %+v", res)
	}
	m := keyLine.FindStringSubmatch(res.stdout)
	if m == nil {
		t.Fatalf("keygen printed no TrustedKey line:\n%s", res.stdout)
	}
	entry := update.TrustedKey{ID: m[1], Algorithm: update.AlgorithmMLDSA87, Status: update.KeyStatusCurrent, PublicKey: m[3]}
	if _, err := update.ParseTrustedMLDSA87Key(entry); err != nil {
		t.Fatalf("printed key line does not parse: %v", err)
	}
	return path, entry
}

func TestKeygenWritesAPrivateFileAndPrintsOnlyThePublicKey(t *testing.T) {
	t.Parallel()
	path, entry := newKey(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode %04o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seedLine := strings.Split(strings.TrimSpace(string(data)), "\n")[2]
	seed := strings.TrimPrefix(seedLine, "seed: ")
	res := runTool(nil, nil, "keygen", "-out", path)
	if res.code == 0 || !strings.Contains(res.stderr, "refusing to overwrite") {
		t.Fatalf("keygen overwrote an existing key: %+v", res)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, data) {
		t.Fatal("existing key file changed")
	}
	// The private seed appears nowhere in keygen's output.
	out := runTool(nil, nil, "keygen", "-out", filepath.Join(t.TempDir(), "other.key"))
	if strings.Contains(out.stdout, seed) || strings.Contains(out.stdout, "seed") {
		t.Fatalf("keygen printed private material:\n%s", out.stdout)
	}
	if entry.ID == "" {
		t.Fatal("no key id")
	}
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	t.Parallel()
	keyPath, entry := newKey(t)
	trusted := []update.TrustedKey{entry}
	dir := t.TempDir()
	archive := filepath.Join(dir, "fleet_1.2.3_linux_amd64.tar.gz")
	if err := os.WriteFile(archive, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(trusted, nil, "sign", "-key-file", keyPath, "-purpose", "release-archive", archive); res.code != 0 {
		t.Fatalf("sign: %+v", res)
	}
	if res := runTool(trusted, nil, "verify", "-purpose", "release-archive", archive); res.code != 0 {
		t.Fatalf("verify: %+v", res)
	}

	// Tampered content, wrong purpose, wrong key and an empty list fail.
	if err := os.WriteFile(archive, []byte("archive2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(trusted, nil, "verify", "-purpose", "release-archive", archive); res.code == 0 {
		t.Fatal("tampered archive verified")
	}
	if err := os.WriteFile(archive, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(trusted, nil, "verify", "-purpose", "release-manifest", "-name", "manifest.json", "-sig", archive+".mldsa87.sig", archive); res.code == 0 {
		t.Fatal("archive signature verified as the manifest")
	}
	_, other := newKey(t)
	if res := runTool([]update.TrustedKey{other}, nil, "verify", "-purpose", "release-archive", archive); res.code == 0 {
		t.Fatal("signature by an untrusted key verified")
	}
	if res := runTool(nil, nil, "verify", "-purpose", "release-archive", archive); res.code == 0 || !strings.Contains(res.stderr, "no ML-DSA-87 public key is built in") {
		t.Fatalf("verify with an empty list: %+v", res)
	}

	// The key from an environment variable, as text or base64.
	keyText, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{string(keyText), base64.StdEncoding.EncodeToString(keyText)} {
		env := map[string]string{"RELEASE_MLDSA87_SECRET_KEY": value}
		if res := runTool(trusted, env, "sign", "-key-env", "RELEASE_MLDSA87_SECRET_KEY", "-purpose", "release-manifest", manifest); res.code != 0 {
			t.Fatalf("sign from env: %+v", res)
		}
		if res := runTool(trusted, nil, "verify", "-purpose", "release-manifest", manifest); res.code != 0 {
			t.Fatalf("verify manifest: %+v", res)
		}
		if res := runTool(trusted, env, "check-key", "-key-env", "RELEASE_MLDSA87_SECRET_KEY"); res.code != 0 {
			t.Fatalf("check-key: %+v", res)
		}
	}
}

func TestSignRefusesUnboundNamesAndLooseKeys(t *testing.T) {
	t.Parallel()
	keyPath, entry := newKey(t)
	trusted := []update.TrustedKey{entry}
	dir := t.TempDir()
	for _, name := range []string{"checksums.txt", "fleet_1.2.3_windows_amd64.tar.gz", "fleet_1.2.3_linux_amd64.zip", "other_1.2.3_linux_amd64.tar.gz",
		"fleet-app_1.2.3_linux_amd64.zip", "fleet-app_1.2.3_darwin_arm64.zip", "fleet-app_1.2.3_darwin_universal.tar.gz", "fleet_1.2.3_darwin_universal.tar.gz"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runTool(trusted, nil, "sign", "-key-file", keyPath, "-purpose", "release-archive", path); res.code == 0 {
			t.Errorf("signed an unbound archive name %s", name)
		}
	}
	for _, name := range []string{"fleet-app_1.2.3_darwin_universal.zip", "fleet-app_1.2.3-beta.1_windows_amd64.zip", "fleet-app_1.2.3_windows_arm64.zip"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runTool(trusted, nil, "sign", "-key-file", keyPath, "-purpose", "release-archive", path); res.code != 0 {
			t.Errorf("did not sign %s: %+v", name, res)
		}
	}
	manifest := filepath.Join(dir, "other.json")
	if err := os.WriteFile(manifest, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runTool(trusted, nil, "sign", "-key-file", keyPath, "-purpose", "release-manifest", manifest); res.code == 0 {
		t.Error("signed a manifest under another name")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(dir, "fleet_1.2.3_linux_amd64.tar.gz")
		if err := os.WriteFile(archive, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runTool(trusted, nil, "sign", "-key-file", keyPath, "-purpose", "release-archive", archive); res.code == 0 || !strings.Contains(res.stderr, "mode") {
			t.Fatalf("signed with a group/world-readable key: %+v", res)
		}
	}
}

// Empty built-in list: the release checks fail (release builds are blocked
// until the owner embeds the key).
func TestEmptyTrustedListBlocksReleaseChecks(t *testing.T) {
	t.Parallel()
	keyPath, entry := newKey(t)
	if res := runTool(nil, nil, "trusted-keys", "-require"); res.code == 0 {
		t.Fatal("trusted-keys -require passed with an empty list")
	}
	if res := runTool(nil, nil, "check-key", "-key-file", keyPath); res.code == 0 || !strings.Contains(res.stderr, "no ML-DSA-87 public key is built in") {
		t.Fatalf("check-key with an empty list: %+v", res)
	}
	_, other := newKey(t)
	if res := runTool([]update.TrustedKey{other}, nil, "check-key", "-key-file", keyPath); res.code == 0 || !strings.Contains(res.stderr, "not in the built-in trusted list") {
		t.Fatalf("check-key with a key that is not embedded: %+v", res)
	}
	if res := runTool([]update.TrustedKey{entry}, nil, "trusted-keys", "-require"); res.code != 0 || !strings.Contains(res.stdout, entry.ID) {
		t.Fatalf("trusted-keys with a key: %+v", res)
	}
	// What this repository ships right now.
	if len(update.TrustedMLDSA87Keys()) == 0 {
		if res := runTool(trustedKeys(), nil, "trusted-keys", "-require"); res.code == 0 {
			t.Fatal("the shipped tool passes -require with no embedded key")
		}
	}
}
