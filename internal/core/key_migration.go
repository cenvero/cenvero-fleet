// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// Moving an existing controller to the hybrid post-quantum key.
//
// This is deliberately NOT RotateKeys. A rotation replaces a key with another
// of the same type under the same file name, and removes the old one from
// every agent; it has no journal, so an interruption leaves it to its
// rollback. A migration changes the key TYPE, and some agents may be too old
// to read the new type at all. So it only ever adds:
//
//   - the new key is generated next to the old one, which stays on disk and
//     keeps its other jobs (reverse-mode host key, secret-encryption source);
//   - the controller offers both keys, new first, to every direct-mode agent;
//   - the new public key is added to an agent only when a session opened with
//     the old key has just reported proto.CapabilityAuthMLDSA44Ed25519, and
//     the old key is left authorized there;
//   - nothing records progress, because none is needed: a server is done when
//     it accepts a login with the new key alone, which is asked of the server
//     itself, so re-running the command resumes wherever it stopped.
//
// The old key is retired automatically, and only by proof: when a run finds
// every server done (every server record readable, every direct-mode server
// that uses the controller key accepting a login with the new key alone), it
// removes the old key from those servers' authorized keys and stops offering
// it (retirePreviousControllerKeyLocked, which checks every server once more
// before it removes anything). A run that leaves servers pending retires
// nothing; a later run finishes the job once the last one is migrated:
// `fleet key migrate` again, or the background helper, whose "key-migration"
// task continues an unfinished migration every hour (ContinueKeyMigration).
// The old key FILE is never deleted: it stays the reverse-mode host key and
// the source of the secret-encryption key (keys/secret.keysource names it).
// Runs are serialised across processes by data/key-migration.lock.

// ErrKeyMigrationBusy reports that another process holds the key-migration
// lock.
var ErrKeyMigrationBusy = errors.New("another key migration run is in progress (the background helper may be continuing the migration); run this again when it has finished")

// ErrKeyRotationInterrupted reports that a key migration or retirement was
// refused because a `fleet key rotate` run did not finish: data/
// key-rotation.json still records it. A migration started now would move the
// very key files the rotation restores or promotes, and the rotation could
// then not be finished or rolled back (it fails closed when the key
// configuration changed since it started). Everything that sets
// previous_primary_key (a migration's start, adjust-init's switch to the
// post-quantum key, an agent install's classical bridge key) refuses with it
// too.
var ErrKeyRotationInterrupted = errors.New("an earlier `fleet key rotate` did not finish (data/key-rotation.json records it)")

// refuseDuringInterruptedRotation is the check every migration and
// retirement run makes once it holds the key-migration lock (a rotation in
// progress holds the same lock, so the journal seen here is one that was left
// behind). cc is the crypto config as it is on disk now.
func refuseDuringInterruptedRotation(configDir string, cc CryptoConfig) error {
	if !KeyRotationInterrupted(configDir) {
		return nil
	}
	if blocker := interruptedRotationBlocker(configDir, cc); blocker != nil {
		// `fleet key rotate` cannot resume it either; its error says how to
		// repair this by hand.
		return fmt.Errorf("%w, and `fleet key rotate` cannot finish or roll it back either, so the key migration was not started or continued and nothing was changed: %v", ErrKeyRotationInterrupted, blocker)
	}
	return fmt.Errorf("%w, so the key migration was not started or continued and nothing was changed; run `fleet key rotate` first to finish that rotation or roll it back, then run this again", ErrKeyRotationInterrupted)
}

// errRefusedDuringInterruptedRotation is the refusal of a change that would
// set previous_primary_key (what) while a rotation is unfinished: the
// rotation could then no longer be finished or rolled back. The caller holds
// the key-migration lock, so no rotation is running.
func errRefusedDuringInterruptedRotation(configDir, what string) error {
	if !KeyRotationInterrupted(configDir) {
		return nil
	}
	return fmt.Errorf("%s was refused and nothing was changed: %w; run `fleet key rotate` first to finish that rotation or roll it back, then try again", what, ErrKeyRotationInterrupted)
}

// keyMigrationLockPath serialises every change to which controller keys are
// configured and authorized, across processes: migration and retirement runs
// (the CLI, adjust-init's rollout, the background helper), adjust-init's own
// key switch and config save, and agent installs (which decide the keys a new
// agent authorizes).
func keyMigrationLockPath(configDir string) string {
	return filepath.Join(configDir, "data", "key-migration.lock")
}

// acquireKeyMigrationLock takes the key-migration lock without waiting, or
// fails with ErrKeyMigrationBusy.
func acquireKeyMigrationLock(configDir string) (func(), error) {
	path := keyMigrationLockPath(configDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return nil, fmt.Errorf("open key migration lock: %w", err)
	}
	acquired, err := fsx.TryLock(file)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("acquire key migration lock: %w", err)
	}
	if !acquired {
		_ = file.Close()
		return nil, ErrKeyMigrationBusy
	}
	return func() { _ = fsx.Unlock(file) }, nil
}

// keyMigrationLockWait bounds how long acquireKeyMigrationLockWait waits for
// a run that holds the lock. Tests shorten it.
var keyMigrationLockWait = 2 * time.Minute

// acquireKeyMigrationLockWait takes the key-migration lock, waiting (up to
// keyMigrationLockWait, or until ctx ends) for a run that holds it. It is for
// callers that only need the lock briefly, or that an operator would rather
// see wait than fail: adjust-init saving its answers, an agent install.
func acquireKeyMigrationLockWait(ctx context.Context, configDir string) (func(), error) {
	deadline := time.Now().Add(keyMigrationLockWait)
	for {
		release, err := acquireKeyMigrationLock(configDir)
		if !errors.Is(err, ErrKeyMigrationBusy) || !time.Now().Before(deadline) {
			return release, err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("%w (%v)", ErrKeyMigrationBusy, ctx.Err())
		case <-timer.C:
		}
	}
}

// keyMigrationCallTimeout bounds every exchange a migration or retirement run
// has with one server: a login check, a hello, an authorized-keys change. An
// agent that accepts the connection and then never answers must not hold the
// key-migration lock (and with it every later run) indefinitely. Tests
// shorten it.
var keyMigrationCallTimeout = time.Minute

// reloadCryptoConfig replaces a.Config.Crypto with what config.toml says now:
// another process may have moved the migration on since this App was opened.
// Callers hold the key-migration lock.
func (a *App) reloadCryptoConfig() error {
	cfg, err := LoadConfig(ConfigPath(a.ConfigDir))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	a.Config.Crypto = cfg.Crypto
	return nil
}

// saveCryptoConfig applies mutate to the crypto section of config.toml as it
// is on disk now, saves it, and adopts the result, so a migration run never
// writes back a stale copy of the rest of the config. Callers hold the
// key-migration lock.
func (a *App) saveCryptoConfig(mutate func(*Config) error) error {
	path := ConfigPath(a.ConfigDir)
	cfg, err := LoadConfig(path)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := mutate(&cfg); err != nil {
		return err
	}
	if err := SaveConfig(path, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	a.Config.Crypto = cfg.Crypto
	return nil
}

// KeyMigrationInProgress reports whether a move to the post-quantum key has
// started and the previous key is not retired yet.
func KeyMigrationInProgress(c CryptoConfig) bool {
	return c.PostQuantumKey() && c.PreviousPrimaryKey != ""
}

// KeyMigrationFailure is one server the migration could not finish, and why.
type KeyMigrationFailure struct {
	Server string `json:"server"`
	Error  string `json:"error"`
}

type KeyMigrationResult struct {
	Algorithm    string `json:"algorithm"`
	PrimaryKey   string `json:"primary_key"`
	PreviousKey  string `json:"previous_key,omitempty"`
	KeyGenerated bool   `json:"key_generated"`
	// Migrated servers were given the new key by this run; AlreadyMigrated
	// ones accepted it before the run touched them.
	Migrated        []string `json:"migrated,omitempty"`
	AlreadyMigrated []string `json:"already_migrated,omitempty"`
	// PendingAgentUpdate servers run an agent too old to read the new key
	// type. They were not changed and keep working on the previous key.
	PendingAgentUpdate []string `json:"pending_agent_update,omitempty"`
	// Failed servers could not be reached or refused the change; they too
	// stay on the previous key.
	Failed []KeyMigrationFailure `json:"failed,omitempty"`
	// OwnKey servers have their own key_path and are never touched.
	OwnKey []string `json:"own_key,omitempty"`
	// ReverseUnchanged servers dial the controller. They authenticate it by
	// its host key, which stays as it is, so there is nothing to move.
	ReverseUnchanged []string `json:"reverse_unchanged,omitempty"`
	// OldKeyRemoved servers had the previous key taken out of their
	// authorized keys by this run's retirement step.
	OldKeyRemoved []string `json:"old_key_removed,omitempty"`
	// Complete is true when no server depends on the previous key any more.
	Complete bool `json:"complete"`
	// OldKeyRetired is true once the previous key has been removed from the
	// agents and is no longer offered. A run that finds the migration
	// complete retires it by itself.
	OldKeyRetired bool `json:"old_key_retired"`
	// RetireError says why a complete migration's previous key could not be
	// retired by this run; the next run tries again.
	RetireError string `json:"retire_error,omitempty"`
}

// resolvedServerMode is the transport a server record actually uses.
func (a *App) resolvedServerMode(server ServerRecord) transport.Mode {
	mode := server.Mode
	if mode == "" || mode == transport.ModePerNode {
		mode = a.Config.DefaultMode
		if mode == "" || mode == transport.ModePerNode {
			mode = transport.ModeDirect
		}
	}
	return mode
}

// acceptsControllerKey asks a direct-mode server whether it lets the
// controller in with exactly this key. It is a question, not a health check:
// "no" is an expected answer for a server that has not been given the key
// yet. So, unlike openDirectSession, it records nothing — a refusal must not
// mark a working server unreachable.
func (a *App) acceptsControllerKey(ctx context.Context, server ServerRecord, keyPath string) error {
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	session, err := transport.Connector{
		Mode:               transport.ModeDirect,
		Username:           server.User,
		PrivateKeyPath:     keyPath,
		KnownHostsPath:     a.Config.Crypto.KnownHostsPath,
		NetworkDialContext: a.NetworkDialContext,
	}.DialContext(ctx, transport.ServerTarget{
		Name:    server.Name,
		Address: server.Address,
		Port:    server.Port,
		Mode:    transport.ModeDirect,
		User:    server.User,
	})
	if err != nil {
		return err
	}
	return session.Close()
}

// helloWithKey opens a session authenticated with exactly keyPath and returns
// the agent's hello, within keyMigrationCallTimeout.
func (a *App) helloWithKey(ctx context.Context, server ServerRecord, keyPath string) (proto.HelloPayload, error) {
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	session, hello, err := a.openDirectSessionWithKeyContext(ctx, server, keyPath, false)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	_ = session.Close()
	return hello, nil
}

// updateAuthorizedKeysContext is updateAuthorizedKeys bounded by ctx and by
// keyMigrationCallTimeout: the session is opened and the auth.update_keys
// call is answered within it, or the call fails.
func (a *App) updateAuthorizedKeysContext(ctx context.Context, server ServerRecord, privateKeyPath string, addKeys, removeKeys []string) error {
	ctx, cancel := context.WithTimeout(ctx, keyMigrationCallTimeout)
	defer cancel()
	session, _, err := a.openDirectSessionWithKeyContext(ctx, server, privateKeyPath, false)
	if err != nil {
		return err
	}
	defer session.Close()
	response, err := session.Call(ctx, proto.Envelope{
		Action: "auth.update_keys",
		Payload: proto.AuthorizedKeysPayload{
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
	_, err = proto.DecodePayload[proto.AuthorizedKeysResult](response.Payload)
	return err
}

// usesControllerKey reports whether a direct-mode server authenticates the
// controller with the controller's own key, as opposed to a key of its own.
// A key_path that merely names the old or new default key counts, however it
// is spelled (another path to the same file, a link, a copy of the key): such
// a server would otherwise be left on the previous key for good, and cut off
// the day that key is retired or rotated.
func usesControllerKey(server ServerRecord, newKeyPath, oldKeyPath string) bool {
	return server.KeyPath == "" || sameControllerKey(server.KeyPath, newKeyPath) || sameControllerKey(server.KeyPath, oldKeyPath)
}

// dropPreviousKeyPath clears a key_path that names the previous default key,
// once the server accepts the new one, so the server follows the controller's
// primary key (and its fallback) like every other.
func (a *App) dropPreviousKeyPath(server ServerRecord, oldKeyPath string) error {
	if server.KeyPath == "" || !sameControllerKey(server.KeyPath, oldKeyPath) {
		return nil
	}
	pinned := server.KeyPath
	return a.updateExistingServer(server.Name, func(s *ServerRecord) bool {
		if s.KeyPath != pinned {
			return false
		}
		s.KeyPath = ""
		return true
	})
}

// MigrateToPostQuantumKey moves the controller to the hybrid post-quantum key,
// rolls the new key out to every direct-mode agent able to take it, and
// retires the previous key once every server has the new one. Progress lines
// go to progress (nil for none). It is safe to interrupt and safe to repeat:
// see the comment at the top of this file.
func (a *App) MigrateToPostQuantumKey(progress io.Writer) (KeyMigrationResult, error) {
	return a.MigrateToPostQuantumKeyContext(context.Background(), progress)
}

// MigrateToPostQuantumKeyContext is MigrateToPostQuantumKey stopped by ctx:
// the servers not yet checked when it ends count as pending, so nothing is
// retired. Every exchange with a server is bounded on its own as well.
func (a *App) MigrateToPostQuantumKeyContext(ctx context.Context, progress io.Writer) (KeyMigrationResult, error) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		return KeyMigrationResult{}, errors.New("this build cannot use ssh-mldsa44-ed25519 keys (it needs Go 1.27 or newer, outside FIPS 140 mode)")
	}
	release, err := acquireKeyMigrationLock(a.ConfigDir)
	if err != nil {
		return KeyMigrationResult{}, err
	}
	defer release()
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyMigrationResult{}, err
	}
	return a.migrateToPostQuantumKeyLocked(ctx, progress, "cli", true)
}

// ContinueKeyMigration is the background helper's half of a migration: when
// a move to the post-quantum key is in progress it runs the rollout again
// (bringing in servers whose agents were updated since) and, once every
// server has the new key, retires the previous one. It never starts a
// migration, and it does nothing (ran is false) while another run holds the
// lock. When ctx ends, the servers not yet checked count as pending (so
// nothing is retired) and the run stops early; a call in flight is cut off
// then too, and no single exchange with a server outlasts
// keyMigrationCallTimeout.
func (a *App) ContinueKeyMigration(ctx context.Context, progress io.Writer) (result KeyMigrationResult, ran bool, err error) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		return KeyMigrationResult{}, false, nil
	}
	release, err := acquireKeyMigrationLock(a.ConfigDir)
	if errors.Is(err, ErrKeyMigrationBusy) {
		return KeyMigrationResult{}, false, nil
	}
	if err != nil {
		return KeyMigrationResult{}, false, err
	}
	defer release()
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyMigrationResult{}, false, err
	}
	if !KeyMigrationInProgress(a.Config.Crypto) {
		return KeyMigrationResult{}, false, nil
	}
	result, err = a.migrateToPostQuantumKeyLocked(ctx, progress, "helper", false)
	return result, true, err
}

// migrateToPostQuantumKeyLocked is one migration run; the caller holds the
// key-migration lock. start allows it to begin a migration on a classical
// controller (generate the key and switch the config to it).
func (a *App) migrateToPostQuantumKeyLocked(ctx context.Context, progress io.Writer, trigger string, start bool) (KeyMigrationResult, error) {
	if err := refuseDuringInterruptedRotation(a.ConfigDir, a.Config.Crypto); err != nil {
		return KeyMigrationResult{}, err
	}
	if progress == nil {
		progress = io.Discard
	}
	say := func(format string, args ...any) { fmt.Fprintf(progress, format+"\n", args...) }
	operator := a.operator()
	if trigger == "helper" {
		operator = "system"
	}

	// Every record counts. A record that cannot be read is a server this run
	// cannot reach or check, so it is reported as failed and keeps the
	// migration from being complete: it may well still need the previous key.
	servers, unreadable, err := a.ListServerRecords()
	if err != nil {
		return KeyMigrationResult{}, err
	}

	result := KeyMigrationResult{}
	if !a.Config.Crypto.PostQuantumKey() {
		if !start {
			return KeyMigrationResult{}, errors.New("no move to the post-quantum key is in progress")
		}
		var generated bool
		if err := a.saveCryptoConfig(func(cfg *Config) error {
			var err error
			generated, err = preparePostQuantumKey(a.ConfigDir, cfg)
			return err
		}); err != nil {
			return KeyMigrationResult{}, err
		}
		result.KeyGenerated = generated
		if generated {
			say("Generated the post-quantum controller key %s.", filepath.Join(a.ConfigDir, "keys", a.Config.Crypto.PrimaryKey))
		}
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "key.migrate.start",
			Target:   a.Config.Crypto.PrimaryKey,
			Operator: operator,
			Details:  fmt.Sprintf("previous=%s host_key=%s generated=%t", a.Config.Crypto.PreviousPrimaryKey, a.Config.Crypto.HostKey, generated),
		})
	}
	cc := a.Config.Crypto
	result.Algorithm = cc.Algorithm
	result.PrimaryKey = cc.PrimaryKey
	result.PreviousKey = cc.PreviousPrimaryKey

	keysDir := filepath.Join(a.ConfigDir, "keys")
	newKeyPath := filepath.Join(keysDir, cc.PrimaryKey)
	if cc.PreviousPrimaryKey == "" {
		// A controller that started on the post-quantum key, or whose previous
		// key was already retired: there is nothing to roll out.
		result.Complete = true
		result.OldKeyRetired = true
		return result, nil
	}
	oldKeyPath := filepath.Join(keysDir, cc.PreviousPrimaryKey)
	if previousKeyIsPrimary(keysDir, cc) {
		return result, errPreviousKeyIsPrimary(cc)
	}
	newPub, err := readPublicKeyLine(newKeyPath + ".pub")
	if err != nil {
		return result, fmt.Errorf("read the new controller public key: %w", err)
	}

	say("Key rotation is starting: adding the post-quantum controller key to every direct-mode server whose agent supports it.")
	say("The previous key (%s) stays authorized on every server until every server has the new key; then it is retired automatically.", cc.PreviousPrimaryKey)

	// Every pooled connection was authenticated before this run; drop them so
	// later calls authenticate afresh, new key first.
	defer func() {
		for _, s := range servers {
			a.dropPooledSession(s.Name)
		}
	}()

	slices.SortFunc(servers, func(x, y ServerRecord) int { return strings.Compare(x.Name, y.Name) })
	for _, server := range servers {
		if err := ctx.Err(); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "not checked: the run was stopped (" + err.Error() + ")"})
			continue
		}
		switch a.resolvedServerMode(server) {
		case transport.ModeReverse:
			result.ReverseUnchanged = append(result.ReverseUnchanged, server.Name)
			continue
		case transport.ModeDirect:
		default:
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: fmt.Sprintf("transport mode %q is not supported by key migration", server.Mode)})
			continue
		}
		if !usesControllerKey(server, newKeyPath, oldKeyPath) {
			result.OwnKey = append(result.OwnKey, server.Name)
			continue
		}
		// The rollout below talks to the server in direct mode whatever its
		// record's own mode field says (it may defer to the default).
		server.Mode = transport.ModeDirect

		// 1. Already done? Only the server can say: log in with the new key alone.
		if a.acceptsControllerKey(ctx, server, newKeyPath) == nil {
			if err := a.dropPreviousKeyPath(server, oldKeyPath); err != nil {
				result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "accepts the new key, but its key_path could not be cleared: " + err.Error()})
				continue
			}
			result.AlreadyMigrated = append(result.AlreadyMigrated, server.Name)
			continue
		}

		// 2. Ask the agent itself, over a session authenticated with the old
		// key, whether it can read the new key type. The capabilities stored
		// in the server record may predate an agent update or a downgrade.
		hello, err := a.helloWithKey(ctx, server, oldKeyPath)
		if err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: not reachable with the previous key (%v); left unchanged.", server.Name, err)
			continue
		}
		if !slices.Contains(hello.Capabilities, proto.CapabilityAuthMLDSA44Ed25519) {
			result.PendingAgentUpdate = append(result.PendingAgentUpdate, server.Name)
			say("  %s: pending agent update (agent %s cannot read the new key type); left on the previous key.", server.Name, hello.AgentVersion)
			continue
		}

		// 3. Add the new key next to the old one, then prove it works.
		if err := a.updateAuthorizedKeysContext(ctx, server, oldKeyPath, []string{newPub}, nil); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: could not add the new key (%v); left on the previous key.", server.Name, err)
			continue
		}
		if err := a.acceptsControllerKey(ctx, server, newKeyPath); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "the new key was added but a login with it failed: " + err.Error()})
			say("  %s: the new key was added but a login with it failed (%v); the previous key still works.", server.Name, err)
			continue
		}
		if err := a.dropPreviousKeyPath(server, oldKeyPath); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "accepts the new key, but its key_path could not be cleared: " + err.Error()})
			continue
		}
		result.Migrated = append(result.Migrated, server.Name)
		say("  %s: now accepts the post-quantum key.", server.Name)
	}

	for _, problem := range unreadable {
		result.Failed = append(result.Failed, KeyMigrationFailure{Server: problem.Name, Error: problem.Error() + "; counted as still needing the previous key"})
		say("  %s: its record cannot be read (%v); counted as still needing the previous key.", safetext.Terminal(problem.Name, false), safetext.Terminal(problem.Err.Error(), false))
	}

	result.Complete = len(result.PendingAgentUpdate) == 0 && len(result.Failed) == 0
	if ctx.Err() == nil { // a run that was stopped says nothing about the rest
		if err := noteKeyMigrationWaiting(a.ConfigDir, cc.PreviousPrimaryKey, result, time.Now()); err != nil {
			say("Which servers still need the previous key could not be recorded: %v", err)
		}
	}
	if !result.Complete {
		say("%d server(s) still depend on the previous key, so it is not retired yet. Update their agents ('fleet sync-agent')", len(result.PendingAgentUpdate)+len(result.Failed))
		say("or fix the errors above. The migration continues where it stopped, and the previous key is retired as soon as")
		say("the last server has the new key: run 'fleet key migrate' again, or let the background helper do it (hourly).")
	}

	// The helper looks every hour while a server waits for a newer agent. A look
	// that found nothing to do is in the helper's status, not in the audit log.
	idle := trigger == "helper" && !result.Complete && !result.KeyGenerated && len(result.Migrated) == 0 && len(result.Failed) == 0
	if idle {
		return result, nil
	}
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.migrate",
		Target:   cc.PrimaryKey,
		Operator: operator,
		Details: fmt.Sprintf("trigger=%s migrated=%d already=%d pending_agent_update=%d failed=%d own_key=%d reverse=%d complete=%t",
			trigger, len(result.Migrated), len(result.AlreadyMigrated), len(result.PendingAgentUpdate), len(result.Failed), len(result.OwnKey), len(result.ReverseUnchanged), result.Complete),
	}); err != nil {
		return result, err
	}
	if !result.Complete {
		return result, nil
	}

	// Every server has the new key: retire the previous one. The retirement
	// checks every server again before it removes anything, and refuses (and
	// changes nothing) if one no longer accepts the new key or a record has
	// become unreadable since.
	say("Every direct-mode server accepts the post-quantum key: retiring the previous key.")
	retired, err := a.retirePreviousControllerKeyLocked(ctx, progress, operator)
	result.OldKeyRemoved = retired.OldKeyRemoved
	if err != nil {
		result.Complete = false
		result.RetireError = err.Error()
		result.Failed = append(result.Failed, retired.Failed...)
		say("The previous key was not retired yet: %v", err)
		say("It stays authorized and offered; the next run ('fleet key migrate', or the background helper) tries again.")
		return result, nil
	}
	result.OldKeyRetired = retired.OldKeyRetired
	return result, nil
}

// RetirePreviousControllerKey ends a migration: it removes the previous
// controller key from the authorized keys of every direct-mode server, then
// stops offering it. A migration run that finds every server done does this
// by itself; this is the manual trigger (`fleet key migrate --retire-old-key`)
// for the same step, under the same rule.
//
// It first checks, without changing anything, that every server record is
// readable and every direct-mode server that uses the controller key accepts
// a login with the new key alone, and refuses if one does not — so it cannot
// cut a server off. The previous key FILE is not deleted: it remains the
// controller's reverse-mode host key and the source of the secret-encryption
// key. Re-running after a partial failure is safe; removing a key that is
// already gone changes nothing.
func (a *App) RetirePreviousControllerKey(progress io.Writer) (KeyMigrationResult, error) {
	return a.RetirePreviousControllerKeyContext(context.Background(), progress)
}

// RetirePreviousControllerKeyContext is RetirePreviousControllerKey stopped
// by ctx: a server it could not check or change in time keeps the previous
// key configured and offered.
func (a *App) RetirePreviousControllerKeyContext(ctx context.Context, progress io.Writer) (KeyMigrationResult, error) {
	release, err := acquireKeyMigrationLock(a.ConfigDir)
	if err != nil {
		return KeyMigrationResult{}, err
	}
	defer release()
	if err := a.reloadCryptoConfig(); err != nil {
		return KeyMigrationResult{}, err
	}
	return a.retirePreviousControllerKeyLocked(ctx, progress, a.operator())
}

// retirePreviousControllerKeyLocked is RetirePreviousControllerKey for a
// caller that holds the key-migration lock.
func (a *App) retirePreviousControllerKeyLocked(ctx context.Context, progress io.Writer, operator string) (KeyMigrationResult, error) {
	if err := refuseDuringInterruptedRotation(a.ConfigDir, a.Config.Crypto); err != nil {
		return KeyMigrationResult{Algorithm: a.Config.Crypto.Algorithm, PrimaryKey: a.Config.Crypto.PrimaryKey, PreviousKey: a.Config.Crypto.PreviousPrimaryKey}, err
	}
	if progress == nil {
		progress = io.Discard
	}
	say := func(format string, args ...any) { fmt.Fprintf(progress, format+"\n", args...) }

	cc := a.Config.Crypto
	result := KeyMigrationResult{Algorithm: cc.Algorithm, PrimaryKey: cc.PrimaryKey, PreviousKey: cc.PreviousPrimaryKey}
	if cc.PreviousPrimaryKey == "" {
		result.Complete = true
		result.OldKeyRetired = true
		return result, nil
	}
	// Strict: a record this run cannot read is a server it cannot check, and
	// removing the previous key could cut that server off.
	servers, err := a.ListServersStrict()
	if err != nil {
		return result, fmt.Errorf("the previous key was NOT retired, nothing was changed: every server record must be readable to prove no server still needs it: %w", err)
	}
	keysDir := filepath.Join(a.ConfigDir, "keys")
	newKeyPath := filepath.Join(keysDir, cc.PrimaryKey)
	oldKeyPath := filepath.Join(keysDir, cc.PreviousPrimaryKey)
	// The key removed below must never be the one the controller keeps.
	if previousKeyIsPrimary(keysDir, cc) {
		return result, errPreviousKeyIsPrimary(cc)
	}
	oldPub, err := readPublicKeyLine(filepath.Join(keysDir, cc.PreviousPrimaryKey+".pub"))
	if err != nil {
		return result, fmt.Errorf("read the previous controller public key: %w", err)
	}

	slices.SortFunc(servers, func(x, y ServerRecord) int { return strings.Compare(x.Name, y.Name) })
	var targets []ServerRecord
	for _, server := range servers {
		switch a.resolvedServerMode(server) {
		case transport.ModeReverse:
			result.ReverseUnchanged = append(result.ReverseUnchanged, server.Name)
			continue
		case transport.ModeDirect:
		default:
			continue
		}
		if !usesControllerKey(server, newKeyPath, oldKeyPath) {
			result.OwnKey = append(result.OwnKey, server.Name)
			continue
		}
		server.Mode = transport.ModeDirect
		if err := ctx.Err(); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "not checked: the run was stopped (" + err.Error() + ")"})
			continue
		}
		if err := a.acceptsControllerKey(ctx, server, newKeyPath); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			continue
		}
		// A record still pinned to the previous key by key_path would stop
		// working the moment that key is removed from the server.
		if server.KeyPath != "" && sameControllerKey(server.KeyPath, oldKeyPath) {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "its record still names the previous key as key_path"})
			continue
		}
		targets = append(targets, server)
	}
	if len(result.Failed) > 0 {
		names := make([]string, 0, len(result.Failed))
		for _, f := range result.Failed {
			names = append(names, f.Server)
		}
		return result, fmt.Errorf("the previous key was NOT retired: %d server(s) do not accept the post-quantum key yet (%s); run 'fleet key migrate' first, nothing was changed", len(names), strings.Join(names, ", "))
	}

	defer func() {
		for _, s := range servers {
			a.dropPooledSession(s.Name)
		}
	}()
	for _, server := range targets {
		if err := ctx.Err(); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: "not changed: the run was stopped (" + err.Error() + ")"})
			say("  %s: the previous key was not removed: the run was stopped.", server.Name)
			continue
		}
		if err := a.updateAuthorizedKeysContext(ctx, server, newKeyPath, nil, []string{oldPub}); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: could not remove the previous key (%v).", server.Name, err)
			continue
		}
		result.OldKeyRemoved = append(result.OldKeyRemoved, server.Name)
		say("  %s: previous key removed.", server.Name)
	}
	if len(result.Failed) > 0 {
		return result, fmt.Errorf("the previous key could not be removed from %d server(s); it is still offered to them — run 'fleet key migrate' again", len(result.Failed))
	}

	if err := a.saveCryptoConfig(func(cfg *Config) error {
		if cfg.Crypto.PreviousPrimaryKey != cc.PreviousPrimaryKey {
			return fmt.Errorf("config.toml changed during the retirement (previous key %q, expected %q); nothing was saved", cfg.Crypto.PreviousPrimaryKey, cc.PreviousPrimaryKey)
		}
		cfg.Crypto.PreviousPrimaryKey = ""
		return nil
	}); err != nil {
		return result, err
	}
	_ = forgetKeyMigrationWaiting(a.ConfigDir)
	result.Complete = true
	result.OldKeyRetired = true
	say("The previous key is no longer authorized on any direct-mode server and is no longer offered.")
	say("Its file (%s) is kept: it is still the controller's reverse-mode host key and protects stored secrets.", filepath.Join(keysDir, cc.PreviousPrimaryKey))
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.migrate.retire",
		Target:   cc.PreviousPrimaryKey,
		Operator: operator,
		Details:  fmt.Sprintf("servers=%d", len(targets)),
	}); err != nil {
		return result, err
	}
	return result, nil
}
