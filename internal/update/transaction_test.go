// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// trustedTestConfigDir returns a config dir that passes checkTrustedUpdateDirs
// whatever the test runner's umask is.
func trustedTestConfigDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fleet")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeTestUpdateBackup puts a backup file named name in configDir's
// backups/updates directory, the only place recovery and rollback accept one.
func writeTestUpdateBackup(t *testing.T, configDir, name string, data []byte) string {
	t.Helper()
	dir := updateBackupDir(configDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// applyTestBinary runs Apply for an unsigned test release of version that
// carries payload.
func applyTestBinary(t *testing.T, configDir, executablePath, version string, payload []byte, now time.Time, ops *updateFileOps) (ApplyResult, error) {
	t.Helper()
	archive := tarGzArchive(t, runtimeExecutableName(), payload, 0o755)
	manifest := Manifest{
		Channels: map[string]ChannelInfo{"stable": {Version: version}},
		Binaries: map[string]map[string]BinaryInfo{version: {
			runtimeUpdateTarget(): {URL: "https://example.invalid/fleet.tar.gz"},
		}},
	}
	return Apply(context.Background(), ApplyOptions{
		Channel: "stable", ConfigDir: configDir, ExecutablePath: executablePath,
		AllowUnsigned: true, fileOps: ops,
		FetchManifest: func(context.Context, string) (Manifest, error) { return manifest, nil },
		DownloadURL:   func(context.Context, string) ([]byte, error) { return archive, nil },
		Now:           func() time.Time { return now },
	})
}

func writeTestExecutable(t *testing.T, data []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), runtimeExecutableName())
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertFileContent(t *testing.T, path string, want []byte, context string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: %s holds %q (err %v), want %q", context, path, got, err, want)
	}
}

func listUpdateBackups(t *testing.T, configDir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(updateBackupDir(configDir), runtimeExecutableName()+".*.bak"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// FND-0112: `update rollback` after a crash in the middle of an apply must
// stop once recovery has put the pre-apply binary back, not fail with an error
// (whose retry would roll back one more generation).
func TestRollbackAfterInterruptedApplyStopsAtRecovery(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	v1, v2, v3 := []byte("fleet-v1"), []byte("fleet-v2"), []byte("fleet-v3")
	executablePath := writeTestExecutable(t, v1, 0o755)
	if _, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", v2, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	statePath := rollbackStatePath(configDir)
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// Interrupted v2 -> v3 apply: backup and journal written, executable
	// swapped, process gone before the rollback state was updated.
	backup := writeTestUpdateBackup(t, configDir, runtimeExecutableName()+".20260201T000000.000000000Z.bak", v2)
	if err := os.WriteFile(executablePath, v3, 0o755); err != nil {
		t.Fatal(err)
	}
	journal := updateJournal{
		Operation:             transactionApply,
		ExecutablePath:        executablePath,
		RecoveryPath:          backup,
		StagedPath:            executablePath + ".new",
		RollbackStatePath:     statePath,
		HadPreviousState:      true,
		PreviousRollbackState: stateBefore,
		AppliedVersion:        "v3.0.0",
		RecoverySHA256:        sha256Of(v2),
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), journal, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := Rollback(configDir, executablePath)
	if err != nil {
		t.Fatalf("Rollback after an interrupted apply returned %v, want the recovery as its result", err)
	}
	if !result.Restored || result.RestoredFrom != backup {
		t.Fatalf("Rollback result = %+v, want Restored from %s", result, backup)
	}
	assertFileContent(t, executablePath, v2, "rollback after interrupted apply")
	state, err := readRollbackState(statePath)
	if err != nil {
		t.Fatalf("pre-apply rollback state was not kept: %v", err)
	}
	if state.AppliedVersion != "v2.0.0" {
		t.Fatalf("rollback state applied version = %q, want the v2.0.0 state from before the interrupted apply", state.AppliedVersion)
	}
	if _, err := os.Stat(updateJournalPath(configDir)); !os.IsNotExist(err) {
		t.Fatalf("journal remains after recovery: %v", err)
	}
}

// FND-0112: Apply carries on with the requested update after it has recovered
// an interrupted transaction.
func TestApplyContinuesAfterRecoveringInterruptedApply(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	original := []byte("fleet-before-crash")
	executablePath := writeTestExecutable(t, []byte("fleet-half-applied"), 0o755)
	backup := writeTestUpdateBackup(t, configDir, runtimeExecutableName()+".20260101T000000.000000000Z.bak", original)
	journal := updateJournal{
		Operation:         transactionApply,
		ExecutablePath:    executablePath,
		RecoveryPath:      backup,
		StagedPath:        executablePath + ".new",
		RollbackStatePath: rollbackStatePath(configDir),
		AppliedVersion:    "v2.0.0",
		RecoverySHA256:    sha256Of(original),
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	ops := defaultUpdateFileOps()
	ops.executablePath = executablePath
	result, err := applyTestBinary(t, configDir, executablePath, "v3.0.0", []byte("fleet-v3"), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), ops)
	if err != nil {
		t.Fatalf("Apply after recovering an interrupted apply: %v", err)
	}
	if !result.Applied {
		t.Fatalf("Apply did not apply after recovery: %+v", result)
	}
	assertFileContent(t, executablePath, []byte("fleet-v3"), "apply after recovery")
	assertFileContent(t, result.BackupPath, original, "backup taken after recovery")
}

// FND-0113: a second update command must not treat a live journal as an
// interrupted one and undo the first command's swap.
func TestConcurrentRollbackCannotUndoLiveApply(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-old"), 0o755)
	ops := defaultUpdateFileOps()
	var concurrentErr error
	ops.replace = func(stagedPath, targetPath string) error {
		if err := replaceFile(stagedPath, targetPath); err != nil {
			return err
		}
		// A second fleet process starts while the journal is live and the
		// rollback state is not written yet.
		_, concurrentErr = Rollback(configDir, executablePath)
		return nil
	}
	result, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-new"), time.Now(), ops)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if concurrentErr == nil || !strings.Contains(concurrentErr.Error(), "in progress") {
		t.Fatalf("concurrent rollback returned %v, want an update-in-progress error", concurrentErr)
	}
	assertFileContent(t, executablePath, []byte("fleet-new"), "apply that reported success")
	if _, err := os.Stat(result.RollbackState); err != nil {
		t.Fatalf("rollback state missing after apply: %v", err)
	}
}

// FND-0110: the installed and the rolled-back executable keep the mode of the
// binary they replace instead of the archive's 0755 minus the umask.
func TestApplyAndRollbackKeepExecutableMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-0700"), 0o700)
	if _, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-new"), time.Now(), nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	info, err := os.Stat(executablePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode after apply = %04o, want 0700", info.Mode().Perm())
	}
	if _, err := Rollback(configDir, executablePath); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	info, err = os.Stat(executablePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode after rollback = %04o, want 0700", info.Mode().Perm())
	}
}

// FND-0114: successful applies keep only the newest keepUpdateBackups backups.
func TestApplyPrunesOldBackups(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-v1.0.0"), 0o755)
	var last ApplyResult
	for i, version := range []string{"v1.0.1", "v1.0.2", "v1.0.3", "v1.0.4", "v1.0.5"} {
		result, err := applyTestBinary(t, configDir, executablePath, version, []byte("fleet-"+version), time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC), nil)
		if err != nil {
			t.Fatalf("Apply %s: %v", version, err)
		}
		last = result
	}
	backups := listUpdateBackups(t, configDir)
	if len(backups) != keepUpdateBackups {
		t.Fatalf("backups after 5 applies = %v, want the newest %d", backups, keepUpdateBackups)
	}
	assertFileContent(t, last.BackupPath, []byte("fleet-v1.0.4"), "backup named by the rollback state")
}

// FND-0114: an apply that fails before the executable is swapped leaves no
// backup behind.
func TestApplyFailureBeforeSwapLeavesNoBackup(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-old"), 0o755)
	// Something that cannot be replaced by a file sits at the staging path.
	if err := os.MkdirAll(filepath.Join(executablePath+".new", "busy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-new"), time.Now(), nil); err == nil {
		t.Fatal("Apply succeeded with an unwritable staging path")
	}
	if backups := listUpdateBackups(t, configDir); len(backups) != 0 {
		t.Fatalf("failed apply left backups %v", backups)
	}
	assertFileContent(t, executablePath, []byte("fleet-old"), "failed apply")
}

// FND-0111: when the executable cannot be replaced at all, the abort must not
// try (and fail) to rename the backup over the untouched executable, and must
// not leave a journal that wedges every later update.
func TestApplyUnreplaceableExecutableDoesNotWedgeJournal(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-old"), 0o755)
	ops := defaultUpdateFileOps()
	ops.replace = func(string, string) error { return errors.New("target is busy") }
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-new"), time.Now(), ops)
		if err == nil || !strings.Contains(err.Error(), "replace executable") {
			t.Fatalf("attempt %d: Apply error = %v, want the replace failure", attempt, err)
		}
		if strings.Contains(err.Error(), "restore original executable") || strings.Contains(err.Error(), "recover") {
			t.Fatalf("attempt %d: abort or recovery failed too: %v", attempt, err)
		}
		if _, statErr := os.Stat(updateJournalPath(configDir)); !os.IsNotExist(statErr) {
			t.Fatalf("attempt %d: journal kept after the abort: %v", attempt, statErr)
		}
	}
	assertFileContent(t, executablePath, []byte("fleet-old"), "unreplaceable executable")
}

// FND-0116: creating backups/updates must fsync the parents that received the
// new directory entries, not only the new leaf. Not parallel: it swaps a
// package variable.
func TestEnsureDirDurableSyncsParentsOfCreatedDirs(t *testing.T) {
	root := t.TempDir()
	var synced []string
	previous := syncDirEntry
	syncDirEntry = func(path string) error {
		synced = append(synced, filepath.Dir(path))
		return nil
	}
	t.Cleanup(func() { syncDirEntry = previous })

	target := filepath.Join(root, "backups", "updates")
	if err := ensureDirDurable(target, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{root, filepath.Join(root, "backups")} {
		found := false
		for _, dir := range synced {
			if dir == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("synced directories %v do not include %s, which received a new entry", synced, want)
		}
	}
}

// The rollback state keeps the hashes that rollback checks.
func TestApplyRecordsHashesInRollbackState(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("fleet-old"), 0o755)
	result, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", []byte("fleet-new"), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result.RollbackState)
	if err != nil {
		t.Fatal(err)
	}
	var record rollbackStateRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	wantBackup, _ := fileSHA256(result.BackupPath)
	wantApplied, _ := fileSHA256(executablePath)
	if record.BackupSHA256 != wantBackup || record.AppliedSHA256 != wantApplied || record.BackupPath != result.BackupPath {
		t.Fatalf("rollback state = %+v, want backup sha %s and applied sha %s", record, wantBackup, wantApplied)
	}
}

// FND-0112: an apply that crashed after writing its journal but before the
// swap changed nothing, so `update rollback` must go on and roll back the
// update recorded in the rollback state.
func TestRollbackAfterApplyInterruptedBeforeSwapStillRollsBack(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	v1, v2 := []byte("fleet-v1"), []byte("fleet-v2")
	executablePath := writeTestExecutable(t, v1, 0o755)
	if _, err := applyTestBinary(t, configDir, executablePath, "v2.0.0", v2, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil); err != nil {
		t.Fatalf("apply: %v", err)
	}
	statePath := rollbackStatePath(configDir)
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	backup := writeTestUpdateBackup(t, configDir, runtimeExecutableName()+".20260201T000000.000000000Z.bak", v2)
	backupSHA, err := fileSHA256(backup)
	if err != nil {
		t.Fatal(err)
	}
	journal := updateJournal{
		Operation:             transactionApply,
		ExecutablePath:        executablePath,
		RecoveryPath:          backup,
		StagedPath:            executablePath + ".new",
		RollbackStatePath:     statePath,
		HadPreviousState:      true,
		PreviousRollbackState: stateBefore,
		AppliedVersion:        "v3.0.0",
		RecoverySHA256:        backupSHA,
	}
	if err := writeJSONAtomic(updateJournalPath(configDir), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Rollback(configDir, executablePath)
	if err != nil || !result.Restored {
		t.Fatalf("Rollback = %+v, %v", result, err)
	}
	assertFileContent(t, executablePath, v1, "rollback after an apply that never swapped")
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("rollback state remains after the rollback: %v", err)
	}
}
