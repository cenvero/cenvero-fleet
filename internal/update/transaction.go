// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
)

const (
	transactionApply    = "apply"
	transactionRollback = "rollback"

	// keepUpdateBackups is how many apply backups of the executable stay in
	// backups/updates after a successful apply.
	keepUpdateBackups = 3
)

type updateFileOps struct {
	replace            func(string, string) error
	writeRollbackState func(string, rollbackStateRecord) error
	removeDurable      func(string) error
	// executablePath is the executable recoverInterruptedUpdate may restore.
	// Empty means os.Executable(). The journal's own executable_path is never
	// used as a write target; it only has to name this file.
	executablePath string
}

func defaultUpdateFileOps() *updateFileOps {
	return &updateFileOps{
		replace:            replaceFile,
		writeRollbackState: writeRollbackState,
		removeDurable:      removeDurable,
	}
}

type updateJournal struct {
	Operation             string          `json:"operation"`
	ExecutablePath        string          `json:"executable_path"`
	RecoveryPath          string          `json:"recovery_path"`
	StagedPath            string          `json:"staged_path"`
	RollbackStatePath     string          `json:"rollback_state_path"`
	HadPreviousState      bool            `json:"had_previous_state"`
	PreviousRollbackState json.RawMessage `json:"previous_rollback_state,omitempty"`
	AppliedVersion        string          `json:"applied_version,omitempty"`
	PreviousVersion       string          `json:"previous_version,omitempty"`
	// RecoverySHA256 is the SHA-256 of RecoveryPath when the journal was
	// written; recovery refuses a backup whose content no longer matches, and one
	// without it.
	RecoverySHA256 string `json:"recovery_sha256,omitempty"`
	// ExecutableMode is the permission bits of the executable before the
	// transaction; a restored executable gets them back.
	ExecutableMode uint32 `json:"executable_mode,omitempty"`
}

// rollbackStateRecord is the on-disk rollback state: the state Apply builds
// plus the SHA-256 of the backup it names and of the executable it installed.
// States written before these fields existed have them empty.
type rollbackStateRecord struct {
	rollbackState
	BackupSHA256  string `json:"backup_sha256,omitempty"`
	AppliedSHA256 string `json:"applied_sha256,omitempty"`
}

func updateJournalPath(configDir string) string {
	return filepath.Join(configDir, "data", "update-transaction.json")
}

func updateLockPath(configDir string) string {
	return filepath.Join(configDir, "data", "update.lock")
}

func updateBackupDir(configDir string) string {
	return filepath.Join(configDir, "backups", "updates")
}

// lockUpdateTransaction takes the exclusive, non-blocking update lock for
// configDir. Every apply, rollback and recovery holds it while it reads or
// writes the journal, the rollback state, the backups or the executable, so a
// second fleet process cannot mistake a live journal for an interrupted one.
func lockUpdateTransaction(configDir string) (func(), error) {
	path := updateLockPath(configDir)
	if err := ensureDirDurable(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	file, err := openUpdateLockFile(path)
	if err != nil {
		return nil, fmt.Errorf("open update lock %s: %w", path, err)
	}
	acquired, err := fsx.TryLock(file)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if !acquired {
		_ = file.Close()
		return nil, fmt.Errorf("another fleet update or rollback is in progress for %s (%s is locked); try again when it has finished", configDir, path)
	}
	return func() { _ = fsx.Unlock(file) }, nil
}

// installUpdate installs payload as opts.ExecutablePath. stateDir holds the
// update lock, journal, rollback state and backups (see updateStateLocator).
// It returns the backup path, the rollback state path and notes for the
// operator.
func installUpdate(opts ApplyOptions, stateDir string, payload []byte, mode os.FileMode, state rollbackState) (string, string, []string, error) {
	ops := opts.fileOps
	if ops == nil {
		ops = defaultUpdateFileOps()
	}
	unlock, err := lockUpdateTransaction(stateDir)
	if err != nil {
		return "", "", nil, err
	}
	defer unlock()
	var notes []string
	// A journal that appeared since Apply started belongs to a process that
	// died holding the lock; finish it before starting a new transaction.
	recovered, err := recoverLockedUpdate(stateDir, opts.ExecutablePath, ops)
	if err != nil {
		return "", "", nil, fmt.Errorf("recover interrupted update: %w", err)
	}
	if recovered != nil {
		notes = append(notes, recoveryNote(recovered))
	}

	exeInfo, err := os.Stat(opts.ExecutablePath)
	if err != nil {
		return "", "", nil, fmt.Errorf("stat current executable: %w", err)
	}
	// The replacement keeps the permission bits of the executable it replaces
	// (set with chmod, so the umask does not narrow them) and, where allowed,
	// its owner and group.
	installMode := exeInfo.Mode().Perm()
	if installMode&0o111 == 0 {
		installMode = normalizeMode(mode)
	}

	updateDir := updateBackupDir(stateDir)
	if err := ensureDirDurable(updateDir, 0o750); err != nil {
		return "", "", nil, err
	}
	backupPath, backupSHA, err := createUpdateBackup(updateDir, opts.ExecutablePath, opts.Now().UTC().Format("20060102T150405.000000000Z"))
	if err != nil {
		return "", "", nil, fmt.Errorf("backup current executable: %w", err)
	}
	// A backup of an attempt that never replaced the executable is useless.
	discardBackup := func() { _ = removeDurable(backupPath) }

	stagedPath := opts.ExecutablePath + ".new"
	defer os.Remove(stagedPath) //nolint:errcheck
	if err := writeFileDurable(stagedPath, payload, installMode); err != nil {
		discardBackup()
		if os.IsPermission(err) {
			userBin := userBinaryInstallPath()
			return "", "", nil, fmt.Errorf(
				"cannot write to %s: permission denied; the fleet binary is at a system path that requires root access to update; either run 'sudo fleet --config-dir %s update apply' or reinstall to a user path with 'install -m 0755 %s %s' and add %s to PATH",
				opts.ExecutablePath, opts.ConfigDir, opts.ExecutablePath, userBin, filepath.Dir(userBin),
			)
		}
		return "", "", nil, fmt.Errorf("write staged executable: %w", err)
	}
	preserveOwner(stagedPath, exeInfo)
	payloadSum := sha256.Sum256(payload)

	record := rollbackStateRecord{
		rollbackState: state,
		BackupSHA256:  backupSHA,
		AppliedSHA256: hex.EncodeToString(payloadSum[:]),
	}
	record.BackupPath = backupPath
	statePath := rollbackStatePath(stateDir)
	previous, hadPrevious, err := readOptionalTrustedFile(statePath)
	if err != nil {
		discardBackup()
		return "", "", nil, fmt.Errorf("read previous rollback state: %w", err)
	}
	journal := updateJournal{
		Operation:             transactionApply,
		ExecutablePath:        opts.ExecutablePath,
		RecoveryPath:          backupPath,
		StagedPath:            stagedPath,
		RollbackStatePath:     statePath,
		HadPreviousState:      hadPrevious,
		PreviousRollbackState: previous,
		AppliedVersion:        state.AppliedVersion,
		PreviousVersion:       state.PreviousVersion,
		RecoverySHA256:        backupSHA,
		ExecutableMode:        uint32(installMode),
	}
	journalPath := updateJournalPath(stateDir)
	if err := writeJSONAtomic(journalPath, journal, 0o600); err != nil {
		discardBackup()
		return "", "", nil, fmt.Errorf("write update transaction journal: %w", err)
	}

	// A replace that happened but could not be flushed is a success with a
	// warning (FND-0104): undoing it would report a failure that did not
	// happen.
	warning, err := splitReplaceError(opts.ExecutablePath, ops.replace(stagedPath, opts.ExecutablePath))
	if err != nil {
		return "", "", nil, abortInstall(journalPath, journal, ops, fmt.Errorf("replace executable: %w", err))
	}
	if warning != "" {
		notes = append(notes, warning)
	}
	if err := ops.writeRollbackState(statePath, record); err != nil {
		return "", "", nil, abortInstall(journalPath, journal, ops, fmt.Errorf("write rollback state: %w", err))
	}
	if err := ops.removeDurable(journalPath); err != nil {
		// The binary and rollback state are already a durable, matching pair. A
		// retained journal is safe: the next update or rollback recognizes the
		// committed state and only removes the stale journal.
		return backupPath, statePath, notes, nil
	}
	// Pruning deletes files, so it only runs where the backups are trusted.
	if checkTrustedUpdateDirs(stateDir) == nil {
		pruneUpdateBackups(updateDir, filepath.Base(opts.ExecutablePath), keepUpdateBackups, backupPath)
	}
	return backupPath, statePath, notes, nil
}

// recoveryNote tells the operator that an interrupted transaction was undone.
func recoveryNote(journal *updateJournal) string {
	return fmt.Sprintf("an interrupted update %s was found and undone: %s was restored from %s", journal.Operation, journal.ExecutablePath, journal.RecoveryPath)
}

// abortInstall undoes an apply that failed after its journal was written. Once
// the original executable is back, the backup made for this attempt is
// discarded.
func abortInstall(journalPath string, journal updateJournal, ops *updateFileOps, cause error) error {
	if _, err := restoreUpdateTransaction(journalPath, journal, ops); err != nil {
		return errors.Join(cause, err)
	}
	_ = removeDurable(journal.RecoveryPath)
	return cause
}

func rollbackUpdate(configDir, executablePath string, ops *updateFileOps) (RollbackResult, error) {
	if configDir == "" {
		return RollbackResult{}, fmt.Errorf("config dir is required")
	}
	if executablePath == "" {
		path, err := os.Executable()
		if err != nil {
			return RollbackResult{}, err
		}
		executablePath = path
	}
	if ops == nil {
		ops = defaultUpdateFileOps()
	}
	unlock, err := lockUpdateTransaction(configDir)
	if err != nil {
		return RollbackResult{}, err
	}
	defer unlock()
	recovered, err := recoverLockedUpdate(configDir, executablePath, ops)
	if err != nil {
		return RollbackResult{}, err
	}
	if recovered != nil && recovered.Operation == transactionApply {
		// Recovery has just put the pre-apply executable back over a binary
		// an interrupted apply had installed, and restored the rollback state
		// from before it. That is what this rollback was asked to do; going on
		// would roll back a second generation.
		return RollbackResult{
			ExecutablePath: executablePath,
			RestoredFrom:   recovered.RecoveryPath,
			Version:        recovered.PreviousVersion,
			Restored:       true,
			Note:           recoveryNote(recovered),
		}, nil
	}
	if err := checkTrustedUpdateDirs(configDir); err != nil {
		return RollbackResult{}, untrustedUpdateDataError(configDir, err)
	}

	statePath := rollbackStatePath(configDir)
	stateBytes, err := readTrustedFile(statePath)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("read rollback state: %w", err)
	}
	var state rollbackStateRecord
	if err := json.Unmarshal(stateBytes, &state); err != nil {
		return RollbackResult{}, fmt.Errorf("decode rollback state: %w", err)
	}
	if state.ExecutablePath != "" && !sameExecutablePath(state.ExecutablePath, executablePath) {
		return RollbackResult{}, fmt.Errorf("rollback state %s was recorded for %s, not for this executable %s; refusing to roll back (remove the state file if it is stale)", statePath, state.ExecutablePath, executablePath)
	}
	if state.BackupPath == "" {
		return RollbackResult{}, fmt.Errorf("rollback backup path is missing")
	}
	transactionDir := updateBackupDir(configDir)
	if !samePath(filepath.Dir(state.BackupPath), transactionDir) {
		return RollbackResult{}, fmt.Errorf("rollback backup %s is not in %s; refusing to roll back", state.BackupPath, transactionDir)
	}

	exeInfo, err := os.Stat(executablePath)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("stat current executable: %w", err)
	}
	if state.AppliedSHA256 != "" {
		current, err := fileSHA256(executablePath)
		if err != nil {
			return RollbackResult{}, fmt.Errorf("hash current executable: %w", err)
		}
		if current != state.AppliedSHA256 {
			return RollbackResult{}, fmt.Errorf("%s is no longer the %s binary that update apply installed (it was replaced since); refusing to roll back to %s (remove %s to discard the stale rollback state)", executablePath, state.AppliedVersion, state.PreviousVersion, statePath)
		}
	}

	if err := ensureDirDurable(transactionDir, 0o750); err != nil {
		return RollbackResult{}, err
	}
	recoveryPath := filepath.Join(transactionDir, filepath.Base(executablePath)+".rollback-recovery")
	recoverySHA, err := copyFile(executablePath, recoveryPath, 0o755)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("backup executable before rollback: %w", err)
	}
	installMode := exeInfo.Mode().Perm()
	if installMode&0o111 == 0 {
		installMode = 0o755
	}
	stagedPath := executablePath + ".rollback"
	defer os.Remove(stagedPath) //nolint:errcheck
	if err := copyTrustedFile(state.BackupPath, stagedPath, state.BackupSHA256, installMode); err != nil {
		_ = removeDurable(recoveryPath)
		return RollbackResult{}, fmt.Errorf("stage rollback executable: %w", err)
	}
	preserveOwner(stagedPath, exeInfo)

	journal := updateJournal{
		Operation:             transactionRollback,
		ExecutablePath:        executablePath,
		RecoveryPath:          recoveryPath,
		StagedPath:            stagedPath,
		RollbackStatePath:     statePath,
		HadPreviousState:      true,
		PreviousRollbackState: stateBytes,
		RecoverySHA256:        recoverySHA,
		ExecutableMode:        uint32(installMode),
	}
	journalPath := updateJournalPath(configDir)
	if err := writeJSONAtomic(journalPath, journal, 0o600); err != nil {
		return RollbackResult{}, fmt.Errorf("write rollback transaction journal: %w", err)
	}
	warning, err := splitReplaceError(executablePath, ops.replace(stagedPath, executablePath))
	if err != nil {
		return RollbackResult{}, abortUpdateTransaction(journalPath, journal, ops, fmt.Errorf("replace executable during rollback: %w", err))
	}
	if err := ops.removeDurable(statePath); err != nil {
		return RollbackResult{}, abortUpdateTransaction(journalPath, journal, ops, fmt.Errorf("remove rollback state: %w", err))
	}
	if err := ops.removeDurable(journalPath); err == nil {
		_ = removeDurable(recoveryPath)
	}

	return RollbackResult{
		ExecutablePath: executablePath,
		RestoredFrom:   state.BackupPath,
		Version:        state.PreviousVersion,
		Restored:       true,
		Note:           warning,
	}, nil
}

// recoverInterruptedUpdate finishes or undoes a transaction whose journal a
// crashed apply or rollback left behind. A completed recovery returns a nil
// error, so the command that triggered it carries on, and the journal it
// rolled back when it put a backup back over the executable. The executable
// it may restore is ops.executablePath, or os.Executable() when that is empty.
func recoverInterruptedUpdate(configDir string, ops *updateFileOps) (*updateJournal, error) {
	if ops == nil {
		ops = defaultUpdateFileOps()
	}
	if _, err := os.Lstat(updateJournalPath(configDir)); os.IsNotExist(err) {
		return nil, nil
	}
	unlock, err := lockUpdateTransaction(configDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return recoverLockedUpdate(configDir, ops.executablePath, ops)
}

// recoverLockedUpdate does the work of recoverInterruptedUpdate for a caller
// that already holds the update lock. It returns the journal it rolled back
// when that put the backup back over the executable, and nil when there was
// nothing to undo or the executable already held the original. The journal is treated as untrusted
// input: the directories and files must pass checkTrustedUpdateDirs and
// readTrustedFile, the executable must be the trusted one, and every other
// path is recomputed from configDir or must sit where this package puts it.
func recoverLockedUpdate(configDir, executablePath string, ops *updateFileOps) (*updateJournal, error) {
	journalPath := updateJournalPath(configDir)
	if _, err := os.Lstat(journalPath); os.IsNotExist(err) {
		return nil, nil
	}
	if err := checkTrustedUpdateDirs(configDir); err != nil {
		return nil, fmt.Errorf("%w (an interrupted update left %s; check the executable, then remove the journal to discard it)", untrustedUpdateDataError(configDir, err), journalPath)
	}
	data, err := readTrustedFile(journalPath)
	if err != nil {
		return nil, fmt.Errorf("read update transaction journal: %w (check the executable, then remove %s to discard it)", err, journalPath)
	}
	var journal updateJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, fmt.Errorf("decode update transaction journal: %w (check the executable, then remove %s to discard it)", err, journalPath)
	}
	if journal.ExecutablePath == "" || journal.RecoveryPath == "" || journal.RollbackStatePath == "" {
		return nil, fmt.Errorf("update transaction journal %s is incomplete; refusing unsafe recovery (check the executable, then remove the journal to discard it)", journalPath)
	}
	if executablePath == "" {
		executablePath, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	if !sameExecutablePath(journal.ExecutablePath, executablePath) {
		return nil, fmt.Errorf("update transaction journal %s is for %s, not for this executable %s; refusing recovery (remove the journal if it is stale)", journalPath, journal.ExecutablePath, executablePath)
	}
	statePath := rollbackStatePath(configDir)
	if !samePath(journal.RollbackStatePath, statePath) {
		return nil, fmt.Errorf("update transaction journal %s names rollback state %s instead of %s; refusing recovery", journalPath, journal.RollbackStatePath, statePath)
	}
	if err := checkJournalRecoveryPath(configDir, executablePath, journal); err != nil {
		return nil, fmt.Errorf("update transaction journal %s: %w; refusing recovery", journalPath, err)
	}
	journal.ExecutablePath = executablePath
	journal.RollbackStatePath = statePath

	committed := false
	switch journal.Operation {
	case transactionApply:
		stateBytes, stateErr := readTrustedFile(statePath)
		if stateErr != nil && !os.IsNotExist(stateErr) {
			return nil, fmt.Errorf("read rollback state: %w", stateErr)
		}
		var state rollbackStateRecord
		if stateErr == nil && json.Unmarshal(stateBytes, &state) == nil &&
			state.AppliedVersion == journal.AppliedVersion &&
			sameExecutablePath(state.ExecutablePath, executablePath) &&
			samePath(state.BackupPath, journal.RecoveryPath) {
			if _, statErr := os.Stat(executablePath); statErr == nil {
				committed = true
			}
		}
	case transactionRollback:
		if _, stateErr := os.Lstat(statePath); os.IsNotExist(stateErr) {
			if _, statErr := os.Stat(executablePath); statErr == nil {
				committed = true
			}
		}
	default:
		return nil, fmt.Errorf("unknown update transaction operation %q", journal.Operation)
	}
	if committed {
		if err := ops.removeDurable(journalPath); err != nil {
			return nil, fmt.Errorf("remove committed update journal: %w", err)
		}
		if journal.Operation == transactionRollback {
			_ = removeDurable(journal.RecoveryPath)
		}
		return nil, nil
	}
	restoredBinary, err := restoreUpdateTransaction(journalPath, journal, ops)
	if err != nil {
		return nil, fmt.Errorf("recover interrupted %s transaction: %w", journal.Operation, err)
	}
	if !restoredBinary {
		return nil, nil
	}
	return &journal, nil
}

// checkJournalRecoveryPath requires the journal's backup to be one this
// package writes: an apply backup <exe>.<timestamp>.bak or the rollback's
// <exe>.rollback-recovery, directly inside backups/updates.
func checkJournalRecoveryPath(configDir, executablePath string, journal updateJournal) error {
	updateDir := updateBackupDir(configDir)
	if !samePath(filepath.Dir(journal.RecoveryPath), updateDir) {
		return fmt.Errorf("backup %s is not in %s", journal.RecoveryPath, updateDir)
	}
	base := filepath.Base(executablePath)
	name := filepath.Base(journal.RecoveryPath)
	switch journal.Operation {
	case transactionApply:
		if !strings.HasPrefix(name, base+".") || !strings.HasSuffix(name, ".bak") {
			return fmt.Errorf("backup %s is not an update backup of %s", journal.RecoveryPath, base)
		}
	case transactionRollback:
		if name != base+".rollback-recovery" {
			return fmt.Errorf("backup %s is not the rollback recovery copy of %s", journal.RecoveryPath, base)
		}
	}
	return nil
}

func abortUpdateTransaction(journalPath string, journal updateJournal, ops *updateFileOps, cause error) error {
	if _, err := restoreUpdateTransaction(journalPath, journal, ops); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// restoreUpdateTransaction puts back the executable and rollback state the
// journal recorded and removes the journal. When the executable already holds
// the recorded original (the replacement never happened), it is left alone,
// so a target that cannot be replaced does not also fail the restore. It
// reports whether it replaced the executable.
func restoreUpdateTransaction(journalPath string, journal updateJournal, ops *updateFileOps) (bool, error) {
	// Without the checksum nothing says that the backup is what it was. Fleet up to
	// v2.7 wrote none.
	if journal.RecoverySHA256 == "" {
		return false, fmt.Errorf("the update transaction journal %s has no checksum of %s, so that was not put back (check the executable, then remove the journal to discard it)", journalPath, journal.RecoveryPath)
	}
	restoreBinary := true
	if current, err := fileSHA256(journal.ExecutablePath); err == nil && current == journal.RecoverySHA256 {
		restoreBinary = false
	}
	if restoreBinary {
		mode := os.FileMode(journal.ExecutableMode).Perm()
		if mode&0o111 == 0 {
			mode = 0o755
		}
		restoreStage := journal.ExecutablePath + ".restore"
		_ = os.Remove(restoreStage)
		if err := copyTrustedFile(journal.RecoveryPath, restoreStage, journal.RecoverySHA256, mode); err != nil {
			return false, fmt.Errorf("stage original executable for recovery: %w", err)
		}
		defer os.Remove(restoreStage) //nolint:errcheck
		if current, err := os.Stat(journal.ExecutablePath); err == nil {
			preserveOwner(restoreStage, current)
		}
		if _, err := splitReplaceError(journal.ExecutablePath, ops.replace(restoreStage, journal.ExecutablePath)); err != nil {
			return false, fmt.Errorf("restore original executable: %w", err)
		}
	}
	if err := restorePreviousRollbackState(journal, ops); err != nil {
		return restoreBinary, fmt.Errorf("restore previous rollback state: %w", err)
	}
	if err := ops.removeDurable(journalPath); err != nil {
		return restoreBinary, fmt.Errorf("remove aborted update journal: %w", err)
	}
	return restoreBinary, nil
}

func restorePreviousRollbackState(journal updateJournal, ops *updateFileOps) error {
	if journal.HadPreviousState {
		if len(journal.PreviousRollbackState) == 0 {
			return fmt.Errorf("journal says previous rollback state existed but carries no data")
		}
		return writeFileAtomic(journal.RollbackStatePath, journal.PreviousRollbackState, 0o600)
	}
	return ops.removeDurable(journal.RollbackStatePath)
}

// checkTrustedUpdateDirs refuses update data that someone other than the user
// running fleet (or root) could have written: the config dir and its data,
// backups and backups/updates directories must pass checkTrustedOwner, and
// the subdirectories must not be symlinks. Directories that do not exist yet
// are skipped. Ancestors of the config dir are not checked.
func checkTrustedUpdateDirs(configDir string) error {
	info, err := os.Stat(configDir)
	if err != nil {
		return err
	}
	if err := checkTrustedOwner(configDir, info); err != nil {
		return err
	}
	for _, dir := range []string{
		filepath.Join(configDir, "data"),
		filepath.Join(configDir, "backups"),
		updateBackupDir(configDir),
	} {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		if err := checkTrustedOwner(dir, info); err != nil {
			return err
		}
	}
	return nil
}

func untrustedUpdateDataError(configDir string, cause error) error {
	return fmt.Errorf("refusing to use the update journal, rollback state or backups in %s: %w; fleet only trusts them when the config dir and its data and backups/updates directories and files belong to the user running fleet (or root) and are not writable by group or others; run the command as the owner of the config dir or correct its ownership and permissions", configDir, cause)
}

// untrustedFileError marks a file that exists but failed the checks in
// openTrustedFile.
type untrustedFileError struct{ error }

func (e untrustedFileError) Unwrap() error { return e.error }

// openTrustedFile opens a regular file that recovery or rollback is about to
// act on. It refuses symlinks, files that fail checkTrustedOwner, and a file
// that was swapped between the check and the open.
func openTrustedFile(path string) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	fsx.PinIdentity(before)
	if !before.Mode().IsRegular() {
		return nil, nil, untrustedFileError{fmt.Errorf("%s is not a regular file", path)}
	}
	if err := checkTrustedOwner(path, before); err != nil {
		return nil, nil, untrustedFileError{err}
	}
	file, err := os.Open(path) // #nosec G304 -- path was checked above: regular file, trusted owner, not a symlink
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, after) {
		_ = file.Close()
		return nil, nil, untrustedFileError{fmt.Errorf("%s changed while it was being opened", path)}
	}
	return file, after, nil
}

func readTrustedFile(path string) ([]byte, error) {
	file, _, err := openTrustedFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// readOptionalTrustedFile reads the previous rollback state for a new
// journal. A state file that fails the trust checks is not carried over: an
// abort then removes it instead of writing its content back.
func readOptionalTrustedFile(path string) (json.RawMessage, bool, error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, false, nil
	}
	data, err := readTrustedFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	var untrusted untrustedFileError
	if errors.As(err, &untrusted) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(data), true, nil
}

// sameExecutablePath reports whether a and b name the same executable. Both
// sides are cleaned and, where possible, resolved through symlinks; when the
// file itself is missing (mid-restore) its directory is resolved instead.
func sameExecutablePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	return resolvedPath(a) == resolvedPath(b)
}

func samePath(a, b string) bool {
	return resolvedPath(a) == resolvedPath(b)
}

func resolvedPath(path string) string {
	path = filepath.Clean(path)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

// pruneUpdateBackups keeps the newest keep apply backups of the executable
// named base (<base>.<timestamp>.bak, oldest first by name) plus every path in
// protect, and removes the rest. Only regular files are removed.
func pruneUpdateBackups(updateDir, base string, keep int, protect ...string) {
	entries, err := os.ReadDir(updateDir)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, base+".") || !strings.HasSuffix(name, ".bak") {
			continue
		}
		names = append(names, name)
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names)
	for _, name := range names[:len(names)-keep] {
		path := filepath.Join(updateDir, name)
		protected := false
		for _, keepPath := range protect {
			if samePath(path, keepPath) {
				protected = true
				break
			}
		}
		if !protected {
			_ = removeDurable(path)
		}
	}
}

func writeRollbackState(path string, state rollbackStateRecord) error {
	return writeJSONAtomic(path, state, 0o600)
}

func writeJSONAtomic(path string, value any, mode os.FileMode) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'), mode)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := ensureDirDurable(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameReplacePlatform(tmpPath, path); err != nil {
		return err
	}
	return syncParentDir(path)
}

// createExclusive creates path as a new file with exactly mode (chmod after
// create, so the umask does not apply). Whatever was at path before is
// removed first and O_EXCL makes the create fail rather than follow a symlink
// planted in between.
func createExclusive(path string, mode os.FileMode) (*os.File, error) {
	_ = os.Remove(path)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) // #nosec G304 -- path is the staged executable or a backup under the config dir's backups/updates
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return file, nil
}

func writeFileDurable(path string, data []byte, mode os.FileMode) error {
	file, err := createExclusive(path, mode)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return syncParentDir(path)
}

// createUpdateBackup copies the executable to a new <base>.<stamp>.bak in
// updateDir, never overwriting an existing backup, and returns its path and
// SHA-256.
func createUpdateBackup(updateDir, executablePath, stamp string) (string, string, error) {
	base := filepath.Base(executablePath)
	for attempt := 0; attempt < 100; attempt++ {
		name := base + "." + stamp + ".bak"
		if attempt > 0 {
			name = fmt.Sprintf("%s.%s-%d.bak", base, stamp, attempt)
		}
		path := filepath.Join(updateDir, name)
		if _, err := os.Lstat(path); err == nil {
			continue
		}
		sum, err := copyFile(executablePath, path, 0o755)
		if err != nil {
			return "", "", err
		}
		return path, sum, nil
	}
	return "", "", fmt.Errorf("no free backup name for %s in %s", base, updateDir)
}

// copyFile copies source to a newly created target with exactly mode and
// returns the SHA-256 of what it copied.
func copyFile(source, target string, mode os.FileMode) (string, error) {
	src, err := os.Open(source) // #nosec G304 -- source is the trusted executable path supplied by the caller
	if err != nil {
		return "", err
	}
	defer src.Close()
	return copyToNewFile(src, target, mode, "")
}

// copyTrustedFile copies a backup that openTrustedFile accepts to a new
// target. When wantSHA256 is set, the copied bytes must hash to it; otherwise
// the target is removed and an error returned.
func copyTrustedFile(source, target, wantSHA256 string, mode os.FileMode) error {
	src, _, err := openTrustedFile(source)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = copyToNewFile(src, target, mode, wantSHA256)
	return err
}

func copyToNewFile(src io.Reader, target string, mode os.FileMode, wantSHA256 string) (string, error) {
	if mode == 0 {
		mode = 0o755
	}
	if err := ensureDirDurable(filepath.Dir(target), 0o750); err != nil {
		return "", err
	}
	dst, err := createExclusive(target, mode)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, hash), src); err != nil {
		_ = dst.Close()
		_ = os.Remove(target)
		return "", err
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	if wantSHA256 != "" && !strings.EqualFold(sum, wantSHA256) {
		_ = dst.Close()
		_ = os.Remove(target)
		return "", fmt.Errorf("SHA-256 of the backup does not match the one recorded when it was made; refusing to use it")
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return "", err
	}
	if err := dst.Close(); err != nil {
		return "", err
	}
	return sum, syncParentDir(target)
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path) // #nosec G304 -- path is the trusted executable path supplied by the caller
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// syncDirEntry fsyncs the directory that holds path. It is a variable only so
// a package test can record which directories ensureDirDurable syncs.
var syncDirEntry = syncParentDir

// ensureDirDurable creates path like os.MkdirAll and then fsyncs the parent of
// every directory it created, so the new entries survive a power loss.
func ensureDirDurable(path string, mode os.FileMode) error {
	var created []string
	for dir := filepath.Clean(path); ; {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			break
		}
		created = append(created, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	for _, dir := range created {
		if err := syncDirEntry(dir); err != nil {
			return err
		}
	}
	return nil
}

func removeDurable(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncParentDir(path)
}
