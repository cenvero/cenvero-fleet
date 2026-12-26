// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// unplugLate makes the late server (port 2223) unreachable while the returned
// flag is true.
func (f *directRotationFixture) unplugLate() *atomic.Bool {
	return f.unplug(":2223")
}

func (f *directRotationFixture) unplug(port string) *atomic.Bool {
	down := &atomic.Bool{}
	down.Store(true)
	dial := f.app.NetworkDialContext
	f.app.NetworkDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if down.Load() && strings.HasSuffix(addr, port) {
			return nil, errors.New("injected: no route to host")
		}
		return dial(ctx, network, addr)
	}
	return down
}

func assertFileTrustsOnly(t *testing.T, path, key string) {
	t.Helper()
	if got := readAuthorizedFile(t, path); len(got) != 1 || got[0] != key {
		t.Fatalf("%s authorises %q, want only %q", path, got, key)
	}
}

// auditDetails returns the details of the last entry with this action.
func auditDetails(t *testing.T, app *App, action string) string {
	t.Helper()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	details := ""
	found := false
	for _, e := range entries {
		if e.Action == action {
			details, found = e.Details, true
		}
	}
	if !found {
		t.Fatalf("no %s audit entry", action)
	}
	return details
}

// FND-0290: a record whose mode is "per-server" is a rotation target like any
// other; dialling it used to fail because the record kept that mode.
func TestRotateKeysRotatesAPerServerModeRecord(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	if err := f.app.UpdateServer("loopback", func(s *ServerRecord) error {
		s.Mode = transport.ModePerNode
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if !slices.Equal(result.RotatedServers, []string{"loopback"}) || !slices.Equal(result.VerifiedServers, []string{"loopback"}) {
		t.Fatalf("result = %+v", result)
	}
	f.assertAgentTrustsOnly(t, f.currentKey(t))
	if record, err := f.app.GetServer("loopback"); err != nil || record.Mode != transport.ModePerNode {
		t.Fatalf("the rotation changed the record's mode: %q, %v", record.Mode, err)
	}
}

// FND-0291: with SkipUnreachable one dead server does not keep the old key in
// use. The server left out is reported and remembered, blocks a plain
// rotation, and is moved to the current key once it is back.
func TestRotateKeysSkipsAnUnreachableServerAndCatchesItUp(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	late := f.addLateServer(t, f.oldKey)
	down := f.unplugLate()

	if _, err := f.app.RotateKeys(); err == nil {
		t.Fatal("RotateKeys() rotated although a server could not be reached")
	}
	if f.currentKey(t) != f.oldKey {
		t.Fatal("the refused rotation changed the key")
	}
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("the rollback waits for a server that was never reached")
	}
	f.assertAgentTrustsOnly(t, f.oldKey)

	result, err := f.app.RotateKeysWithOptions(context.Background(), KeyRotationOptions{SkipUnreachable: true})
	if err != nil {
		t.Fatalf("RotateKeysWithOptions(SkipUnreachable) error = %v", err)
	}
	if len(result.UnreachableServers) != 1 || result.UnreachableServers[0].Server != "late" || !strings.Contains(result.UnreachableServers[0].Error, "no route to host") {
		t.Fatalf("UnreachableServers = %+v", result.UnreachableServers)
	}
	if !slices.Equal(result.RotatedServers, []string{"loopback"}) {
		t.Fatalf("RotatedServers = %q", result.RotatedServers)
	}
	second := f.currentKey(t)
	f.assertAgentTrustsOnly(t, second)
	assertFileTrustsOnly(t, late, f.oldKey)
	if details := auditDetails(t, f.app, "key.rotate"); !strings.Contains(details, "late") {
		t.Fatalf("audit details %q do not name the server left out", details)
	}
	plan, err := f.app.PlanKeyRotation()
	if err != nil || !slices.Equal(plan.OnRetiredKey, []string{"late"}) {
		t.Fatalf("PlanKeyRotation() = %+v, %v", plan, err)
	}

	// Still down: a plain rotation refuses before anything changes.
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "late") {
		t.Fatalf("RotateKeys() with a server left behind error = %v", err)
	}
	if f.currentKey(t) != second || KeyRotationInterrupted(f.configDir) {
		t.Fatal("the refused rotation changed something")
	}
	caught, err := f.app.CatchUpKeyRotation(context.Background())
	if err != nil || len(caught.CaughtUp) != 0 || len(caught.Pending) != 1 {
		t.Fatalf("CatchUpKeyRotation() while down = %+v, %v", caught, err)
	}

	// Left out twice: it still trusts only the first key.
	if _, err := f.app.RotateKeysWithOptions(context.Background(), KeyRotationOptions{SkipUnreachable: true}); err != nil {
		t.Fatalf("second skipping rotation error = %v", err)
	}
	third := f.currentKey(t)
	if third == second {
		t.Fatal("the second rotation did not change the key")
	}

	down.Store(false)
	caught, err = f.app.CatchUpKeyRotation(context.Background())
	if err != nil || !slices.Equal(caught.CaughtUp, []string{"late"}) || len(caught.Pending) != 0 {
		t.Fatalf("CatchUpKeyRotation() = %+v, %v", caught, err)
	}
	assertFileTrustsOnly(t, late, third)
	if _, err := os.Stat(retiredKeyServersPath(f.configDir)); !os.IsNotExist(err) {
		t.Fatalf("the list of servers left out is still there: %v", err)
	}
	if _, err := f.app.RotateKeys(); err != nil {
		t.Fatalf("RotateKeys() after catching up error = %v", err)
	}
	assertFileTrustsOnly(t, late, f.currentKey(t))
	f.assertAgentTrustsOnly(t, f.currentKey(t))
}

// FND-0291: a server left out is also caught up by the next rotation itself.
func TestRotateKeysCatchesUpBeforeRotating(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	late := f.addLateServer(t, f.oldKey)
	down := f.unplugLate()
	if _, err := f.app.RotateKeysWithOptions(context.Background(), KeyRotationOptions{SkipUnreachable: true}); err != nil {
		t.Fatal(err)
	}
	down.Store(false)
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if !slices.Equal(result.CaughtUpServers, []string{"late"}) || len(result.RotatedServers) != 2 {
		t.Fatalf("result = %+v", result)
	}
	assertFileTrustsOnly(t, late, f.currentKey(t))
}

// FND-0291: when no server answers, the controller's own network is the
// likely cause, and rotating would lock it out of the whole fleet.
func TestRotateKeysRefusesToSkipEveryServer(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	f.unplug(":2222")
	_, err := f.app.RotateKeysWithOptions(context.Background(), KeyRotationOptions{SkipUnreachable: true})
	if err == nil || !strings.Contains(err.Error(), "no server could be reached") {
		t.Fatalf("error = %v", err)
	}
	if f.currentKey(t) != f.oldKey || KeyRotationInterrupted(f.configDir) {
		t.Fatal("the refused rotation changed something")
	}
}

// A snapshot that a server left out still needs outlives the retention bound.
func TestPruneOldRotationsKeepsProtectedSnapshots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"2020-01-01-000000", "2021-01-01-000000", "2022-01-01-000000"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := pruneOldRotations(root, 1, "2020-01-01-000000")
	if err != nil || len(removed) != 1 || filepath.Base(removed[0]) != "2021-01-01-000000" {
		t.Fatalf("pruneOldRotations() = %q, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "2020-01-01-000000")); err != nil {
		t.Fatalf("the protected snapshot is gone: %v", err)
	}
}

// A list of left-out servers that cannot be read says nothing about which
// archived keys are still in use, so none may be treated as unused.
func TestRetiredKeySnapshotsFailsOnAnUnreadableList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if names, err := retiredKeySnapshots(dir); err != nil || len(names) != 0 {
		t.Fatalf("without a list: %q, %v", names, err)
	}
	path := retiredKeyServersPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if names, err := retiredKeySnapshots(dir); err == nil {
		t.Fatalf("an unreadable list was read as %q", names)
	}
}

// Stopping a rotation (Ctrl-C) rolls it back; the rollback itself still
// reaches the servers.
func TestRotateKeysCancelledIsRolledBack(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "cleanup:loopback" {
			cancel()
		}
		return nil
	})
	_, err := f.app.RotateKeysWithOptions(ctx, KeyRotationOptions{})
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || !errors.Is(err, context.Canceled) || !rotationErr.complete() {
		t.Fatalf("error = %v, want a complete rollback after the cancellation", err)
	}
	if f.currentKey(t) != f.oldKey {
		t.Fatal("the controller key was not restored")
	}
	f.assertAgentTrustsOnly(t, f.oldKey)
	assertRotationSecretSurvives(t, f.configDir)
	if details := auditDetails(t, f.app, "key.rotate.failed"); !strings.Contains(details, "rolled_back=true") || !strings.Contains(details, "context canceled") {
		t.Fatalf("audit details of the failed rotation = %q", details)
	}
}

// FND-0293: a rotation that is complete reports what it did even when its
// audit entry cannot be written.
func TestRotateKeysReportsTheResultWhenTheAuditEntryFails(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	f.app.AuditLog = logs.NewAuditLog(t.TempDir()) // a directory: every append fails
	result, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() error = %v, want the result of the finished rotation", err)
	}
	if !slices.Equal(result.RotatedServers, []string{"loopback"}) || result.RotationDir == "" {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "audit") {
		t.Fatalf("Warnings = %q", result.Warnings)
	}
	f.assertAgentTrustsOnly(t, f.currentKey(t))
}

// FND-0235: re-sealing for a new key keeps every value bound to its secret. A
// value moved to another name stays refused, and does not stop the rotation.
func TestResealKeepsSecretsBoundToTheirNames(t *testing.T) {
	t.Parallel()
	configDir := initConfigDir(t)
	onDisk, err := DeriveSecretKey(configDir)
	if err != nil {
		t.Fatal(err)
	}
	old := make([]byte, len(onDisk))
	for i := range old {
		old[i] = onDisk[i] ^ 0x5a
	}
	bound, err := sealSecretValue(old, "alpha", "one")
	if err != nil {
		t.Fatal(err)
	}
	unbound, err := encryptValue(old, "three")
	if err != nil {
		t.Fatal(err)
	}
	s := NewSecretStore(configDir)
	if err := s.write(secretsDocument{Secrets: map[string]secretRecord{
		"alpha": {Value: bound, Enc: secretEncMarker},
		"moved": {Value: bound, Enc: secretEncMarker},
		"early": {Value: unbound, Enc: secretEncMarker},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := resealSecretsForKeyOnDisk(configDir, [][]byte{old}); err != nil {
		t.Fatalf("resealSecretsForKeyOnDisk() error = %v", err)
	}
	store := NewSecretStore(configDir)
	for name, want := range map[string]string{"alpha": "one", "early": "three"} {
		if got, err := store.Get(name); err != nil || got != want {
			t.Fatalf("Get(%s) = %q, %v", name, got, err)
		}
	}
	if got, err := store.Get("moved"); err == nil {
		t.Fatalf("Get(moved) = %q: re-sealing accepted a value sealed for another secret", got)
	}
	doc, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	for name, prefix := range map[string]string{"alpha": "n1:alpha:", "moved": "n1:alpha:", "early": "n1:early:"} {
		if !strings.HasPrefix(doc.Secrets[name].Value, prefix) {
			t.Fatalf("%s is stored as %.12q, want it bound as %q", name, doc.Secrets[name].Value, prefix)
		}
	}
}

// The rollback paths of FND-0789.

func assertRotationRolledBack(t *testing.T, f *directRotationFixture, err error) {
	t.Helper()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || !rotationErr.complete() {
		t.Fatalf("RotateKeys() error = %v, want a complete rollback", err)
	}
	if f.currentKey(t) != f.oldKey {
		t.Fatal("the controller key was not restored")
	}
	f.assertPrivateMatchesPublic(t, f.oldKey)
	f.assertAgentTrustsOnly(t, f.oldKey)
	assertRotationSecretSurvives(t, f.configDir)
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("a complete rollback left the journal behind")
	}
}

func TestRotateKeysRollsBackAStagingFailure(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	f.manager.setFaults(func(p proto.AuthorizedKeysPayload) bool { return len(p.AddKeys) > 0 }, nil)
	_, err := f.app.RotateKeys()
	if err == nil || !strings.Contains(err.Error(), "add the new controller key") {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	assertRotationRolledBack(t, f, err)
}

func TestRotateKeysRollsBackWhenTheNewKeyIsNotAccepted(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "staged:loopback" { // the agent said yes but does not keep the key
			return os.WriteFile(f.authorizedKeys, []byte(f.oldKey+"\n"), 0o600)
		}
		return nil
	})
	_, err := f.app.RotateKeys()
	if err == nil || !strings.Contains(err.Error(), "log in with the new controller key") {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	assertRotationRolledBack(t, f, err)
}

// The second of two servers fails after the previous key was already taken off
// the first: the first gets it back.
func TestRotateKeysRollsBackAServerAlreadyCleaned(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	late := f.addLateServer(t, f.oldKey) // listed, and so cleaned, before loopback
	f.manager.setFaults(isOldKeyRemoval(f.oldKey), nil)
	cleaned := false
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "cleanup:loopback" {
			cleaned = !authorizesKey(t, late, f.oldKey)
		}
		return nil
	})
	_, err := f.app.RotateKeys()
	if !cleaned {
		t.Fatal("setup: the first server still had the previous key when the second failed")
	}
	assertRotationRolledBack(t, f, err)
	assertFileTrustsOnly(t, late, f.oldKey)
}

// Secrets that cannot be re-sealed stop the promotion, and the rollback too:
// nothing is deleted, and the next run finishes the rollback once they are
// readable again.
func TestRotateKeysResumesAfterAResealFailure(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	storeRotationSecret(t, f.configDir)
	good, err := os.ReadFile(SecretsPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "promote:id_ed25519" {
			return os.WriteFile(SecretsPath(f.configDir), []byte("{not json"), 0o600)
		}
		return nil
	})
	_, err = f.app.RotateKeys()
	var rotationErr *KeyRotationError
	if !errors.As(err, &rotationErr) || rotationErr.RolledBack || !rotationErr.Pending {
		t.Fatalf("RotateKeys() error = %v, want an unfinished rollback", err)
	}
	if _, err := os.Stat(filepath.Join(rotationErr.NewKeyDir, "id_ed25519")); err != nil {
		t.Fatalf("the new key's copy is gone: %v", err)
	}
	keyRotationCheckpoints.Delete(f.configDir)
	if err := os.WriteFile(SecretsPath(f.configDir), good, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.RotateKeys()
	if err != nil || !strings.Contains(result.Recovered, "rolled back") {
		t.Fatalf("RotateKeys() after the repair = %+v, %v", result, err)
	}
	f.assertAgentTrustsOnly(t, f.currentKey(t))
	assertRotationSecretSurvives(t, f.configDir)
}

// steps records what a rotation says about its progress.
func steps(out *[]string) func(KeyRotationStep, int, int) {
	return func(step KeyRotationStep, done, total int) {
		*out = append(*out, fmt.Sprintf("%s %d/%d", step, done, total))
	}
}

func TestARotationSaysHowFarItIs(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	f.addLateServer(t, f.oldKey)
	var said []string
	if _, err := f.app.RotateKeysWithOptions(t.Context(), KeyRotationOptions{Progress: steps(&said)}); err != nil {
		t.Fatal(err)
	}
	want := []string{"check 0/0", "spread 0/2", "spread 1/2", "spread 2/2", "prove 0/2", "prove 1/2", "prove 2/2", "switch 0/0", "clean 0/2", "clean 1/2", "clean 2/2"}
	if !slices.Equal(said, want) {
		t.Errorf("said %q, want %q", said, want)
	}
	// One that is taken back says so, and the next is not told about.
	said = nil
	f.unplugLate()
	if _, err := f.app.RotateKeysWithOptions(t.Context(), KeyRotationOptions{Progress: steps(&said)}); err == nil {
		t.Fatal("a rotation without one of the servers")
	}
	if !slices.Contains(said, "back 0/0") || slices.Contains(said, "switch 0/0") {
		t.Errorf("said %q", said)
	}
	n := len(said)
	_, _ = f.app.RotateKeys()
	if len(said) != n {
		t.Errorf("a rotation nobody asked about said %q", said[n:])
	}
}

func TestTheKeysAndWhoAcceptsThem(t *testing.T) {
	t.Parallel()
	f := newDirectRotationFixture(t, ServerRecord{})
	f.addLateServer(t, f.oldKey)
	own := filepath.Join(t.TempDir(), "own")
	if err := os.WriteFile(own, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.app.AddServer(ServerRecord{Name: "own", Address: "127.0.0.1", Port: 2224, Mode: transport.ModeDirect, User: "cenvero-agent", KeyPath: own}); err != nil {
		t.Fatal(err)
	}
	state := func() ([]ControllerKey, map[string]string) {
		t.Helper()
		keys, holders, err := f.app.ControllerKeys()
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]string{}
		for _, h := range holders {
			states[h.Server] = h.State
		}
		return keys, states
	}
	keys, states := state()
	first := keys[0]
	if len(keys) != 1 || !first.Current || first.Algorithm != "ed25519" || first.PostQuantum || first.Role != KeyRoleSignIn || !strings.HasPrefix(first.Fingerprint, "SHA256:") || first.Since.IsZero() {
		t.Errorf("keys %+v", keys)
	}
	if !maps.Equal(states, map[string]string{"loopback": "current", "late": "current", "own": "own"}) {
		t.Errorf("%v", states)
	}
	f.unplugLate()
	if _, err := f.app.RotateKeysWithOptions(t.Context(), KeyRotationOptions{SkipUnreachable: true}); err != nil {
		t.Fatal(err)
	}
	keys, states = state()
	if len(keys) != 2 || !keys[0].Current || keys[0].Fingerprint == first.Fingerprint || keys[1].Current || keys[1].Fingerprint != first.Fingerprint {
		t.Errorf("keys after one that left a server out: %+v", keys)
	}
	if !maps.Equal(states, map[string]string{"loopback": "current", "late": "old", "own": "own"}) {
		t.Errorf("%v", states)
	}
	// With a server that connects to fleet, the key it knows fleet by counts too.
	if err := f.app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	if _, states = state(); states["rev"] != KeyHolderCurrent {
		t.Errorf("%v", states)
	}
}
