// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// directRotationFixture is a controller with one direct-mode server whose
// agent runs in-process with a fault-injectable authorized_keys manager.
type directRotationFixture struct {
	configDir      string
	app            *App
	authorizedKeys string
	manager        *failingAuthorizedKeysManager
	oldKey         string
}

func newDirectRotationFixture(t *testing.T, record ServerRecord) *directRotationFixture {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	oldKey, err := readPublicKeyLine(filepath.Join(configDir, "keys", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	authorizedKeys := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(authorizedKeys, []byte(oldKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { app.Close() })
	manager := &failingAuthorizedKeysManager{path: authorizedKeys}
	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: authorizedKeys,
		AuthorizedKeysMgr:  manager,
	}
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40200", "127.0.0.1:2222")
		go func() { _ = server.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if record.Name == "" {
		record.Name = "loopback"
	}
	record.Address, record.Port, record.Mode, record.User = "127.0.0.1", 2222, transport.ModeDirect, "cenvero-agent"
	if err := app.AddServer(record); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}
	return &directRotationFixture{configDir: configDir, app: app, authorizedKeys: authorizedKeys, manager: manager, oldKey: oldKey}
}

func (f *directRotationFixture) currentKey(t *testing.T) string {
	t.Helper()
	key, err := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func (f *directRotationFixture) authorized(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.authorizedKeys)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			keys = append(keys, line)
		}
	}
	return keys
}

// assertAgentTrustsOnly checks that the agent authorises exactly key.
func (f *directRotationFixture) assertAgentTrustsOnly(t *testing.T, key string) {
	t.Helper()
	if got := f.authorized(t); len(got) != 1 || got[0] != key {
		t.Fatalf("agent authorises %q, want only %q", got, key)
	}
}

// assertPrivateMatchesPublic checks that keys/id_ed25519 is the private half
// of pub: a half-promoted key set fails it.
func (f *directRotationFixture) assertPrivateMatchesPublic(t *testing.T, pub string) {
	t.Helper()
	signer, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(f.configDir, "keys", "id_ed25519"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); got != pub {
		t.Fatalf("keys/id_ed25519 is the private half of %q, want %q", got, pub)
	}
}

func setRotationCheckpoint(t *testing.T, configDir string, hook func(step string) error) {
	t.Helper()
	keyRotationCheckpoints.Store(configDir, hook)
	t.Cleanup(func() { keyRotationCheckpoints.Delete(configDir) })
}

// rotateUntilCrash runs RotateKeys and reports whether it stopped by panicking
// (the checkpoint standing in for the process dying).
func rotateUntilCrash(app *App) (crashed bool) {
	defer func() {
		if recover() != nil {
			crashed = true
		}
	}()
	_, _ = app.RotateKeys()
	return false
}

func readJournal(t *testing.T, configDir string) *keyRotationJournal {
	t.Helper()
	j, err := loadKeyRotationJournal(configDir)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func isOldKeyRemoval(oldKey string) func(proto.AuthorizedKeysPayload) bool {
	return func(p proto.AuthorizedKeysPayload) bool {
		for _, k := range p.RemoveKeys {
			if strings.TrimSpace(k) == oldKey {
				return true
			}
		}
		return false
	}
}

func isOldKeyAdd(oldKey string) func(proto.AuthorizedKeysPayload) bool {
	return func(p proto.AuthorizedKeysPayload) bool {
		for _, k := range p.AddKeys {
			if strings.TrimSpace(k) == oldKey {
				return true
			}
		}
		return false
	}
}

// FND-0285: promotion that fails after the new private key is in keys/ must
// restore the previous key files before it removes the new key from the
// servers, or the controller is left holding a key no server accepts.
func TestRotateKeysRollsBackAPartialPromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "promote:id_ed25519.pub" { // keys/id_ed25519 is already the new key
			return errors.New("injected: disk full")
		}
		return nil
	})
	_, err := f.app.RotateKeys()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || !rotationErr.RolledBack || len(rotationErr.Failures) != 0 {
		t.Fatalf("RotateKeys() error = %#v, want a clean rollback", err)
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("error %q does not carry the cause", err)
	}
	if got := f.currentKey(t); got != f.oldKey {
		t.Fatalf("keys/id_ed25519.pub = %q, want the previous key", got)
	}
	f.assertPrivateMatchesPublic(t, f.oldKey)
	f.assertAgentTrustsOnly(t, f.oldKey)
	assertRotationSecretSurvives(t, f.configDir)
	if readJournal(t, f.configDir) != nil {
		t.Fatal("a completed rollback left the journal behind")
	}
}

// FND-0286: when the rollback cannot give the previous key back to a server
// that may have lost it, the controller must stay on the new key (which that
// server accepts), report the server, and finish on the next run.
func TestRotateKeysKeepsTheNewKeyWhenRollbackCannotRestoreTheOldOne(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	// The agent removes the old key, but the reply is lost; giving the old
	// key back then fails too.
	f.manager.setFaults(isOldKeyAdd(f.oldKey), isOldKeyRemoval(f.oldKey))

	_, err := f.app.RotateKeys()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || !rotationErr.KeptNewKey || rotationErr.RolledBack {
		t.Fatalf("RotateKeys() error = %#v, want the new key kept", err)
	}
	if len(rotationErr.Failures) != 1 || rotationErr.Failures[0].Server != "loopback" || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("failures = %#v (%v), want loopback reported", rotationErr.Failures, err)
	}
	current := f.currentKey(t)
	if current == f.oldKey {
		t.Fatal("the controller went back to the previous key, which the agent no longer accepts")
	}
	f.assertPrivateMatchesPublic(t, current)
	f.assertAgentTrustsOnly(t, current)
	assertRotationSecretSurvives(t, f.configDir)
	if j := readJournal(t, f.configDir); j == nil || j.Phase != rotationPhasePromoting {
		t.Fatalf("journal = %#v, want phase %q", j, rotationPhasePromoting)
	}
	if _, err := os.Stat(filepath.Join(rotationErr.NewKeyDir, "id_ed25519")); err != nil {
		t.Fatalf("the new key's archived copy is gone: %v", err)
	}

	// The next run finishes that rotation instead of starting another.
	f.manager.setFaults(nil, nil)
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("second RotateKeys() error = %v", err)
	}
	if !strings.Contains(result.Recovered, "finished") {
		t.Fatalf("Recovered = %q, want the interrupted rotation finished", result.Recovered)
	}
	if f.currentKey(t) != current {
		t.Fatal("finishing the rotation changed the key again")
	}
	f.assertAgentTrustsOnly(t, current)
	assertRotationSecretSurvives(t, f.configDir)
	if readJournal(t, f.configDir) != nil {
		t.Fatal("a finished rotation left the journal behind")
	}
}

// FND-0287: a rotation that dies after promotion is finished by the next
// run, which takes the previous key off the servers. Without the journal the
// next run rotated again and only ever removed the key it found in keys/.
func TestRotateKeysFinishesARotationInterruptedAfterPromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "cleanup:loopback" {
			panic("injected: process killed")
		}
		return nil
	})
	if !rotateUntilCrash(f.app) {
		t.Fatal("the checkpoint did not fire")
	}
	keyRotationCheckpoints.Delete(f.configDir)
	interrupted := f.currentKey(t)
	if interrupted == f.oldKey {
		t.Fatal("setup: the crash came before promotion")
	}
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("no journal records the interrupted rotation")
	}

	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() after the crash error = %v", err)
	}
	if !strings.Contains(result.Recovered, "finished") {
		t.Fatalf("Recovered = %q", result.Recovered)
	}
	f.assertAgentTrustsOnly(t, f.currentKey(t))
	for _, key := range f.authorized(t) {
		if key == f.oldKey {
			t.Fatal("the previous controller key is still authorised after the interrupted rotation was resumed")
		}
	}
	assertRotationSecretSurvives(t, f.configDir)
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("journal left behind")
	}
}

// FND-0287: a rotation that dies before promotion is rolled back by the next
// run (the stranded new key comes off the server) before it rotates afresh.
func TestRotateKeysRollsBackARotationInterruptedBeforePromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "staged:loopback" {
			panic("injected: process killed")
		}
		return nil
	})
	if !rotateUntilCrash(f.app) {
		t.Fatal("the checkpoint did not fire")
	}
	keyRotationCheckpoints.Delete(f.configDir)
	stranded := f.manager.addedKeys()
	if len(stranded) != 1 || f.currentKey(t) != f.oldKey {
		t.Fatalf("setup: added %q, key on disk changed = %v", stranded, f.currentKey(t) != f.oldKey)
	}
	j := readJournal(t, f.configDir)
	if j == nil || j.Phase != rotationPhaseStaging {
		t.Fatalf("journal = %#v", j)
	}
	if _, err := os.Stat(filepath.Join(j.newDir(f.configDir), "id_ed25519")); err != nil {
		t.Fatalf("the new key an agent was given is not kept: %v", err)
	}

	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() after the crash error = %v", err)
	}
	if !strings.Contains(result.Recovered, "rolled back") {
		t.Fatalf("Recovered = %q", result.Recovered)
	}
	current := f.currentKey(t)
	if current == f.oldKey || current == stranded[0] {
		t.Fatal("no fresh rotation ran after the rollback")
	}
	f.assertAgentTrustsOnly(t, current)
	assertRotationSecretSurvives(t, f.configDir)
	if _, err := os.Stat(j.newDir(f.configDir)); !os.IsNotExist(err) {
		t.Fatalf("the abandoned new key is still kept although no server accepts it: %v", err)
	}
}

// FND-0288: a rotation and a key migration (or a second rotation) share
// data/key-migration.lock.
func TestRotateKeysRefusesWhileTheKeyMigrationLockIsHeld(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	release, err := acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := f.app.RotateKeys(); !errors.Is(err, ErrKeyRotationBusy) {
		t.Fatalf("RotateKeys() error = %v, want ErrKeyRotationBusy", err)
	}
	if f.currentKey(t) != f.oldKey {
		t.Fatal("the key changed while the lock was held elsewhere")
	}
	f.assertAgentTrustsOnly(t, f.oldKey)
}

// FND-0288: the migration guard reads config.toml as it is now, not the copy
// this App loaded when it was opened.
func TestRotateKeysReadsTheMigrationStateFromDisk(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	// Another process started a migration after this App was opened.
	cfg.Crypto.PreviousPrimaryKey = "id_rsa4096"
	if err := SaveConfig(ConfigPath(f.configDir), cfg); err != nil {
		t.Fatal(err)
	}
	if f.app.Config.Crypto.PreviousPrimaryKey != "" {
		t.Fatal("setup: the App already sees the migration")
	}
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("RotateKeys() error = %v, want the unfinished-migration refusal", err)
	}
	if f.currentKey(t) != f.oldKey {
		t.Fatal("the key changed during an unfinished migration")
	}
}

// FND-0297/FND-0288: the secrets.json lock is held from promoting the new key
// until the secrets are re-sealed for it, so no secret is written, and no
// backup taken, in between.
func TestRotateKeysHoldsTheKeyMaterialLockAcrossPromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	checked := map[string]bool{}
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step != "promote:id_ed25519" && step != "promoted" {
			return nil
		}
		file, err := os.OpenFile(SecretsPath(f.configDir)+".lock", os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		defer file.Close()
		acquired, err := fsx.TryLock(file)
		if err != nil {
			return err
		}
		checked[step] = !acquired
		return nil
	})
	if _, err := f.app.RotateKeys(); err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	for _, step := range []string{"promote:id_ed25519", "promoted"} {
		if held, ok := checked[step]; !ok || !held {
			t.Fatalf("secrets.json lock held at %s = %v (checked %v)", step, held, ok)
		}
	}
	assertRotationSecretSurvives(t, f.configDir)
}

// FND-0289: a server whose key path is another spelling of the primary key
// (here a symlink) is rotated, not skipped and locked out.
func TestRotateKeysRotatesAServerThatNamesThePrimaryKeyDifferently(t *testing.T) {
	t.Parallel()
	link := filepath.Join(t.TempDir(), "fleet-key")
	f := newDirectRotationFixture(t, ServerRecord{Name: "aliased"})
	if err := os.Symlink(filepath.Join(f.configDir, "keys", "id_ed25519"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	record, err := f.app.GetServer("aliased")
	if err != nil {
		t.Fatal(err)
	}
	record.KeyPath = link
	if err := f.app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if len(result.SkippedServers) != 0 || len(result.RotatedServers) != 1 {
		t.Fatalf("rotated %v, skipped %v; want the aliased server rotated", result.RotatedServers, result.SkippedServers)
	}
	f.assertAgentTrustsOnly(t, f.currentKey(t))
}

// FND-0289: a server that logs in with a hard link to the primary key would
// keep the previous key under that name, so the rotation is refused before
// anything changes.
func TestRotateKeysRefusesAServerOnAHardLinkToTheControllerKey(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{Name: "linked"})
	link := filepath.Join(f.configDir, "linked-key")
	if err := os.Link(filepath.Join(f.configDir, "keys", "id_ed25519"), link); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	record, err := f.app.GetServer("linked")
	if err != nil {
		t.Fatal(err)
	}
	record.KeyPath = link
	if err := f.app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "server linked") {
		t.Fatalf("RotateKeys() error = %v, want the hard-linked server refused", err)
	}
	if f.currentKey(t) != f.oldKey || len(f.manager.addedKeys()) != 0 {
		t.Fatal("a refused rotation changed something")
	}
}

// D15: a passphrase-protected controller key is not silently replaced by one
// without a passphrase.
func TestRotateKeysRefusesAPassphraseProtectedKey(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	protected := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(protected, fleetcrypto.AlgorithmEd25519, []byte("correct horse")); err != nil {
		t.Fatal(err)
	}
	keysDir := filepath.Join(f.configDir, "keys")
	for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
		data, err := os.ReadFile(filepath.Join(protected, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keysDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(filepath.Join(keysDir, "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "passphrase") {
		t.Fatalf("RotateKeys() error = %v, want a passphrase refusal", err)
	}
	if after, _ := os.ReadFile(filepath.Join(keysDir, "id_ed25519")); !bytes.Equal(before, after) {
		t.Fatal("the passphrase-protected key was replaced")
	}
	if KeyRotationInterrupted(f.configDir) || len(f.manager.addedKeys()) != 0 {
		t.Fatal("the refused rotation started anyway")
	}
	if entries, _ := os.ReadDir(filepath.Join(keysDir, "rotations")); len(entries) != 0 {
		t.Fatalf("the refused rotation left a snapshot: %v", entries)
	}
	plan, err := f.app.PlanKeyRotation()
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) == 0 || len(plan.Direct) != 1 {
		t.Fatalf("plan = %#v, want the direct server and a passphrase blocker", plan)
	}
}

// FND-0287: the crash windows inside promotion itself (part of the key set
// copied; key set copied and secrets re-sealed but not yet recorded) are
// finished by the next run with a consistent key pair and readable secrets.
func TestRotateKeysFinishesARotationInterruptedDuringPromotion(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"promote:id_ed25519.pub", "promoted"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			f := newDirectRotationFixture(t, ServerRecord{})
			storeRotationSecret(t, f.configDir)
			setRotationCheckpoint(t, f.configDir, func(s string) error {
				if s == step {
					panic("injected: process killed")
				}
				return nil
			})
			if !rotateUntilCrash(f.app) {
				t.Fatal("the checkpoint did not fire")
			}
			keyRotationCheckpoints.Delete(f.configDir)
			if j := readJournal(t, f.configDir); j == nil || j.Phase != rotationPhasePromoting {
				t.Fatalf("journal = %#v, want phase %q", j, rotationPhasePromoting)
			}

			result, err := f.app.RotateKeys()
			if err != nil {
				t.Fatalf("RotateKeys() after the crash error = %v", err)
			}
			if !strings.Contains(result.Recovered, "finished") {
				t.Fatalf("Recovered = %q", result.Recovered)
			}
			current := f.currentKey(t)
			if current == f.oldKey {
				t.Fatal("the interrupted rotation was not finished")
			}
			f.assertPrivateMatchesPublic(t, current)
			f.assertAgentTrustsOnly(t, current)
			assertRotationSecretSurvives(t, f.configDir)
			if KeyRotationInterrupted(f.configDir) {
				t.Fatal("journal left behind")
			}
		})
	}
}

// A resume after a key migration started in between fails closed instead of
// copying archived keys over the ones the migration now uses.
func TestRotateKeysDoesNotResumeAcrossAKeyMigration(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "staged:loopback" {
			panic("injected: process killed")
		}
		return nil
	})
	if !rotateUntilCrash(f.app) {
		t.Fatal("the checkpoint did not fire")
	}
	keyRotationCheckpoints.Delete(f.configDir)
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Crypto.PreviousPrimaryKey = "id_rsa4096"
	if err := SaveConfig(ConfigPath(f.configDir), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "configuration has changed") {
		t.Fatalf("RotateKeys() error = %v, want a fail-closed refusal", err)
	}
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("the journal was dropped")
	}
}

// addLateServer starts a second in-process agent on port 2223 that trusts
// only trusted, and adds it to the fleet, as an install that ran while the
// rotation did would.
func (f *directRotationFixture) addLateServer(t *testing.T, trusted string) string {
	t.Helper()
	authorizedKeys := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(authorizedKeys, []byte(trusted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	late := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: authorizedKeys,
	}
	first := f.app.NetworkDialContext
	f.app.NetworkDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !strings.HasSuffix(addr, ":2223") {
			return first(ctx, network, addr)
		}
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40300", "127.0.0.1:2223")
		go func() { _ = late.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if err := f.app.AddServer(ServerRecord{Name: "late", Address: "127.0.0.1", Port: 2223, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatalf("AddServer(late) error = %v", err)
	}
	return authorizedKeys
}

func readAuthorizedFile(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			keys = append(keys, line)
		}
	}
	return keys
}

func authorizesKey(t *testing.T, path, key string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == key {
			return true
		}
	}
	return false
}

// FND-0288: a server installed before promotion (with the previous key) is
// brought into the rotation instead of being cut off when the previous key
// is removed.
func TestRotateKeysAdoptsAServerAddedBeforePromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	var lateKeys string
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "staged:loopback" && lateKeys == "" {
			lateKeys = f.addLateServer(t, f.oldKey)
		}
		return nil
	})
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if !strings.Contains(strings.Join(result.RotatedServers, ","), "late") {
		t.Fatalf("rotated %v, want the late server adopted", result.RotatedServers)
	}
	current := f.currentKey(t)
	if !authorizesKey(t, lateKeys, current) || authorizesKey(t, lateKeys, f.oldKey) {
		t.Fatalf("late server authorises %q; want the new key %q only", readAuthorizedFile(t, lateKeys), current)
	}
}

// FND-0288: a server installed after promotion (with the new key only) is
// given the previous key back before a rollback restores it.
func TestRotateKeysRollbackKeepsAServerAddedAfterPromotion(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	var lateKeys string
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "cleanup:loopback" {
			lateKeys = f.addLateServer(t, f.currentKey(t))
			return errors.New("injected: cleanup failed")
		}
		return nil
	})
	_, err := f.app.RotateKeys()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if lateKeys == "" {
		t.Fatal("the checkpoint did not fire")
	}
	current := f.currentKey(t)
	if !authorizesKey(t, lateKeys, current) {
		t.Fatalf("late server authorises %q but the controller holds %q: locked out", readAuthorizedFile(t, lateKeys), current)
	}
	if !rotationErr.complete() || current != f.oldKey {
		t.Fatalf("error = %v, keys/ holds the previous key = %v; want a clean rollback", err, current == f.oldKey)
	}
	if got := readAuthorizedFile(t, lateKeys); len(got) != 1 || got[0] != f.oldKey {
		t.Fatalf("late server authorises %q, want only the previous key (the abandoned new key removed)", got)
	}
	f.assertAgentTrustsOnly(t, current)
}

// ─── INT3: no rotation/migration deadlock over a classical bridge key ────────

// newPostQuantumRotationFixture is newDirectRotationFixture on a post-quantum
// controller (primary id_mldsa44_ed25519, host key id_ed25519): its oldKey is
// the hybrid primary key, the only key the loopback agent authorizes.
func newPostQuantumRotationFixture(t *testing.T) *directRotationFixture {
	t.Helper()
	skipWithoutPostQuantum(t)
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		UpdateChannel: "stable", UpdatePolicy: update.PolicyDisabled,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	oldKey := readKeyLine(t, configDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	authorizedKeys := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(authorizedKeys, []byte(oldKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { app.Close() })
	if !app.Config.Crypto.PostQuantumKey() || app.Config.Crypto.hostKeyName() != fleetcrypto.KeyFileEd25519 {
		t.Fatalf("setup: not a post-quantum controller: %+v", app.Config.Crypto)
	}
	manager := &failingAuthorizedKeysManager{path: authorizedKeys}
	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: authorizedKeys,
		AuthorizedKeysMgr:  manager,
	}
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40200", "127.0.0.1:2222")
		go func() { _ = server.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if err := app.AddServer(ServerRecord{Name: "loopback", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}
	return &directRotationFixture{configDir: configDir, app: app, authorizedKeys: authorizedKeys, manager: manager, oldKey: oldKey}
}

func readKeyLine(t *testing.T, configDir, name string) string {
	t.Helper()
	key, err := readPublicKeyLine(filepath.Join(configDir, "keys", name+".pub"))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// crashRotationAt starts a rotation and kills it at step.
func (f *directRotationFixture) crashRotationAt(t *testing.T, step string) {
	t.Helper()
	setRotationCheckpoint(t, f.configDir, func(s string) error {
		if s == step {
			panic("injected: process killed")
		}
		return nil
	})
	if !rotateUntilCrash(f.app) {
		t.Fatalf("the checkpoint %s did not fire", step)
	}
	keyRotationCheckpoints.Delete(f.configDir)
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("setup: no journal")
	}
}

// A rotation interrupted after promotion, then a direct-mode agent install
// (as an older build allowed) recording the classical host key as the
// previous key: `fleet key rotate` finishes the rotation, keeping that key as
// it is and configured, and the key migration can then retire it. Before,
// the rotation refused to resume and the migration refused to run.
func TestRotateKeysFinishesAcrossAnInstallBridgeKey(t *testing.T) {
	t.Parallel()
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "cleanup:loopback")
	setPreviousKey(t, f.configDir, fleetcrypto.KeyFileEd25519)
	bridge := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519)
	newKey := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	if newKey == f.oldKey {
		t.Fatal("setup: the rotation did not promote its new key")
	}

	// Both the notice and a migration run point at `fleet key rotate`.
	if d := noticeIDs(CollectNotices(f.configDir))["key-rotation"].Detail; strings.Contains(d, "manual repair") || !strings.Contains(d, "fleet key rotate") {
		t.Fatalf("key-rotation notice for a resumable rotation: %q", d)
	}
	if _, _, err := f.app.ContinueKeyMigration(context.Background(), nil); !errors.Is(err, ErrKeyRotationInterrupted) || strings.Contains(err.Error(), "manual repair") || !strings.Contains(err.Error(), "fleet key rotate` first") {
		t.Fatalf("ContinueKeyMigration() during a resumable rotation error = %v", err)
	}

	result, err := f.app.RotateKeys()
	if err != nil || !strings.Contains(result.Recovered, "finished") {
		t.Fatalf("RotateKeys() = %+v, %v; want the interrupted rotation finished", result, err)
	}
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("journal left behind")
	}
	f.assertAgentTrustsOnly(t, newKey)
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519); got != bridge {
		t.Fatalf("the bridge key file changed across the resume: %q, want %q", got, bridge)
	}
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Crypto.PreviousPrimaryKey != fleetcrypto.KeyFileEd25519 {
		t.Fatalf("the bridge key is no longer recorded: %+v", cfg.Crypto)
	}
	// The ordinary migration now runs, and retires the bridge key.
	migrated, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil || !migrated.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() after the resume = %+v, %v", migrated, err)
	}
}

// The trap a plain "tolerate the bridge key" would fall into: a rotation
// interrupted before its new keys were copied into keys/, and an agent
// installed since that can read only the (old) classical bridge key.
// Finishing would replace keys/id_ed25519 and strand that agent, so the
// resume rolls back instead: the bridge key stays exactly as it was, the
// agent stays reachable, and the migration can go on.
func TestRotateKeysRollsBackAcrossAnUnpromotedBridgeKey(t *testing.T) {
	t.Parallel()
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "promote:"+fleetcrypto.KeyFileMLDSA44Ed25519)
	if j := readJournal(t, f.configDir); j.Phase != rotationPhasePromoting {
		t.Fatalf("setup: journal phase %q", j.Phase)
	}
	bridge := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519)
	f.addLateServer(t, bridge) // an agent that reads only the classical key
	setPreviousKey(t, f.configDir, fleetcrypto.KeyFileEd25519)

	_, err := f.app.RotateKeys()
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "fleet key migrate") {
		t.Fatalf("RotateKeys() error = %v; want the rotation rolled back and a new one refused until the migration is done", err)
	}
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("journal left behind")
	}
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519); got != bridge {
		t.Fatalf("the bridge key file changed across the resume: %q, want %q", got, bridge)
	}
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519); got != f.oldKey {
		t.Fatalf("the primary key after the rollback is %q, want the old %q", got, f.oldKey)
	}
	f.assertAgentTrustsOnly(t, f.oldKey)
	if cfg, err := LoadConfig(ConfigPath(f.configDir)); err != nil || cfg.Crypto.PreviousPrimaryKey != fleetcrypto.KeyFileEd25519 {
		t.Fatalf("the bridge key is no longer recorded: %+v, %v", cfg.Crypto, err)
	}
	// The next command still reaches the late agent, through the bridge key.
	fresh, err := Open(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fresh.Close() })
	fresh.NetworkDialContext = f.app.NetworkDialContext
	if _, err := fresh.ProbeAgent(context.Background(), "late"); err != nil {
		t.Fatalf("the agent that reads only the bridge key was locked out: %v", err)
	}
	// And the migration is no longer refused: it gives the late agent the
	// post-quantum key and retires the bridge key.
	if result, err := fresh.MigrateToPostQuantumKey(nil); err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() after the rollback = %+v, %v", result, err)
	}
}

// When no resume path leaves the bridge key as it is (here keys/id_ed25519 is
// neither the rotation's old nor its new key), `fleet key rotate` still
// refuses and changes nothing, and its error, the migration's and the notice
// say how to repair it by hand.
func TestRotateKeysRefusesWhenTheBridgeKeyWouldChange(t *testing.T) {
	t.Parallel()
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "cleanup:loopback")
	keysDir := filepath.Join(f.configDir, "keys")
	other := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(other, fleetcrypto.KeyFileEd25519, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{fleetcrypto.KeyFileEd25519, fleetcrypto.KeyFileEd25519 + ".pub"} {
		data, err := os.ReadFile(filepath.Join(other, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keysDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setPreviousKey(t, f.configDir, fleetcrypto.KeyFileEd25519)
	bridge := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519)
	journalBefore, _ := os.ReadFile(keyRotationJournalPath(f.configDir))

	_, err := f.app.RotateKeys()
	if err == nil || !strings.Contains(err.Error(), "configuration has changed") || !strings.Contains(err.Error(), "manual repair") || !strings.Contains(err.Error(), "no key file may be deleted") {
		t.Fatalf("RotateKeys() error = %v, want a refusal with the manual repair steps", err)
	}
	if journalAfter, _ := os.ReadFile(keyRotationJournalPath(f.configDir)); !bytes.Equal(journalBefore, journalAfter) {
		t.Fatal("a refused resume changed the journal")
	}
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519); got != bridge {
		t.Fatal("a refused resume changed the bridge key")
	}
	if _, _, err := f.app.ContinueKeyMigration(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "manual repair") {
		t.Fatalf("ContinueKeyMigration() error = %v", err)
	}
	if d := noticeIDs(CollectNotices(f.configDir))["key-rotation"].Detail; !strings.Contains(d, "manual repair") {
		t.Fatalf("key-rotation notice: %q", d)
	}
}

// probeWithFreshApp probes server the way the next command would.
func (f *directRotationFixture) probeWithFreshApp(t *testing.T, server string) error {
	t.Helper()
	fresh, err := Open(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	fresh.NetworkDialContext = f.app.NetworkDialContext
	_, err = fresh.ProbeAgent(context.Background(), server)
	return err
}

// A rotation interrupted after its post-quantum key was promoted but before
// the classical bridge key was, and an agent installed since that logs in
// only with the (old) bridge key, as an agent too old for the post-quantum
// key would. The resume rolls back, which cannot prove that agent on the old
// post-quantum key, so the controller keeps the new one: nothing changes on
// disk, the agent stays reachable through the bridge key, and the error says
// to update its agent. Once it is updated, the next run rolls back cleanly.
func TestRotateKeysKeepsABridgeOnlyAgentReachableAcrossAPartialPromotion(t *testing.T) {
	t.Parallel()
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "promote:"+fleetcrypto.KeyFileEd25519)
	primary := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	bridge := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519)
	if primary == f.oldKey {
		t.Fatal("setup: the post-quantum key was not promoted")
	}
	lateKeys := f.addLateServer(t, bridge)
	setPreviousKey(t, f.configDir, fleetcrypto.KeyFileEd25519)

	for run := 1; run <= 2; run++ {
		_, err := f.app.RotateKeys()
		var rotationErr *KeyRotationError
		if !errors.As(err, &rotationErr) || !rotationErr.KeptNewKey || !strings.Contains(err.Error(), "fleet sync-agent") {
			t.Fatalf("run %d: RotateKeys() error = %v; want the new key kept and the agent update named", run, err)
		}
		if !KeyRotationInterrupted(f.configDir) {
			t.Fatalf("run %d: the journal was dropped", run)
		}
		if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519); got != bridge {
			t.Fatalf("run %d: the bridge key file changed", run)
		}
		if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519); got != primary {
			t.Fatalf("run %d: the primary key file changed", run)
		}
		if err := f.probeWithFreshApp(t, "late"); err != nil {
			t.Fatalf("run %d: the agent that reads only the bridge key was locked out: %v", run, err)
		}
		if err := f.probeWithFreshApp(t, "loopback"); err != nil {
			t.Fatalf("run %d: loopback was locked out: %v", run, err)
		}
	}
	if _, err := f.app.MigrateToPostQuantumKey(nil); !errors.Is(err, ErrKeyRotationInterrupted) || strings.Contains(err.Error(), "manual repair") {
		t.Fatalf("MigrateToPostQuantumKey() error = %v", err)
	}

	// The agent is updated: it now reads the post-quantum line its install
	// gave it (the primary key at the time) next to the bridge key.
	if err := os.WriteFile(lateKeys, []byte(primary+"\n"+bridge+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "fleet key migrate") {
		t.Fatalf("RotateKeys() after the agent update error = %v", err)
	}
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("journal left behind")
	}
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519); got != bridge {
		t.Fatal("the bridge key file changed")
	}
	if got := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519); got != f.oldKey {
		t.Fatal("the rollback did not restore the old primary key")
	}
	for _, server := range []string{"late", "loopback"} {
		if err := f.probeWithFreshApp(t, server); err != nil {
			t.Fatalf("%s was locked out after the rollback: %v", server, err)
		}
	}
}

// The finish path with an agent installed after promotion that logs in only
// with the (new) bridge key: the rotation cannot prove it on the post-quantum
// key, keeps the new key and changes nothing on disk; the agent stays
// reachable, and after its agent is updated the rotation finishes.
func TestRotateKeysKeepsABridgeOnlyAgentReachableWhenFinishing(t *testing.T) {
	t.Parallel()
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "cleanup:loopback")
	primary := readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	bridge := readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519)
	lateKeys := f.addLateServer(t, bridge)
	setPreviousKey(t, f.configDir, fleetcrypto.KeyFileEd25519)

	_, err := f.app.RotateKeys()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || !rotationErr.KeptNewKey || !strings.Contains(err.Error(), "fleet sync-agent") {
		t.Fatalf("RotateKeys() error = %v; want the new key kept and the agent update named", err)
	}
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("the journal was dropped")
	}
	if readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519) != bridge || readKeyLine(t, f.configDir, fleetcrypto.KeyFileMLDSA44Ed25519) != primary {
		t.Fatal("a key file changed")
	}
	for _, server := range []string{"late", "loopback"} {
		if err := f.probeWithFreshApp(t, server); err != nil {
			t.Fatalf("%s was locked out: %v", server, err)
		}
	}

	if err := os.WriteFile(lateKeys, []byte(primary+"\n"+bridge+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.RotateKeys()
	if err != nil || !strings.Contains(result.Recovered, "finished") {
		t.Fatalf("RotateKeys() after the agent update = %+v, %v", result, err)
	}
	if KeyRotationInterrupted(f.configDir) || readKeyLine(t, f.configDir, fleetcrypto.KeyFileEd25519) != bridge {
		t.Fatal("journal left behind or bridge key changed")
	}
	if authorizesKey(t, lateKeys, f.oldKey) || !authorizesKey(t, lateKeys, primary) {
		t.Fatalf("late agent authorises %q", readAuthorizedFile(t, lateKeys))
	}
	for _, server := range []string{"late", "loopback"} {
		if err := f.probeWithFreshApp(t, server); err != nil {
			t.Fatalf("%s was locked out after the rotation finished: %v", server, err)
		}
	}
}
