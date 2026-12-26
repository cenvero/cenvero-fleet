// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

type KeyRotationResult struct {
	RotationDir     string   `json:"rotation_dir"`
	Algorithm       string   `json:"algorithm"`
	PrimaryKey      string   `json:"primary_key"`
	RotatedServers  []string `json:"rotated_servers,omitempty"`
	VerifiedServers []string `json:"verified_servers,omitempty"`
	SkippedServers  []string `json:"skipped_servers,omitempty"`
	ArchivedFiles   []string `json:"archived_files,omitempty"`
	VerificationKey string   `json:"verification_key"`
	// Recovered says what this run did about a rotation an earlier run left
	// unfinished (it was finished, or rolled back before this one started).
	Recovered string `json:"recovered,omitempty"`
	// UnreachableServers were left out because they could not be reached
	// (KeyRotationOptions.SkipUnreachable). They still trust the key this
	// rotation retired; see CatchUpKeyRotation.
	UnreachableServers []KeyRotationServerFailure `json:"unreachable_servers,omitempty"`
	// CaughtUpServers were left out of an earlier rotation and were moved
	// from the key retired then to the current one before this run started.
	CaughtUpServers []string `json:"caught_up_servers,omitempty"`
	// Warnings lists what went wrong after the rotation itself was complete.
	Warnings []string `json:"warnings,omitempty"`
}

// KeyRotationOptions changes how RotateKeysWithOptions rotates.
type KeyRotationOptions struct {
	// SkipUnreachable leaves servers that cannot be reached out of the
	// rotation instead of refusing it, so one dead server does not keep a
	// compromised key in use. A server left out still trusts the retired key,
	// which stays archived until CatchUpKeyRotation (or the next rotation) has
	// moved that server on.
	SkipUnreachable bool
	// Progress, when set, is called before and after each server of a step.
	Progress func(step KeyRotationStep, done, total int)
}

// KeyRotationStep is a part of a rotation, for people who watch.
type KeyRotationStep string

// The steps in their order. RotationGoesBack comes in the place of the rest when
// something went wrong.
const (
	RotationChecks   KeyRotationStep = "check"  // that every server can be reached
	RotationSpreads  KeyRotationStep = "spread" // the servers get the new key
	RotationProves   KeyRotationStep = "prove"  // they let fleet in with it
	RotationSwitches KeyRotationStep = "switch" // this controller uses it
	RotationCleans   KeyRotationStep = "clean"  // the old key is taken off the servers
	RotationGoesBack KeyRotationStep = "back"
)

// ErrKeyRotationBusy reports that another key rotation, or a key migration,
// holds the lock they share.
var ErrKeyRotationBusy = errors.New("another key rotation or key migration is running (the background helper may be continuing a key migration); run 'fleet key rotate' again when it has finished")

// KeyRotationServerFailure is one server a rotation, or its rollback, could
// not bring to the state it needed, and why.
type KeyRotationServerFailure struct {
	Server string `json:"server"`
	Step   string `json:"step"`
	Error  string `json:"error"`
}

// KeyRotationError is a rotation that did not finish. It says where the
// controller key ended up and lists every server the rollback could not
// bring back, so nothing is left to guess.
type KeyRotationError struct {
	Cause error
	// RolledBack: the controller is back on its previous key.
	RolledBack bool
	// KeptNewKey: some server may accept only the new key, so the controller
	// stays on it; the next `fleet key rotate` finishes the rotation.
	KeptNewKey bool
	// Pending: data/key-rotation.json is kept and the next `fleet key rotate`
	// resumes from it.
	Pending  bool
	Failures []KeyRotationServerFailure
	// NewKeyDir holds the new key while any server may still accept it.
	NewKeyDir string
	// Hint is what to do before the next run, when the reason is known.
	Hint string
}

func (e *KeyRotationError) Unwrap() error { return e.Cause }

func (e *KeyRotationError) Error() string {
	var b strings.Builder
	if e.Cause != nil {
		b.WriteString(e.Cause.Error())
	} else {
		b.WriteString("key rotation did not finish")
	}
	failures := func() string { return describeServerFailures(e.Failures) }
	switch {
	case e.KeptNewKey:
		fmt.Fprintf(&b, "; the rotation was NOT rolled back and the new controller key stays active, because these servers may accept only it: %s; run 'fleet key rotate' again to finish the rotation", failures())
	case !e.RolledBack:
		fmt.Fprintf(&b, "; rolling back did not finish: %s; no key was deleted (the previous key is archived next to %s, the new key is in it); run 'fleet key rotate' again to finish the rollback", failures(), e.NewKeyDir)
	case len(e.Failures) > 0:
		fmt.Fprintf(&b, "; rolled back to the previous controller key, but the abandoned new key is still authorised on: %s; it is kept in %s and the next 'fleet key rotate' removes it from those servers first", failures(), e.NewKeyDir)
	default:
		b.WriteString("; rolled back to the previous controller key")
	}
	if e.Hint != "" {
		b.WriteString("; ")
		b.WriteString(e.Hint)
	}
	return b.String()
}

func describeServerFailures(failures []KeyRotationServerFailure) string {
	parts := make([]string, 0, len(failures))
	for _, f := range failures {
		parts = append(parts, fmt.Sprintf("%s (%s: %s)", f.Server, f.Step, f.Error))
	}
	return strings.Join(parts, "; ")
}

func serverFailureNames(failures []KeyRotationServerFailure) []string {
	names := make([]string, 0, len(failures))
	for _, f := range failures {
		names = append(names, f.Server)
	}
	return names
}

// complete reports a rollback that left nothing behind.
func (e *KeyRotationError) complete() bool {
	return e.RolledBack && !e.Pending && len(e.Failures) == 0
}

// KeyRotationPlan is what `fleet key rotate` would do now, for the
// confirmation shown before it starts. Blockers are the reasons RotateKeys
// would refuse.
type KeyRotationPlan struct {
	Algorithm  string   `json:"algorithm"`
	PrimaryKey string   `json:"primary_key"`
	Direct     []string `json:"direct,omitempty"`
	Reverse    []string `json:"reverse,omitempty"`
	Skipped    []string `json:"skipped,omitempty"`
	// Interrupted: an earlier rotation did not finish; RotateKeys finishes or
	// rolls it back first.
	Interrupted bool     `json:"interrupted,omitempty"`
	Blockers    []string `json:"blockers,omitempty"`
	// OnRetiredKey servers were left out of an earlier rotation and still
	// trust the key it retired; RotateKeys moves them to the current key first.
	OnRetiredKey []string `json:"on_retired_key,omitempty"`
}

// PlanKeyRotation reports what RotateKeys would do, reading the crypto config
// from disk. It changes nothing.
func (a *App) PlanKeyRotation() (KeyRotationPlan, error) {
	cfg, err := LoadConfig(ConfigPath(a.ConfigDir))
	if err != nil {
		return KeyRotationPlan{}, fmt.Errorf("load config: %w", err)
	}
	servers, err := a.ListServersStrict()
	if err != nil {
		return KeyRotationPlan{}, err
	}
	direct, reverse, skipped, blockers := rotationPreflight(a.ConfigDir, cfg.Crypto, cfg.DefaultMode, servers)
	plan := KeyRotationPlan{
		Algorithm:   cfg.Crypto.Algorithm,
		PrimaryKey:  cfg.Crypto.PrimaryKey,
		Skipped:     skipped,
		Blockers:    blockers,
		Interrupted: KeyRotationInterrupted(a.ConfigDir),
	}
	for _, s := range direct {
		plan.Direct = append(plan.Direct, s.Name)
	}
	for _, s := range reverse {
		plan.Reverse = append(plan.Reverse, s.Name)
	}
	retired, err := loadRetiredKeyServers(a.ConfigDir)
	if err != nil {
		return KeyRotationPlan{}, err
	}
	for _, r := range retired {
		plan.OnRetiredKey = appendName(plan.OnRetiredKey, r.Server)
	}
	return plan, nil
}

// RotateKeys replaces the controller key and rolls it out to every managed
// server. It is a journaled state machine (data/key-rotation.json):
//
//	staging    the new key is generated into keys/rotations/<ts>/new and
//	           added to every server; direct servers prove they accept it
//	promoting  the new key is copied into keys/ and the stored secrets are
//	           re-sealed for it, holding the key-material lock throughout
//	promoted   reverse servers reconnect, then the previous key is taken off
//	           every server
//
// Any failure rolls back, and a rollback that cannot bring every server
// back to the previous key keeps the controller on the new one instead. A
// run that dies part way is picked up by the next RotateKeys: before the new
// key was promoted it is rolled back, after that it is finished. The new key
// is never deleted while any server may accept it, and the previous key stays
// archived in keys/rotations/<ts>.
//
// Rotations and key migrations exclude each other through
// data/key-migration.lock.
func (a *App) RotateKeys() (KeyRotationResult, error) {
	return a.RotateKeysWithOptions(context.Background(), KeyRotationOptions{})
}

// RotateKeysWithOptions is RotateKeys with options. When ctx ends the
// rotation stops at its next step and is rolled back like any other failure;
// the rollback itself is not cut short.
func (a *App) RotateKeysWithOptions(ctx context.Context, opts KeyRotationOptions) (KeyRotationResult, error) {
	release, err := acquireKeyRotationLock(a.ConfigDir)
	if err != nil {
		return KeyRotationResult{}, err
	}
	defer release()
	a.rotationProgress = opts.Progress
	defer func() { a.rotationProgress = nil }()
	a.rotationStep(RotationChecks, 0, 0)
	// Rotation replaces the controller key every pooled connection
	// authenticated with. Drop them all so later calls re-authenticate with
	// the key now on disk.
	defer a.dropRotationSessions()
	// Another process may have moved the key migration on since this App was
	// opened; the guards below must see config.toml as it is now.
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyRotationResult{}, err
	}

	var recovered string
	journal, err := loadKeyRotationJournal(a.ConfigDir)
	if err != nil {
		return KeyRotationResult{}, err
	}
	if journal != nil {
		result, finished, err := a.resumeKeyRotation(ctx, journal)
		if err != nil || finished {
			return result, err
		}
		recovered = fmt.Sprintf("rolled back the key rotation started at %s, which did not finish, before starting this one", journal.StartedAt.Format(time.RFC3339))
	}
	result, err := a.startKeyRotation(ctx, opts)
	if err != nil {
		if recovered != "" {
			return result, fmt.Errorf("%s; then: %w", recovered, err)
		}
		return result, err
	}
	result.Recovered = recovered
	return result, nil
}

func (a *App) rotationStep(step KeyRotationStep, done, total int) {
	if a.rotationProgress != nil {
		a.rotationProgress(step, done, total)
	}
}

// FinishInterruptedKeyRotation finishes or rolls back a key rotation an
// earlier process left unfinished, without starting a new one. found is false
// when there was none. It is safe to call at any time: it takes the same lock
// as RotateKeys and fails with ErrKeyRotationBusy while one runs.
func (a *App) FinishInterruptedKeyRotation() (result KeyRotationResult, found bool, err error) {
	if !KeyRotationInterrupted(a.ConfigDir) {
		return KeyRotationResult{}, false, nil
	}
	release, err := acquireKeyRotationLock(a.ConfigDir)
	if err != nil {
		return KeyRotationResult{}, true, err
	}
	defer release()
	defer a.dropRotationSessions()
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyRotationResult{}, true, err
	}
	journal, err := loadKeyRotationJournal(a.ConfigDir)
	if err != nil || journal == nil {
		return KeyRotationResult{}, journal != nil, err
	}
	result, finished, err := a.resumeKeyRotation(context.Background(), journal)
	if err == nil && !finished {
		result.Recovered = fmt.Sprintf("rolled back the key rotation started at %s, which did not finish", journal.StartedAt.Format(time.RFC3339))
	}
	return result, true, err
}

// KeyRotationInterrupted reports whether a key rotation was left unfinished
// (data/key-rotation.json exists).
func KeyRotationInterrupted(configDir string) bool {
	_, err := os.Lstat(keyRotationJournalPath(configDir))
	return err == nil
}

func acquireKeyRotationLock(configDir string) (func(), error) {
	release, err := acquireKeyMigrationLock(configDir)
	if errors.Is(err, ErrKeyMigrationBusy) {
		return nil, ErrKeyRotationBusy
	}
	return release, err
}

func (a *App) dropRotationSessions() {
	servers, _, _ := a.ListServerRecords()
	for _, s := range servers {
		a.dropPooledSession(s.Name)
	}
}

// resumeKeyRotation picks up a journaled rotation. finished is true when it
// completed the rotation; false with a nil error when it rolled it back
// cleanly.
func (a *App) resumeKeyRotation(ctx context.Context, j *keyRotationJournal) (_ KeyRotationResult, _ bool, err error) {
	// A key migration started since would have moved the very files this
	// rotation restores or promotes. Fail closed rather than overwrite a key
	// in use; the one change it goes on across is a classical bridge key that
	// it leaves exactly as it is (see planRotationResume).
	rollBack, err := planRotationResume(a.ConfigDir, a.Config.Crypto, j)
	if err != nil {
		return KeyRotationResult{}, false, err
	}
	if previous := a.Config.Crypto.PreviousPrimaryKey; previous != "" {
		// Resuming across a bridge key: an agent installed meanwhile may log
		// in with nothing else, and the rotation (which proves each server on
		// exactly its primary keys) then keeps failing safely until that
		// agent can read the post-quantum key.
		defer func() {
			var rotationErr *KeyRotationError
			if errors.As(err, &rotationErr) && !rotationErr.complete() && rotationErr.Hint == "" {
				rotationErr.Hint = fmt.Sprintf("a server that logs in only with the classical key %s (an agent too old for the post-quantum key, installed while the rotation was unfinished) cannot take part in it: it stays reachable through that key, which the rotation leaves as it is; update its agent ('fleet sync-agent --server <name>'), then run 'fleet key rotate' again", previous)
			}
		}()
	}
	switch {
	case rollBack:
		cause := j.Cause
		switch {
		case cause != "":
		case j.Phase == rotationPhasePromoting:
			cause = fmt.Sprintf("the key rotation started at %s was interrupted while its new key was being promoted, and the classical key %s that agents installed since then may depend on had not been promoted yet, so it was rolled back instead of finished", j.StartedAt.Format(time.RFC3339), a.Config.Crypto.PreviousPrimaryKey)
		default:
			cause = "the key rotation started at " + j.StartedAt.Format(time.RFC3339) + " was interrupted before the new key was promoted"
		}
		rollback := a.rollBackRotation(ctx, j, errors.New(cause))
		if rollback.complete() {
			return KeyRotationResult{}, false, nil
		}
		return KeyRotationResult{}, false, rollback
	default:
		result, err := a.runRotation(ctx, j)
		if err != nil {
			return result, false, err
		}
		result.Recovered = "finished the key rotation started at " + j.StartedAt.Format(time.RFC3339) + ", which an earlier run left unfinished"
		return result, true, nil
	}
}

// planRotationResume decides how a journaled rotation can be picked up under
// cc, the crypto config as it is on disk now: rollBack says it is rolled
// back rather than finished. An error means neither is safe; it changes
// nothing and says how to repair the state by hand.
//
// Normally the rotation resumes only if the key configuration is the one it
// started with: it restores (rollback) or promotes (finish) the key files,
// and would overwrite a key a migration has started to use since. There is
// one exception. On a post-quantum controller a direct-mode agent install
// (or adjust-init/migration in an older build) may have recorded the
// classical host key as previous_primary_key while the rotation was
// unfinished: the agent was given that key next to the post-quantum one, in
// case its binary cannot read the hybrid key, and the controller offers it.
// The rotation replaces that same file (it is the host key), so it goes on
// only along a path that leaves the file exactly as it is now: the rollback
// when the file holds the archived (old) key, the finish when it holds the
// new one. Any server that might then lose the primary key is covered by the
// rotation's own checks (a rollback restores nothing until every server
// proves it accepts the old key, else the new key stays), and the classical
// key stays configured and offered, for `fleet key migrate` to retire once
// every agent accepts the post-quantum key alone.
func planRotationResume(configDir string, cc CryptoConfig, j *keyRotationJournal) (rollBack bool, err error) {
	rollBack = j.Phase == rotationPhaseStaging || j.Phase == rotationPhaseRollingBack
	if cc.PrimaryKey != j.PrimaryKey || cc.hostKeyName() != j.HostKey {
		return false, errRotationNeedsRepair(configDir, cc, j, "the primary or host key changed")
	}
	previous := cc.PreviousPrimaryKey
	if previous == "" {
		return rollBack, nil
	}
	if !primaryKeyIsPostQuantum(cc) || previous != j.HostKey || classicalBridgeKey(cc) != previous || previousKeyIsPrimary(filepath.Join(configDir, "keys"), cc) {
		return false, errRotationNeedsRepair(configDir, cc, j, fmt.Sprintf("previous_primary_key %q is not the classical host key kept next to the post-quantum key", previous))
	}
	current, _, err := rotationKeyVersion(filepath.Join(configDir, "keys"), previous)
	if err == nil && current == "" {
		err = fmt.Errorf("keys/%s is missing", previous)
	}
	if err != nil {
		return false, errRotationNeedsRepair(configDir, cc, j, fmt.Sprintf("the previous key cannot be checked: %v", err))
	}
	// What keys/<previous> holds after each path: a path that does not have
	// the file leaves it alone.
	after := func(dir string) (string, error) {
		version, present, err := rotationKeyVersion(dir, previous)
		if err != nil || !present {
			return current, err
		}
		return version, nil
	}
	archived, err := after(j.dir(configDir))
	if err != nil {
		return false, errRotationNeedsRepair(configDir, cc, j, fmt.Sprintf("the archived copy of the previous key cannot be checked: %v", err))
	}
	promoted, err := after(j.newDir(configDir))
	if err != nil {
		return false, errRotationNeedsRepair(configDir, cc, j, fmt.Sprintf("the new copy of the previous key cannot be checked: %v", err))
	}
	switch {
	case rollBack && archived == current:
		return true, nil
	case !rollBack && promoted == current:
		return false, nil
	case j.Phase == rotationPhasePromoting && archived == current:
		// Interrupted before the previous key's file was promoted: agents
		// installed since hold its old version, which only a rollback keeps.
		return true, nil
	}
	return false, errRotationNeedsRepair(configDir, cc, j, fmt.Sprintf("keys/%s is the classical key agents installed since may depend on, and resuming from phase %q would replace it", previous, j.Phase))
}

// rotationKeyVersion is the public key the key pair dir/name holds, after
// proving the private key and its .pub agree. It is "" with present false
// when neither file exists.
func rotationKeyVersion(dir, name string) (version string, present bool, err error) {
	private := filepath.Join(dir, name)
	_, errPrivate := os.Lstat(private)
	_, errPublic := os.Lstat(private + ".pub")
	if os.IsNotExist(errPrivate) && os.IsNotExist(errPublic) {
		return "", false, nil
	}
	id := keyFileIdentity(private)
	pub, err := readPublicKey(private + ".pub")
	if id == "" || err != nil || string(pub.Marshal()) != id {
		return "", true, fmt.Errorf("%s and %s.pub are not one usable key pair", private, private)
	}
	return id, true, nil
}

// errRotationNeedsRepair is planRotationResume's refusal: the rotation
// cannot be finished or rolled back safely, and neither can a key migration
// go on while it is unfinished. It names where everything is and how to get
// out by hand, without deleting any key file.
func errRotationNeedsRepair(configDir string, cc CryptoConfig, j *keyRotationJournal, why string) error {
	return fmt.Errorf("the key rotation started at %s did not finish, and the controller key configuration has changed since (it rotated %s and host key %s; config.toml now names %s, host key %s, previous key %q): %s. Finishing or undoing it now could overwrite a key in use, so nothing was changed. Its keys are in %s (the new ones in %s) and its state in %s. This needs manual repair, and no key file may be deleted: "+
		"(a) if no server depends on the previous key (none was installed while the rotation was unfinished) and every server still accepts the key the rotation started from, set config.toml's crypto section back to algorithm %q, primary_key %q, host_key %q and an empty previous_primary_key, run `fleet key rotate` (it finishes or rolls back the rotation), then make the key change again; "+
		"(b) otherwise, check with `fleet doctor <server>` (its \"agent online\" check) that every server is reachable with the keys config.toml names now, and only then move %s out of the data directory, keeping %s so `fleet key migrate` can go on%s",
		j.StartedAt.Format(time.RFC3339), j.PrimaryKey, j.HostKey, cc.PrimaryKey, cc.hostKeyName(), cc.PreviousPrimaryKey, why,
		j.dir(configDir), j.newDir(configDir), keyRotationJournalPath(configDir),
		j.Algorithm, j.PrimaryKey, j.HostKey,
		keyRotationJournalPath(configDir), j.dir(configDir), secretsCaveat(j))
}

// secretsCaveat warns, for the manual repair's step (b), that a rotation
// stopped part way through promoting or rolling back may have left the
// stored secrets sealed for the key it was moving away from.
func secretsCaveat(j *keyRotationJournal) string {
	if j.Phase != rotationPhasePromoting && j.Phase != rotationPhaseRollingBack {
		return ""
	}
	return fmt.Sprintf(" (it stopped in phase %q, so the stored secrets may still be sealed for its other key, which only the rotation re-seals; prefer (a))", j.Phase)
}

// interruptedRotationBlocker reports why the rotation data/key-rotation.json
// records cannot be resumed under cc: nil when there is none or `fleet key
// rotate` can finish or roll it back.
func interruptedRotationBlocker(configDir string, cc CryptoConfig) error {
	j, err := loadKeyRotationJournal(configDir)
	if err != nil || j == nil {
		return err
	}
	_, err = planRotationResume(configDir, cc, j)
	return err
}

// rotationPreflight splits the servers into rotation targets and lists every
// reason a rotation must not start.
func rotationPreflight(configDir string, cc CryptoConfig, defaultMode transport.Mode, servers []ServerRecord) (direct, reverse []ServerRecord, skipped, blockers []string) {
	if unsupported := unsupportedRotationServers(servers); len(unsupported) > 0 {
		blockers = append(blockers, fmt.Sprintf("key rotation supports only direct or reverse fleets right now; unsupported servers: %s", strings.Join(unsupported, ", ")))
	}
	// While a move to a new key algorithm is in progress some servers still
	// accept only the previous key, which is also the reverse-mode host key a
	// rotation would replace. Rotating now would cut those servers off.
	if previous := cc.PreviousPrimaryKey; previous != "" {
		blockers = append(blockers, fmt.Sprintf("the move to the %s controller key is not finished (the previous key %s is still in use); run 'fleet key migrate' until every server accepts the new key (the previous key is then retired automatically), and rotate after that", cc.Algorithm, previous))
	}
	keysDir := filepath.Join(configDir, "keys")
	// Fleet cannot create passphrase-protected keys yet, so a rotation would
	// silently replace a protected key with an unprotected one.
	for _, name := range rotatedKeyFiles(cc) {
		if keyNeedsPassphrase(filepath.Join(keysDir, name)) {
			blockers = append(blockers, fmt.Sprintf("the controller key %s is passphrase-protected, and a rotation would replace it with a key that has no passphrase (Fleet cannot create passphrase-protected keys yet); nothing was changed", filepath.Join(keysDir, name)))
		}
	}
	direct, reverse, skipped, conflicts := rotationTargets(configDir, cc, defaultMode, servers)
	blockers = append(blockers, conflicts...)
	return direct, reverse, skipped, blockers
}

// startKeyRotation prepares a new rotation and runs it.
func (a *App) startKeyRotation(ctx context.Context, opts KeyRotationOptions) (KeyRotationResult, error) {
	// Strict: a server left out of the rotation would lose the controller.
	servers, err := a.ListServersStrict()
	if err != nil {
		return KeyRotationResult{}, err
	}
	cc := a.Config.Crypto
	direct, reverse, skipped, blockers := rotationPreflight(a.ConfigDir, cc, a.Config.DefaultMode, servers)
	if len(blockers) > 0 {
		return KeyRotationResult{}, errors.New(strings.Join(blockers, "; "))
	}
	if err := ctx.Err(); err != nil {
		return KeyRotationResult{}, err
	}

	// Servers an earlier rotation left out still trust only the key it
	// retired: they must be on the current key before it is replaced.
	caughtUp, unreachable, err := a.catchUpRetiredKeyServers(ctx, servers)
	if err != nil {
		return KeyRotationResult{}, err
	}
	if len(unreachable) > 0 && !opts.SkipUnreachable {
		return KeyRotationResult{CaughtUpServers: caughtUp}, fmt.Errorf("the controller key was not rotated: these servers were left out of an earlier rotation, still trust the key it retired, and could not be moved to the current key: %s; bring them back, remove them from the fleet, or leave them out again (--skip-unreachable)", describeServerFailures(unreachable))
	}
	if opts.SkipUnreachable {
		if direct, reverse, unreachable, err = a.dropUnreachableTargets(ctx, direct, reverse, unreachable); err != nil {
			return KeyRotationResult{CaughtUpServers: caughtUp}, err
		}
	}

	keysDir := filepath.Join(a.ConfigDir, "keys")
	snapshot, rotationDir, err := newRotationSnapshot(filepath.Join(keysDir, "rotations"))
	if err != nil {
		return KeyRotationResult{}, err
	}
	// Until the journal is written no server has been told about the new key,
	// so a failure here simply removes the snapshot.
	journalWritten := false
	defer func() {
		if !journalWritten {
			_ = os.RemoveAll(rotationDir)
		}
	}()

	archived, err := archiveKeyFiles(keysDir, rotationDir)
	if err != nil {
		return KeyRotationResult{}, err
	}

	// The controller key has two roles: direct-mode agents authorize it as a
	// client key, reverse-mode agents pin it as the controller's host key. For
	// a classical algorithm one key file plays both. For the post-quantum
	// algorithm they are two files (the host key stays classical), and both
	// are rotated here, each on its own leg. The new key is generated inside
	// the snapshot, not in tmp/, so it survives until no server needs it.
	newDir := filepath.Join(rotationDir, rotationNewKeyDir)
	hostKeyName := cc.hostKeyName()
	if hostKeyName == cc.PrimaryKey {
		if err := fleetcrypto.GenerateKeySet(newDir, fleetcrypto.Algorithm(cc.Algorithm), nil); err != nil {
			return KeyRotationResult{}, err
		}
	} else {
		for _, name := range []string{cc.PrimaryKey, hostKeyName} {
			if err := fleetcrypto.GenerateKeyFile(newDir, name, nil); err != nil {
				return KeyRotationResult{}, err
			}
		}
	}

	j := &keyRotationJournal{
		Version:    keyRotationJournalVersion,
		Phase:      rotationPhaseStaging,
		StartedAt:  time.Now().UTC(),
		Snapshot:   snapshot,
		Algorithm:  cc.Algorithm,
		PrimaryKey: cc.PrimaryKey,
		HostKey:    hostKeyName,
		Skipped:    skipped,
		Archived:   archived,

		Unreachable: unreachable,
	}
	for _, s := range direct {
		j.Direct = append(j.Direct, s.Name)
	}
	for _, s := range reverse {
		j.Reverse = append(j.Reverse, s.Name)
	}
	// oldHostKey/newHostKey are what reverse-mode agents pin. They equal
	// oldKey/newKey whenever one file plays both roles.
	for _, k := range []struct {
		dst  *string
		path string
	}{
		{&j.OldKey, filepath.Join(keysDir, cc.PrimaryKey+".pub")},
		{&j.NewKey, filepath.Join(newDir, cc.PrimaryKey+".pub")},
		{&j.OldHostKey, filepath.Join(keysDir, hostKeyName+".pub")},
		{&j.NewHostKey, filepath.Join(newDir, hostKeyName+".pub")},
	} {
		if *k.dst, err = readPublicKeyLine(k.path); err != nil {
			return KeyRotationResult{}, err
		}
	}

	// The secret-encryption key is HKDF-derived from a controller private key
	// (see secret_crypto.go). Deriving it now pins its source if nothing has
	// yet, and proves the stored secrets are readable before anything changes.
	oldSecretKey, err := DeriveSecretKey(a.ConfigDir)
	if err != nil {
		return KeyRotationResult{}, fmt.Errorf("derive pre-rotation secret key: %w", err)
	}
	wipe(oldSecretKey)

	if err := j.save(a.ConfigDir); err != nil {
		return KeyRotationResult{}, err
	}
	journalWritten = true
	result, err := a.runRotation(ctx, j)
	result.CaughtUpServers = caughtUp
	return result, err
}

// runRotation runs a journaled rotation forward from its phase. Any failure
// rolls it back.
func (a *App) runRotation(ctx context.Context, j *keyRotationJournal) (KeyRotationResult, error) {
	if j.Phase == rotationPhaseStaging {
		if err := a.stageRotation(ctx, j); err != nil {
			return KeyRotationResult{}, a.rollBackRotation(ctx, j, err)
		}
		j.Phase = rotationPhasePromoting
		if err := j.save(a.ConfigDir); err != nil {
			return KeyRotationResult{}, a.rollBackRotation(ctx, j, err)
		}
	}
	if j.Phase == rotationPhasePromoting {
		a.rotationStep(RotationSwitches, 0, 0)
		if err := a.promoteRotation(j); err != nil {
			return KeyRotationResult{}, a.rollBackRotation(ctx, j, err)
		}
		j.Phase = rotationPhasePromoted
		if err := j.save(a.ConfigDir); err != nil {
			return KeyRotationResult{}, a.rollBackRotation(ctx, j, err)
		}
	}
	if j.Phase != rotationPhasePromoted {
		return KeyRotationResult{}, fmt.Errorf("key rotation journal %s: unexpected phase %q", keyRotationJournalPath(a.ConfigDir), j.Phase)
	}
	if err := a.finishRotation(ctx, j); err != nil {
		return KeyRotationResult{}, a.rollBackRotation(ctx, j, err)
	}
	return a.completeRotation(j)
}

// stageRotation adds the new key to every target and has every direct
// target prove it accepts it. A server is recorded as staged before it is
// asked, so one whose answer was lost is still cleaned up. One the request
// never reached is taken off again: it has nothing to clean up, and a rollback
// that waited for it would also hold up a rotation that leaves it out.
func (a *App) stageRotation(ctx context.Context, j *keyRotationJournal) error {
	direct, reverse, err := a.rotationServers(j)
	if err != nil {
		return err
	}
	notSent := func(server string, before []string, err error) {
		if transport.RequestNotSent(err) && !slices.Contains(before, server) {
			j.Staged = removeName(j.Staged, server)
		}
	}
	total := len(direct) + len(reverse)
	a.rotationStep(RotationSpreads, 0, total)
	for i, server := range direct {
		before := slices.Clone(j.Staged)
		j.Staged = appendName(j.Staged, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		if err := a.updateAuthorizedKeysContext(ctx, server, a.serverPrivateKeyPath(server), []string{j.NewKey}, nil); err != nil {
			notSent(server.Name, before, err)
			return fmt.Errorf("%s: add the new controller key: %w", server.Name, err)
		}
		a.rotationStep(RotationSpreads, i+1, total)
		if err := a.rotationCheckpoint("staged:" + server.Name); err != nil {
			return err
		}
	}
	for i, server := range reverse {
		before := slices.Clone(j.Staged)
		j.Staged = appendName(j.Staged, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		if err := a.updateControllerHostKeys(ctx, server, []string{j.NewHostKey}, nil); err != nil {
			notSent(server.Name, before, err)
			return fmt.Errorf("%s: add the new controller host key: %w", server.Name, err)
		}
		a.rotationStep(RotationSpreads, len(direct)+i+1, total)
		if err := a.rotationCheckpoint("staged:" + server.Name); err != nil {
			return err
		}
	}
	a.rotationStep(RotationProves, 0, len(direct))
	for i, server := range direct {
		if err := a.verifyAuthorizedKey(ctx, server, j.newPrimaryPath(a.ConfigDir)); err != nil {
			return fmt.Errorf("%s: log in with the new controller key: %w", server.Name, err)
		}
		j.Verified = appendName(j.Verified, server.Name)
		a.rotationStep(RotationProves, i+1, len(direct))
	}
	return nil
}

// promoteRotation copies the new key into keys/ and re-seals the stored
// secrets for it, holding the key-material lock throughout so no secret is
// written, and no backup taken, between the two.
func (a *App) promoteRotation(j *keyRotationJournal) error {
	keysDir := filepath.Join(a.ConfigDir, "keys")
	newDir := j.newDir(a.ConfigDir)
	return withKeyMaterialLock(a.ConfigDir, func() error {
		for _, name := range controllerKeyFileNames {
			if err := a.rotationCheckpoint("promote:" + name); err != nil {
				return err
			}
			if _, err := copyControllerKeyFile(newDir, keysDir, name); err != nil {
				return fmt.Errorf("promote the new controller key file %s: %w", name, err)
			}
		}
		if err := resealRotationSecrets(a.ConfigDir, j); err != nil {
			return fmt.Errorf("re-encrypt secrets across key rotation: %w", err)
		}
		return a.rotationCheckpoint("promoted")
	})
}

// finishRotation reconnects reverse servers on the new host key, then takes
// the previous key off every server.
func (a *App) finishRotation(ctx context.Context, j *keyRotationJournal) error {
	if err := a.adoptServersAddedDuringRotation(ctx, j); err != nil {
		return err
	}
	// Direct servers were verified while staging (late ones when adopted);
	// only reverse ones have to come back on the new host key here.
	_, reverse, err := a.rotationServers(j)
	if err != nil {
		return err
	}
	for _, server := range reverse {
		if err := a.verifyReverseReconnect(ctx, server); err != nil {
			return err
		}
		j.Verified = appendName(j.Verified, server.Name)
	}
	// Reverse reconnects can take a while; look again right before the
	// previous key goes.
	if err := a.adoptServersAddedDuringRotation(ctx, j); err != nil {
		return err
	}
	direct, reverse, err := a.rotationServers(j)
	if err != nil {
		return err
	}
	total := len(direct) + len(reverse)
	a.rotationStep(RotationCleans, 0, total)
	for i, server := range reverse {
		j.Cleaned = appendName(j.Cleaned, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		if err := a.rotationCheckpoint("cleanup:" + server.Name); err != nil {
			return err
		}
		if err := a.updateControllerHostKeys(ctx, server, nil, []string{j.OldHostKey}); err != nil {
			return fmt.Errorf("%s: remove the previous controller host key: %w", server.Name, err)
		}
		a.rotationStep(RotationCleans, i+1, total)
	}
	for i, server := range direct {
		j.Cleaned = appendName(j.Cleaned, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		if err := a.rotationCheckpoint("cleanup:" + server.Name); err != nil {
			return err
		}
		if err := a.updateAuthorizedKeysContext(ctx, server, j.newPrimaryPath(a.ConfigDir), nil, []string{j.OldKey}); err != nil {
			return fmt.Errorf("%s: remove the previous controller key: %w", server.Name, err)
		}
		a.rotationStep(RotationCleans, len(reverse)+i+1, total)
	}
	return nil
}

// completeRotation ends a rotation that every server finished.
//
// An error means the journal is kept and the next run completes it.
func (a *App) completeRotation(j *keyRotationJournal) (KeyRotationResult, error) {
	rotationDir := j.dir(a.ConfigDir)
	// The rotation is complete from here on: every server has the new key and
	// keys/ holds it. What still fails is reported with the result, never
	// instead of it.
	var warnings []string
	// The servers left out are recorded before the journal, which also names
	// them, goes.
	if err := recordRetiredKeyServers(a.ConfigDir, j); err != nil {
		return KeyRotationResult{}, fmt.Errorf("the key rotation is complete, but the servers left out of it could not be recorded, so it stays open; run 'fleet key rotate' again to finish it: %w", err)
	}
	if err := removeKeyRotationJournal(a.ConfigDir); err != nil {
		// A kept journal is picked up again and needs the copy of the new key.
		warnings = append(warnings, fmt.Sprintf("%v; the next 'fleet key rotate' only finishes this rotation again", err))
	} else {
		_ = os.RemoveAll(j.newDir(a.ConfigDir))
	}

	rotatedNames := append(append([]string(nil), j.Direct...), j.Reverse...)
	verifiedNames := append([]string(nil), j.Verified...)
	skipped := append([]string(nil), j.Skipped...)
	slices.Sort(rotatedNames)
	slices.Sort(verifiedNames)
	slices.Sort(skipped)

	// Retention: rotated-out controller keys are archived under keys/rotations/<ts>/
	// and were previously kept forever, so every prior controller key — and via HKDF
	// every prior derived secret key — accumulated on disk indefinitely, widening the
	// blast radius of a controller-dir compromise. Prune older rotation dirs now that
	// this rotation has fully succeeded, keeping only the most recent
	// keyRotationRetention snapshots (enough for rollback). Best-effort: a prune
	// failure must not fail an otherwise-successful rotation.
	var pruned []string
	inUse, pruneErr := retiredKeySnapshots(a.ConfigDir)
	if pruneErr == nil {
		pruned, pruneErr = pruneOldRotations(filepath.Join(a.ConfigDir, "keys", "rotations"), keyRotationRetention, inUse...)
	}

	auditDetails := fmt.Sprintf("rotation_dir=%s direct=%d reverse=%d skipped=%d pruned=%d", rotationDir, len(j.Direct), len(j.Reverse), len(j.Skipped), len(pruned))
	if len(j.Unreachable) > 0 {
		auditDetails += fmt.Sprintf(" unreachable=%d still_on_retired_key=%q", len(j.Unreachable), strings.Join(serverFailureNames(j.Unreachable), ","))
	}
	if pruneErr != nil {
		auditDetails += fmt.Sprintf(" prune_error=%q", pruneErr.Error())
	}
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.rotate",
		Target:   j.PrimaryKey,
		Operator: a.operator(),
		Details:  auditDetails,
	}); err != nil {
		warnings = append(warnings, "the audit entry for this rotation could not be written: "+err.Error())
	}

	return KeyRotationResult{
		RotationDir:     rotationDir,
		Algorithm:       j.Algorithm,
		PrimaryKey:      j.PrimaryKey,
		RotatedServers:  rotatedNames,
		VerifiedServers: verifiedNames,
		SkippedServers:  skipped,
		ArchivedFiles:   append([]string(nil), j.Archived...),
		VerificationKey: filepath.Join(a.ConfigDir, "keys", j.PrimaryKey+".pub"),

		UnreachableServers: slices.Clone(j.Unreachable),
		Warnings:           warnings,
	}, nil
}

// rollBackRotation undoes a rotation as far as it safely can and returns
// what it did. It never leaves the controller on a key some server may not
// accept:
//
//  1. Every server that may have lost the previous key gets it back, and
//     direct ones prove they accept it, as must any server added while the
//     new key was in keys/. If any cannot, the controller stays on the new
//     key (which every target accepts once it was promoted) and the journal
//     goes back to "promoting", so the next run finishes.
//  2. The previous key files are restored and the secrets re-sealed for
//     them, under the key-material lock.
//  3. The abandoned new key is taken off every server that may have it. The
//     new key is deleted only when no server is left that may accept it.
//
// It runs to its end even when ctx, the rotation's, has ended: a rotation
// stopped half way must still give every server a key that works.
func (a *App) rollBackRotation(ctx context.Context, j *keyRotationJournal, cause error) *KeyRotationError {
	ctx = context.WithoutCancel(ctx)
	a.rotationStep(RotationGoesBack, 0, 0)
	result := &KeyRotationError{Cause: cause, NewKeyDir: j.newDir(a.ConfigDir)}
	defer func() { a.auditRotationFailure(j, result) }()
	j.Phase = rotationPhaseRollingBack
	if j.Cause == "" && cause != nil {
		j.Cause = cause.Error()
	}
	save := func() {
		if err := j.save(a.ConfigDir); err != nil {
			result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "record the rollback in " + keyRotationJournalPath(a.ConfigDir), Error: err.Error()})
		}
	}
	save()
	result.Pending = true

	records, err := a.rotationRecordsByName()
	if err != nil {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "read the server records", Error: err.Error()})
		return result
	}
	oldPrimary := filepath.Join(j.dir(a.ConfigDir), j.PrimaryKey)
	newPrimary := j.newPrimaryPath(a.ConfigDir)

	// 1. Give the previous key back to every server that may have lost it.
	keepNewKey := false
	for _, name := range slices.Clone(j.Cleaned) {
		server, ok := records[name]
		if !ok { // removed from the fleet since
			j.Cleaned = removeName(j.Cleaned, name)
			continue
		}
		var err error
		if slices.Contains(j.Reverse, name) {
			err = a.updateControllerHostKeys(ctx, server, []string{j.OldHostKey}, nil)
		} else if err = a.updateAuthorizedKeysContext(ctx, server, newPrimary, []string{j.OldKey}, nil); err == nil {
			err = a.verifyAuthorizedKey(ctx, server, oldPrimary)
		}
		if err != nil {
			keepNewKey = true
			result.Failures = append(result.Failures, KeyRotationServerFailure{Server: name, Step: "give back the previous controller key", Error: err.Error()})
			continue
		}
		j.Cleaned = removeName(j.Cleaned, name)
		save()
	}
	if !keepNewKey && !a.proveAddedServersAcceptOldKey(ctx, j, result) {
		keepNewKey = true
	}
	if keepNewKey {
		// Back to "promoting", not "promoted": the next run then copies the new
		// key in again and re-seals the secrets for it before finishing, in
		// case the failure came part way through promotion.
		j.Phase = rotationPhasePromoting
		j.Cause = ""
		save()
		result.KeptNewKey = true
		return result
	}

	// 2. Restore the previous key files and re-seal the secrets for them.
	if err := withKeyMaterialLock(a.ConfigDir, func() error {
		if err := restoreActiveKeyFiles(j.dir(a.ConfigDir), filepath.Join(a.ConfigDir, "keys")); err != nil {
			return fmt.Errorf("restore the previous controller key files from %s: %w", j.dir(a.ConfigDir), err)
		}
		if err := resealRotationSecrets(a.ConfigDir, j); err != nil {
			return fmt.Errorf("re-seal the stored secrets for the previous controller key: %w", err)
		}
		return nil
	}); err != nil {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "restore the previous controller key", Error: err.Error()})
		return result
	}
	result.RolledBack = true

	// 3. Take the abandoned new key off every server that may have it.
	for _, name := range slices.Clone(j.Staged) {
		server, ok := records[name]
		if !ok {
			j.Staged = removeName(j.Staged, name)
			continue
		}
		var err error
		if slices.Contains(j.Reverse, name) {
			err = a.updateControllerHostKeys(ctx, server, nil, []string{j.NewHostKey})
		} else {
			err = a.updateAuthorizedKeysContext(ctx, server, oldPrimary, nil, []string{j.NewKey})
		}
		if err != nil {
			result.Failures = append(result.Failures, KeyRotationServerFailure{Server: name, Step: "remove the abandoned new controller key", Error: err.Error()})
			continue
		}
		j.Staged = removeName(j.Staged, name)
		save()
	}
	if len(j.Staged) > 0 {
		return result
	}

	// Nothing accepts the new key any more.
	if err := removeKeyRotationJournal(a.ConfigDir); err != nil {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "remove " + keyRotationJournalPath(a.ConfigDir), Error: err.Error()})
		return result
	}
	result.Pending = false
	_ = os.RemoveAll(j.newDir(a.ConfigDir))
	return result
}

// auditRotationFailure records a rotation that did not finish and where it
// left the controller key. Best effort: the error says the same.
func (a *App) auditRotationFailure(j *keyRotationJournal, result *KeyRotationError) {
	cause := ""
	if result.Cause != nil {
		cause = result.Cause.Error()
	}
	details := fmt.Sprintf("started_at=%s rolled_back=%t kept_new_key=%t pending=%t cause=%q", j.StartedAt.Format(time.RFC3339), result.RolledBack, result.KeptNewKey, result.Pending, cause)
	if len(result.Failures) > 0 {
		details += fmt.Sprintf(" failures=%q", describeServerFailures(result.Failures))
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.rotate.failed",
		Target:   j.PrimaryKey,
		Operator: a.operator(),
		Details:  details,
	})
}

// rotationServers returns the journal's targets as their current records.
// A target removed from the fleet since the rotation started is left out.
func (a *App) rotationServers(j *keyRotationJournal) (direct, reverse []ServerRecord, err error) {
	records, err := a.rotationRecordsByName()
	if err != nil {
		return nil, nil, err
	}
	for _, name := range j.Direct {
		if server, ok := records[name]; ok {
			direct = append(direct, server)
		}
	}
	for _, name := range j.Reverse {
		if server, ok := records[name]; ok {
			reverse = append(reverse, server)
		}
	}
	return direct, reverse, nil
}

func (a *App) rotationRecordsByName() (map[string]ServerRecord, error) {
	servers, err := a.ListServersStrict()
	if err != nil {
		return nil, err
	}
	records := make(map[string]ServerRecord, len(servers))
	for _, server := range servers {
		// The calls below need the mode the server really uses, not
		// "per-server" or nothing.
		server.Mode = a.resolvedServerMode(server)
		records[server.Name] = server
	}
	return records, nil
}

// serversAddedDuringRotation returns the servers that exist now but were not
// there when the rotation started.
func (a *App) serversAddedDuringRotation(j *keyRotationJournal) ([]ServerRecord, error) {
	servers, err := a.ListServersStrict()
	if err != nil {
		return nil, err
	}
	var added []ServerRecord
	for _, server := range servers {
		if !slices.Contains(j.Direct, server.Name) && !slices.Contains(j.Reverse, server.Name) && !slices.Contains(j.Skipped, server.Name) && !slices.Contains(serverFailureNames(j.Unreachable), server.Name) {
			added = append(added, server)
		}
	}
	return added, nil
}

// adoptServersAddedDuringRotation brings a server added while the rotation
// ran into it. It was installed with whichever key keys/ held at the time, so
// it is made to accept the new key (dialling with the archived previous key
// if it does not yet) and is then handled like every other target. Taking the
// previous key off the fleet without it, or rolling back past it, could cut
// it off.
func (a *App) adoptServersAddedDuringRotation(ctx context.Context, j *keyRotationJournal) error {
	added, err := a.serversAddedDuringRotation(j)
	if err != nil || len(added) == 0 {
		return err
	}
	direct, reverse, skipped, conflicts := rotationTargets(a.ConfigDir, a.Config.Crypto, a.Config.DefaultMode, added)
	if unsupported := unsupportedRotationServers(added); len(unsupported) > 0 {
		conflicts = append(conflicts, "server(s) of an unsupported mode were added during the rotation: "+strings.Join(unsupported, ", "))
	}
	if len(conflicts) > 0 {
		return errors.New(strings.Join(conflicts, "; "))
	}
	for _, name := range skipped {
		j.Skipped = appendName(j.Skipped, name)
	}
	oldPrimary := filepath.Join(j.dir(a.ConfigDir), j.PrimaryKey)
	newPrimary := j.newPrimaryPath(a.ConfigDir)
	for _, server := range direct {
		j.Direct = appendName(j.Direct, server.Name)
		j.Staged = appendName(j.Staged, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		// Installed after promotion, it may not accept the previous key at
		// all; a rollback must then give it back before restoring it.
		if a.verifyAuthorizedKey(ctx, server, oldPrimary) != nil {
			j.Cleaned = appendName(j.Cleaned, server.Name)
			if err := j.save(a.ConfigDir); err != nil {
				return err
			}
		}
		if a.verifyAuthorizedKey(ctx, server, newPrimary) == nil {
			j.Verified = appendName(j.Verified, server.Name)
			continue
		}
		if err := a.updateAuthorizedKeysContext(ctx, server, oldPrimary, []string{j.NewKey}, nil); err != nil {
			return fmt.Errorf("%s (added during the rotation): add the new controller key: %w", server.Name, err)
		}
		if err := a.verifyAuthorizedKey(ctx, server, newPrimary); err != nil {
			return fmt.Errorf("%s (added during the rotation): log in with the new controller key: %w", server.Name, err)
		}
		j.Verified = appendName(j.Verified, server.Name)
	}
	for _, server := range reverse {
		// Its host key pin cannot be checked from here, so a rollback gives
		// it the previous host key back in any case.
		j.Reverse = appendName(j.Reverse, server.Name)
		j.Staged = appendName(j.Staged, server.Name)
		j.Cleaned = appendName(j.Cleaned, server.Name)
		if err := j.save(a.ConfigDir); err != nil {
			return err
		}
		if err := a.updateControllerHostKeys(ctx, server, []string{j.NewHostKey}, nil); err != nil {
			return fmt.Errorf("%s (added during the rotation): add the new controller host key: %w", server.Name, err)
		}
	}
	return j.save(a.ConfigDir)
}

// proveAddedServersAcceptOldKey is the rollback's check on servers added
// while the new key was already in keys/: they were installed with it and
// may accept nothing else. Each must accept the previous key (it is given it
// if not); false means some may not, and the controller must keep the new
// key.
func (a *App) proveAddedServersAcceptOldKey(ctx context.Context, j *keyRotationJournal, result *KeyRotationError) bool {
	if onDisk, err := readPublicKeyLine(filepath.Join(a.ConfigDir, "keys", j.PrimaryKey+".pub")); err != nil || onDisk != j.NewKey {
		// Not promoted: whatever was installed meanwhile got the previous key.
		return true
	}
	added, err := a.serversAddedDuringRotation(j)
	if err != nil {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "read the server records", Error: err.Error()})
		return false
	}
	direct, reverse, _, conflicts := rotationTargets(a.ConfigDir, a.Config.Crypto, a.Config.DefaultMode, added)
	ok := len(conflicts) == 0
	for _, conflict := range conflicts {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "check a server added during the rotation", Error: conflict})
	}
	oldPrimary := filepath.Join(j.dir(a.ConfigDir), j.PrimaryKey)
	for _, server := range direct {
		err := a.verifyAuthorizedKey(ctx, server, oldPrimary)
		if err != nil {
			if err = a.updateAuthorizedKeysContext(ctx, server, j.newPrimaryPath(a.ConfigDir), []string{j.OldKey}, nil); err == nil {
				err = a.verifyAuthorizedKey(ctx, server, oldPrimary)
			}
		}
		if err != nil {
			ok = false
			result.Failures = append(result.Failures, KeyRotationServerFailure{Server: server.Name, Step: "give the previous controller key to a server added during the rotation", Error: err.Error()})
			continue
		}
		// From here on it is a target like any other: the rollback takes the
		// new key off it again.
		j.Direct = appendName(j.Direct, server.Name)
		j.Staged = appendName(j.Staged, server.Name)
	}
	for _, server := range reverse {
		if err := a.updateControllerHostKeys(ctx, server, []string{j.OldHostKey}, nil); err != nil {
			ok = false
			result.Failures = append(result.Failures, KeyRotationServerFailure{Server: server.Name, Step: "give the previous controller host key to a server added during the rotation", Error: err.Error()})
			continue
		}
		j.Reverse = appendName(j.Reverse, server.Name)
		j.Staged = appendName(j.Staged, server.Name)
	}
	if err := j.save(a.ConfigDir); err != nil {
		result.Failures = append(result.Failures, KeyRotationServerFailure{Server: "controller", Step: "record the rollback in " + keyRotationJournalPath(a.ConfigDir), Error: err.Error()})
	}
	return ok
}

// resealRotationSecrets makes the stored secrets decrypt with the controller
// key now on disk, whichever of the rotation's two keys they are sealed
// under. The caller holds the key-material lock.
func resealRotationSecrets(configDir string, j *keyRotationJournal) error {
	candidates, err := rotationSecretKeys(filepath.Join(configDir, "keys"), j.dir(configDir), j.newDir(configDir))
	if err != nil {
		return err
	}
	defer func() {
		for _, key := range candidates {
			wipe(key)
		}
	}()
	return resealSecretsForKeyOnDisk(configDir, candidates)
}

// rotationSecretKeys derives the secret-encryption key each of dirs would
// give, from the pinned source. A secret key that does not come from a
// controller key (the dedicated secret.key) does not change in a rotation,
// so there is nothing to derive.
func rotationSecretKeys(keysDir string, dirs ...string) ([][]byte, error) {
	pinned, hasPin, err := readPinnedSource(keysDir)
	if err != nil {
		return nil, err
	}
	name, ok := strings.CutPrefix(pinned, "controller:")
	if !hasPin || !ok {
		return nil, nil
	}
	var keys [][]byte
	for _, dir := range dirs {
		if key, ok := controllerSecretKey(dir, name); ok {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// resealSecretsForKeyOnDisk makes the stored secrets decrypt with whichever
// controller key is on disk now. candidates are the keys a record may be
// sealed under instead. Each record is opened under the key on disk or the
// first candidate that opens it, so a store left mixed (a secret written
// between a crash and the resume) is handled too; records not already sealed
// for the key on disk are re-sealed in one atomic write. If any record opens
// under none of them, nothing is written. The caller holds the key-material
// lock.
func resealSecretsForKeyOnDisk(configDir string, candidates [][]byte) error {
	sealed, err := sealedSecretValues(configDir)
	if err != nil || len(sealed) == 0 {
		return err
	}
	onDisk, err := DeriveSecretKey(configDir)
	if err != nil {
		return fmt.Errorf("derive the secret key from the controller key on disk: %w", err)
	}
	defer wipe(onDisk)
	if opensAll(onDisk, sealed) {
		return nil
	}
	return resealSecretsLocked(configDir, onDisk, candidates)
}

// resealSecretsLocked re-seals, under target, every record that target does
// not already open, opening it under the first of sources that does. It is
// SecretStore.Rekey for a caller that already holds the secrets.json lock
// (withKeyMaterialLock): Rekey takes that lock itself, on a second
// descriptor, and would wait for the caller until it timed out. Like Rekey it
// opens everything first and writes once, atomically.
// DUPLICATE: keep in step with SecretStore.Rekey in secret.go.
func resealSecretsLocked(configDir string, target []byte, sources [][]byte) error {
	s := NewSecretStore(configDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return err
	}
	changed := false
	for name, rec := range doc.Secrets {
		if rec.Enc == "" {
			continue // legacy plaintext: sealed by the next ordinary write
		}
		if rec.Enc != secretEncMarker {
			return fmt.Errorf("re-seal secret %q: unsupported encryption format %q", name, rec.Enc)
		}
		if _, err := decryptValue(target, rec.Value); err == nil {
			continue
		}
		var plain string
		opened := false
		for _, key := range sources {
			if plain, err = decryptValue(key, rec.Value); err == nil {
				opened = true
				break
			}
		}
		if !opened {
			return fmt.Errorf("re-seal secret %q: it opens under neither the previous nor the new controller key; nothing was changed", name)
		}
		// A value stays bound to the secret it was sealed for. One moved to
		// another name in the file keeps its own, so reading it is still
		// refused, and it does not stop the rotation. A value from before
		// values were bound gets its record's name.
		enc, err := sealSecretValue(target, sealedForName(name, rec.Value), plain)
		if err != nil {
			return fmt.Errorf("re-seal secret %q: %w", name, err)
		}
		doc.Secrets[name] = secretRecord{Value: enc, Enc: secretEncMarker, Created: rec.Created}
		changed = true
	}
	if !changed {
		return nil
	}
	return s.write(doc)
}

// sealedForName is the name a sealed value is bound to, or record, the name it
// is stored under, for a value that is not bound to one.
func sealedForName(record, value string) string {
	if rest, ok := strings.CutPrefix(value, secretBoundPrefix); ok {
		if i := strings.LastIndexByte(rest, ':'); i >= 0 {
			return rest[:i]
		}
	}
	return record
}

// keyRotationCheckpoints lets a test stop a rotation at a named step, keyed
// by config dir: an error fails the step (and rolls back), a panic stands in
// for the process dying there. Production code never stores anything here.
var keyRotationCheckpoints sync.Map // config dir -> func(step string) error

func (a *App) rotationCheckpoint(step string) error {
	if hook, ok := keyRotationCheckpoints.Load(a.ConfigDir); ok {
		return hook.(func(string) error)(step)
	}
	return nil
}

// Servers left out of a rotation.

// retiredKeyServer is a server a rotation left out because it could not be
// reached. A direct server still accepts only the key that rotation retired,
// which is archived in keys/rotations/<Snapshot>; a reverse server still pins
// the retired host key.
type retiredKeyServer struct {
	Server     string    `json:"server"`
	Reason     string    `json:"reason"`
	SkippedAt  time.Time `json:"skipped_at"`
	Snapshot   string    `json:"snapshot"`
	PrimaryKey string    `json:"primary_key"`
	OldKey     string    `json:"old_key"`
	OldHostKey string    `json:"old_host_key"`
}

// retiredKeyServersPath is data/key-rotation-skipped.json. Like the journal it
// holds public keys only.
func retiredKeyServersPath(configDir string) string {
	return filepath.Join(configDir, "data", "key-rotation-skipped.json")
}

// loadRetiredKeyServers returns the servers still on a retired key. A file it
// cannot trust is an error: it is the only record of who trusts which key.
func loadRetiredKeyServers(configDir string) ([]retiredKeyServer, error) {
	path := retiredKeyServersPath(configDir)
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file inside the controller's own config dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the list of servers left out of a key rotation: %w", err)
	}
	var servers []retiredKeyServer
	if err := json.Unmarshal(data, &servers); err != nil {
		return nil, fmt.Errorf("the list of servers left out of a key rotation, %s, is unreadable: %w", path, err)
	}
	for _, s := range servers {
		if validateSafeName(s.Server) != nil || validateSafeName(s.Snapshot) != nil || !slices.Contains(fleetcrypto.KeyFileNames(), s.PrimaryKey) || s.OldKey == "" {
			return nil, fmt.Errorf("the list of servers left out of a key rotation, %s, has an invalid entry for %q", path, s.Server)
		}
	}
	return servers, nil
}

func saveRetiredKeyServers(configDir string, servers []retiredKeyServer) error {
	path := retiredKeyServersPath(configDir)
	if len(servers) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove the list of servers left out of a key rotation: %w", err)
		}
		return nil
	}
	data, err := json.MarshalIndent(servers, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the list of servers left out of a key rotation: %w", err)
	}
	if err := writeRotationState(path, data); err != nil {
		return fmt.Errorf("write the list of servers left out of a key rotation: %w", err)
	}
	return nil
}

// recordRetiredKeyServers adds the servers j left out. One left out of an
// earlier rotation too then has an entry for each: which of those keys it
// still accepts is known only once it can be reached.
func recordRetiredKeyServers(configDir string, j *keyRotationJournal) error {
	if len(j.Unreachable) == 0 {
		return nil
	}
	servers, err := loadRetiredKeyServers(configDir)
	if err != nil {
		return err
	}
	for _, left := range j.Unreachable {
		if slices.ContainsFunc(servers, func(s retiredKeyServer) bool { return s.Server == left.Server && s.Snapshot == j.Snapshot }) {
			continue
		}
		servers = append(servers, retiredKeyServer{
			Server: left.Server, Reason: left.Error, SkippedAt: j.StartedAt,
			Snapshot: j.Snapshot, PrimaryKey: j.PrimaryKey, OldKey: j.OldKey, OldHostKey: j.OldHostKey,
		})
	}
	return saveRetiredKeyServers(configDir, servers)
}

// retiredKeySnapshots names the archives that hold a key some server still
// accepts; pruning must keep them, so with an error nothing may be pruned.
func retiredKeySnapshots(configDir string) ([]string, error) {
	servers, err := loadRetiredKeyServers(configDir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Snapshot)
	}
	return names, nil
}

// KeyCatchUpResult is what CatchUpKeyRotation did.
type KeyCatchUpResult struct {
	CaughtUp []string `json:"caught_up,omitempty"`
	// Pending servers still trust the retired key, and why.
	Pending []KeyRotationServerFailure `json:"pending,omitempty"`
}

// CatchUpKeyRotation moves the servers a rotation left out
// (KeyRotationOptions.SkipUnreachable) from the key it retired to the current
// one, without rotating again. It does nothing when there are none, and fails
// with ErrKeyRotationBusy while a rotation or migration runs.
func (a *App) CatchUpKeyRotation(ctx context.Context) (KeyCatchUpResult, error) {
	if retired, err := loadRetiredKeyServers(a.ConfigDir); err != nil || len(retired) == 0 {
		return KeyCatchUpResult{}, err
	}
	release, err := acquireKeyRotationLock(a.ConfigDir)
	if err != nil {
		return KeyCatchUpResult{}, err
	}
	defer release()
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyCatchUpResult{}, err
	}
	if KeyRotationInterrupted(a.ConfigDir) {
		return KeyCatchUpResult{}, fmt.Errorf("%w; run `fleet key rotate` first to finish that rotation or roll it back", ErrKeyRotationInterrupted)
	}
	servers, err := a.ListServersStrict()
	if err != nil {
		return KeyCatchUpResult{}, err
	}
	caughtUp, pending, err := a.catchUpRetiredKeyServers(ctx, servers)
	return KeyCatchUpResult{CaughtUp: caughtUp, Pending: pending}, err
}

// catchUpRetiredKeyServers moves every recorded server it can reach to the
// current key and forgets it. The caller holds the key-migration lock and no
// rotation is unfinished.
func (a *App) catchUpRetiredKeyServers(ctx context.Context, servers []ServerRecord) (caughtUp []string, pending []KeyRotationServerFailure, err error) {
	retired, err := loadRetiredKeyServers(a.ConfigDir)
	if err != nil || len(retired) == 0 {
		return nil, nil, err
	}
	direct, reverse, _, _ := rotationTargets(a.ConfigDir, a.Config.Crypto, a.Config.DefaultMode, servers)
	find := func(list []ServerRecord, name string) (ServerRecord, bool) {
		i := slices.IndexFunc(list, func(s ServerRecord) bool { return s.Name == name })
		if i < 0 {
			return ServerRecord{}, false
		}
		return list[i], true
	}
	var left []retiredKeyServer
	var names []string
	for _, entry := range retired {
		names = appendName(names, entry.Server)
	}
	for _, name := range names {
		entries := slices.DeleteFunc(slices.Clone(retired), func(e retiredKeyServer) bool { return e.Server != name })
		var step string
		var stepErr error
		if server, ok := find(direct, name); ok {
			step, stepErr = "move it from the retired controller key to the current one", a.catchUpDirectServer(ctx, server, entries)
		} else if _, ok := find(reverse, name); ok {
			// A connected agent has accepted the current host key.
			step = "it still pins the retired controller host key; re-enrol its agent"
			var reason string
			if reason, stepErr = a.probeReverseServer(ctx, name); stepErr == nil && reason != "" {
				stepErr = errors.New(reason)
			}
		} else {
			// Removed from the fleet, or given a key of its own.
			continue
		}
		if stepErr != nil {
			left = append(left, entries...)
			pending = append(pending, KeyRotationServerFailure{Server: name, Step: step, Error: stepErr.Error()})
			continue
		}
		caughtUp = append(caughtUp, name)
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "key.rotate.catch_up",
			Target:   name,
			Operator: a.operator(),
			Details:  fmt.Sprintf("retired_key_snapshot=%s skipped_at=%s", entries[0].Snapshot, entries[0].SkippedAt.Format(time.RFC3339)),
		})
	}
	if len(left) != len(retired) {
		if err := saveRetiredKeyServers(a.ConfigDir, left); err != nil {
			return caughtUp, pending, err
		}
	}
	return caughtUp, pending, nil
}

// catchUpDirectServer gives a direct server the current key, logging in with
// whichever archived key of entries it still accepts, and then takes those
// retired keys off it.
func (a *App) catchUpDirectServer(ctx context.Context, server ServerRecord, entries []retiredKeyServer) error {
	keysDir := filepath.Join(a.ConfigDir, "keys")
	current := filepath.Join(keysDir, a.Config.Crypto.PrimaryKey)
	if err := a.acceptsControllerKey(ctx, server, current); err != nil {
		currentPublic, readErr := readPublicKeyLine(current + ".pub")
		if readErr != nil {
			return readErr
		}
		for _, entry := range entries {
			archived := filepath.Join(keysDir, "rotations", entry.Snapshot, entry.PrimaryKey)
			if err = a.updateAuthorizedKeysContext(ctx, server, archived, []string{currentPublic}, nil); err == nil {
				break
			}
		}
		if err != nil {
			return err
		}
		if err := a.acceptsControllerKey(ctx, server, current); err != nil {
			return fmt.Errorf("log in with the current controller key: %w", err)
		}
	}
	retired := make([]string, 0, len(entries))
	for _, entry := range entries {
		retired = append(retired, entry.OldKey)
	}
	if err := a.updateAuthorizedKeysContext(ctx, server, current, nil, retired); err != nil {
		return fmt.Errorf("remove the retired controller key: %w", err)
	}
	return nil
}

// probeReverseServer reports why a reverse-mode server cannot be reached, or
// "" when its agent is connected. An error means the daemon that holds the
// connections did not answer, which says nothing about the server.
func (a *App) probeReverseServer(ctx context.Context, name string) (string, error) {
	const notConnected = "its agent is not connected"
	if a.ReverseStatusLookup != nil {
		status, err := a.ReverseStatusLookup(name)
		switch {
		case err != nil:
			return err.Error(), nil
		case !status.Connected:
			return notConnected, nil
		}
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	resp, _, err := a.controlExchange(ctx, controlRequestSpec{kind: controlTypeStatus, server: name})
	switch {
	case err != nil:
		return "", err
	case resp.Error != nil:
		return resp.Error.Code + ": " + resp.Error.Message, nil
	case resp.Status == nil || !resp.Status.Connected:
		return notConnected, nil
	}
	return "", nil
}

// dropUnreachableTargets leaves out of the rotation every server it cannot
// reach with the key in use now, besides those in known, and returns why for
// each. Nothing has been sent to a server left out, so it trusts exactly the
// key it trusted before. It refuses when no server at all can be reached:
// then the controller's own network (or its daemon) is the likely cause.
func (a *App) dropUnreachableTargets(ctx context.Context, direct, reverse []ServerRecord, known []KeyRotationServerFailure) (keptDirect, keptReverse []ServerRecord, unreachable []KeyRotationServerFailure, err error) {
	unreachable = slices.Clone(known)
	skip := serverFailureNames(known)
	reasons := make([]string, len(direct))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, server := range direct {
		if slices.Contains(skip, server.Name) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := a.acceptsControllerKey(ctx, server, a.serverPrivateKeyPath(server)); err != nil {
				reasons[i] = err.Error()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	leaveOut := func(server ServerRecord, reason string) {
		unreachable = append(unreachable, KeyRotationServerFailure{Server: server.Name, Step: "reach the server before the rotation", Error: reason})
	}
	for i, server := range direct {
		switch {
		case slices.Contains(skip, server.Name):
		case reasons[i] != "":
			leaveOut(server, reasons[i])
		default:
			keptDirect = append(keptDirect, server)
		}
	}
	for _, server := range reverse {
		if slices.Contains(skip, server.Name) {
			continue
		}
		reason, err := a.probeReverseServer(ctx, server.Name)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("check which reverse-mode servers are connected (nothing was changed): %w", err)
		}
		if reason != "" {
			leaveOut(server, reason)
			continue
		}
		keptReverse = append(keptReverse, server)
	}
	if len(unreachable) > 0 && len(keptDirect) == 0 && len(keptReverse) == 0 {
		return nil, nil, nil, fmt.Errorf("no server could be reached, so the controller key was not rotated and nothing was changed: %s", describeServerFailures(unreachable))
	}
	return keptDirect, keptReverse, unreachable, nil
}

// The rotation journal.

const (
	keyRotationJournalVersion = 1
	rotationNewKeyDir         = "new"

	rotationPhaseStaging     = "staging"
	rotationPhasePromoting   = "promoting"
	rotationPhasePromoted    = "promoted"
	rotationPhaseRollingBack = "rolling-back"
)

// keyRotationJournal is data/key-rotation.json: where a rotation is, and
// which servers may hold which key. It holds public keys only; the private
// keys stay in the snapshot directory keys/rotations/<Snapshot>.
type keyRotationJournal struct {
	Version    int       `json:"version"`
	Phase      string    `json:"phase"`
	StartedAt  time.Time `json:"started_at"`
	Snapshot   string    `json:"snapshot"`
	Algorithm  string    `json:"algorithm"`
	PrimaryKey string    `json:"primary_key"`
	HostKey    string    `json:"host_key"`
	OldKey     string    `json:"old_key"`
	NewKey     string    `json:"new_key"`
	OldHostKey string    `json:"old_host_key"`
	NewHostKey string    `json:"new_host_key"`
	Direct     []string  `json:"direct,omitempty"`
	Reverse    []string  `json:"reverse,omitempty"`
	Skipped    []string  `json:"skipped,omitempty"`
	Archived   []string  `json:"archived,omitempty"`
	// Staged servers may accept the new key; Cleaned ones may no longer
	// accept the previous one. A server is added before it is asked.
	Staged   []string `json:"staged,omitempty"`
	Cleaned  []string `json:"cleaned,omitempty"`
	Verified []string `json:"verified,omitempty"`
	// Unreachable servers were left out (KeyRotationOptions.SkipUnreachable).
	Unreachable []KeyRotationServerFailure `json:"unreachable,omitempty"`
	// Cause is why a rollback started.
	Cause string `json:"cause,omitempty"`
}

func keyRotationJournalPath(configDir string) string {
	return filepath.Join(configDir, "data", "key-rotation.json")
}

func (j *keyRotationJournal) dir(configDir string) string {
	return filepath.Join(configDir, "keys", "rotations", j.Snapshot)
}

func (j *keyRotationJournal) newDir(configDir string) string {
	return filepath.Join(j.dir(configDir), rotationNewKeyDir)
}

func (j *keyRotationJournal) newPrimaryPath(configDir string) string {
	return filepath.Join(j.newDir(configDir), j.PrimaryKey)
}

func (j *keyRotationJournal) save(configDir string) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("encode key rotation journal: %w", err)
	}
	if err := writeRotationState(keyRotationJournalPath(configDir), data); err != nil {
		return fmt.Errorf("write key rotation journal: %w", err)
	}
	return nil
}

// writeRotationState replaces path with data, durably and all at once.
func writeRotationState(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".key-rotation-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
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
	return fsx.Replace(tmpPath, path)
}

// loadKeyRotationJournal returns the journal, or nil when no rotation is
// unfinished. A journal it cannot trust is an error, never ignored: it may
// be the only record of a key some server accepts.
func loadKeyRotationJournal(configDir string) (*keyRotationJournal, error) {
	path := keyRotationJournalPath(configDir)
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file inside the controller's own config dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read key rotation journal: %w", err)
	}
	var j keyRotationJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("key rotation journal %s is unreadable (%v); an earlier rotation did not finish and its keys are in %s", path, err, filepath.Join(configDir, "keys", "rotations"))
	}
	switch {
	case j.Version != keyRotationJournalVersion:
		return nil, fmt.Errorf("key rotation journal %s has version %d, which this release cannot finish", path, j.Version)
	case !slices.Contains([]string{rotationPhaseStaging, rotationPhasePromoting, rotationPhasePromoted, rotationPhaseRollingBack}, j.Phase):
		return nil, fmt.Errorf("key rotation journal %s has an unknown phase %q", path, j.Phase)
	case validateSafeName(j.Snapshot) != nil || !slices.Contains(fleetcrypto.KeyFileNames(), j.PrimaryKey) || !slices.Contains(fleetcrypto.KeyFileNames(), j.HostKey):
		return nil, fmt.Errorf("key rotation journal %s names an invalid snapshot or key file", path)
	case j.OldKey == "" || j.NewKey == "" || j.OldHostKey == "" || j.NewHostKey == "":
		return nil, fmt.Errorf("key rotation journal %s is missing a key", path)
	}
	return &j, nil
}

func removeKeyRotationJournal(configDir string) error {
	if err := os.Remove(keyRotationJournalPath(configDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove key rotation journal: %w", err)
	}
	return nil
}

func appendName(names []string, name string) []string {
	if slices.Contains(names, name) {
		return names
	}
	return append(names, name)
}

func removeName(names []string, name string) []string {
	return slices.DeleteFunc(names, func(n string) bool { return n == name })
}

// newRotationSnapshot creates keys/rotations/<UTC timestamp>, adding a
// suffix if a directory of that name already exists, so two rotations never
// share one.
func newRotationSnapshot(root string) (name, dir string, err error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	base := time.Now().UTC().Format("2006-01-02-150405")
	for i := 0; i < 100; i++ {
		name = base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		dir = filepath.Join(root, name)
		err = os.Mkdir(dir, 0o700)
		if err == nil {
			return name, dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("create key rotation snapshot under %s: %w", root, err)
}

func unsupportedRotationServers(servers []ServerRecord) []string {
	var unsupported []string
	for _, server := range servers {
		switch server.Mode {
		case "", transport.ModeDirect, transport.ModeReverse, transport.ModePerNode:
			// per-server mode is resolved to direct or reverse in rotationTargets
		default:
			unsupported = append(unsupported, server.Name)
		}
	}
	slices.Sort(unsupported)
	return unsupported
}

// rotationTargets splits the servers into direct and reverse targets and
// the direct servers that log in with a key of their own (skipped). A server
// whose key path is one of the controller key files the rotation replaces,
// under any spelling, is a target if that file is the primary key and a
// conflict otherwise: skipping it would leave it on a key that is about to be
// replaced. Files are compared by identity, not by how the path is written.
func rotationTargets(configDir string, cc CryptoConfig, defaultMode transport.Mode, servers []ServerRecord) (direct, reverse []ServerRecord, skipped, conflicts []string) {
	keysDir := filepath.Join(configDir, "keys")
	primaryPath := filepath.Join(keysDir, cc.PrimaryKey)
	replaced := rotatedKeyFiles(cc)
	for _, server := range servers {
		mode := server.Mode
		if mode == "" || mode == transport.ModePerNode {
			mode = defaultMode
			if mode == "" || mode == transport.ModePerNode {
				mode = transport.ModeDirect
			}
		}
		// The caller dials the record it gets back, so it carries the mode the
		// server really uses.
		server.Mode = mode
		switch mode {
		case transport.ModeDirect:
			if server.KeyPath == "" {
				direct = append(direct, server)
				continue
			}
			name, same := controllerKeyFileFor(server.KeyPath, keysDir, replaced)
			switch {
			case !same:
				skipped = append(skipped, server.Name)
			case name == cc.PrimaryKey && sameResolvedPath(server.KeyPath, primaryPath):
				direct = append(direct, server)
			case name == cc.PrimaryKey:
				conflicts = append(conflicts, fmt.Sprintf("server %s logs in with %s, a second name (hard link or copy in place) for the controller key %s; a rotation replaces %s and would leave that name on the previous key, which is then removed from the server; point the server at %s or give it a key of its own, then rotate", server.Name, server.KeyPath, primaryPath, primaryPath, primaryPath))
			default:
				conflicts = append(conflicts, fmt.Sprintf("server %s logs in with %s, which is the controller key file %s that a rotation replaces, but only the primary key %s is rolled out to servers; point the server at %s or give it a key of its own, then rotate", server.Name, server.KeyPath, filepath.Join(keysDir, name), primaryPath, primaryPath))
			}
		case transport.ModeReverse:
			reverse = append(reverse, server)
		}
	}
	slices.Sort(skipped)
	return direct, reverse, skipped, conflicts
}

// rotatedKeyFiles lists the controller private-key files a rotation of cc
// replaces.
func rotatedKeyFiles(cc CryptoConfig) []string {
	if host := cc.hostKeyName(); host != cc.PrimaryKey {
		return []string{cc.PrimaryKey, host}
	}
	return fleetcrypto.Algorithm(cc.Algorithm).KeyFiles()
}

// controllerKeyFileFor reports which of names (files in keysDir) is the same
// file as keyPath, followed through symlinks. A path that cannot be read is
// not a controller key file: the server could not log in with it anyway.
func controllerKeyFileFor(keyPath, keysDir string, names []string) (string, bool) {
	info, err := os.Stat(keyPath)
	if err != nil {
		return "", false
	}
	for _, name := range names {
		candidate, err := os.Stat(filepath.Join(keysDir, name))
		if err == nil && os.SameFile(info, candidate) {
			return name, true
		}
	}
	return "", false
}

// sameResolvedPath reports whether a and b name the same directory entry
// once made absolute and followed through symlinks. A hard link has its own
// entry, and a rotation, which replaces the entry, leaves it behind.
func sameResolvedPath(a, b string) bool {
	resolve := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
		return filepath.Clean(p)
	}
	return resolve(a) == resolve(b)
}

// keyRotationRetention is the number of most-recent rotation snapshots kept under
// keys/rotations/. Older snapshots are pruned after a successful rotation. The
// bound is small but leaves enough history for a rollback to a recent key while
// preventing every historical controller key (and its HKDF-derived secret key)
// from accumulating on disk forever.
const keyRotationRetention = 5

// pruneOldRotations removes all but the newest `keep` snapshot directories under
// rotationsRoot, returning the paths it removed. Snapshot dirs are named with a
// UTC timestamp (2006-01-02-150405) so a lexicographic sort is chronological;
// the newest `keep` are retained. Non-directory entries and any name that is not
// a plausible snapshot are left untouched. It is best-effort: the first removal
// error is returned, but earlier successful removals still count. A missing
// rotationsRoot is not an error (nothing to prune).
//
// A snapshot named in protect is never removed.
func pruneOldRotations(rotationsRoot string, keep int, protect ...string) ([]string, error) {
	if keep < 1 {
		keep = 1
	}
	entries, err := os.ReadDir(rotationsRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return nil, nil
	}
	// Sort ascending (oldest first); the timestamp name makes this chronological.
	slices.Sort(names)
	toRemove := names[:len(names)-keep]
	var removed []string
	var firstErr error
	for _, name := range toRemove {
		if slices.Contains(protect, name) {
			continue
		}
		dir := filepath.Join(rotationsRoot, name)
		if err := os.RemoveAll(dir); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed = append(removed, dir)
	}
	return removed, firstErr
}

var controllerKeyFileNames = []string{
	fleetcrypto.KeyFileMLDSA44Ed25519, fleetcrypto.KeyFileMLDSA44Ed25519 + ".pub",
	fleetcrypto.KeyFileEd25519, fleetcrypto.KeyFileEd25519 + ".pub",
	fleetcrypto.KeyFileRSA4096, fleetcrypto.KeyFileRSA4096 + ".pub",
}

func copyControllerKeyFile(sourceDir, targetDir, name string) (bool, error) {
	source := filepath.Join(sourceDir, name)
	info, err := os.Lstat(source)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, fmt.Errorf("refusing non-regular or symlink controller key %q", source)
	}
	target := filepath.Join(targetDir, name)
	if err := CopyLocalFileAtomic(source, target, info.Mode().Perm()); err != nil {
		return false, err
	}
	// The time says since when the key is in use. Only people read it.
	_ = os.Chtimes(target, time.Time{}, info.ModTime())
	return true, nil
}

func archiveKeyFiles(sourceDir, rotationDir string) ([]string, error) {
	var archived []string
	for _, name := range controllerKeyFileNames {
		copied, err := copyControllerKeyFile(sourceDir, rotationDir, name)
		if err != nil {
			return nil, err
		}
		if copied {
			archived = append(archived, filepath.Join(rotationDir, name))
		}
	}
	slices.Sort(archived)
	return archived, nil
}

func restoreActiveKeyFiles(rotationDir, targetDir string) error {
	for _, name := range controllerKeyFileNames {
		if _, err := copyControllerKeyFile(rotationDir, targetDir, name); err != nil {
			return err
		}
	}
	return nil
}

func readPublicKeyLine(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path names fixed controller public key material selected by rotation logic
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// verifyAuthorizedKey proves that the server lets the controller in with
// exactly this key, within keyMigrationCallTimeout.
func (a *App) verifyAuthorizedKey(ctx context.Context, server ServerRecord, privateKeyPath string) error {
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	session, _, err := a.openDirectSessionWithKeyContext(ctx, server, privateKeyPath, false)
	if err != nil {
		return err
	}
	return session.Close()
}

// updateControllerHostKeys changes which controller host keys a reverse-mode
// agent pins, within keyMigrationCallTimeout.
func (a *App) updateControllerHostKeys(ctx context.Context, server ServerRecord, addKeys, removeKeys []string) error {
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	response, err := a.callRPCContext(ctx, server, proto.Envelope{
		Action: "auth.update_controller_host_keys",
		Payload: proto.ControllerKnownHostsPayload{
			AddKeys:    addKeys,
			RemoveKeys: removeKeys,
		},
	})
	if err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}
	_, err = proto.DecodePayload[proto.ControllerKnownHostsResult](response.Payload)
	return err
}

func (a *App) verifyReverseReconnect(ctx context.Context, server ServerRecord) error {
	status, err := a.reverseStatus(server.Name)
	if err != nil {
		return err
	}
	if err := a.reverseDisconnect(server.Name); err != nil {
		return err
	}

	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		current, err := a.reverseStatus(server.Name)
		if err == nil && current.Connected && current.ConnectedAt.After(status.ConnectedAt) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: wait for the agent to reconnect on the new controller host key: %w", server.Name, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}

	return fmt.Errorf("reverse session for %q did not reconnect after controller host key rotation", server.Name)
}
