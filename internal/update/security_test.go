// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fixedUpdateResolver map[string][]net.IP

func (r fixedUpdateResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips := r[host]
	out := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: ip})
	}
	return out, nil
}

func TestResolvedAddressPolicyRejectsInternalDestinations(t *testing.T) {
	t.Parallel()
	for _, blocked := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.100.100.200", "::1", "fe80::1", "fd00:ec2::254",
	} {
		blocked := blocked
		t.Run(blocked, func(t *testing.T) {
			parsed, err := url.Parse("https://updates.example/artifact")
			if err != nil {
				t.Fatal(err)
			}
			resolver := fixedUpdateResolver{"updates.example": {net.ParseIP(blocked)}}
			if err := validateUpdateDestination(context.Background(), resolver, parsed); err == nil {
				t.Fatalf("resolved address %s was not rejected", blocked)
			}
		})
	}

	parsed, _ := url.Parse("https://updates.example/artifact")
	mixed := fixedUpdateResolver{"updates.example": {net.ParseIP("93.184.216.34"), net.ParseIP("127.0.0.1")}}
	if err := validateUpdateDestination(context.Background(), mixed, parsed); err == nil {
		t.Fatal("mixed public/private DNS answer did not fail closed")
	}
	public := fixedUpdateResolver{"updates.example": {net.ParseIP("93.184.216.34")}}
	if err := validateUpdateDestination(context.Background(), public, parsed); err != nil {
		t.Fatalf("public-only DNS answer rejected: %v", err)
	}
}

func TestApplyRequiresHashAndSizeBeforeDownload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		info BinaryInfo
	}{
		{name: "missing sha256", info: BinaryInfo{URL: "https://example.invalid/fleet.tar.gz", Signature: "https://example.invalid/fleet.tar.gz.minisig", Size: 123}},
		{name: "missing size", info: BinaryInfo{URL: "https://example.invalid/fleet.tar.gz", Signature: "https://example.invalid/fleet.tar.gz.minisig", SHA256: strings.Repeat("a", 64)}},
		{name: "malformed sha256", info: BinaryInfo{URL: "https://example.invalid/fleet.tar.gz", Signature: "https://example.invalid/fleet.tar.gz.minisig", SHA256: "not-a-hash", Size: 123}},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			executable := filepath.Join(t.TempDir(), runtimeExecutableName())
			if err := os.WriteFile(executable, []byte("original"), 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := Manifest{
				Channels: map[string]ChannelInfo{"stable": {Version: "v2.0.0"}},
				Binaries: map[string]map[string]BinaryInfo{"v2.0.0": {runtimeUpdateTarget(): tc.info}},
			}
			downloads := 0
			_, err := Apply(context.Background(), ApplyOptions{
				Channel: "stable", ConfigDir: t.TempDir(), ExecutablePath: executable, CurrentVersion: "v1.0.0",
				FetchManifest: func(context.Context, string) (Manifest, error) { return manifest, nil },
				DownloadURL:   func(context.Context, string) ([]byte, error) { downloads++; return nil, nil },
			})
			if err == nil {
				t.Fatal("incomplete integrity metadata was accepted")
			}
			if downloads != 0 {
				t.Fatalf("made %d downloads before rejecting metadata, want zero", downloads)
			}
		})
	}
}

func TestApplyRejectsMalformedMinimumVersionDespiteOverrides(t *testing.T) {
	t.Parallel()
	executable := filepath.Join(t.TempDir(), runtimeExecutableName())
	if err := os.WriteFile(executable, []byte("original"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{
		Channels: map[string]ChannelInfo{"stable": {Version: "v1.0.0", MinSupported: "not-semver"}},
		Binaries: map[string]map[string]BinaryInfo{"v1.0.0": {runtimeUpdateTarget(): {URL: "https://example.invalid/fleet.tar.gz"}}},
	}
	_, err := Apply(context.Background(), ApplyOptions{
		Channel: "stable", ConfigDir: t.TempDir(), ExecutablePath: executable,
		CurrentVersion: "v1.0.0", AllowDowngrade: true, AllowUnsigned: true,
		FetchManifest: func(context.Context, string) (Manifest, error) { return manifest, nil },
		DownloadURL: func(context.Context, string) ([]byte, error) {
			t.Fatal("malformed min_supported must fail before download")
			return nil, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid minimum supported version") {
		t.Fatalf("malformed min_supported did not fail closed: %v", err)
	}
}

// FND-0109: the journal is read from the config dir, so a journal that names
// a backup outside backups/updates must not get that file installed.
func TestRecoveryRefusesJournalBackupOutsideUpdateDir(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-current"), 0o755)
	planted := filepath.Join(t.TempDir(), runtimeExecutableName()+".evil.bak")
	if err := os.WriteFile(planted, []byte("attacker-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	journal := updateJournal{
		Operation:         transactionApply,
		ExecutablePath:    executablePath,
		RecoveryPath:      planted,
		RollbackStatePath: rollbackStatePath(configDir),
		AppliedVersion:    "v9.9.9",
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil {
		t.Fatal("rollback accepted a journal whose backup is outside backups/updates")
	}
	assertFileContent(t, executablePath, []byte("fleet-current"), "journal with a planted backup")
}

// FND-0109: recovery restores only the executable it was given; a journal
// naming any other file must not get that file overwritten.
func TestRecoveryRefusesJournalForAnotherExecutable(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-current"), 0o755)
	victim := writeTestExecutable(t, []byte("unrelated-file"), 0o644)
	backup := writeTestUpdateBackup(t, configDir, filepath.Base(victim)+".20260101T000000.000000000Z.bak", []byte("attacker-binary"))
	journal := updateJournal{
		Operation:         transactionApply,
		ExecutablePath:    victim,
		RecoveryPath:      backup,
		RollbackStatePath: rollbackStatePath(configDir),
		AppliedVersion:    "v9.9.9",
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil {
		t.Fatal("rollback accepted a journal for another executable")
	}
	assertFileContent(t, victim, []byte("unrelated-file"), "file named by the journal")
	assertFileContent(t, executablePath, []byte("fleet-current"), "running executable")
}

// FND-0109 / FND-0115: rollback must not switch to the executable path stored
// in update-rollback.json.
func TestRollbackRefusesStateForAnotherExecutable(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-current"), 0o755)
	victim := writeTestExecutable(t, []byte("unrelated-file"), 0o644)
	backup := writeTestUpdateBackup(t, configDir, runtimeExecutableName()+".20260101T000000.000000000Z.bak", []byte("attacker-binary"))
	state := rollbackState{ExecutablePath: victim, BackupPath: backup, PreviousVersion: "v1.0.0", AppliedVersion: "v2.0.0"}
	if err := writeJSONAtomic(rollbackStatePath(configDir), state, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil {
		t.Fatal("rollback followed the executable path stored in the rollback state")
	}
	assertFileContent(t, victim, []byte("unrelated-file"), "file named by the rollback state")
	assertFileContent(t, executablePath, []byte("fleet-current"), "running executable")
}

// FND-0109: rollback installs only a backup from backups/updates.
func TestRollbackRefusesBackupOutsideUpdateDir(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-current"), 0o755)
	planted := filepath.Join(t.TempDir(), "planted.bak")
	if err := os.WriteFile(planted, []byte("attacker-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := rollbackState{ExecutablePath: executablePath, BackupPath: planted, PreviousVersion: "v1.0.0", AppliedVersion: "v2.0.0"}
	if err := writeJSONAtomic(rollbackStatePath(configDir), state, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil {
		t.Fatal("rollback installed a backup from outside backups/updates")
	}
	assertFileContent(t, executablePath, []byte("fleet-current"), "rollback to a planted backup")
}

// FND-0109: a backup whose content changed after the apply recorded its
// SHA-256 is refused.
func TestRollbackRefusesModifiedBackup(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-v1"), 0o755)
	result, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-v2"), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(result.BackupPath, []byte("attacker-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("rollback with a modified backup returned %v, want a SHA-256 refusal", err)
	}
	assertFileContent(t, executablePath, []byte("fleet-v2"), "rollback to a modified backup")
}

// FND-0109: when the config dir or the files in it can be written by someone
// other than the user running fleet, rollback and recovery refuse to use them.
func TestRollbackRefusesGroupOrWorldWritableUpdateData(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX ownership and permission bits")
	}
	for _, tc := range []struct {
		name string
		path func(configDir string, result ApplyResult) string
		mode os.FileMode
	}{
		{"config dir", func(configDir string, _ ApplyResult) string { return configDir }, 0o777},
		{"backups dir", func(configDir string, _ ApplyResult) string { return updateBackupDir(configDir) }, 0o770},
		{"rollback state", func(_ string, result ApplyResult) string { return result.RollbackState }, 0o666},
		{"backup", func(_ string, result ApplyResult) string { return result.BackupPath }, 0o777},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configDir := trustedTestConfigDir(t)
			executablePath := writeTestExecutable(t, []byte("fleet-v1"), 0o755)
			result, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-v2"), time.Now(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(tc.path(configDir, result), tc.mode); err != nil {
				t.Fatal(err)
			}
			if _, err := Rollback(configDir, executablePath); err == nil {
				t.Fatalf("rollback trusted a %s with mode %04o", tc.name, tc.mode)
			}
			assertFileContent(t, executablePath, []byte("fleet-v2"), "rollback with writable "+tc.name)
		})
	}
}

// FND-0115: rollback refuses when the executable is no longer the binary that
// update apply installed (for example after a reinstall with install.sh).
func TestRollbackRefusesWhenExecutableReplacedSinceApply(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-v1"), 0o755)
	if _, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-v2"), time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executablePath, []byte("fleet-v3-reinstalled"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(configDir, executablePath); err == nil || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("rollback over a reinstalled executable returned %v, want a refusal", err)
	}
	assertFileContent(t, executablePath, []byte("fleet-v3-reinstalled"), "rollback over a reinstalled executable")
}

// Rollback states written before the hashes existed still roll back.
func TestRollbackAcceptsLegacyStateWithoutHashes(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-v2"), 0o755)
	backup := writeTestUpdateBackup(t, configDir, runtimeExecutableName()+".20260101T000000.000000000Z.bak", []byte("fleet-v1"))
	state := rollbackState{ExecutablePath: executablePath, BackupPath: backup, PreviousVersion: "v1.0.0", AppliedVersion: "v2.0.0"}
	if err := writeJSONAtomic(rollbackStatePath(configDir), state, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Rollback(configDir, executablePath)
	if err != nil || !result.Restored {
		t.Fatalf("legacy rollback = %+v, %v", result, err)
	}
	assertFileContent(t, executablePath, []byte("fleet-v1"), "legacy rollback")
}
