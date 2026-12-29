// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cenvero/fleet/internal/fsx"
)

// defaultRootUpdateStateBase holds the update state of root runs against a
// config dir root does not own.
const defaultRootUpdateStateBase = "/var/lib/cenvero-fleet/update-state"

// updateStateLocator decides where the update lock, journal, rollback state,
// backups and manifest floor of a config dir live.
//
// Normally that is the config dir itself. A run as root against a config dir
// owned by another user (sudo fleet update apply) must neither trust files
// that user could have written (FND-0109) nor leave root-owned files, such as
// the lock, in the user's dir, where they would block the user's own updates.
// Such runs keep their state in a root-owned 0700 directory under base, named
// after a hash of the config dir's path, so a root apply can still be rolled
// back and recovered by root.
type updateStateLocator struct {
	euid func() int
	base string
}

func defaultUpdateStateLocator() updateStateLocator {
	return updateStateLocator{euid: os.Geteuid, base: defaultRootUpdateStateBase}
}

// resolve returns the directory that holds the update state for configDir
// and whether it is a root-owned directory outside configDir.
func (l updateStateLocator) resolve(configDir string) (string, bool, error) {
	dir, redirected, err := l.locate(configDir)
	if err != nil || !redirected {
		return dir, redirected, err
	}
	if err := ensureRootOnlyDir(dir); err != nil {
		return "", false, fmt.Errorf("prepare root-owned update state directory %s for %s (not owned by root): %w", dir, configDir, err)
	}
	return dir, true, nil
}

// locate is resolve without creating the directory.
func (l updateStateLocator) locate(configDir string) (string, bool, error) {
	if l.euid == nil || l.euid() != 0 {
		return configDir, false, nil
	}
	uid, known, err := pathOwnerUID(configDir)
	if os.IsNotExist(err) || (err == nil && (!known || uid == 0)) {
		return configDir, false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("stat config dir %s: %w", configDir, err)
	}
	sum := sha256.Sum256([]byte(resolvedPath(configDir)))
	return filepath.Join(l.base, hex.EncodeToString(sum[:16])), true, nil
}

// RollbackAvailable reports whether Rollback(configDir, …), run by this user,
// would find a recorded apply to roll back. It creates nothing.
func RollbackAvailable(configDir string) bool {
	return rollbackAvailable(configDir, defaultUpdateStateLocator())
}

func rollbackAvailable(configDir string, locator updateStateLocator) bool {
	dir, _, err := locator.locate(configDir)
	if err != nil {
		return false
	}
	_, err = os.Stat(rollbackStatePath(dir))
	return err == nil
}

// redirectedStateNote explains where a root run keeps its update state.
func redirectedStateNote(configDir, stateDir string) string {
	return fmt.Sprintf("running as root against %s, which root does not own: the update lock, journal, rollback state and backups for this run are in %s (roll back as root too)", configDir, stateDir)
}

// ensureRootOnlyDir creates dir with mode 0700 and checks that it is a real,
// root-owned directory nobody else can write, inside directories nobody but
// their owner (root or this user) can change.
func ensureRootOnlyDir(dir string) error {
	if err := ensureDirDurable(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := checkTrustedOwner(dir, info); err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a directory needs its search bit
			return err
		}
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	for parent := filepath.Dir(resolved); ; parent = filepath.Dir(parent) {
		info, err := os.Stat(parent)
		if err != nil {
			return err
		}
		if err := checkTrustedAncestor(parent, info); err != nil {
			return err
		}
		if filepath.Dir(parent) == parent {
			return nil
		}
	}
}

// manifestFloorFile records the newest signed manifest this installation has
// accepted, so a replayed older (still unexpired) manifest is refused.
const manifestFloorFile = "update-manifest-state.json"

type manifestFloor struct {
	Sequence int64  `json:"sequence"`
	IssuedAt string `json:"issued_at,omitempty"`
}

func manifestFloorPath(stateDir string) string {
	return filepath.Join(stateDir, "data", manifestFloorFile)
}

// checkManifestFloor refuses a signed manifest whose sequence number is lower
// than the newest one already accepted from stateDir. The same manifest
// fetched again is accepted.
func checkManifestFloor(stateDir string, manifest Manifest) error {
	data, err := fsx.ReadFile(manifestFloorPath(stateDir)) // fixed name under the update state directory
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the accepted manifest record: %w", err)
	}
	var floor manifestFloor
	if err := json.Unmarshal(data, &floor); err != nil {
		// A damaged record cannot lower the floor; the next accepted
		// manifest rewrites it.
		return nil
	}
	if manifest.Sequence < floor.Sequence {
		return fmt.Errorf("the release manifest (sequence %d, issued %s) is older than one this installation already accepted (sequence %d, issued %s); refusing a rolled-back manifest",
			manifest.Sequence, manifest.IssuedAt, floor.Sequence, floor.IssuedAt)
	}
	return nil
}

// recordManifestFloor raises the stored floor to manifest's sequence.
func recordManifestFloor(stateDir string, manifest Manifest) error {
	path := manifestFloorPath(stateDir)
	if data, err := fsx.ReadFile(path); err == nil { // fixed name under the update state directory
		var floor manifestFloor
		if json.Unmarshal(data, &floor) == nil && floor.Sequence >= manifest.Sequence {
			return nil
		}
	}
	return writeJSONAtomic(path, manifestFloor{Sequence: manifest.Sequence, IssuedAt: manifest.IssuedAt}, 0o600)
}
