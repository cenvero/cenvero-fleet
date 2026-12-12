// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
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
// Removing the old key from the agents is a separate, explicit step
// (RetirePreviousControllerKey) that refuses to start while any server still
// depends on it.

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
	// authorized keys by RetirePreviousControllerKey.
	OldKeyRemoved []string `json:"old_key_removed,omitempty"`
	// Complete is true when no server depends on the previous key any more.
	Complete bool `json:"complete"`
	// OldKeyRetired is true once the previous key has been removed from the
	// agents (see RetirePreviousControllerKey).
	OldKeyRetired bool `json:"old_key_retired"`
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
func (a *App) acceptsControllerKey(server ServerRecord, keyPath string) error {
	session, err := transport.Connector{
		Mode:               transport.ModeDirect,
		Username:           server.User,
		PrivateKeyPath:     keyPath,
		KnownHostsPath:     a.Config.Crypto.KnownHostsPath,
		NetworkDialContext: a.NetworkDialContext,
	}.DialContext(context.Background(), transport.ServerTarget{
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

// usesControllerKey reports whether a direct-mode server authenticates the
// controller with the controller's own key, as opposed to a key of its own.
// A key_path that merely spells out the old or new default key counts: such a
// server would otherwise be left on the previous key for good, and cut off
// the day that key is retired or rotated.
func usesControllerKey(server ServerRecord, newKeyPath, oldKeyPath string) bool {
	return server.KeyPath == "" || server.KeyPath == newKeyPath || server.KeyPath == oldKeyPath
}

// dropPreviousKeyPath clears a key_path that spells out the previous default
// key, once the server accepts the new one, so the server follows the
// controller's primary key (and its fallback) like every other.
func (a *App) dropPreviousKeyPath(server ServerRecord, oldKeyPath string) error {
	if server.KeyPath == "" || server.KeyPath != oldKeyPath {
		return nil
	}
	return a.updateExistingServer(server.Name, func(s *ServerRecord) bool {
		if s.KeyPath != oldKeyPath {
			return false
		}
		s.KeyPath = ""
		return true
	})
}

// MigrateToPostQuantumKey moves the controller to the hybrid post-quantum key
// and rolls the new key out to every direct-mode agent able to take it.
// Progress lines go to progress (nil for none). It is safe to interrupt and
// safe to repeat: see the comment at the top of this file.
func (a *App) MigrateToPostQuantumKey(progress io.Writer) (KeyMigrationResult, error) {
	if progress == nil {
		progress = io.Discard
	}
	say := func(format string, args ...any) { fmt.Fprintf(progress, format+"\n", args...) }

	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		return KeyMigrationResult{}, errors.New("this build cannot use ssh-mldsa44-ed25519 keys (it needs Go 1.27 or newer, outside FIPS 140 mode)")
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
		cfg := a.Config
		generated, err := preparePostQuantumKey(a.ConfigDir, &cfg)
		if err != nil {
			return KeyMigrationResult{}, err
		}
		if err := SaveConfig(ConfigPath(a.ConfigDir), cfg); err != nil {
			return KeyMigrationResult{}, fmt.Errorf("save config: %w", err)
		}
		a.Config = cfg
		result.KeyGenerated = generated
		if generated {
			say("Generated the post-quantum controller key %s.", filepath.Join(a.ConfigDir, "keys", cfg.Crypto.PrimaryKey))
		}
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "key.migrate.start",
			Target:   cfg.Crypto.PrimaryKey,
			Operator: a.operator(),
			Details:  fmt.Sprintf("previous=%s host_key=%s generated=%t", cfg.Crypto.PreviousPrimaryKey, cfg.Crypto.HostKey, generated),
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
	newPub, err := readPublicKeyLine(newKeyPath + ".pub")
	if err != nil {
		return result, fmt.Errorf("read the new controller public key: %w", err)
	}

	say("Key rotation is starting: adding the post-quantum controller key to every direct-mode server whose agent supports it.")
	say("The previous key (%s) stays on this controller and stays authorized on every server.", cc.PreviousPrimaryKey)

	// Every pooled connection was authenticated before this run; drop them so
	// later calls authenticate afresh, new key first.
	defer func() {
		for _, s := range servers {
			a.dropPooledSession(s.Name)
		}
	}()

	slices.SortFunc(servers, func(x, y ServerRecord) int { return strings.Compare(x.Name, y.Name) })
	for _, server := range servers {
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
		if a.acceptsControllerKey(server, newKeyPath) == nil {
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
		session, hello, err := a.openDirectSessionWithKey(server, oldKeyPath, false)
		if err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: not reachable with the previous key (%v); left unchanged.", server.Name, err)
			continue
		}
		_ = session.Close()
		if !slices.Contains(hello.Capabilities, proto.CapabilityAuthMLDSA44Ed25519) {
			result.PendingAgentUpdate = append(result.PendingAgentUpdate, server.Name)
			say("  %s: pending agent update (agent %s cannot read the new key type); left on the previous key.", server.Name, hello.AgentVersion)
			continue
		}

		// 3. Add the new key next to the old one, then prove it works.
		if err := a.updateAuthorizedKeys(server, oldKeyPath, []string{newPub}, nil); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: could not add the new key (%v); left on the previous key.", server.Name, err)
			continue
		}
		if err := a.acceptsControllerKey(server, newKeyPath); err != nil {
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
	switch {
	case result.Complete:
		say("Every direct-mode server accepts the post-quantum key. The previous key is still authorized on them;")
		say("remove it with 'fleet key migrate --retire-old-key' once you are satisfied.")
	default:
		say("%d server(s) still depend on the previous key. Update their agents ('fleet sync-agent') or fix the", len(result.PendingAgentUpdate)+len(result.Failed))
		say("errors above, then run 'fleet key migrate' again: it continues where it stopped.")
	}

	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.migrate",
		Target:   cc.PrimaryKey,
		Operator: a.operator(),
		Details: fmt.Sprintf("migrated=%d already=%d pending_agent_update=%d failed=%d own_key=%d reverse=%d complete=%t",
			len(result.Migrated), len(result.AlreadyMigrated), len(result.PendingAgentUpdate), len(result.Failed), len(result.OwnKey), len(result.ReverseUnchanged), result.Complete),
	}); err != nil {
		return result, err
	}
	return result, nil
}

// RetirePreviousControllerKey ends a migration: it removes the previous
// controller key from the authorized keys of every direct-mode server, then
// stops offering it. It is never run automatically.
//
// It first checks, without changing anything, that every such server accepts
// a login with the new key alone, and refuses if one does not — so it cannot
// cut a server off. The previous key FILE is not deleted: it remains the
// controller's reverse-mode host key and the source of the secret-encryption
// key. Re-running after a partial failure is safe; removing a key that is
// already gone changes nothing.
func (a *App) RetirePreviousControllerKey(progress io.Writer) (KeyMigrationResult, error) {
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
		if err := a.acceptsControllerKey(server, newKeyPath); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			continue
		}
		// A record still pinned to the previous key by key_path would stop
		// working the moment that key is removed from the server.
		if server.KeyPath == oldKeyPath {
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
		if err := a.updateAuthorizedKeys(server, newKeyPath, nil, []string{oldPub}); err != nil {
			result.Failed = append(result.Failed, KeyMigrationFailure{Server: server.Name, Error: err.Error()})
			say("  %s: could not remove the previous key (%v).", server.Name, err)
			continue
		}
		result.OldKeyRemoved = append(result.OldKeyRemoved, server.Name)
		say("  %s: previous key removed.", server.Name)
	}
	if len(result.Failed) > 0 {
		return result, fmt.Errorf("the previous key could not be removed from %d server(s); it is still offered to them — run 'fleet key migrate --retire-old-key' again", len(result.Failed))
	}

	cfg := a.Config
	cfg.Crypto.PreviousPrimaryKey = ""
	if err := SaveConfig(ConfigPath(a.ConfigDir), cfg); err != nil {
		return result, fmt.Errorf("save config: %w", err)
	}
	a.Config = cfg
	result.Complete = true
	result.OldKeyRetired = true
	say("The previous key is no longer authorized on any direct-mode server and is no longer offered.")
	say("Its file (%s) is kept: it is still the controller's reverse-mode host key and protects stored secrets.", filepath.Join(keysDir, cc.PreviousPrimaryKey))
	say("If the controller daemon is running, restart it ('fleet stop', then 'fleet start') so it stops using the previous key.")
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "key.migrate.retire",
		Target:   cc.PreviousPrimaryKey,
		Operator: a.operator(),
		Details:  fmt.Sprintf("servers=%d", len(targets)),
	}); err != nil {
		return result, err
	}
	return result, nil
}
