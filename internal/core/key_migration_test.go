// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func skipWithoutPostQuantum(t *testing.T) {
	t.Helper()
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
}

// ─── chooser ─────────────────────────────────────────────────────────────────

func runChooser(input string, current fleetcrypto.Algorithm, requireAnswer bool) (fleetcrypto.Algorithm, string, error) {
	var out bytes.Buffer
	algo, err := keyChooser{
		reader:        bufio.NewReader(strings.NewReader(input)),
		out:           &out,
		indent:        "  ",
		current:       current,
		requireAnswer: requireAnswer,
		// As at a terminal; TestKeyChooserEmptyLineNeedsTerminal covers
		// piped input.
		interactive: true,
	}.choose()
	return algo, out.String(), err
}

func TestKeyChooserDefaultsToPostQuantum(t *testing.T) {
	skipWithoutPostQuantum(t)
	for _, input := range []string{"\n", "1\n", ""} {
		algo, out, err := runChooser(input, "", false)
		if err != nil || algo != fleetcrypto.AlgorithmMLDSA44Ed25519 {
			t.Fatalf("input %q: chose %q, %v", input, algo, err)
		}
		// Numbered, recommended first, legacy algorithms not on the first screen.
		first, second, third := strings.Index(out, "[1] ML-DSA-44 + Ed25519"), strings.Index(out, "[2] Ed25519"), strings.Index(out, "[3] Legacy algorithms")
		if first < 0 || second < first || third < second {
			t.Fatalf("options are not listed recommended-first:\n%s", out)
		}
		if strings.Contains(out, "RSA-4096") {
			t.Fatalf("a legacy algorithm is offered on the first screen:\n%s", out)
		}
	}
	if algo, _, err := runChooser("2\n", "", false); err != nil || algo != fleetcrypto.AlgorithmEd25519 {
		t.Fatalf("choice 2 = %q, %v", algo, err)
	}
	// Anything that is not an option is asked again, not taken as a default.
	if algo, out, err := runChooser("7\n2\n", "", false); err != nil || algo != fleetcrypto.AlgorithmEd25519 || !strings.Contains(out, "Please enter 1, 2 or 3.") {
		t.Fatalf("invalid then 2 = %q, %v\n%s", algo, err, out)
	}
}

func TestKeyChooserLegacyNeedsThreeConfirmations(t *testing.T) {
	skipWithoutPostQuantum(t)
	// All three confirmed, then the sub-choice.
	algo, out, err := runChooser("3\ny\nyes\ny\n1\n", "", false)
	if err != nil || algo != fleetcrypto.AlgorithmRSA4096 {
		t.Fatalf("confirmed legacy choice = %q, %v\n%s", algo, err, out)
	}
	for _, want := range []string{"WARNING 1 of 3", "NOT quantum-safe", "WARNING 2 of 3", "slower", "WARNING 3 of 3", "only for peers too old"} {
		if !strings.Contains(out, want) {
			t.Fatalf("legacy path does not show %q:\n%s", want, out)
		}
	}
	if algo, _, err := runChooser("3\ny\ny\ny\n2\n", "", false); err != nil || algo != fleetcrypto.AlgorithmBoth {
		t.Fatalf("legacy sub-choice 2 = %q, %v", algo, err)
	}

	// Refusal at each warning — an explicit no, or just Enter, since the
	// default answer is no — returns to the main list; the next line picks.
	for _, input := range []string{
		"3\nn\n2\n",          // no at warning 1
		"3\n\n2\n",           // Enter at warning 1
		"3\ny\nn\n2\n",       // no at warning 2
		"3\ny\ny\n\n2\n",     // Enter at warning 3
		"3\ny\ny\ny\n\n2\n",  // all confirmed, Enter at the sub-choice (no default there)
		"3\ny\ny\ny\n9\n2\n", // all confirmed, not an option at the sub-choice
	} {
		algo, out, err := runChooser(input, "", false)
		if err != nil || algo != fleetcrypto.AlgorithmEd25519 {
			t.Fatalf("input %q: chose %q, %v\n%s", input, algo, err, out)
		}
		if !strings.Contains(out, "No legacy algorithm selected.") {
			t.Fatalf("input %q: backing out was not reported:\n%s", input, out)
		}
	}
	// Input that ends inside the warnings never yields a legacy algorithm.
	if algo, _, err := runChooser("3\ny\ny\n", "", false); err != nil || algo.Legacy() {
		t.Fatalf("truncated legacy confirmation chose %q, %v", algo, err)
	}
}

func TestKeyChooserForExistingInstall(t *testing.T) {
	skipWithoutPostQuantum(t)
	// Input that ends without an answer must never start a rotation.
	for _, input := range []string{"", "3\ny\ny\n"} {
		if algo, _, err := runChooser(input, fleetcrypto.AlgorithmEd25519, true); !errors.Is(err, errNoKeyChoice) {
			t.Fatalf("input %q on an existing install = %q, %v; want errNoKeyChoice", input, algo, err)
		}
	}
	// Enter still means the default, post-quantum.
	if algo, out, err := runChooser("\n", fleetcrypto.AlgorithmEd25519, true); err != nil || algo != fleetcrypto.AlgorithmMLDSA44Ed25519 || !strings.Contains(out, "[current]") {
		t.Fatalf("Enter on an existing install = %q, %v\n%s", algo, err, out)
	}
	// Keeping the current algorithm is allowed.
	if algo, _, err := runChooser("2\n", fleetcrypto.AlgorithmEd25519, true); err != nil || algo != fleetcrypto.AlgorithmEd25519 {
		t.Fatalf("keep ed25519 = %q, %v", algo, err)
	}
	// A classical-to-classical change is refused and asked again.
	algo, out, err := runChooser("2\n1\n", fleetcrypto.AlgorithmRSA4096, true)
	if err != nil || algo != fleetcrypto.AlgorithmMLDSA44Ed25519 || !strings.Contains(out, "is not supported") {
		t.Fatalf("rsa-4096 → ed25519 then 1 = %q, %v\n%s", algo, err, out)
	}
}

// ─── init ────────────────────────────────────────────────────────────────────

func TestInitializeDefaultsToPostQuantumAndGatesLegacy(t *testing.T) {
	skipWithoutPostQuantum(t)
	configDir := filepath.Join(t.TempDir(), "fleet")
	result, err := Initialize(InitOptions{ConfigDir: configDir, DefaultMode: transport.ModeDirect, UpdatePolicy: update.PolicyDisabled})
	if err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	c := result.Config.Crypto
	if c.Algorithm != "mldsa44-ed25519" || c.PrimaryKey != "id_mldsa44_ed25519" || c.HostKey != "id_ed25519" || c.PreviousPrimaryKey != "" {
		t.Fatalf("unexpected crypto config for a new install: %+v", c)
	}
	if result.Config.InitVersion != CurrentInitVersion {
		t.Fatalf("init version = %d", result.Config.InitVersion)
	}
	for _, name := range []string{"id_mldsa44_ed25519", "id_mldsa44_ed25519.pub", "id_ed25519", "id_ed25519.pub"} {
		if _, err := os.Stat(filepath.Join(configDir, "keys", name)); err != nil {
			t.Fatalf("missing key file %s: %v", name, err)
		}
	}
	// A new post-quantum install is told nothing about its key.
	for _, n := range CollectNotices(configDir) {
		if n.ID == "key-algorithm" || n.ID == "key-migration" {
			t.Fatalf("unexpected notice on a new post-quantum install: %+v", n)
		}
	}

	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	// The reverse-mode host key stays Ed25519; the client key is the hybrid.
	fingerprint, err := app.ControllerHostKeyFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(configDir, "keys", "id_ed25519"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint != ssh.FingerprintSHA256(hostSigner.PublicKey()) || hostSigner.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("controller host key is not the Ed25519 key (fingerprint %s)", fingerprint)
	}
	if got := app.serverPrivateKeyPath(ServerRecord{}); filepath.Base(got) != "id_mldsa44_ed25519" {
		t.Fatalf("client key = %s", got)
	}
	if extra := app.serverFallbackKeyPaths(ServerRecord{}); len(extra) != 0 {
		t.Fatalf("a new install offers a fallback key: %v", extra)
	}
	// Only the hybrid key is authorized by the controller's own key set —
	// not the host key. (An agent install adds the classical host key next
	// to it until the new agent is proven to read the hybrid key: see
	// TestBootstrapOnPostQuantumControllerKeepsAnOldAgentReachable.)
	authorized, err := app.controllerAuthorizedKeys()
	if err != nil || strings.Count(strings.TrimSpace(string(authorized)), "\n") != 0 || !strings.HasPrefix(string(authorized), ssh.KeyAlgoMLDSA44Ed25519+" ") {
		t.Fatalf("authorized keys for a new agent = %q, %v", authorized, err)
	}
	// Secrets work on a new post-quantum install. Their key comes from the
	// Ed25519 host key file, never from the post-quantum key.
	storeRotationSecret(t, configDir)
	assertRotationSecretSurvives(t, configDir)
	if pin, err := os.ReadFile(filepath.Join(configDir, "keys", secretKeySourceFile)); err != nil || strings.TrimSpace(string(pin)) != "controller:id_ed25519" {
		t.Fatalf("secret key source on a new post-quantum install = %q, %v", pin, err)
	}

	// Legacy algorithms need the explicit acknowledgement.
	for _, legacy := range []string{"rsa-4096", "both"} {
		dir := filepath.Join(t.TempDir(), "fleet")
		_, err := Initialize(InitOptions{ConfigDir: dir, CryptoAlgorithm: legacy})
		if err == nil || !strings.Contains(err.Error(), "--accept-legacy-crypto") {
			t.Fatalf("Initialize(%s) without acknowledgement error = %v", legacy, err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "keys", "id_rsa4096")); statErr == nil {
			t.Fatalf("a %s key was generated without acknowledgement", legacy)
		}
	}
	dir := filepath.Join(t.TempDir(), "fleet")
	res, err := Initialize(InitOptions{ConfigDir: dir, CryptoAlgorithm: "both", AcceptLegacyCrypto: true})
	if err != nil || res.Config.Crypto.PrimaryKey != "id_ed25519" || res.Config.Crypto.HostKey != "" {
		t.Fatalf("Initialize(both, acknowledged) = %+v, %v", res.Config.Crypto, err)
	}
	if _, err := Initialize(InitOptions{ConfigDir: filepath.Join(t.TempDir(), "fleet"), CryptoAlgorithm: "ssh-mldsa-44"}); err == nil {
		t.Fatal("a non-standard pure ML-DSA algorithm was accepted")
	}
}

// ─── migration ───────────────────────────────────────────────────────────────

// migrationFleet is a controller as 2.7.0 left it (Ed25519 key, init version
// 3) with in-process direct-mode agents, each with its own authorized_keys.
type migrationFleet struct {
	configDir string
	app       *App
	agents    map[string]*agent.Server // by "address:port"
	keysPath  map[string]string        // server name → authorized_keys path
	dials     map[string]int
}

func newMigrationFleet(t *testing.T, names ...string) *migrationFleet {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyDisabled, // CollectNotices must not go looking for updates
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	// Put the config back to what a 2.7.0 install has on disk.
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.InitVersion = 3
	if err := SaveConfig(ConfigPath(configDir), cfg); err != nil {
		t.Fatal(err)
	}
	oldKey, err := readPublicKeyLine(filepath.Join(configDir, "keys", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	f := &migrationFleet{configDir: configDir, agents: map[string]*agent.Server{}, keysPath: map[string]string{}, dials: map[string]int{}}
	f.reopen(t)
	for i, name := range names {
		path := filepath.Join(t.TempDir(), "authorized_keys")
		if err := os.WriteFile(path, []byte(oldKey+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		port := 2201 + i
		f.keysPath[name] = path
		f.agents[fmt.Sprintf("127.0.0.1:%d", port)] = &agent.Server{
			Mode:               transport.ModeDirect,
			HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
			AuthorizedKeysPath: path,
		}
		if err := f.app.AddServer(ServerRecord{Name: name, Address: "127.0.0.1", Port: port, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
			t.Fatalf("AddServer(%s) error = %v", name, err)
		}
	}
	return f
}

// reopen loads the App afresh from disk, as the next command would.
func (f *migrationFleet) reopen(t *testing.T) {
	t.Helper()
	if f.app != nil {
		f.app.Close()
	}
	app, err := Open(f.configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { app.Close() })
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		srv, ok := f.agents[address]
		if !ok || srv == nil {
			return nil, fmt.Errorf("connection refused: %s", address)
		}
		f.dials[address]++
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40100", address)
		go func() { _ = srv.ServeConn(serverConn) }()
		return clientConn, nil
	}
	f.app = app
}

// makeOld turns a server's agent into one that predates the post-quantum key:
// it does not advertise the capability, and (like such an agent's parser)
// would refuse a key line of that type. calls counts auth.update_keys calls.
func (f *migrationFleet) makeOld(address string, calls *int) {
	srv := f.agents[address]
	srv.WithheldCapabilities = []string{proto.CapabilityAuthMLDSA44Ed25519}
	srv.ReportedVersion = "2.7.0"
	srv.AuthorizedKeysMgr = countingKeysManager{calls: calls}
}

func (f *migrationFleet) authorizedKeys(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(f.keysPath[name])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMigrateToPostQuantumKeyGatesOnAgentCapability(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "new-agent", "old-agent", "offline")
	oldAgentCalls := 0
	f.makeOld("127.0.0.1:2202", &oldAgentCalls)
	old := f.agents["127.0.0.1:2202"]
	offline := f.agents["127.0.0.1:2203"]
	f.agents["127.0.0.1:2203"] = nil

	storeRotationSecret(t, f.configDir)
	oldKeyBytes, err := os.ReadFile(filepath.Join(f.configDir, "keys", "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	oldPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	if ids := noticeIDs(CollectNotices(f.configDir)); ids["key-algorithm"].Fix != "fleet adjust-init" {
		t.Fatalf("a 2.7.0 install with a classical key is not told to re-select: %+v", ids)
	}

	var progress bytes.Buffer
	result, err := f.app.MigrateToPostQuantumKey(&progress)
	if err != nil {
		t.Fatalf("MigrateToPostQuantumKey() error = %v\n%s", err, progress.String())
	}
	if !result.KeyGenerated || result.Complete || result.OldKeyRetired {
		t.Fatalf("unexpected result flags: %+v", result)
	}
	if !slices.Equal(result.Migrated, []string{"new-agent"}) || !slices.Equal(result.PendingAgentUpdate, []string{"old-agent"}) {
		t.Fatalf("migrated=%v pending=%v", result.Migrated, result.PendingAgentUpdate)
	}
	if len(result.Failed) != 1 || result.Failed[0].Server != "offline" {
		t.Fatalf("failed=%+v", result.Failed)
	}
	if !strings.Contains(progress.String(), "Key rotation is starting") || !strings.Contains(progress.String(), "pending agent update") {
		t.Fatalf("progress output:\n%s", progress.String())
	}

	// The new agent holds both keys; the old agent was never sent the new one.
	newPub, err := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.authorizedKeys(t, "new-agent"); !strings.Contains(got, newPub) || !strings.Contains(got, oldPub) {
		t.Fatalf("new agent's authorized_keys should hold both keys:\n%s", got)
	}
	if got := f.authorizedKeys(t, "old-agent"); got != oldPub+"\n" {
		t.Fatalf("old agent's authorized_keys was changed:\n%s", got)
	}
	if oldAgentCalls != 0 {
		t.Fatalf("auth.update_keys was sent to an agent without the capability (%d calls)", oldAgentCalls)
	}
	// Asking a server whether it takes the new key is not a health check: the
	// "no" of a server that was not given it must not mark it unreachable.
	assertReachable := func(when string) {
		t.Helper()
		record, err := f.app.GetServer("old-agent")
		if err != nil || !record.Observed.Reachable || record.Observed.LastError != "" {
			t.Fatalf("%s: old-agent recorded as unreachable (%q, %v)", when, record.Observed.LastError, err)
		}
	}
	assertReachable("after the migration")

	// The old key is untouched on disk, still the host key, still offered.
	after, _ := os.ReadFile(filepath.Join(f.configDir, "keys", "id_ed25519"))
	if !bytes.Equal(after, oldKeyBytes) {
		t.Fatal("the previous controller key file changed")
	}
	c := f.app.Config.Crypto
	if c.Algorithm != "mldsa44-ed25519" || c.PrimaryKey != "id_mldsa44_ed25519" || c.HostKey != "id_ed25519" || c.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("crypto config after migration: %+v", c)
	}
	// Secrets: same key source, same key — readable now and after a restart.
	assertRotationSecretSurvives(t, f.configDir)

	// A fresh process: both agents still answer ordinary calls (the old one
	// through the previous key, offered after the new one), the secret still
	// decrypts, and the unfinished migration is reported.
	f.reopen(t)
	assertRotationSecretSurvives(t, f.configDir)
	for _, name := range []string{"new-agent", "old-agent"} {
		if _, err := f.app.ProbeAgent(context.Background(), name); err != nil {
			t.Fatalf("ProbeAgent(%s) after migration error = %v", name, err)
		}
	}
	notices := noticeIDs(CollectNotices(f.configDir))
	if notices["key-migration"].Fix != "fleet key migrate" {
		t.Fatalf("unfinished migration is not reported: %+v", notices)
	}
	if !strings.Contains(notices["key-migration"].Detail, "records it as the previous key") {
		t.Fatalf("the notice does not explain the classical key recorded by agent installs: %q", notices["key-migration"].Detail)
	}
	if _, stillAsked := notices["key-algorithm"]; stillAsked {
		t.Fatal("still told to re-select after choosing the post-quantum key")
	}

	// While it is unfinished, a plain rotation and a retire both refuse.
	if _, err := f.app.RotateKeys(); err == nil || !strings.Contains(err.Error(), "fleet key migrate") {
		t.Fatalf("RotateKeys() during a migration error = %v", err)
	}
	if _, err := f.app.RetirePreviousControllerKey(nil); err == nil || !strings.Contains(err.Error(), "NOT retired") {
		t.Fatalf("RetirePreviousControllerKey() with pending servers error = %v", err)
	}
	if got := f.authorizedKeys(t, "new-agent"); !strings.Contains(got, oldPub) {
		t.Fatal("a refused retire removed the previous key from a server")
	}
	assertReachable("after a refused retire")

	// The background helper has the migration on its list while it is
	// unfinished; nothing else is pending, so a re-run without changes keeps
	// the previous key exactly where it was.
	if !keyMigrationPending(f.configDir, time.Now()) {
		t.Fatal("the helper does not see the unfinished migration")
	}
	if again, ran, err := f.app.ContinueKeyMigration(context.Background(), nil); err != nil || !ran || again.OldKeyRetired || again.Complete {
		t.Fatalf("ContinueKeyMigration() with servers still pending = %+v, ran=%v, %v", again, ran, err)
	}
	if got := f.authorizedKeys(t, "new-agent"); !strings.Contains(got, oldPub) {
		t.Fatal("the previous key was removed while servers still need it")
	}

	// Resume, the way the background helper does it: the old agent is
	// updated and the offline one comes back. The last pending server is
	// migrated, so the same run retires the previous key by itself.
	*old = agent.Server{Mode: transport.ModeDirect, HostKeyPath: old.HostKeyPath, AuthorizedKeysPath: old.AuthorizedKeysPath}
	f.agents["127.0.0.1:2203"] = offline
	result, ran, err := f.app.ContinueKeyMigration(context.Background(), nil)
	if err != nil || !ran {
		t.Fatalf("ContinueKeyMigration() = ran %v, %v", ran, err)
	}
	if result.KeyGenerated {
		t.Fatal("a re-run generated another key")
	}
	if !slices.Equal(result.AlreadyMigrated, []string{"new-agent"}) || !slices.Equal(result.Migrated, []string{"offline", "old-agent"}) || !result.Complete {
		t.Fatalf("resume: already=%v migrated=%v complete=%v failed=%+v pending=%v", result.AlreadyMigrated, result.Migrated, result.Complete, result.Failed, result.PendingAgentUpdate)
	}
	if after, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519.pub")); after != newPub {
		t.Fatal("the post-quantum key changed between runs")
	}

	// Retired automatically: gone from the servers, kept on the controller.
	if !result.OldKeyRetired || len(result.OldKeyRemoved) != 3 || result.RetireError != "" {
		t.Fatalf("automatic retirement: %+v", result)
	}
	if f.app.Config.Crypto.PreviousPrimaryKey != "" || keyMigrationPending(f.configDir, time.Now()) {
		t.Fatalf("the previous key is still offered after the automatic retirement: %+v", f.app.Config.Crypto)
	}
	// The manual trigger now has nothing left to do.
	if retired, err := f.app.RetirePreviousControllerKey(nil); err != nil || !retired.OldKeyRetired || len(retired.OldKeyRemoved) != 0 {
		t.Fatalf("RetirePreviousControllerKey() after the automatic retirement = %+v, %v", retired, err)
	}
	for _, name := range []string{"new-agent", "old-agent", "offline"} {
		if got := f.authorizedKeys(t, name); strings.Contains(got, oldPub) || !strings.Contains(got, newPub) {
			t.Fatalf("%s after retire:\n%s", name, got)
		}
	}
	after, _ = os.ReadFile(filepath.Join(f.configDir, "keys", "id_ed25519"))
	if !bytes.Equal(after, oldKeyBytes) {
		t.Fatal("retiring deleted or changed the previous key file")
	}
	f.reopen(t)
	if f.app.Config.Crypto.PreviousPrimaryKey != "" || f.app.Config.Crypto.HostKey != "id_ed25519" {
		t.Fatalf("crypto config after retire: %+v", f.app.Config.Crypto)
	}
	assertRotationSecretSurvives(t, f.configDir)
	if _, err := f.app.ProbeAgent(context.Background(), "old-agent"); err != nil {
		t.Fatalf("ProbeAgent after retire error = %v", err)
	}
	if n := noticeIDs(CollectNotices(f.configDir)); n["key-migration"].ID != "" {
		t.Fatal("a finished migration is still reported")
	}

	// And an ordinary rotation works again on the post-quantum install: the
	// client key and the (Ed25519) host key are both replaced, secrets follow.
	rotated, err := f.app.RotateKeys()
	if err != nil {
		t.Fatalf("RotateKeys() on a post-quantum install error = %v", err)
	}
	if rotated.PrimaryKey != "id_mldsa44_ed25519" || len(rotated.RotatedServers) != 3 {
		t.Fatalf("rotation result: %+v", rotated)
	}
	rotatedPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519.pub"))
	if rotatedPub == newPub || !strings.HasPrefix(rotatedPub, ssh.KeyAlgoMLDSA44Ed25519+" ") {
		t.Fatal("the post-quantum key was not rotated")
	}
	if got := f.authorizedKeys(t, "new-agent"); got != rotatedPub+"\n" {
		t.Fatalf("authorized_keys after rotation:\n%s", got)
	}
	if hostAfter, _ := os.ReadFile(filepath.Join(f.configDir, "keys", "id_ed25519")); bytes.Equal(hostAfter, oldKeyBytes) {
		t.Fatal("the host key was not rotated")
	}
	assertRotationSecretSurvives(t, f.configDir)
}

// countingKeysManager refuses every auth.update_keys call and counts them. It
// never reaches a real file: an agent without the capability must not be called.
type countingKeysManager struct{ calls *int }

func (m countingKeysManager) Update(context.Context, proto.AuthorizedKeysPayload) (proto.AuthorizedKeysResult, error) {
	*m.calls++
	return proto.AuthorizedKeysResult{}, &agent.RPCError{Code: "invalid_authorized_key", Message: "ssh: unknown key algorithm"}
}

// TestMigrationDoesNotTrustStoredCapabilities: the capability is read from the
// agent during the run. A server record that claims support (say, from before
// a downgrade) does not get the key pushed.
func TestMigrationDoesNotTrustStoredCapabilities(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "downgraded")
	calls := 0
	f.makeOld("127.0.0.1:2201", &calls)
	if err := f.app.updateExistingServer("downgraded", func(s *ServerRecord) bool {
		s.Capabilities = []string{proto.CapabilityAuthMLDSA44Ed25519}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.PendingAgentUpdate, []string{"downgraded"}) || calls != 0 {
		t.Fatalf("pending=%v update calls=%d", result.PendingAgentUpdate, calls)
	}
}

// TestMigrationResumesAfterInterruption: a run that died after generating the
// key but before saving the config, or between the two key files, is picked
// up by simply running it again — same key, nothing lost.
func TestMigrationResumesAfterInterruption(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	keysDir := filepath.Join(f.configDir, "keys")
	// Key generated, config never saved, .pub never written.
	if err := fleetcrypto.GenerateKeyFile(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519, nil); err != nil {
		t.Fatal(err)
	}
	signer, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub")); err != nil {
		t.Fatal(err)
	}
	storeRotationSecret(t, f.configDir)

	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil {
		t.Fatalf("MigrateToPostQuantumKey() error = %v", err)
	}
	if result.KeyGenerated || !result.Complete || !slices.Equal(result.Migrated, []string{"node"}) {
		t.Fatalf("result after an interrupted first run: %+v", result)
	}
	pub, err := readPublicKeyLine(filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"))
	if err != nil || pub != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) {
		t.Fatalf("the existing key was not reused (%v)", err)
	}
	assertRotationSecretSurvives(t, f.configDir)
}

// ─── adjust-init ─────────────────────────────────────────────────────────────

func TestAdjustInitReselectsKeyAlgorithm(t *testing.T) {
	skipWithoutPostQuantum(t)

	// Input that ends before the question is answered changes nothing.
	f := newMigrationFleet(t, "node")
	before, _ := os.ReadFile(ConfigPath(f.configDir))
	var out bytes.Buffer
	if _, err := AdjustInitWithOutcome(f.configDir, strings.NewReader(""), &out); !errors.Is(err, errNoKeyChoice) {
		t.Fatalf("AdjustInit with no input error = %v\n%s", err, out.String())
	}
	if after, _ := os.ReadFile(ConfigPath(f.configDir)); !bytes.Equal(before, after) {
		t.Fatal("config changed although no key algorithm was chosen")
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519")); err == nil {
		t.Fatal("a key was generated although nothing was chosen")
	}

	// Keeping the classical key: recorded as answered, no migration, no nag.
	out.Reset()
	outcome, err := AdjustInitWithOutcome(f.configDir, strings.NewReader("2\n"), &out)
	if err != nil || outcome.StartKeyMigration {
		t.Fatalf("AdjustInit keep = %+v, %v\n%s", outcome, err, out.String())
	}
	cfg, _ := LoadConfig(ConfigPath(f.configDir))
	if cfg.InitVersion != CurrentInitVersion || cfg.Crypto.Algorithm != "ed25519" || cfg.Crypto.PrimaryKey != "id_ed25519" || cfg.Crypto.PreviousPrimaryKey != "" {
		t.Fatalf("config after keeping ed25519: %+v (init %d)", cfg.Crypto, cfg.InitVersion)
	}
	if n := noticeIDs(CollectNotices(f.configDir)); n["key-algorithm"].ID != "" || n["key-migration"].ID != "" {
		t.Fatalf("still nagged after an explicit choice: %+v", n)
	}

	// Choosing the post-quantum key: key generated, config flipped, server
	// records untouched, and the caller is told to roll out. (Piped input
	// must answer explicitly; Enter takes the default only at a terminal.)
	g := newMigrationFleet(t, "node")
	storeRotationSecret(t, g.configDir)
	recordBefore, _ := os.ReadFile(filepath.Join(g.configDir, "servers", "node.toml"))
	out.Reset()
	outcome, err = AdjustInitWithOutcome(g.configDir, strings.NewReader("1\n"), &out)
	if err != nil || !outcome.StartKeyMigration {
		t.Fatalf("AdjustInit choose post-quantum = %+v, %v\n%s", outcome, err, out.String())
	}
	if !strings.Contains(out.String(), "starts a key rotation") || !strings.Contains(out.String(), "Generated the post-quantum controller key") {
		t.Fatalf("adjust-init output:\n%s", out.String())
	}
	cfg, _ = LoadConfig(ConfigPath(g.configDir))
	if cfg.InitVersion != CurrentInitVersion || cfg.Crypto.Algorithm != "mldsa44-ed25519" || cfg.Crypto.PreviousPrimaryKey != "id_ed25519" || cfg.Crypto.HostKey != "id_ed25519" {
		t.Fatalf("config after choosing post-quantum: %+v", cfg.Crypto)
	}
	if recordAfter, _ := os.ReadFile(filepath.Join(g.configDir, "servers", "node.toml")); !bytes.Equal(recordBefore, recordAfter) || len(recordBefore) == 0 {
		t.Fatal("adjust-init changed a server record")
	}
	assertRotationSecretSurvives(t, g.configDir)
	// The rollout the CLI starts next.
	g.reopen(t)
	var progress bytes.Buffer
	result, err := g.app.MigrateToPostQuantumKey(&progress)
	if err != nil || !result.Complete || !slices.Equal(result.Migrated, []string{"node"}) || result.KeyGenerated {
		t.Fatalf("rollout after adjust-init = %+v, %v", result, err)
	}
	if !strings.Contains(progress.String(), "Key rotation is starting") {
		t.Fatalf("rollout did not announce itself:\n%s", progress.String())
	}
	assertRotationSecretSurvives(t, g.configDir)
}

// TestSecretsSurviveMigrationFromRSA: the secret-encryption key is pinned to
// the key FILE it came from. Migration leaves that file and its pin alone, so
// an RSA-keyed controller's secrets survive too.
func TestSecretsSurviveMigrationFromRSA(t *testing.T) {
	skipWithoutPostQuantum(t)
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{ConfigDir: configDir, DefaultMode: transport.ModeDirect, CryptoAlgorithm: "rsa-4096", AcceptLegacyCrypto: true}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	storeRotationSecret(t, configDir)
	pinBefore, err := os.ReadFile(filepath.Join(configDir, "keys", secretKeySourceFile))
	if err != nil || strings.TrimSpace(string(pinBefore)) != "controller:id_rsa4096" {
		t.Fatalf("pin before migration = %q, %v", pinBefore, err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	result, err := app.MigrateToPostQuantumKey(nil)
	if err != nil || !result.Complete || !result.OldKeyRetired || result.PreviousKey != "id_rsa4096" {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	// No server needed the RSA key, so it was retired at once; its file stays
	// the host key and the secret-key source.
	c := app.Config.Crypto
	if c.PrimaryKey != "id_mldsa44_ed25519" || c.HostKey != "id_rsa4096" || c.PreviousPrimaryKey != "" {
		t.Fatalf("crypto config: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_rsa4096")); err != nil {
		t.Fatalf("the RSA key file is gone: %v", err)
	}
	if pinAfter, _ := os.ReadFile(filepath.Join(configDir, "keys", secretKeySourceFile)); !bytes.Equal(pinBefore, pinAfter) {
		t.Fatalf("the secret key source pin changed: %q", pinAfter)
	}
	assertRotationSecretSurvives(t, configDir)
	// The reverse-mode host key is still the RSA key agents have pinned.
	fingerprint, err := app.ControllerHostKeyFingerprint()
	rsaSigner, _ := fleetcrypto.LoadPrivateKeySigner(filepath.Join(configDir, "keys", "id_rsa4096"), nil)
	if err != nil || fingerprint != ssh.FingerprintSHA256(rsaSigner.PublicKey()) {
		t.Fatalf("host key fingerprint changed: %s, %v", fingerprint, err)
	}
}

// TestMigrationAdoptsServerPinnedToPreviousKeyPath: a server whose key_path
// merely spells out the controller's old default key is migrated like any
// other and released from that path, so retiring or rotating the old key
// later cannot cut it off. A server with a key of its own is left alone.
func TestMigrationAdoptsServerPinnedToPreviousKeyPath(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "pinned", "own")
	oldKeyPath := filepath.Join(f.configDir, "keys", "id_ed25519")
	ownKeyDir := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(ownKeyDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	ownPub, _ := readPublicKeyLine(filepath.Join(ownKeyDir, "id_ed25519.pub"))
	if err := os.WriteFile(f.keysPath["own"], []byte(ownPub+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, keyPath := range map[string]string{"pinned": oldKeyPath, "own": filepath.Join(ownKeyDir, "id_ed25519")} {
		if err := f.app.updateExistingServer(name, func(s *ServerRecord) bool { s.KeyPath = keyPath; return true }); err != nil {
			t.Fatal(err)
		}
	}
	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Migrated, []string{"pinned"}) || !slices.Equal(result.OwnKey, []string{"own"}) || !result.Complete || !result.OldKeyRetired {
		t.Fatalf("migrated=%v own=%v complete=%v retired=%v failed=%+v", result.Migrated, result.OwnKey, result.Complete, result.OldKeyRetired, result.Failed)
	}
	if record, _ := f.app.GetServer("pinned"); record.KeyPath != "" {
		t.Fatalf("pinned server still has key_path %q", record.KeyPath)
	}
	if record, _ := f.app.GetServer("own"); record.KeyPath == "" {
		t.Fatal("a server's own key_path was cleared")
	}
	if got := f.authorizedKeys(t, "own"); got != ownPub+"\n" {
		t.Fatalf("a server with its own key was changed:\n%s", got)
	}
	if _, err := f.app.RetirePreviousControllerKey(nil); err != nil {
		t.Fatalf("RetirePreviousControllerKey() error = %v", err)
	}
	f.reopen(t)
	for _, name := range []string{"pinned", "own"} {
		if _, err := f.app.ProbeAgent(context.Background(), name); err != nil {
			t.Fatalf("ProbeAgent(%s) after retire error = %v", name, err)
		}
	}
}

// TestUnreadableRecordKeepsPreviousKey: a server record that cannot be read
// is a server nobody can check, so it counts as still needing the previous
// key. The migration carries on for the readable servers but is not complete,
// and the previous key is not retired while the record stays unreadable.
func TestUnreadableRecordKeepsPreviousKey(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	oldPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	broken := filepath.Join(f.configDir, "servers", "broken.toml")
	if err := os.WriteFile(broken, []byte("name = \"broken\"\naddress = \n"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil {
		t.Fatalf("MigrateToPostQuantumKey() error = %v", err)
	}
	if !slices.Equal(result.Migrated, []string{"node"}) || result.Complete || result.OldKeyRetired {
		t.Fatalf("result with an unreadable record: %+v", result)
	}
	if len(result.Failed) != 1 || result.Failed[0].Server != "broken" {
		t.Fatalf("the unreadable record is not reported: %+v", result.Failed)
	}
	if _, err := f.app.RetirePreviousControllerKey(nil); err == nil || !strings.Contains(err.Error(), "NOT retired") {
		t.Fatalf("RetirePreviousControllerKey() with an unreadable record error = %v", err)
	}
	if got := f.authorizedKeys(t, "node"); !strings.Contains(got, oldPub) {
		t.Fatalf("the previous key was removed while a record was unreadable:\n%s", got)
	}
	if f.app.Config.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("crypto config: %+v", f.app.Config.Crypto)
	}

	// The background helper's run does not retire it either.
	if result, ran, err := f.app.ContinueKeyMigration(context.Background(), nil); err != nil || !ran || result.Complete || result.OldKeyRetired {
		t.Fatalf("ContinueKeyMigration() with an unreadable record = %+v, ran=%v, %v", result, ran, err)
	}
	if got := f.authorizedKeys(t, "node"); !strings.Contains(got, oldPub) {
		t.Fatalf("the helper removed the previous key while a record was unreadable:\n%s", got)
	}

	// Once the record is repaired (here: removed), the migration completes
	// and the previous key is retired.
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	result, err = f.app.MigrateToPostQuantumKey(nil)
	if err != nil || !result.Complete || !slices.Equal(result.AlreadyMigrated, []string{"node"}) || !result.OldKeyRetired {
		t.Fatalf("after the repair: %+v, %v", result, err)
	}
	if got := f.authorizedKeys(t, "node"); strings.Contains(got, oldPub) {
		t.Fatalf("the previous key is still authorized after the retirement:\n%s", got)
	}
}

// TestContinueKeyMigrationNeverStarts: the background helper only finishes a
// migration an operator started. On a classical controller it does nothing.
func TestContinueKeyMigrationNeverStarts(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	if keyMigrationPending(f.configDir, time.Now()) {
		t.Fatal("the helper sees a migration on a classical controller")
	}
	before, _ := os.ReadFile(ConfigPath(f.configDir))
	result, ran, err := f.app.ContinueKeyMigration(context.Background(), nil)
	if err != nil || ran || result.KeyGenerated {
		t.Fatalf("ContinueKeyMigration() on a classical controller = %+v, ran=%v, %v", result, ran, err)
	}
	if after, _ := os.ReadFile(ConfigPath(f.configDir)); !bytes.Equal(before, after) {
		t.Fatal("the config changed")
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519")); err == nil {
		t.Fatal("a post-quantum key was generated")
	}
}

// TestKeyMigrationRunsAreSerialised: the CLI, adjust-init and the helper take
// the same lock. While another process holds it, an interactive run fails
// with ErrKeyMigrationBusy and changes nothing, and the helper skips its run.
func TestKeyMigrationRunsAreSerialised(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	release, err := acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.MigrateToPostQuantumKey(nil); !errors.Is(err, ErrKeyMigrationBusy) {
		t.Fatalf("MigrateToPostQuantumKey() while locked error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519")); err == nil {
		t.Fatal("a locked-out run generated a key")
	}
	if _, err := f.app.RetirePreviousControllerKey(nil); !errors.Is(err, ErrKeyMigrationBusy) {
		t.Fatalf("RetirePreviousControllerKey() while locked error = %v", err)
	}
	if _, ran, err := f.app.ContinueKeyMigration(context.Background(), nil); ran || err != nil {
		t.Fatalf("ContinueKeyMigration() while locked = ran %v, %v", ran, err)
	}
	release()
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() after the lock was released = %+v, %v", result, err)
	}
}

// TestLongRunningProcessFollowsRetirement: a process that opened the
// controller before the migration (the daemon) keeps its config in memory.
// When another process migrates the fleet and retires the previous key, the
// old process still reaches every direct-mode server, because the keys it
// offers and installs follow config.toml.
func TestLongRunningProcessFollowsRetirement(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	daemon, err := Open(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.Close() })
	daemon.NetworkDialContext = f.app.NetworkDialContext
	if _, err := daemon.ProbeAgent(context.Background(), "node"); err != nil {
		t.Fatalf("ProbeAgent() before the migration error = %v", err)
	}

	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil || !result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	oldPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	if got := f.authorizedKeys(t, "node"); strings.Contains(got, oldPub) {
		t.Fatalf("the previous key is still authorized:\n%s", got)
	}
	if daemon.Config.Crypto.PrimaryKey != "id_ed25519" {
		t.Fatalf("the stale process's config changed: %+v", daemon.Config.Crypto)
	}
	daemon.dropPooledSession("node")
	if _, err := daemon.ProbeAgent(context.Background(), "node"); err != nil {
		t.Fatalf("ProbeAgent() from the stale process after the retirement error = %v", err)
	}
	keys, err := daemon.controllerAuthorizedKeys()
	newPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519.pub"))
	if err != nil || strings.TrimSpace(string(keys)) != newPub {
		t.Fatalf("the stale process would install %q (%v), want only the post-quantum key", keys, err)
	}
}

// TestFailedRetirementIsRetried: when every server has the new key but the
// previous key cannot be removed from one of them, the run reports it
// (retire_error, not complete), keeps the previous key configured and
// offered, and a later run finishes the retirement.
func TestFailedRetirementIsRetried(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "a", "b")
	oldPub, _ := readPublicKeyLine(filepath.Join(f.configDir, "keys", "id_ed25519.pub"))
	calls := 0
	f.makeOld("127.0.0.1:2202", &calls)
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || result.Complete || result.OldKeyRetired {
		t.Fatalf("first run = %+v, %v", result, err)
	}

	// b's agent is updated; a's agent now refuses every authorized-keys
	// change (it already holds the new key, so only the removal is hit).
	b := f.agents["127.0.0.1:2202"]
	*b = agent.Server{Mode: transport.ModeDirect, HostKeyPath: b.HostKeyPath, AuthorizedKeysPath: b.AuthorizedKeysPath}
	refusals := 0
	f.agents["127.0.0.1:2201"].AuthorizedKeysMgr = countingKeysManager{calls: &refusals}

	result, err := f.app.MigrateToPostQuantumKey(nil)
	if err != nil {
		t.Fatalf("second run error = %v", err)
	}
	if result.OldKeyRetired || result.Complete || result.RetireError == "" || refusals == 0 {
		t.Fatalf("a failed removal was not reported: %+v (refusals %d)", result, refusals)
	}
	if f.app.Config.Crypto.PreviousPrimaryKey != "id_ed25519" || !keyMigrationPending(f.configDir, time.Now()) {
		t.Fatalf("the previous key stopped being offered although a server still has it: %+v", f.app.Config.Crypto)
	}
	if got := f.authorizedKeys(t, "a"); !strings.Contains(got, oldPub) {
		t.Fatalf("a's authorized_keys:\n%s", got)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := f.app.ProbeAgent(context.Background(), name); err != nil {
			t.Fatalf("ProbeAgent(%s) after a failed retirement error = %v", name, err)
		}
	}

	// The agent accepts changes again: the helper's next run finishes.
	f.agents["127.0.0.1:2201"].AuthorizedKeysMgr = nil
	result, ran, err := f.app.ContinueKeyMigration(context.Background(), nil)
	if err != nil || !ran || !result.OldKeyRetired || result.RetireError != "" {
		t.Fatalf("retry = %+v, ran=%v, %v", result, ran, err)
	}
	for _, name := range []string{"a", "b"} {
		if got := f.authorizedKeys(t, name); strings.Contains(got, oldPub) {
			t.Fatalf("%s still authorizes the previous key:\n%s", name, got)
		}
	}
}

// TestStoppedHelperRunRetiresNothing: a helper run whose context ends (its
// timeout) checks no further servers, counts them as pending, and so never
// retires the previous key.
func TestStoppedHelperRunRetiresNothing(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "a", "b")
	calls := 0
	f.makeOld("127.0.0.1:2202", &calls)
	if _, err := f.app.MigrateToPostQuantumKey(nil); err != nil {
		t.Fatal(err)
	}
	b := f.agents["127.0.0.1:2202"]
	*b = agent.Server{Mode: transport.ModeDirect, HostKeyPath: b.HostKeyPath, AuthorizedKeysPath: b.AuthorizedKeysPath}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, ran, err := f.app.ContinueKeyMigration(ctx, nil)
	if err != nil || !ran || result.Complete || result.OldKeyRetired || len(result.Failed) != 2 {
		t.Fatalf("stopped run = %+v, ran=%v, %v", result, ran, err)
	}
	if f.app.Config.Crypto.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("crypto config: %+v", f.app.Config.Crypto)
	}
}

// TestBackupRestoreKeepsPostQuantumKeys: a backup taken in the middle of a
// migration restores every controller key file (the new key, and the
// previous key that is still the host key and secret-key source), the crypto
// settings, and readable secrets.
func TestBackupRestoreKeepsPostQuantumKeys(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "node")
	calls := 0
	f.makeOld("127.0.0.1:2201", &calls)
	storeRotationSecret(t, f.configDir)
	if result, err := f.app.MigrateToPostQuantumKey(nil); err != nil || result.OldKeyRetired {
		t.Fatalf("MigrateToPostQuantumKey() = %+v, %v", result, err)
	}
	archive := filepath.Join(t.TempDir(), "fleet.tar.gz")
	if _, err := Backup(f.configDir, BackupOptions{OutputPath: archive}); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreBackup(archive, restored); err != nil {
		t.Fatalf("RestoreBackup() error = %v", err)
	}
	for _, name := range []string{"id_mldsa44_ed25519", "id_mldsa44_ed25519.pub", "id_ed25519", "id_ed25519.pub", secretKeySourceFile} {
		want, err := os.ReadFile(filepath.Join(f.configDir, "keys", name))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(restored, "keys", name)); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored keys/%s differs (%v)", name, err)
		}
	}
	cfg, err := LoadConfig(ConfigPath(restored))
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Crypto; c.PrimaryKey != "id_mldsa44_ed25519" || c.HostKey != "id_ed25519" || c.PreviousPrimaryKey != "id_ed25519" {
		t.Fatalf("restored crypto config: %+v", c)
	}
	assertRotationSecretSurvives(t, restored)
}

// A key migration (or retirement) must not start or continue while a key
// rotation is unfinished: it would move the key files the rotation restores
// or promotes, after which the rotation fails closed for good. Each refuses,
// changing nothing, and points at `fleet key rotate`; a notice says so too.
func TestKeyMigrationRefusesWhileARotationIsInterrupted(t *testing.T) {
	skipWithoutPostQuantum(t)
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
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("setup: no journal")
	}

	n := noticeIDs(CollectNotices(f.configDir))
	if n["key-rotation"].Fix != "fleet key rotate" {
		t.Fatalf("no notice for the unfinished rotation: %+v", n)
	}

	if _, err := f.app.MigrateToPostQuantumKey(nil); err == nil || !strings.Contains(err.Error(), "fleet key rotate") {
		t.Fatalf("MigrateToPostQuantumKey() during an unfinished rotation error = %v", err)
	}
	cfg, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Crypto.Algorithm != "ed25519" || cfg.Crypto.PreviousPrimaryKey != "" {
		t.Fatalf("a refused migration changed the crypto config: %+v", cfg.Crypto)
	}
	if _, err := os.Stat(filepath.Join(f.configDir, "keys", "id_mldsa44_ed25519")); !os.IsNotExist(err) {
		t.Fatalf("a refused migration generated the post-quantum key: %v", err)
	}
	if _, err := f.app.RetirePreviousControllerKey(nil); err == nil || !strings.Contains(err.Error(), "fleet key rotate") {
		t.Fatalf("RetirePreviousControllerKey() during an unfinished rotation error = %v", err)
	}

	// A migration that is already under way (as adjust-init or an agent
	// install can record one) is not continued either, by the CLI or by the
	// background helper: the rotation cannot be finished across it, so the
	// helper reports the failure and skips the migration.
	if err := fleetcrypto.GenerateKeyFile(filepath.Join(f.configDir, "keys"), fleetcrypto.KeyFileMLDSA44Ed25519, nil); err != nil {
		t.Fatal(err)
	}
	cfg.Crypto.Algorithm = string(fleetcrypto.AlgorithmMLDSA44Ed25519)
	cfg.Crypto.PrimaryKey = fleetcrypto.KeyFileMLDSA44Ed25519
	cfg.Crypto.HostKey = fleetcrypto.KeyFileEd25519
	cfg.Crypto.PreviousPrimaryKey = fleetcrypto.KeyFileEd25519
	if err := SaveConfig(ConfigPath(f.configDir), cfg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.app.ContinueKeyMigration(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "manual repair") {
		t.Fatalf("ContinueKeyMigration() during an unfinished rotation error = %v", err)
	}
	// Both under way: the rotation fails closed too, and the notice says so
	// instead of promising that `fleet key rotate` resolves it.
	if d := noticeIDs(CollectNotices(f.configDir))["key-rotation"].Detail; !strings.Contains(d, "manual repair") {
		t.Fatalf("key-rotation notice with a migration under way: %q", d)
	}
	if _, err := runHelperTask(t, helperKeyMigration, f.app); err == nil || !strings.Contains(err.Error(), "fleet key rotate") {
		t.Fatalf("helper key-migration task during an unfinished rotation error = %v", err)
	}
	after, err := LoadConfig(ConfigPath(f.configDir))
	if err != nil {
		t.Fatal(err)
	}
	if after.Crypto.PreviousPrimaryKey != fleetcrypto.KeyFileEd25519 || !KeyRotationInterrupted(f.configDir) {
		t.Fatalf("a refused run changed the migration or dropped the journal: %+v", after.Crypto)
	}
}

// The helper's key-migration task finishes or rolls back an unfinished key
// rotation first, as `fleet key rotate` would, and then goes on.
func TestHelperKeyMigrationFinishesAnInterruptedRotationFirst(t *testing.T) {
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

	msg, err := runHelperTask(t, helperKeyMigration, f.app)
	if err != nil || !strings.Contains(msg, "rolled back") {
		t.Fatalf("helper key-migration task: %q, %v", msg, err)
	}
	if KeyRotationInterrupted(f.configDir) {
		t.Fatal("the unfinished rotation was left in place")
	}
	f.assertAgentTrustsOnly(t, f.oldKey)
	if n := noticeIDs(CollectNotices(f.configDir)); n["key-rotation"].ID != "" {
		t.Fatal("the rotation notice stays after the rotation was rolled back")
	}
}

// While another run holds the key-migration lock, the helper's task skips an
// unfinished rotation (and the migration) without failing.
func TestHelperKeyMigrationSkipsWhileTheLockIsHeld(t *testing.T) {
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
	release, err := acquireKeyMigrationLock(f.configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	msg, err := runHelperTask(t, helperKeyMigration, f.app)
	if err != nil || !strings.Contains(msg, "skipped") {
		t.Fatalf("helper key-migration task with the lock held: %q, %v", msg, err)
	}
	if !KeyRotationInterrupted(f.configDir) {
		t.Fatal("the journal went away while another run held the lock")
	}
}

// While a server waits for a newer agent, the helper looks every hour. A look
// that changes nothing leaves no trace in the audit log.
func TestAnIdleKeyMigrationRunIsNotAudited(t *testing.T) {
	skipWithoutPostQuantum(t)
	f := newMigrationFleet(t, "new-agent", "old-agent")
	calls := 0
	f.makeOld("127.0.0.1:2202", &calls)
	if _, err := f.app.MigrateToPostQuantumKey(nil); err != nil {
		t.Fatal(err)
	}
	before := len(auditEntries(t, f.app, "key.migrate"))
	if before != 1 {
		t.Fatalf("the migration left %d audit entries, want 1", before)
	}
	for range 3 {
		if result, ran, err := f.app.ContinueKeyMigration(context.Background(), nil); err != nil || !ran || len(result.PendingAgentUpdate) != 1 || len(result.Failed) != 0 {
			t.Fatalf("ContinueKeyMigration() = %+v, ran=%v, %v", result, ran, err)
		}
	}
	if after := len(auditEntries(t, f.app, "key.migrate")); after != before {
		t.Fatalf("three idle runs wrote %d audit entries", after-before)
	}
	// One that does something is recorded.
	old := f.agents["127.0.0.1:2202"]
	*old = agent.Server{Mode: transport.ModeDirect, HostKeyPath: old.HostKeyPath, AuthorizedKeysPath: old.AuthorizedKeysPath}
	if result, _, err := f.app.ContinueKeyMigration(context.Background(), nil); err != nil || len(result.Migrated) != 1 {
		t.Fatalf("after the agent's update: %+v, %v", result, err)
	}
	if after := len(auditEntries(t, f.app, "key.migrate")); after != before+1 {
		t.Fatalf("the run that moved a server wrote %d audit entries, want 1", after-before)
	}
}
