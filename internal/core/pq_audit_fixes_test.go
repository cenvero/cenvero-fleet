// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// Regression tests for the post-quantum controller-key audit findings
// (FND-0801 to FND-0807) and the notes folded in with them.

// fipsV1BuildEnv names the variable a FIPS 140-3 v1.0 build (GOFIPS140 with
// the certified module, which has no ML-DSA) sets to say that the missing
// post-quantum support is expected.
const fipsV1BuildEnv = "FLEET_TEST_FIPS_V1_0"

// TestBuildSupportsPostQuantumKeys: every other post-quantum test skips when
// the build cannot make ssh-mldsa44-ed25519 keys, so a toolchain or module
// regression would turn them all into silent skips. A normal build must
// support them; only a build that says it is FIPS v1.0 may not.
func TestBuildSupportsPostQuantumKeys(t *testing.T) {
	if os.Getenv(fipsV1BuildEnv) != "" {
		t.Skipf("%s is set: a FIPS v1.0 build has no ML-DSA", fipsV1BuildEnv)
	}
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Fatalf("this build cannot create ssh-mldsa44-ed25519 keys: release and CI builds must use Go 1.27+ outside FIPS 140 mode (set %s=1 only for a FIPS v1.0 build)", fipsV1BuildEnv)
	}
	if !slices.Contains(transport.SupportedHostKeyAlgos(), ssh.KeyAlgoMLDSA44Ed25519) {
		t.Fatal("the transport does not accept ssh-mldsa44-ed25519 although the build supports it")
	}
}

// ─── FND-0807: a piped empty line is not an answer ───────────────────────────

func TestKeyChooserEmptyLineNeedsTerminal(t *testing.T) {
	skipWithoutPostQuantum(t)
	run := func(input string, interactive bool) (fleetcrypto.Algorithm, error) {
		return keyChooser{
			reader:        bufioReader(input),
			out:           io.Discard,
			current:       fleetcrypto.AlgorithmEd25519,
			requireAnswer: true,
			interactive:   interactive,
		}.choose()
	}
	// Not a terminal: an empty line is refused, never the default.
	for _, input := range []string{"\n", "\n\n\n1\n"} {
		if algo, err := run(input, false); !errors.Is(err, errKeyChoiceNotInteractive) || algo != "" {
			t.Fatalf("non-interactive %q = %q, %v; want errKeyChoiceNotInteractive", input, algo, err)
		}
	}
	// An explicit answer still works without a terminal; EOF stays an error.
	if algo, err := run("1\n", false); err != nil || algo != fleetcrypto.AlgorithmMLDSA44Ed25519 {
		t.Fatalf("non-interactive 1 = %q, %v", algo, err)
	}
	if _, err := run("", false); !errors.Is(err, errNoKeyChoice) {
		t.Fatalf("non-interactive EOF error = %v", err)
	}
	// At a terminal, Enter takes the default.
	if algo, err := run("\n", true); err != nil || algo != fleetcrypto.AlgorithmMLDSA44Ed25519 {
		t.Fatalf("interactive Enter = %q, %v", algo, err)
	}

	// The exported chooser (`fleet key migrate`) decides from the input itself.
	cfg := Config{Crypto: CryptoConfig{Algorithm: "ed25519"}}
	if _, err := ChooseKeyAlgorithmForExistingInstall(cfg, strings.NewReader("\n"), io.Discard); !errors.Is(err, errKeyChoiceNotInteractive) {
		t.Fatalf("ChooseKeyAlgorithmForExistingInstall(piped Enter) error = %v", err)
	}
	setInputIsTerminal(t, true)
	if algo, err := ChooseKeyAlgorithmForExistingInstall(cfg, strings.NewReader("\n"), io.Discard); err != nil || algo != "mldsa44-ed25519" {
		t.Fatalf("ChooseKeyAlgorithmForExistingInstall(terminal Enter) = %q, %v", algo, err)
	}
}

// TestAdjustInitPipedEmptyLineStartsNothing: `yes ” | fleet adjust-init`
// must not generate a key or switch the controller.
func TestAdjustInitPipedEmptyLineStartsNothing(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	before, _ := os.ReadFile(ConfigPath(f.configDir))
	outcome, err := AdjustInitWithOutcome(f.configDir, strings.NewReader(strings.Repeat("\n", 20)), io.Discard)
	if !errors.Is(err, errKeyChoiceNotInteractive) || outcome.StartKeyMigration {
		t.Fatalf("adjust-init with piped empty lines = %+v, %v", outcome, err)
	}
	if after, _ := os.ReadFile(ConfigPath(f.configDir)); !bytes.Equal(before, after) {
		t.Fatal("config changed although no key algorithm was chosen")
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", fleetcrypto.KeyFileMLDSA44Ed25519)); err == nil {
		t.Fatal("a post-quantum key was generated from piped empty input")
	}
}

// ─── FND-0804: adjust-init never writes a stale crypto section ───────────────

// hookReader runs before on its first Read: the moment adjust-init blocks on
// its first prompt, after it has loaded the config.
type hookReader struct {
	before func()
	r      io.Reader
	done   bool
}

func (h *hookReader) Read(p []byte) (int, error) {
	if !h.done {
		h.done = true
		h.before()
	}
	return h.r.Read(p)
}

func TestAdjustInitKeepAfterConcurrentRetirement(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	var migrated KeyMigrationResult
	in := &hookReader{r: strings.NewReader("2\n"), before: func() {
		// Another shell migrates the whole fleet and retires the old key
		// while adjust-init waits for its answer.
		var err error
		migrated, err = f.app.MigrateToPostQuantumKey(nil)
		if err != nil {
			t.Errorf("concurrent MigrateToPostQuantumKey() error = %v", err)
		}
	}}
	var out bytes.Buffer
	outcome, err := AdjustInitWithOutcome(f.configDir, in, &out)
	if err != nil || outcome.StartKeyMigration {
		t.Fatalf("adjust-init keep = %+v, %v\n%s", outcome, err, out.String())
	}
	if !migrated.OldKeyRetired {
		t.Fatalf("the concurrent run did not retire the old key: %+v", migrated)
	}
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Crypto; c.Algorithm != "mldsa44-ed25519" || c.PrimaryKey != fleetcrypto.KeyFileMLDSA44Ed25519 || c.PreviousPrimaryKey != "" || c.HostKey != "id_ed25519" {
		t.Fatalf("adjust-init wrote back the crypto section it loaded before its prompt: %+v", c)
	}
	if cfg.InitVersion != CurrentInitVersion {
		t.Fatalf("init version = %d", cfg.InitVersion)
	}
	// Every process still reaches the server.
	f.reopen(t)
	if _, err := f.app.ProbeAgent(context.Background(), "node"); err != nil {
		t.Fatalf("ProbeAgent() after adjust-init error = %v", err)
	}
}

func TestAdjustInitKeySwitchTakesMigrationLock(t *testing.T) {
	skipWithoutPostQuantum(t)
	saved := keyMigrationLockWait
	keyMigrationLockWait = 200 * time.Millisecond
	t.Cleanup(func() { keyMigrationLockWait = saved })

	f := newMigrationFleet(t, "node")
	before, _ := os.ReadFile(ConfigPath(f.configDir))
	release, err := acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AdjustInitWithOutcome(f.configDir, strings.NewReader("1\n"), io.Discard); !errors.Is(err, ErrKeyMigrationBusy) {
		t.Fatalf("adjust-init while a migration run holds the lock error = %v", err)
	}
	if after, _ := os.ReadFile(ConfigPath(f.configDir)); !bytes.Equal(before, after) {
		t.Fatal("adjust-init saved the config while another run held the lock")
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", fleetcrypto.KeyFileMLDSA44Ed25519)); err == nil {
		t.Fatal("adjust-init generated a key while another run held the lock")
	}
	release()

	// Once the lock is free the switch happens, and is audited like a
	// migration run's own switch.
	outcome, err := AdjustInitWithOutcome(f.configDir, strings.NewReader("1\n"), io.Discard)
	if err != nil || !outcome.StartKeyMigration {
		t.Fatalf("adjust-init = %+v, %v", outcome, err)
	}
	audit, _ := os.ReadFile(filepath.Join(f.configDir, "logs", "_audit.log"))
	if !strings.Contains(string(audit), "key.migrate.start") || !strings.Contains(string(audit), "trigger=adjust-init") {
		t.Fatalf("adjust-init's key switch is not audited:\n%s", audit)
	}
}

// ─── FND-0805: the previous key is never the primary key ─────────────────────

func TestRetirementRefusesPreviousKeyThatIsThePrimary(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	keysDir := filepath.Join(f.configDir, "keys")
	newPub, _ := readPublicKeyLine(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	oldPub, _ := readPublicKeyLine(filepath.Join(keysDir, "id_ed25519.pub"))
	// The agent holds another line too, so removing the post-quantum line
	// would not leave its file empty (which the agent itself refuses).
	if err := os.WriteFile(f.keysPath["node"], []byte(newPub+"\n"+oldPub+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A copy of the post-quantum key under another name is the same key.
	for _, suffix := range []string{"", ".pub"} {
		data, err := os.ReadFile(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keysDir, "id_copy"+suffix), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, previous := range []string{fleetcrypto.KeyFileMLDSA44Ed25519, "id_copy"} {
		setPreviousKey(t, f.configDir, previous)
		f.reopen(t)
		if _, err := f.app.RetirePreviousControllerKey(nil); err == nil || !strings.Contains(err.Error(), "same key") {
			t.Fatalf("previous=%s: RetirePreviousControllerKey() error = %v", previous, err)
		}
		if _, err := f.app.MigrateToPostQuantumKey(nil); err == nil || !strings.Contains(err.Error(), "same key") {
			t.Fatalf("previous=%s: MigrateToPostQuantumKey() error = %v", previous, err)
		}
		if _, ran, err := f.app.ContinueKeyMigration(context.Background(), nil); !ran || err == nil {
			t.Fatalf("previous=%s: ContinueKeyMigration() = ran %v, %v", previous, ran, err)
		}
		if got := f.authorizedKeys(t, "node"); !strings.Contains(got, newPub) {
			t.Fatalf("previous=%s: the controller's only key was removed from the agent:\n%s", previous, got)
		}
		if _, err := f.app.ProbeAgent(context.Background(), "node"); err != nil {
			t.Fatalf("previous=%s: ProbeAgent() error = %v", previous, err)
		}
	}
}

// TestPreparePostQuantumKeyNeverSetsPreviousToPrimary: a config whose
// algorithm was edited back to a classical one while its primary key is
// still the post-quantum file only gets its algorithm corrected; the
// migration then has nothing to retire and the agents keep the key.
func TestPreparePostQuantumKeyNeverSetsPreviousToPrimary(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	keysDir := filepath.Join(f.configDir, "keys")
	newPub, _ := readPublicKeyLine(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	oldPub, _ := readPublicKeyLine(filepath.Join(keysDir, "id_ed25519.pub"))
	if err := os.WriteFile(f.keysPath["node"], []byte(newPub+"\n"+oldPub+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Crypto.Algorithm = "ed25519" // the hand edit
	if err := SaveConfig(ConfigPath(f.configDir), cfg); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, err := f.app.MigrateToPostQuantumKey(nil); err != nil {
		t.Fatalf("MigrateToPostQuantumKey() error = %v", err)
	}
	cfg, _ = LoadConfig(ConfigPath(f.configDir))
	if c := cfg.Crypto; c.Algorithm != "mldsa44-ed25519" || c.PrimaryKey != fleetcrypto.KeyFileMLDSA44Ed25519 || c.PreviousPrimaryKey == c.PrimaryKey {
		t.Fatalf("crypto config after the re-migration: %+v", c)
	}
	if got := f.authorizedKeys(t, "node"); !strings.Contains(got, newPub) {
		t.Fatalf("the controller's only key was removed from the agent:\n%s", got)
	}
	f.reopen(t)
	if _, err := f.app.ProbeAgent(context.Background(), "node"); err != nil {
		t.Fatalf("ProbeAgent() error = %v", err)
	}
}

// ─── notes: ensureControllerKeyFile and usesControllerKey ────────────────────

func TestEnsureControllerKeyFileChecksTheKeyType(t *testing.T) {
	skipWithoutPostQuantum(t)
	configDir := t.TempDir()
	keysDir := filepath.Join(configDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// An Ed25519 key sitting where the post-quantum key belongs.
	if err := fleetcrypto.GenerateKeyFile(keysDir, fleetcrypto.KeyFileEd25519, nil); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", ".pub"} {
		if err := os.Rename(filepath.Join(keysDir, fleetcrypto.KeyFileEd25519+suffix), filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ensureControllerKeyFile(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519); err == nil || !strings.Contains(err.Error(), "not "+ssh.KeyAlgoMLDSA44Ed25519) {
		t.Fatalf("ensureControllerKeyFile() adopted an Ed25519 key as the post-quantum key: %v", err)
	}
	cfg := Config{Crypto: CryptoConfig{Algorithm: "ed25519", PrimaryKey: "id_ed25519"}}
	if _, err := preparePostQuantumKey(configDir, &cfg); err == nil || cfg.Crypto.PostQuantumKey() {
		t.Fatalf("preparePostQuantumKey() over an Ed25519 key = %v, %+v", err, cfg.Crypto)
	}

	// A .pub that belongs to another key is refused too.
	other := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(other, fleetcrypto.KeyFileMLDSA44Ed25519, nil); err != nil {
		t.Fatal(err)
	}
	mixed := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(mixed, fleetcrypto.KeyFileMLDSA44Ed25519, nil); err != nil {
		t.Fatal(err)
	}
	strange, _ := os.ReadFile(filepath.Join(other, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	if err := os.WriteFile(filepath.Join(mixed, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"), strange, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureControllerKeyFile(mixed, fleetcrypto.KeyFileMLDSA44Ed25519); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("ensureControllerKeyFile() accepted a mismatched .pub: %v", err)
	}
}

func TestUsesControllerKeyComparesFilesNotStrings(t *testing.T) {
	keysDir := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(keysDir, fleetcrypto.KeyFileEd25519, nil); err != nil {
		t.Fatal(err)
	}
	oldKey := filepath.Join(keysDir, fleetcrypto.KeyFileEd25519)
	newKey := filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519)
	copied := filepath.Join(t.TempDir(), "fleet_key")
	data, _ := os.ReadFile(oldKey)
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, spelled := range []string{
		keysDir + string(filepath.Separator) + "." + string(filepath.Separator) + fleetcrypto.KeyFileEd25519,
		keysDir + string(filepath.Separator) + string(filepath.Separator) + fleetcrypto.KeyFileEd25519,
		copied,
	} {
		if !usesControllerKey(ServerRecord{KeyPath: spelled}, newKey, oldKey) {
			t.Fatalf("key_path %q (the old controller key) is treated as a key of the server's own", spelled)
		}
	}
	own := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(own, fleetcrypto.KeyFileEd25519, nil); err != nil {
		t.Fatal(err)
	}
	if usesControllerKey(ServerRecord{KeyPath: filepath.Join(own, fleetcrypto.KeyFileEd25519)}, newKey, oldKey) {
		t.Fatal("a server's own key is treated as the controller key")
	}
}

// ─── FND-0806: a stalled agent does not hold the lock ────────────────────────

// serveStalledAgent stands in for an agent that authenticates the controller
// (with authorized only) and opens the fleet channel, then never answers.
func serveStalledAgent(conn net.Conn, host ssh.Signer, authorized ssh.PublicKey) {
	cfg := &ssh.ServerConfig{
		Config: ssh.Config{Ciphers: transport.SupportedCiphers(), KeyExchanges: transport.SupportedKEX(), MACs: transport.SupportedMACs()},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized")
		},
	}
	cfg.AddHostKey(host)
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		// The channel ends with the connection.
		_, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go ssh.DiscardRequests(chReqs)
	}
}

// waitForRun fails the test if run does not return within limit.
func waitForRun(t *testing.T, limit time.Duration, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); run() }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("the run did not finish within %s: a stalled agent holds it (and the key-migration lock)", limit)
	}
}

func TestStalledAgentDoesNotHoldKeyMigrationLock(t *testing.T) {
	skipWithoutPostQuantum(t)
	saved := keyMigrationCallTimeout
	keyMigrationCallTimeout = 2 * time.Second // the healthy agents have to answer in time on a busy machine, too
	t.Cleanup(func() { keyMigrationCallTimeout = saved })

	f := newMigrationFleet(t, "node", "stalled")
	oldSigner, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(f.configDir, "keys", "id_ed25519"), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The stalled agent presents the real agent's host key, so the pin it
	// leaves fits the agent when it recovers below.
	host, err := fleetcrypto.EnsureEd25519Signer(f.agents["127.0.0.1:2202"].HostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	inner := f.app.NetworkDialContext
	f.app.NetworkDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "127.0.0.1:2202" {
			return inner(ctx, network, address)
		}
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40200", address)
		go serveStalledAgent(serverConn, host, oldSigner.PublicKey())
		return clientConn, nil
	}

	// Step 2 (hello over the old key) never gets an answer from "stalled".
	var result KeyMigrationResult
	waitForRun(t, 20*time.Second, func() { result, err = f.app.MigrateToPostQuantumKey(nil) })
	if err != nil {
		t.Fatalf("MigrateToPostQuantumKey() error = %v", err)
	}
	if result.Complete || result.OldKeyRetired || !slices.Equal(result.Migrated, []string{"node"}) {
		t.Fatalf("result with a stalled agent: %+v", result)
	}
	if len(result.Failed) != 1 || result.Failed[0].Server != "stalled" {
		t.Fatalf("the stalled agent is not reported: %+v", result.Failed)
	}
	release, err := acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatalf("the key-migration lock is still held after the run: %v", err)
	}
	release()

	// Retirement: every server accepts the new key, but one agent never
	// answers the removal. The run still ends, and keeps the old key.
	f.app.NetworkDialContext = inner
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || !slices.Equal(result.Migrated, []string{"stalled"}) || !result.OldKeyRetired {
		// "stalled" is an ordinary agent again; it is migrated and the old
		// key retired. Put the old key back for the retirement case below.
		t.Fatalf("migration of the recovered agent = %+v, %v", result, err)
	}
	oldPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	newPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	for _, name := range []string{"node", "stalled"} {
		if err := os.WriteFile(f.keysPath[name], []byte(newPub+"\n"+oldPub+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setPreviousKey(t, f.configDir, "id_ed25519")
	f.agents["127.0.0.1:2202"].AuthorizedKeysMgr = blockingKeysManager{release: stuck}
	waitForRun(t, 20*time.Second, func() { result, err = f.app.RetirePreviousControllerKey(nil) })
	if err == nil || result.OldKeyRetired {
		t.Fatalf("RetirePreviousControllerKey() with a stalled agent = %+v, %v", result, err)
	}
	if cfg, _ := LoadConfig(ConfigPath(f.configDir)); cfg.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("the previous key stopped being offered although a server may still hold it: %+v", cfg.Crypto)
	}
	release, err = acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatalf("the key-migration lock is still held after the retirement: %v", err)
	}
	release()
}

// blockingKeysManager never finishes an authorized-keys change until release
// is closed.
type blockingKeysManager struct{ release <-chan struct{} }

func (m blockingKeysManager) Update(ctx context.Context, _ proto.AuthorizedKeysPayload) (proto.AuthorizedKeysResult, error) {
	select {
	case <-m.release:
	case <-ctx.Done():
	}
	return proto.AuthorizedKeysResult{}, errors.New("stopped")
}

// ─── FND-0801: an unloadable fallback key is skipped ─────────────────────────

func TestUnloadableFallbackKeyDoesNotBlockDirectDial(t *testing.T) {
	skipWithoutPostQuantum(t)
	if runtime.GOOS == "windows" {
		t.Skip("private key permission checks are POSIX-only")
	}
	f := newMigrationFleet(t, "new-agent", "old-agent")
	calls := 0
	f.makeOld("127.0.0.1:2202", &calls)
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || result.Complete {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	// The previous key file is still configured but can no longer be loaded.
	if err := os.Chmod(filepath.Join(f.configDir, "keys", "id_ed25519"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, err := f.app.ProbeAgent(context.Background(), "new-agent"); err != nil {
		t.Fatalf("ProbeAgent() of a server on the new key, with an unloadable fallback key, error = %v", err)
	}
	// A server that needed that key fails, and says why.
	_, err := f.app.ProbeAgent(context.Background(), "old-agent")
	if err == nil || !strings.Contains(err.Error(), "cannot be loaded") {
		t.Fatalf("ProbeAgent() of a server needing the unloadable key error = %v", err)
	}
}

func TestSSHSessionSkipsUnloadableFallbackKeyAndRecordsKeyExchange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent's interactive shell is unix-only")
	}
	app := sshTestApp(t)
	// A previous key is configured but its file cannot be loaded.
	broken := filepath.Join(app.ConfigDir, "keys", "id_broken")
	if err := os.WriteFile(broken, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	setPreviousKey(t, app.ConfigDir, "id_broken")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.Server{
		Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub"),
		SessionShell:       "/bin/sh", SessionHome: t.TempDir(),
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() { stop(); <-done })
	if err := app.AddServer(ServerRecord{Name: "web", Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port,
		Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	if err := app.ReconnectServer("web", true); err != nil { // pin the host key
		t.Fatalf("ReconnectServer() error = %v", err)
	}
	if err := app.updateExistingServer("web", func(s *ServerRecord) bool { s.Observed.KeyExchange = ""; return true }); err != nil {
		t.Fatal(err)
	}
	if err := runSSHWithPipedStdin(t, app, "web", "exit 0\n"); err != nil {
		t.Fatalf("RunSSHSession() with an unloadable fallback key error = %v", err)
	}
	record, err := app.GetServer("web")
	if err != nil || record.Observed.KeyExchange != transport.KEXPostQuantum {
		t.Fatalf("fleet ssh did not record the negotiated key exchange: %q, %v", record.Observed.KeyExchange, err)
	}
}

// ─── FND-0802 / FND-0803: agent installs on a post-quantum controller ────────

func newPostQuantumController(t *testing.T) *App {
	t.Helper()
	skipWithoutPostQuantum(t)
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		UpdateChannel: "stable", UpdatePolicy: update.PolicyDisabled}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

// uploadNamed returns the content of the upload whose path ends in suffix.
func uploadNamed(t *testing.T, req BootstrapRequest, suffix string) string {
	t.Helper()
	for _, upload := range req.Uploads {
		if strings.HasSuffix(upload.Path, suffix) {
			return string(upload.Content)
		}
	}
	t.Fatalf("no upload ending in %s", suffix)
	return ""
}

func classicalLines(keys string) string {
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(keys), "\n") {
		if !strings.HasPrefix(line, ssh.KeyAlgoMLDSA44Ed25519+" ") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n") + "\n"
}

func TestBootstrapOnPostQuantumControllerKeepsAnOldAgentReachable(t *testing.T) {
	app := newPostQuantumController(t)
	keysDir := filepath.Join(app.ConfigDir, "keys")
	pqPub, _ := readPublicKeyLine(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	edPub, _ := readPublicKeyLine(filepath.Join(keysDir, "id_ed25519.pub"))
	if err := app.AddServer(ServerRecord{Name: "web", Address: "127.0.0.1", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	agentBinary := filepath.Join(t.TempDir(), "fleet-agent")
	if err := os.WriteFile(agentBinary, testutil.LinuxProgram(), 0o755); err != nil {
		t.Fatal(err)
	}
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	if _, err := app.BootstrapServer("web", BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary}); err != nil {
		t.Fatalf("BootstrapServer() error = %v", err)
	}
	req := executor.requests[0]
	installed := uploadNamed(t, req, "/agent.keys")
	if !strings.Contains(installed, pqPub) || !strings.Contains(installed, edPub) {
		t.Fatalf("a new agent must authorize a classical key next to the post-quantum one:\n%s", installed)
	}
	// FND-0803: the default login (Fleet's own key) offers the classical
	// key after the post-quantum one.
	if len(req.ExtraPrivateKeyPaths) != 1 || req.ExtraPrivateKeyPaths[0] != filepath.Join(keysDir, "id_ed25519") {
		t.Fatalf("default bootstrap login offers %v after %s", req.ExtraPrivateKeyPaths, req.PrivateKeyPath)
	}
	cfg, _ := LoadConfig(ConfigPath(app.ConfigDir))
	if cfg.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("the classical key installed on the agent is not recorded as the previous key: %+v", cfg.Crypto)
	}

	// The binary turns out to be an agent that cannot read the hybrid line:
	// it authorizes only what it can parse. It is still reachable.
	oldKeysPath := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(oldKeysPath, []byte(classicalLines(installed)), 0o600); err != nil {
		t.Fatal(err)
	}
	old := &agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "host"), AuthorizedKeysPath: oldKeysPath,
		WithheldCapabilities: []string{proto.CapabilityAuthMLDSA44Ed25519}, ReportedVersion: "2.7.0"}
	current := old
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40300", address)
		srv := current
		go func() { _ = srv.ServeConn(serverConn) }()
		return clientConn, nil
	}
	app2, err := Open(app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app2.Close() })
	app2.NetworkDialContext = app.NetworkDialContext
	if _, err := app2.ProbeAgent(context.Background(), "web"); err != nil {
		t.Fatalf("an agent that cannot read the post-quantum key is locked out: %v", err)
	}
	// Nothing retires the classical key while that agent needs it.
	if result, err := app2.MigrateToPostQuantumKey(nil); err != nil || result.OldKeyRetired || !slices.Equal(result.PendingAgentUpdate, []string{"web"}) {
		t.Fatalf("MigrateToPostQuantumKey() with the old agent = %+v, %v", result, err)
	}

	// Once the agent can read the key (updated), the ordinary migration
	// retires the classical key from it.
	newKeysPath := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(newKeysPath, []byte(installed), 0o600); err != nil {
		t.Fatal(err)
	}
	current = &agent.Server{Mode: transport.ModeDirect, HostKeyPath: old.HostKeyPath, AuthorizedKeysPath: newKeysPath}
	result, err := app2.MigrateToPostQuantumKey(nil)
	if err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() with the updated agent = %+v, %v", result, err)
	}
	if got, _ := os.ReadFile(newKeysPath); strings.Contains(string(got), edPub) || !strings.Contains(string(got), pqPub) {
		t.Fatalf("authorized_keys after the retirement:\n%s", got)
	}
	if cfg, _ := LoadConfig(ConfigPath(app.ConfigDir)); cfg.Crypto.PreviousPrimaryKey != "" {
		t.Fatalf("crypto config after the retirement: %+v", cfg.Crypto)
	}
}

func TestAutoInstallOnPostQuantumControllerInstallsClassicalKeyToo(t *testing.T) {
	oldVersion := version.Version
	version.Version = "v1.2.3" // a release install: the target downloads the agent
	t.Cleanup(func() { version.Version = oldVersion })
	app := newPostQuantumController(t)
	keysDir := filepath.Join(app.ConfigDir, "keys")
	edPub, _ := readPublicKeyLine(filepath.Join(keysDir, "id_ed25519.pub"))
	if err := app.AddServer(ServerRecord{Name: "web", Address: "192.0.2.80", Port: 2222, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	executor := &failingAgentInstallExecutor{err: errors.New("stop after request capture")}
	app.BootstrapExecutor = executor
	if err := app.AutoInstallAgentContext(context.Background(), "web", "root", "", "", 22, false); err == nil || len(executor.requests) != 1 {
		t.Fatalf("AutoInstallAgentContext() = %v, %d requests", err, len(executor.requests))
	}
	req := executor.requests[0]
	if keys := uploadNamed(t, req, "/agent.keys"); !strings.Contains(keys, edPub) {
		t.Fatalf("auto-install did not install a classical key next to the post-quantum one:\n%s", keys)
	}
	if len(req.ExtraPrivateKeyPaths) != 1 || req.ExtraPrivateKeyPaths[0] != filepath.Join(keysDir, "id_ed25519") {
		t.Fatalf("default install login offers %v after %s", req.ExtraPrivateKeyPaths, req.PrivateKeyPath)
	}
	// The lock is released once the install is over.
	release, err := acquireKeyMigrationLock(app.ConfigDir)
	if err != nil {
		t.Fatalf("the key-migration lock is still held after the install: %v", err)
	}
	release()
	// A login key of the operator's own gets no fallback.
	own := t.TempDir()
	if err := fleetcrypto.GenerateKeyFile(own, fleetcrypto.KeyFileEd25519, nil); err != nil {
		t.Fatal(err)
	}
	if extra := app.loginFallbackKeyPaths(filepath.Join(own, fleetcrypto.KeyFileEd25519)); len(extra) != 0 {
		t.Fatalf("an operator's own login key gets fallbacks: %v", extra)
	}
}

// raceExecutor runs during in its Bootstrap, standing in for whatever
// happens on the controller while an install is under way.
type raceExecutor struct {
	during func()
}

func (r raceExecutor) Bootstrap(context.Context, BootstrapRequest) error {
	r.during()
	return nil
}

// TestAgentInstallDoesNotHoldLockAndKeepsBridgeKey: the install itself (which
// can take minutes, or wait on a host-key prompt) runs without the
// key-migration lock, and a retirement that clears the previous key while it
// runs does not leave the classical key the new agent was given unoffered.
func TestAgentInstallDoesNotHoldLockAndKeepsBridgeKey(t *testing.T) {
	app := newPostQuantumController(t)
	if err := app.AddServer(ServerRecord{Name: "web", Address: "192.0.2.81", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	agentBinary := filepath.Join(t.TempDir(), "fleet-agent")
	if err := os.WriteFile(agentBinary, testutil.LinuxProgram(), 0o755); err != nil {
		t.Fatal(err)
	}
	app.BootstrapExecutor = raceExecutor{during: func() {
		release, err := acquireKeyMigrationLock(app.ConfigDir)
		if err != nil {
			t.Errorf("the key-migration lock is held during the install: %v", err)
			return
		}
		defer release()
		// A retirement finishing meanwhile.
		setPreviousKey(t, app.ConfigDir, "")
	}}
	if _, err := app.BootstrapServer("web", BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary}); err != nil {
		t.Fatalf("BootstrapServer() error = %v", err)
	}
	if cfg, _ := LoadConfig(ConfigPath(app.ConfigDir)); cfg.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("the classical key installed on the agent is no longer offered: %+v", cfg.Crypto)
	}
}

// TestStaleProcessStopsOfferingRetiredKey: a process opened mid-migration
// (the daemon) stops offering the previous key once another process has
// retired it, instead of offering it until restarted.
func TestStaleProcessStopsOfferingRetiredKey(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node", "old")
	calls := 0
	f.makeOld("127.0.0.1:2202", &calls)
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	daemon, err := Open(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.Close() })
	if got := daemon.serverFallbackKeyPaths(ServerRecord{}); len(got) != 1 || filepath.Base(got[0]) != "id_ed25519" {
		t.Fatalf("mid-migration fallback keys = %v", got)
	}
	old := f.agents["127.0.0.1:2202"]
	*old = agent.Server{Mode: transport.ModeDirect, HostKeyPath: old.HostKeyPath, AuthorizedKeysPath: old.AuthorizedKeysPath}
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	if daemon.Config.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("the stale process's config changed: %+v", daemon.Config.Crypto)
	}
	if got := daemon.serverFallbackKeyPaths(ServerRecord{}); len(got) != 0 {
		t.Fatalf("the stale process still offers the retired key: %v", got)
	}
}

// stockSSHD stands in for a target's system sshd that does not know the
// hybrid key type: it accepts only Ed25519 user keys (authorized), and
// refuses every command, so a login that gets in fails right after.
func stockSSHD(conn net.Conn, host ssh.Signer, authorized ssh.PublicKey) {
	cfg := &ssh.ServerConfig{
		PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoED25519},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized")
		},
	}
	cfg.AddHostKey(host)
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range chReqs {
				_ = req.Reply(false, nil)
			}
			_ = ch.Close()
		}()
	}
}

func TestTeardownLoginOffersClassicalKeyToStockSSHD(t *testing.T) {
	app := newPostQuantumController(t)
	keysDir := filepath.Join(app.ConfigDir, "keys")
	edSigner, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(keysDir, "id_ed25519"), nil)
	if err != nil {
		t.Fatal(err)
	}
	host, err := fleetcrypto.EnsureEd25519Signer(filepath.Join(t.TempDir(), "sshd_host"))
	if err != nil {
		t.Fatal(err)
	}
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40400", address)
		go stockSSHD(serverConn, host, edSigner.PublicKey())
		return clientConn, nil
	}
	server := ServerRecord{Name: "web", Address: "192.0.2.90", Mode: transport.ModeDirect, Agent: AgentInstall{
		Managed: true, LoginUser: "root", LoginPort: 22, ServiceName: "fleet-agent",
		// What bootstrap and auto-install store for the default login.
		LoginKey: filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519),
	}}
	err = app.TeardownAgent(server)
	if err == nil {
		t.Fatal("TeardownAgent() against an sshd that refuses commands succeeded")
	}
	if strings.Contains(err.Error(), "unable to authenticate") || !strings.Contains(err.Error(), "staging directory") {
		t.Fatalf("the default teardown login was not accepted by a stock sshd: %v", err)
	}
}

// ─── helpers ─────────────────────────────────────────────────────────────────

func setPreviousKey(t *testing.T, configDir, previous string) {
	t.Helper()
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Crypto.PreviousPrimaryKey = previous
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
}

func setInputIsTerminal(t *testing.T, interactive bool) {
	t.Helper()
	saved := inputIsTerminal
	inputIsTerminal = func(io.Reader) bool { return interactive }
	t.Cleanup(func() { inputIsTerminal = saved })
}

func bufioReader(input string) *bufio.Reader {
	return bufio.NewReader(strings.NewReader(input))
}

// ─── INT3: nothing records a previous key while a rotation is unfinished ─────

// A direct-mode agent install on a post-quantum controller records the
// classical bridge key as previous_primary_key. With a key rotation
// unfinished that would leave a state the rotation may not resume from, so
// bootstrap and auto-install are refused before anything reaches the target.
func TestAgentInstallRefusedWhileARotationIsInterrupted(t *testing.T) {
	f := newPostQuantumRotationFixture(t)
	f.crashRotationAt(t, "staged:loopback")
	app := f.app
	if err := app.AddServer(ServerRecord{Name: "web", Address: "192.0.2.82", Port: 2222, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	agentBinary := filepath.Join(t.TempDir(), "fleet-agent")
	if err := os.WriteFile(agentBinary, testutil.LinuxProgram(), 0o755); err != nil {
		t.Fatal(err)
	}
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	// The refusal is reported as itself, not as a failure to read a key.
	_, err := app.BootstrapServer("web", BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary})
	if !errors.Is(err, ErrKeyRotationInterrupted) || !strings.Contains(err.Error(), "fleet key rotate") || strings.Contains(err.Error(), "read controller public key") {
		t.Errorf("BootstrapServer() during an unfinished rotation error = %v", err)
	}
	failing := &failingAgentInstallExecutor{err: errors.New("must not be reached")}
	app.BootstrapExecutor = failing
	if err := app.AutoInstallAgentContext(context.Background(), "web", "root", "", "", 22, false); !errors.Is(err, ErrKeyRotationInterrupted) || strings.Contains(err.Error(), "read controller public key") {
		t.Fatalf("AutoInstallAgentContext() during an unfinished rotation error = %v", err)
	}
	if len(executor.requests) != 0 || len(failing.requests) != 0 {
		t.Fatalf("the install reached the target: %d + %d requests", len(executor.requests), len(failing.requests))
	}
	if cfg, _ := LoadConfig(ConfigPath(app.ConfigDir)); cfg.Crypto.PreviousPrimaryKey != "" {
		t.Fatalf("a refused install recorded a previous key: %+v", cfg.Crypto)
	}
	// Once the rotation is finished or rolled back, the install goes ahead.
	if _, err := app.RotateKeys(); err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	app.BootstrapExecutor = executor
	if _, err := app.BootstrapServer("web", BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary}); err != nil || len(executor.requests) != 1 {
		t.Fatalf("BootstrapServer() after the rotation = %v, %d requests", err, len(executor.requests))
	}
}

// adjust-init's switch to the post-quantum key records the current key as
// previous_primary_key; with a rotation unfinished it is refused, and
// nothing is saved or generated.
func TestAdjustInitSwitchRefusedWhileARotationIsInterrupted(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	setRotationCheckpoint(t, f.configDir, func(step string) error {
		if step == "staged:node" {
			panic("injected: process killed")
		}
		return nil
	})
	if !rotateUntilCrash(f.app) {
		t.Fatal("the checkpoint did not fire")
	}
	keyRotationCheckpoints.Delete(f.configDir)
	before, _ := os.ReadFile(ConfigPath(f.configDir))
	outcome, err := AdjustInitWithOutcome(f.configDir, strings.NewReader("1\n"), io.Discard)
	if !errors.Is(err, ErrKeyRotationInterrupted) || !strings.Contains(err.Error(), "fleet key rotate") || outcome.StartKeyMigration {
		t.Fatalf("adjust-init during an unfinished rotation = %+v, %v", outcome, err)
	}
	if after, _ := os.ReadFile(ConfigPath(f.configDir)); !bytes.Equal(before, after) {
		t.Fatal("adjust-init saved the config during an unfinished rotation")
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", fleetcrypto.KeyFileMLDSA44Ed25519)); err == nil {
		t.Fatal("adjust-init generated the post-quantum key during an unfinished rotation")
	}
	// After `fleet key rotate` rolls the rotation back, the switch goes ahead.
	if _, err := f.app.RotateKeys(); err != nil {
		t.Fatalf("RotateKeys() error = %v", err)
	}
	if outcome, err := AdjustInitWithOutcome(f.configDir, strings.NewReader("1\n"), io.Discard); err != nil || !outcome.StartKeyMigration {
		t.Fatalf("adjust-init after the rotation = %+v, %v", outcome, err)
	}
}
