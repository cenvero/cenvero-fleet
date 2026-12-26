// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
)

// runFleetStdin runs a fleet command with the given standard input, keeping
// stdout (the JSON result) and stderr (questions and progress) apart.
func runFleetStdin(t *testing.T, configDir, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := NewRootCommand()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"--config-dir", configDir}, args...))
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func disableUpdateCheck(t *testing.T, configDir string) {
	t.Helper()
	cfg, err := core.LoadConfig(core.ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Updates.Policy = "disabled"
	if err := core.SaveConfig(core.ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestKeyMigrateCommand(t *testing.T) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	configDir := newServerCommandTestConfig(t) // an Ed25519 controller
	disableUpdateCheck(t, configDir)
	pqKey := filepath.Join(configDir, "keys", "id_mldsa44_ed25519")

	// No answer on stdin: an error, and nothing is generated or changed.
	if _, _, err := runFleetStdin(t, configDir, "", "key", "migrate"); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("key migrate with no input: err = %v", err)
	}
	if _, err := os.Stat(pqKey); err == nil {
		t.Fatal("a key was generated although nothing was chosen")
	}

	// Keeping the current algorithm: the question goes to stderr, the result
	// (JSON) to stdout, and nothing changes.
	stdout, stderr, err := runFleetStdin(t, configDir, "2\n", "key", "migrate")
	if err != nil {
		t.Fatalf("key migrate (keep): %v\n%s", err, stderr)
	}
	var kept core.KeyMigrationResult
	if err := json.Unmarshal([]byte(stdout), &kept); err != nil || kept.Algorithm != "ed25519" {
		t.Fatalf("stdout is not the JSON result: %v\n%s", err, stdout)
	}
	if !strings.Contains(stderr, "[1] ML-DSA-44 + Ed25519") || !strings.Contains(stderr, "Keeping ed25519") {
		t.Fatalf("stderr:\n%s", stderr)
	}
	if _, err := os.Stat(pqKey); err == nil {
		t.Fatal("a key was generated although the current algorithm was kept")
	}

	// A piped empty line is not an answer: Enter takes the default only at a
	// terminal, and nothing is generated.
	if _, _, err := runFleetStdin(t, configDir, "\n", "key", "migrate"); err == nil || !strings.Contains(err.Error(), "not a terminal") {
		t.Fatalf("key migrate with a piped empty line: err = %v", err)
	}
	if _, err := os.Stat(pqKey); err == nil {
		t.Fatal("a key was generated from a piped empty line")
	}

	// Choosing the post-quantum key: the operator is told the rotation is
	// starting and it runs.
	stdout, stderr, err = runFleetStdin(t, configDir, "1\n", "key", "migrate")
	if err != nil {
		t.Fatalf("key migrate: %v\n%s", err, stderr)
	}
	var result core.KeyMigrationResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("stdout is not the JSON result: %v\n%s", err, stdout)
	}
	// No server needs the previous key, so the same run retires it: it is no
	// longer offered, and its file stays (host key, secret-key source).
	if result.Algorithm != "mldsa44-ed25519" || !result.KeyGenerated || !result.Complete || result.PreviousKey != "id_ed25519" || !result.OldKeyRetired {
		t.Fatalf("result: %+v", result)
	}
	if !strings.Contains(stderr, "Key rotation is starting") || !strings.Contains(stderr, "retiring the previous key") {
		t.Fatalf("the operator was not told the rotation is starting and the old key retired:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_ed25519")); err != nil {
		t.Fatalf("the previous key is gone: %v", err)
	}
	if cfg, _ := core.LoadConfig(core.ConfigPath(configDir)); cfg.Crypto.PreviousPrimaryKey != "" || cfg.Crypto.HostKey != "id_ed25519" {
		t.Fatalf("crypto config after the migration: %+v", cfg.Crypto)
	}

	// Running it again asks nothing and generates nothing.
	stdout, _, err = runFleetStdin(t, configDir, "", "key", "migrate")
	if err != nil {
		t.Fatalf("key migrate (again): %v", err)
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.KeyGenerated || !result.Complete || !result.OldKeyRetired {
		t.Fatalf("second run: %+v, %v", result, err)
	}

	// The manual retire trigger has nothing left to do, and says so.
	stdout, _, err = runFleetStdin(t, configDir, "", "key", "migrate", "--retire-old-key")
	if err != nil {
		t.Fatalf("key migrate --retire-old-key: %v", err)
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || !result.OldKeyRetired {
		t.Fatalf("retire: %+v, %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_ed25519")); err != nil {
		t.Fatalf("retiring deleted the previous key file: %v", err)
	}
}

func TestInitCryptoFlag(t *testing.T) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	testutil.SetHome(t, t.TempDir()) // init records the active config dir in the home folder
	initIn := func(dir string, extra ...string) error {
		root := NewRootCommand()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"init", "--non-interactive", "--init-config-dir", dir, "--mode", "direct", "--policy", "disabled"}, extra...))
		return root.Execute()
	}

	// No --crypto: the post-quantum key.
	dir := filepath.Join(t.TempDir(), "default")
	if err := initIn(dir); err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil || cfg.Crypto.Algorithm != "mldsa44-ed25519" || cfg.Crypto.PrimaryKey != "id_mldsa44_ed25519" {
		t.Fatalf("default init crypto = %+v, %v", cfg.Crypto, err)
	}

	// A legacy algorithm without the acknowledgement flag is refused.
	dir = filepath.Join(t.TempDir(), "legacy")
	if err := initIn(dir, "--crypto", "rsa-4096"); err == nil || !strings.Contains(err.Error(), "--accept-legacy-crypto") {
		t.Fatalf("init --crypto rsa-4096: err = %v", err)
	}
	if core.IsInitialized(dir) {
		t.Fatal("a refused init left a config behind")
	}
	if err := initIn(dir, "--crypto", "rsa-4096", "--accept-legacy-crypto"); err != nil {
		t.Fatalf("init --crypto rsa-4096 --accept-legacy-crypto: %v", err)
	}
}

// TestAdjustInitStartsKeyRotation is the upgrade path end to end: a controller
// left by 2.7.0 (init version 3, Ed25519 key) runs `fleet adjust-init`, picks
// the post-quantum key, is told the rotation is starting, and ends up on the
// post-quantum key with its old key and records intact.
func TestAdjustInitStartsKeyRotation(t *testing.T) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	configDir := newServerCommandTestConfig(t)
	cfg, err := core.LoadConfig(core.ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.InitVersion = 3
	cfg.Updates.Policy = "disabled"
	if err := core.SaveConfig(core.ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
	oldKey, err := os.ReadFile(filepath.Join(configDir, "keys", "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}

	// No answer: nothing happens, and the question is still pending.
	if _, _, err := runFleetStdin(t, configDir, "", "adjust-init"); err == nil {
		t.Fatal("adjust-init with no input succeeded")
	}
	if cfg, _ := core.LoadConfig(core.ConfigPath(configDir)); cfg.InitVersion != 3 || cfg.Crypto.Algorithm != "ed25519" {
		t.Fatalf("config changed without an answer: init %d, %+v", cfg.InitVersion, cfg.Crypto)
	}

	// A piped empty line is not an answer either.
	if _, _, err := runFleetStdin(t, configDir, "\n", "adjust-init"); err == nil || !strings.Contains(err.Error(), "not a terminal") {
		t.Fatalf("adjust-init with a piped empty line: err = %v", err)
	}
	if cfg, _ := core.LoadConfig(core.ConfigPath(configDir)); cfg.InitVersion != 3 || cfg.Crypto.Algorithm != "ed25519" {
		t.Fatalf("config changed by a piped empty line: init %d, %+v", cfg.InitVersion, cfg.Crypto)
	}

	stdout, stderr, err := runFleetStdin(t, configDir, "1\n", "adjust-init")
	if err != nil {
		t.Fatalf("adjust-init: %v\n%s%s", err, stdout, stderr)
	}
	for _, want := range []string{"Re-select the key algorithm", "[1] ML-DSA-44 + Ed25519", "Generated the post-quantum controller key", "Key rotation is starting"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("adjust-init output lacks %q:\n%s", want, stdout)
		}
	}
	cfg, err = core.LoadConfig(core.ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	// No server needed the previous key, so the rollout retired it at once.
	if cfg.InitVersion != core.CurrentInitVersion || cfg.Crypto.Algorithm != "mldsa44-ed25519" || cfg.Crypto.PrimaryKey != "id_mldsa44_ed25519" || cfg.Crypto.HostKey != "id_ed25519" || cfg.Crypto.PreviousPrimaryKey != "" {
		t.Fatalf("config after adjust-init: init %d, %+v", cfg.InitVersion, cfg.Crypto)
	}
	if !strings.Contains(stdout, "retiring the previous key") {
		t.Fatalf("adjust-init did not report the retirement:\n%s", stdout)
	}
	if after, _ := os.ReadFile(filepath.Join(configDir, "keys", "id_ed25519")); !bytes.Equal(after, oldKey) {
		t.Fatal("the previous key changed")
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_mldsa44_ed25519")); err != nil {
		t.Fatalf("the post-quantum key is missing: %v", err)
	}
}

// TestKeyMigrateIsClassifiedDestructive: `fleet key migrate` changes which
// keys every agent accepts (and retires the previous one), so the RBAC gate
// knows it as a mutating, destructive leaf, the web console leaves it to a
// terminal, and --config-dir/--token are refused after its name like
// everywhere else.
func TestKeyMigrateIsClassifiedDestructive(t *testing.T) {
	root := executedRootCommand(t)
	cmd, _, err := root.Find([]string{"key", "migrate"})
	if err != nil || cmd == nil || cmd.Name() != "migrate" {
		t.Fatalf("key migrate is not in the command tree: %v", err)
	}
	path, mutating, known := classifyLeaf(cmd)
	if path != "key migrate" || !known || !mutating {
		t.Fatalf("classifyLeaf(key migrate) = %q mutating:%v known:%v", path, mutating, known)
	}
	if !core.IsDestructiveCommand("key", "migrate", nil) {
		t.Fatal("key migrate is not destructive")
	}
	token := core.Token{Name: "ci", AllowCommands: []string{"key"}}
	if err := core.Authorize(token, "key", "", mutating, nil, nil); err == nil {
		t.Fatal("a token without --destructive may run key migrate")
	}
	token.DestructiveAllowed = true
	if err := core.Authorize(token, "key", "", mutating, nil, nil); err != nil {
		t.Fatalf("a destructive token is refused key migrate: %v", err)
	}
	if webUnavailable["key migrate"] == "" {
		t.Fatal("the web console offers key migrate")
	}

	configDir := newServerCommandTestConfig(t)
	saved := invocationArgs
	t.Cleanup(func() { invocationArgs = saved })
	for _, args := range [][]string{
		{"--config-dir", configDir, "key", "migrate", "--config-dir", newServerCommandTestConfig(t)},
		{"--config-dir", configDir, "key", "migrate", "--token", "abc"},
	} {
		invocationArgs = func() []string { return args }
		root := NewRootCommand()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetIn(strings.NewReader(""))
		root.SetArgs(args)
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "must come before the command name") {
			t.Errorf("fleet %s: err = %v, want the misplaced-flag refusal", strings.Join(args, " "), err)
		}
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_mldsa44_ed25519")); err == nil {
		t.Fatal("a refused invocation generated a key")
	}
}
