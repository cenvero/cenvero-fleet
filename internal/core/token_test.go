// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
)

func TestTokenStoreCreateGetListRevoke(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)

	created, err := store.Create(Token{Name: "ci", AllowCommands: []string{"exec"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == "" {
		t.Fatal("Create did not fill ID")
	}
	if len(created.ID) != 32 {
		t.Fatalf("ID = %q, want 32 hex chars", created.ID)
	}
	if created.Created.IsZero() {
		t.Fatal("Create did not fill Created")
	}

	// File must be 0600.
	info, err := os.Stat(TokensPath(dir))
	if err != nil {
		t.Fatalf("stat tokens.json: %v", err)
	}
	if !testutil.PermIs(info, 0o600) {
		t.Fatalf("tokens.json perm = %o, want 600", info.Mode().Perm())
	}

	got, err := store.Get(created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != "ci" {
		t.Fatalf("Get name = %q, want ci", got.Name)
	}

	list, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List len = %d, want 1", len(list))
	}

	if err := store.Revoke(created.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := store.Get(created.ID); err == nil {
		t.Fatal("Get after Revoke should fail")
	}
	if err := store.Revoke(created.ID); err == nil {
		t.Fatal("Revoke of unknown token should fail")
	}
	if err := store.Revoke("does-not-exist"); err == nil {
		t.Fatal("Revoke of unknown token should fail")
	}
}

// TestAdvisoryLockProcessHelper holds a real store lock until the parent kills
// this process. It is invoked only by TestTokenStoreKilledLockHolderDoesNotWedge.
func TestAdvisoryLockProcessHelper(t *testing.T) {
	if os.Getenv("FLEET_ADVISORY_LOCK_HELPER") != "1" {
		return
	}
	args := os.Args
	sep := -1
	for i, arg := range args {
		if arg == "--" {
			sep = i
			break
		}
	}
	if sep < 0 || len(args) != sep+3 {
		t.Fatalf("bad lock helper args: %v", args)
	}
	lockPath, readyPath := args[sep+1], args[sep+2]
	if err := withAdvisoryFileLock(lockPath, func() error {
		if err := os.WriteFile(readyPath, []byte("locked\n"), 0o600); err != nil {
			return err
		}
		time.Sleep(time.Hour)
		return nil
	}); err != nil {
		t.Fatalf("hold advisory lock: %v", err)
	}
}

func waitForTestFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatalf("stat %s: %v", path, err)
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTokenStoreKilledLockHolderDoesNotWedge(t *testing.T) {
	dir := t.TempDir()
	lockPath := TokensPath(dir) + ".lock"
	readyPath := filepath.Join(dir, "holder-ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestAdvisoryLockProcessHelper$", "--", lockPath, readyPath)
	cmd.Env = append(os.Environ(), "FLEET_ADVISORY_LOCK_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start lock holder: %v", err)
	}
	waited := false
	t.Cleanup(func() {
		if waited {
			return
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitForTestFile(t, readyPath)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill lock holder: %v", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("killed lock holder exited successfully")
	}
	waited = true

	// The sidecar deliberately remains, but its kernel-owned lock died with the
	// helper process. A stale file must not delay or prevent token mutation.
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("stat retained lock sidecar: %v", err)
	}
	created, err := NewTokenStore(dir).Create(Token{Name: "after-crash"})
	if err != nil {
		t.Fatalf("Create after killed lock holder: %v", err)
	}
	if created.Name != "after-crash" {
		t.Fatalf("created token = %+v", created)
	}
}

func TestTokenStoreLockFailureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	lockPath := TokensPath(dir) + ".lock"
	// A directory at the fixed sidecar path simulates a local attempt to break
	// lock acquisition. The store must reject the mutation, never continue
	// without serialization.
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatalf("plant unusable lock path: %v", err)
	}
	if _, err := NewTokenStore(dir).Create(Token{Name: "must-not-persist"}); err == nil {
		t.Fatal("Create succeeded without acquiring its advisory lock")
	}
	if _, err := os.Stat(TokensPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("token document exists after failed lock acquisition: %v", err)
	}
}

func TestTokenStoreConcurrentIndependentStoresDoNotLoseUpdates(t *testing.T) {
	dir := t.TempDir()
	const creates = 40
	start := make(chan struct{})
	errs := make(chan error, creates)
	var wg sync.WaitGroup
	for i := 0; i < creates; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := NewTokenStore(dir).Create(Token{Name: "race-" + strconv.Itoa(i)})
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent independent Create: %v", err)
		}
	}
	list, err := NewTokenStore(dir).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != creates {
		t.Fatalf("concurrent creates lost updates: got %d tokens, want %d", len(list), creates)
	}
}

func TestTokenStoreProcessHelper(t *testing.T) {
	if os.Getenv("FLEET_TOKEN_STORE_HELPER") != "1" {
		return
	}
	args := os.Args
	sep := -1
	for i, arg := range args {
		if arg == "--" {
			sep = i
			break
		}
	}
	if sep < 0 || len(args) != sep+5 {
		t.Fatalf("bad helper args: %v", args)
	}
	op, dir, value, gate := args[sep+1], args[sep+2], args[sep+3], args[sep+4]
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(gate); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for process gate")
		}
		time.Sleep(5 * time.Millisecond)
	}
	store := NewTokenStore(dir)
	switch op {
	case "create":
		if _, err := store.Create(Token{Name: value}); err != nil {
			t.Fatalf("Create(%q): %v", value, err)
		}
	case "revoke":
		if err := store.Revoke(value); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	default:
		t.Fatalf("unknown helper op %q", op)
	}
}

func TestTokenStoreCrossProcessReadModifyWrite(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)
	const workers = 12
	created := make([]Token, workers)
	for i := range created {
		tok, err := store.Create(Token{Name: "base-" + strconv.Itoa(i)})
		if err != nil {
			t.Fatalf("seed token %d: %v", i, err)
		}
		created[i] = tok
	}

	gate := filepath.Join(dir, "start-gate")
	commands := make([]*exec.Cmd, 0, workers)
	for i := 0; i < workers/2; i++ {
		commands = append(commands, exec.Command(os.Args[0], "-test.run=^TestTokenStoreProcessHelper$", "--", "revoke", dir, created[i].ID, gate))
	}
	for i := 0; i < workers/2; i++ {
		commands = append(commands, exec.Command(os.Args[0], "-test.run=^TestTokenStoreProcessHelper$", "--", "create", dir, "new-"+strconv.Itoa(i), gate))
	}
	for _, cmd := range commands {
		cmd.Env = append(os.Environ(), "FLEET_TOKEN_STORE_HELPER=1")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper: %v", err)
		}
	}
	if err := os.WriteFile(gate, []byte("go\n"), 0o600); err != nil {
		t.Fatalf("open process gate: %v", err)
	}
	for _, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper failed: %v", err)
		}
	}

	list, err := store.List()
	if err != nil {
		t.Fatalf("List after concurrent updates: %v", err)
	}
	if len(list) != workers {
		t.Fatalf("concurrent create/revoke lost updates: got %d tokens, want %d", len(list), workers)
	}
	for i := 0; i < workers/2; i++ {
		if _, err := store.Get(created[i].ID); err == nil {
			t.Errorf("concurrently revoked token %d still exists", i)
		}
	}
}

func TestCreateRequiresName(t *testing.T) {
	store := NewTokenStore(t.TempDir())
	if _, err := store.Create(Token{Name: "   "}); err == nil {
		t.Fatal("Create with blank name should fail")
	}
}

// TestTokenIDHashedAtRest pins the FL-030 hardening: the cleartext bearer id is
// NEVER written to tokens.json. Only a SHA-256 hash and an 8-char display prefix
// are persisted; a presented id is hashed and looked up by hash. The full id is
// returned (in memory) exactly once at create time.
func TestTokenIDHashedAtRest(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)

	created, err := store.Create(Token{Name: "ci", Servers: []string{"web-01"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(created.ID) != 32 {
		t.Fatalf("create should return the full 32-char id, got %q", created.ID)
	}

	// The raw file must NOT contain the cleartext id, but MUST contain its hash
	// and the 8-char prefix.
	raw, err := os.ReadFile(TokensPath(dir))
	if err != nil {
		t.Fatalf("read tokens.json: %v", err)
	}
	if strings.Contains(string(raw), created.ID) {
		t.Fatalf("cleartext token id leaked to disk:\n%s", raw)
	}
	wantHash := hashTokenID(created.ID)
	if !strings.Contains(string(raw), wantHash) {
		t.Fatalf("tokens.json does not contain the id hash %q:\n%s", wantHash, raw)
	}
	if !strings.Contains(string(raw), created.ID[:8]) {
		t.Fatalf("tokens.json does not contain the 8-char display prefix %q:\n%s", created.ID[:8], raw)
	}

	// Look up by the cleartext id (which gets hashed internally).
	got, err := store.Get(created.ID)
	if err != nil {
		t.Fatalf("Get by id: %v", err)
	}
	if got.Hash != wantHash {
		t.Fatalf("loaded token Hash = %q, want %q", got.Hash, wantHash)
	}
	if got.Prefix != created.ID[:8] {
		t.Fatalf("loaded token Prefix = %q, want %q", got.Prefix, created.ID[:8])
	}
	// The loaded token must NOT carry the cleartext id.
	if got.ID != "" {
		t.Fatalf("loaded token should not carry the cleartext id, got %q", got.ID)
	}

	// A wrong id (and the hash value itself) must not resolve.
	if _, err := store.Get("deadbeefdeadbeefdeadbeefdeadbeef"); err == nil {
		t.Fatal("Get with an unknown id should fail")
	}
	if _, err := store.Get(wantHash); err == nil {
		t.Fatal("Get with the HASH (not the id) should fail — the hash is not the bearer secret")
	}

	// List surfaces the non-secret prefix in the ID field for display.
	list, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != created.ID[:8] {
		t.Fatalf("List should surface the 8-char prefix as the display id, got %+v", list)
	}

	// Revoke by the cleartext id works (hashed internally).
	if err := store.Revoke(created.ID); err != nil {
		t.Fatalf("Revoke by id: %v", err)
	}
	if _, err := store.Get(created.ID); err == nil {
		t.Fatal("token should be gone after revoke")
	}
}

func TestIsDestructiveCommand(t *testing.T) {
	// RUNTIME args shape: cobra has already consumed the subcommand by the time
	// enforcement runs, so the subcommand is passed explicitly as `sub` and the
	// positional args (here) do NOT contain it — args[0] is the first leaf
	// positional (typically a server name), which must NOT drive classification.
	cases := []struct {
		top  string
		sub  string
		args []string // leaf positionals at runtime (no subcommand)
		want bool
	}{
		// server
		{"server", "remove", []string{"web-01"}, true},
		{"server", "list", nil, false},
		// file
		{"file", "rm", []string{"web-01", "/tmp/x"}, true},
		{"file", "list", []string{"web-01"}, false},
		// key: any mutating sub destructive, read subs exempt
		{"key", "rotate", nil, true},
		{"key", "migrate", nil, true},
		{"key", "regenerate", nil, true},
		{"key", "fingerprint", nil, false},
		{"key", "list", nil, false},
		{"key", "", nil, false}, // bare key = help/list
		// firewall / fw
		{"firewall", "enable", []string{"web-01"}, true},
		{"firewall", "status", []string{"web-01"}, false},
		{"fw", "enable", []string{"web-01"}, true},
		// guard / revert: any sub destructive
		{"guard", "web-01", []string{"rm -rf /"}, true},
		{"revert", "", []string{"abc123"}, true},
		// newly-added destructive set
		{"tag", "set", []string{"web-01", "role=web"}, true},
		{"tag", "list", nil, false},
		{"port", "open", []string{"web-01", "80"}, true},
		{"port", "close", []string{"web-01", "80"}, true},
		{"port", "list", []string{"web-01"}, false},
		{"cron", "add", []string{"web-01"}, true},
		{"cron", "rm", []string{"web-01"}, true},
		{"cron", "list", []string{"web-01"}, false},
		{"cmd-policy", "set", nil, true},
		{"cmd-policy", "list", nil, false},
		{"secret", "set", []string{"name"}, true},
		{"secret", "rotate", []string{"name"}, true},
		{"secret", "rm", []string{"name"}, true},
		{"secret", "list", nil, false},
		{"policy", "set", nil, true},
		{"policy", "show", nil, false},
		// svc: state-changing systemd control is destructive; status is read.
		{"svc", "restart", []string{"web-01", "nginx"}, true},
		{"svc", "stop", []string{"web-01", "nginx"}, true},
		{"svc", "disable", []string{"web-01", "nginx"}, true},
		{"svc", "enable", []string{"web-01", "nginx"}, true},
		{"svc", "start", []string{"web-01", "nginx"}, true},
		{"svc", "status", []string{"web-01", "nginx"}, false},
		{"svc", "", []string{"web-01"}, false},
		// firewall/fw disable is a lock-out / exposure vector and must be gated too.
		{"firewall", "disable", []string{"web-01"}, true},
		{"fw", "disable", []string{"web-01"}, true},
		// sync / bootstrap are FLAT commands (resolved sub is ""); whole command is
		// destructive via the "*" wildcard.
		{"sync", "", []string{"web-01", "./site", "/var/www"}, true},
		{"bootstrap", "", []string{"web-01"}, true},
		// template apply mutates the server; list is read.
		{"template", "apply", []string{"web-01", "nginx"}, true},
		{"template", "list", nil, false},
		// update apply/rollback swap the controller binary; check is read.
		{"update", "apply", nil, true},
		{"update", "rollback", nil, true},
		{"update", "check", nil, false},
		// agent update pushes a new agent binary; agent version is read.
		{"agent", "update", nil, true},
		{"agent", "version", nil, false},
		// config: mutating subs destructive, read subs exempt
		{"config", "set", nil, true},
		{"config", "edit", nil, true},
		{"config", "show", nil, false},
		{"config", "", nil, false},
		// non-destructive
		{"drift", "", []string{"web-01"}, false},
		// Arbitrary execution can mutate remote state and requires destructive permission.
		{"exec", "", []string{"web-01", "uptime"}, true},
		{"status", "", nil, false},
		// CRITICAL regression: a server name in args[0] must NOT be mistaken for a
		// destructive subcommand. `firewall <server>` with sub="" (bare) is not
		// destructive even though args[0] could be any string.
		{"firewall", "", []string{"enable"}, false},
		{"server", "", []string{"remove"}, false},
	}
	for _, c := range cases {
		if got := IsDestructiveCommand(c.top, c.sub, c.args); got != c.want {
			t.Errorf("IsDestructiveCommand(%q, %q, %v) = %v, want %v", c.top, c.sub, c.args, got, c.want)
		}
	}
}

func TestAuthorizeAllowDenyByCommand(t *testing.T) {
	// Deny-list: command present in DenyCommands is rejected.
	tok := Token{Name: "t", DenyCommands: []string{"server"}, DestructiveAllowed: true}
	if err := Authorize(tok, "server", "", false, nil, nil); err == nil {
		t.Fatal("expected deny for command in DenyCommands")
	} else if !strings.Contains(err.Error(), "denied") {
		t.Fatalf("error = %q, want 'denied: ...'", err)
	}
	// A command not on the deny-list is allowed.
	if err := Authorize(tok, "status", "", false, nil, nil); err != nil {
		t.Fatalf("status should be allowed: %v", err)
	}

	// Allow-list: only listed commands pass.
	allowTok := Token{Name: "t", AllowCommands: []string{"exec"}}
	if err := Authorize(allowTok, "exec", "", false, nil, nil); err != nil {
		t.Fatalf("exec should be allowed: %v", err)
	}
	if err := Authorize(allowTok, "file", "", false, nil, nil); err == nil {
		t.Fatal("file should be denied (not in allow-list)")
	}

	// Deny wins over allow when both list the same command.
	bothTok := Token{Name: "t", AllowCommands: []string{"exec"}, DenyCommands: []string{"exec"}}
	if err := Authorize(bothTok, "exec", "", false, nil, nil); err == nil {
		t.Fatal("deny should win over allow")
	}
}

func TestAuthorizeServerScope(t *testing.T) {
	tok := Token{Name: "t", Servers: []string{"web-01", "web-02"}}

	// In-scope server is allowed.
	if err := Authorize(tok, "exec", "web-01", false, nil, nil); err != nil {
		t.Fatalf("web-01 should be in scope: %v", err)
	}
	// Out-of-scope server is denied.
	if err := Authorize(tok, "exec", "db-01", false, nil, nil); err == nil {
		t.Fatal("db-01 should be out of scope")
	}
	// No target server -> server scope not enforced.
	if err := Authorize(tok, "status", "", false, nil, nil); err != nil {
		t.Fatalf("no-target command should pass: %v", err)
	}
	// Unscoped token (no Servers/Groups) targets any server.
	open := Token{Name: "open"}
	if err := Authorize(open, "exec", "anything", false, nil, nil); err != nil {
		t.Fatalf("unscoped token should allow any server: %v", err)
	}
}

func TestAuthorizeGroupScope(t *testing.T) {
	dir := t.TempDir()
	tags := NewTagStore(dir)
	if err := tags.SetTags("web-01", map[string]string{"role": "web"}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if err := tags.SetTags("web-02", map[string]string{"role": "web"}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if err := tags.SetTags("db-01", map[string]string{"role": "db"}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	all := []string{"web-01", "web-02", "db-01"}

	tok := Token{Name: "t", Groups: []string{"role=web"}}

	if err := Authorize(tok, "exec", "web-01", false, all, tags); err != nil {
		t.Fatalf("web-01 matches role=web: %v", err)
	}
	if err := Authorize(tok, "exec", "db-01", false, all, tags); err == nil {
		t.Fatal("db-01 does not match role=web; should be denied")
	}

	// Group + explicit server union.
	tok2 := Token{Name: "t", Groups: []string{"role=web"}, Servers: []string{"db-01"}}
	if err := Authorize(tok2, "exec", "db-01", false, all, tags); err != nil {
		t.Fatalf("db-01 is explicitly listed: %v", err)
	}
}

func TestAuthorizeDestructive(t *testing.T) {
	// Destructive op denied for a constrained token without the grant.
	tok := Token{Name: "t", AllowCommands: []string{"server", "exec"}}
	if err := Authorize(tok, "server", "web-01", true, nil, nil); err == nil {
		t.Fatal("destructive op should be denied without DestructiveAllowed")
	}
	// Allowed when DestructiveAllowed is true (and server in scope / unscoped).
	allow := tok
	allow.DestructiveAllowed = true
	if err := Authorize(allow, "server", "web-01", true, nil, nil); err != nil {
		t.Fatalf("destructive op should be allowed: %v", err)
	}
	// Non-destructive op is unaffected by DestructiveAllowed=false.
	if err := Authorize(tok, "exec", "web-01", false, nil, nil); err != nil {
		t.Fatalf("non-destructive op should pass: %v", err)
	}
	// A constraint-free token is admin-equivalent and preserves full behavior.
	if err := Authorize(Token{Name: "admin"}, "server", "web-01", true, nil, nil); err != nil {
		t.Fatalf("unscoped admin token should retain destructive access: %v", err)
	}
}

// TestAuthorizeNewlyClassifiedDestructive confirms the newly-classified
// state-mutating commands (firewall/fw disable, sync, bootstrap, template apply,
// update apply/rollback, agent update) are gated behind DestructiveAllowed end to
// end: IsDestructiveCommand classifies them, and Authorize denies a
// DestructiveAllowed=false token but allows a DestructiveAllowed=true one.
func TestAuthorizeNewlyClassifiedDestructive(t *testing.T) {
	cases := []struct {
		top  string
		sub  string
		args []string
	}{
		{"firewall", "disable", []string{"web-01"}},
		{"fw", "disable", []string{"web-01"}},
		{"sync", "", []string{"web-01", "./site", "/var/www"}},
		{"bootstrap", "", []string{"web-01"}},
		{"template", "apply", []string{"web-01", "nginx"}},
		{"update", "apply", nil},
		{"update", "rollback", nil},
		{"agent", "update", nil},
	}
	denyTok := Token{Name: "ci"} // not unscoped: carries no destructive grant via flag below
	denyTok.ReadOnlyDefault = false
	// Make the token scoped (so IsScoped()==true) without granting destructive,
	// matching how a real least-privilege token is shaped.
	denyTok.AllowCommands = []string{"firewall", "fw", "sync", "bootstrap", "template", "update", "agent"}
	allowTok := denyTok
	allowTok.DestructiveAllowed = true

	for _, c := range cases {
		isDestructive := IsDestructiveCommand(c.top, c.sub, c.args)
		if !isDestructive {
			t.Errorf("IsDestructiveCommand(%q,%q) = false, want true", c.top, c.sub)
			continue
		}
		if err := Authorize(denyTok, c.top, "", isDestructive, nil, nil); err == nil {
			t.Errorf("Authorize(%q,%q) should be DENIED without DestructiveAllowed", c.top, c.sub)
		}
		if err := Authorize(allowTok, c.top, "", isDestructive, nil, nil); err != nil {
			t.Errorf("Authorize(%q,%q) should be ALLOWED with DestructiveAllowed: %v", c.top, c.sub, err)
		}
	}
}

func TestIsScoped(t *testing.T) {
	cases := []struct {
		name string
		tok  Token
		want bool
	}{
		{"no constraints (admin-equivalent)", Token{Name: "admin"}, false},
		{"servers", Token{Servers: []string{"web-01"}}, true},
		{"groups", Token{Groups: []string{"role=web"}}, true},
		{"allow-list", Token{AllowCommands: []string{"exec"}}, true},
		{"deny-list", Token{DenyCommands: []string{"server"}}, true},
		{"read-only", Token{ReadOnlyDefault: true}, true},
		{"destructive-allowed", Token{DestructiveAllowed: true}, true},
	}
	for _, c := range cases {
		if got := c.tok.IsScoped(); got != c.want {
			t.Errorf("%s: IsScoped() = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestTagSetNotReadOnly guards the regression where `tag set` (a WRITE) slipped
// past a ReadOnlyDefault token because `tag` was in readCommands. `tag` must NOT
// be a read command, and `tag set` must additionally be destructive.
func TestTagSetNotReadOnly(t *testing.T) {
	if IsReadCommand("tag") {
		t.Fatal("tag must not be a read-only command (tag set is a WRITE)")
	}
	tok := Token{Name: "ro", ReadOnlyDefault: true}
	if err := Authorize(tok, "tag", "", false, nil, nil); err == nil {
		t.Fatal("read-only token must be denied 'tag' (no longer a read command)")
	}
	// And classified destructive so even a non-read-only token without
	// DestructiveAllowed is blocked.
	if !IsDestructiveCommand("tag", "set", []string{"web-01", "role=web"}) {
		t.Fatal("tag set must be destructive")
	}
}

func TestAuthorizeReadOnlyDefault(t *testing.T) {
	tok := Token{Name: "t", ReadOnlyDefault: true}

	// A read command passes.
	if err := Authorize(tok, "status", "", false, nil, nil); err != nil {
		t.Fatalf("read command should pass under read-only default: %v", err)
	}
	// A non-read command is denied.
	if err := Authorize(tok, "exec", "web-01", false, nil, nil); err == nil {
		t.Fatal("exec should be denied under read-only default")
	}
	// ... unless explicitly allowed.
	tokAllow := Token{Name: "t", ReadOnlyDefault: true, AllowCommands: []string{"exec"}}
	if err := Authorize(tokAllow, "exec", "web-01", false, nil, nil); err != nil {
		t.Fatalf("explicitly-allowed exec should pass under read-only default: %v", err)
	}
}

// TestOperatorAttributionNotForgeable pins the FL-030 fix: the audited operator
// comes from the programmatic SetActingOperator (set by the CLI ONLY after it
// verifies --token), and the previously-trusted FLEET_OPERATOR environment
// variable is IGNORED so no other process can spoof the audit operator.
func TestOperatorAttributionNotForgeable(t *testing.T) {
	// A forged env var must NOT be honored anymore.
	t.Setenv("FLEET_OPERATOR", "token:attacker")

	// With nothing set programmatically and no config operator, attribution falls
	// back to the OS user — NEVER to the forged env var.
	app := &App{}
	if got := app.operator(); got == "token:attacker" {
		t.Fatalf("operator() honored the forgeable FLEET_OPERATOR env var: %q", got)
	}

	// Config operator is used when no acting operator is set.
	app.Config.Operator = "config-user"
	if got := app.operator(); got != "config-user" {
		t.Fatalf("operator() = %q, want config-user (env var must be ignored)", got)
	}

	// A verified token's acting operator wins over config and env.
	app.SetActingOperator("token:ci")
	if got := app.operator(); got != "token:ci" {
		t.Fatalf("operator() = %q, want token:ci (the programmatic acting operator)", got)
	}
}

// TestAuthorizeSecret pins the FL-004 privesc fix: a SCOPED token may read only
// the secrets in its AllowSecrets allowlist (a scoped token with an empty
// allowlist may read NONE), while an UNSCOPED admin-equivalent token is
// unrestricted for back-compat.
func TestAuthorizeSecret(t *testing.T) {
	// Scoped token with an allowlist: only listed secrets pass.
	scoped := Token{Name: "ci", AllowCommands: []string{"exec"}, AllowSecrets: []string{"deploy_key"}}
	if err := AuthorizeSecret(scoped, "deploy_key"); err != nil {
		t.Fatalf("allowed secret should pass: %v", err)
	}
	if err := AuthorizeSecret(scoped, "db_password"); err == nil {
		t.Fatal("secret not in AllowSecrets must be denied")
	} else if !strings.Contains(err.Error(), "denied") {
		t.Fatalf("error = %q, want a 'denied: ...' message", err)
	}

	// Scoped token with an EMPTY allowlist: denied EVERY secret.
	scopedNone := Token{Name: "ci", AllowCommands: []string{"exec"}}
	if err := AuthorizeSecret(scopedNone, "deploy_key"); err == nil {
		t.Fatal("a scoped token with empty AllowSecrets must be denied all secrets")
	}

	// A token scoped ONLY by AllowSecrets is still scoped, and may read its secret.
	secretOnly := Token{Name: "s", AllowSecrets: []string{"only"}}
	if !secretOnly.IsScoped() {
		t.Fatal("a token carrying AllowSecrets must be considered scoped")
	}
	if err := AuthorizeSecret(secretOnly, "only"); err != nil {
		t.Fatalf("its own listed secret should pass: %v", err)
	}
	if err := AuthorizeSecret(secretOnly, "other"); err == nil {
		t.Fatal("an unlisted secret must be denied for a secret-scoped token")
	}

	// Unscoped admin-equivalent token: unrestricted (back-compat).
	admin := Token{Name: "admin"}
	if err := AuthorizeSecret(admin, "anything"); err != nil {
		t.Fatalf("unscoped token must be unrestricted: %v", err)
	}
}

func TestTagDestructiveClassification(t *testing.T) {
	// `tag <server> key=value` WRITES tags (destructive); `tag` / `tag <server>`
	// only READ. The command is flat (sub is always ""), so classification keys
	// off a key=value arg.
	if !IsDestructiveCommand("tag", "", []string{"web-01", "role=web"}) {
		t.Error("tag <server> key=value must be destructive")
	}
	if IsDestructiveCommand("tag", "", []string{"web-01"}) {
		t.Error("tag <server> (read) must NOT be destructive")
	}
	if IsDestructiveCommand("tag", "", nil) {
		t.Error("bare tag (read) must NOT be destructive")
	}
}

// FND-0177: --read-only-default checked only the top-level name, and port,
// drift, config and alerts are read commands with mutating leaves, so a
// read-only token that also had --destructive could open firewall ports.
func TestAuthorizeReadOnlyDefaultRefusesMutatingLeafOfReadCommand(t *testing.T) {
	tok := Token{Name: "ro", ReadOnlyDefault: true, DestructiveAllowed: true}
	for _, path := range []string{"port open", "port close", "drift capture", "alerts ack"} {
		mutating, known := ClassifyCommandMutation(path, nil)
		if !known || !mutating {
			t.Fatalf("%q classification = %v,%v, want mutating", path, mutating, known)
		}
		top := strings.Fields(path)[0]
		if !IsReadCommand(top) {
			t.Fatalf("%q is no longer a read command; pick another read command with a mutating leaf", top)
		}
		if err := Authorize(tok, top, "", mutating, nil, nil); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("read-only token ran %q: err = %v, want a read-only denial", path, err)
		}
	}
	// The read leaves of the same commands still pass.
	for _, path := range []string{"port list", "drift", "alerts"} {
		mutating, _ := ClassifyCommandMutation(path, nil)
		if err := Authorize(tok, strings.Fields(path)[0], "", mutating, nil, nil); err != nil {
			t.Errorf("read-only token refused the read %q: %v", path, err)
		}
	}
	// An explicit allow entry still overrides the read-only default.
	allowed := Token{Name: "ro", ReadOnlyDefault: true, DestructiveAllowed: true, AllowCommands: []string{"port"}}
	if err := Authorize(allowed, "port", "", true, nil, nil); err != nil {
		t.Errorf("explicitly allowed port open refused: %v", err)
	}
}

// FND-0178: a deny entry that is not a top-level command name denied nothing,
// and the token was still created. Create now refuses such entries.
func TestTokenCreateRejectsDenyEntriesThatDenyNothing(t *testing.T) {
	store := NewTokenStore(t.TempDir())
	for _, deny := range [][]string{{"Exec"}, {"file rm"}, {"exce"}, {"exec", "firewal"}} {
		if _, err := store.Create(Token{Name: "t", Servers: []string{"web-01"}, DenyCommands: deny}); err == nil {
			t.Errorf("Create accepted deny list %q, which denies nothing", deny)
		}
	}
	if list, err := store.List(); err != nil || len(list) != 0 {
		t.Fatalf("refused tokens were stored: %v %v", list, err)
	}
	// Every real top-level command is accepted, including the argument-sensitive tag.
	if _, err := store.Create(Token{Name: "t", DenyCommands: []string{"exec", "ssh", "fw", "firewall", "tag", "file"}}); err != nil {
		t.Fatalf("Create refused real command names: %v", err)
	}
}

// FND-0173: a server scope is a set of names, so a server-scoped token must
// never add or remove server records (it could point an in-scope name at any
// host), whatever --destructive says.
func TestAuthorizeServerRebindingRefusesServerScopedTokens(t *testing.T) {
	for _, tok := range []Token{
		{Name: "s", Servers: []string{"web-01"}, DestructiveAllowed: true},
		{Name: "g", Groups: []string{"role=web"}, DestructiveAllowed: true, AllowCommands: []string{"server"}},
	} {
		for _, path := range []string{"server add", "server remove", " server   remove "} {
			if err := AuthorizeServerRebinding(tok, path); err == nil || !strings.Contains(err.Error(), "denied") {
				t.Errorf("%s: %q err = %v, want a denial", tok.Name, path, err)
			}
		}
		for _, path := range []string{"server show", "server reconnect", "exec", "server"} {
			if err := AuthorizeServerRebinding(tok, path); err != nil {
				t.Errorf("%s: %q refused: %v", tok.Name, path, err)
			}
		}
	}
	// Tokens without a server scope keep their existing rules.
	for _, tok := range []Token{{Name: "admin"}, {Name: "cmd", AllowCommands: []string{"server"}, DestructiveAllowed: true}} {
		if err := AuthorizeServerRebinding(tok, "server add"); err != nil {
			t.Errorf("%s: server add refused: %v", tok.Name, err)
		}
	}
}

// FND-0509: bare `fleet` and `fleet help` are refused by an allow list or a
// read-only default although they only print help.
func TestAuthorizeAllowsHelpUnderEveryScope(t *testing.T) {
	for _, tok := range []Token{
		{Name: "allow", AllowCommands: []string{"exec"}},
		{Name: "ro", ReadOnlyDefault: true},
		{Name: "srv", Servers: []string{"web-01"}},
	} {
		for _, top := range []string{"fleet", "help"} {
			if err := Authorize(tok, top, "", false, nil, nil); err != nil {
				t.Errorf("%s: %q refused: %v", tok.Name, top, err)
			}
		}
	}
	if err := Authorize(Token{Name: "d", DenyCommands: []string{"help"}}, "help", "", false, nil, nil); err == nil {
		t.Error("an explicit deny entry for help was ignored")
	}
	for _, path := range []string{"help", "__complete", "completion bash", "completion zsh", "completion fish", "completion powershell"} {
		if mutating, known := ClassifyCommandMutation(path, nil); !known || mutating {
			t.Errorf("%q classification = %v,%v, want a known read", path, mutating, known)
		}
	}
}

func TestTokenServerInScope(t *testing.T) {
	dir := t.TempDir()
	tags := NewTagStore(dir)
	if err := tags.SetTags("web-02", map[string]string{"role": "web"}); err != nil {
		t.Fatal(err)
	}
	tok := Token{Name: "s", Servers: []string{"web-01"}, Groups: []string{"role=web"}}
	for name, want := range map[string]bool{"web-01": true, "web-02": true, "db-01": false} {
		if got, err := tok.ServerInScope(name, tags); err != nil || got != want {
			t.Errorf("ServerInScope(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	if got, err := (Token{Name: "admin"}).ServerInScope("db-01", nil); err != nil || !got {
		t.Errorf("a token without a server scope: %v, %v", got, err)
	}
}

// FND-0003 / FND-0507: the pinned --config-dir/--token must not be overridable
// by a later copy, including one behind a "--" that a value-taking flag
// swallows as its value.
func TestMisplacedPinnedFlag(t *testing.T) {
	// The flags of a made-up leaf: --format and -o take a value, --json and -y do not.
	lookup := func(name string, shorthand bool) (bool, bool) {
		if shorthand {
			switch name {
			case "o":
				return true, true
			case "y", "h":
				return true, false
			}
			return false, false
		}
		switch name {
		case "format":
			return true, true
		case "json", "help":
			return true, false
		}
		return false, false
	}
	cases := []struct {
		name     string
		args     []string
		flag     string
		repeated bool
	}{
		{"leading pair", []string{"--config-dir", "A", "--token", "T", "server", "list"}, "", false},
		{"leading = form", []string{"--config-dir=A", "--token=T", "exec", "web-01", "id"}, "", false},
		{"leading value that looks like a flag", []string{"--token", "--config-dir", "status"}, "", false},
		{"leading local flag first", []string{"--format", "json", "--token", "T", "server", "list"}, "", false},
		{"after the command", []string{"--config-dir", "A", "exec", "web-01", "--config-dir", "B", "id"}, "--config-dir", false},
		{"after the command, = form", []string{"exec", "web-01", "--token=mine", "id"}, "--token", false},
		{"right after the command name", []string{"exec", "--token", "mine", "web-01", "id"}, "--token", false},
		{"repeated leading", []string{"--token", "T", "--token", "mine", "exec", "web-01", "id"}, "--token", true},
		{"repeated config-dir", []string{"--config-dir=A", "--config-dir=B", "status"}, "--config-dir", true},
		{"-- swallowed by --format", []string{"--config-dir=A", "server", "list", "--format", "--", "--config-dir=B"}, "--config-dir", false},
		{"-- swallowed by -o", []string{"exec", "web-01", "-o", "--", "--token", "x"}, "--token", false},
		{"-- swallowed by -yo", []string{"exec", "web-01", "-yo", "--", "--token", "x"}, "--token", false},
		{"-- after an unknown flag", []string{"exec", "web-01", "--mystery", "--", "--token", "x"}, "--token", false},
		{"real -- after a bool flag", []string{"exec", "web-01", "--json", "--", "echo", "--token"}, "", false},
		{"real -- after a = value", []string{"exec", "web-01", "--format=x", "--", "--config-dir=B"}, "", false},
		{"real -- after -ox", []string{"exec", "web-01", "-ox", "--", "--token"}, "", false},
		{"real -- first", []string{"exec", "--", "web-01", "--token"}, "", false},
		{"value of a flag", []string{"exec", "web-01", "--format", "--token", "id"}, "", false},
		{"similar names", []string{"console", "serve", "--token-stdin", "--config-directory"}, "", false},
	}
	for _, c := range cases {
		flag, repeated := MisplacedPinnedFlag(c.args, true, lookup)
		if flag != c.flag || repeated != c.repeated {
			t.Errorf("%s: MisplacedPinnedFlag(%q) = %q,%v; want %q,%v", c.name, c.args, flag, repeated, c.flag, c.repeated)
		}
	}

	// Without a lookup and without a leading slot (the web console's
	// arguments), every copy is refused, "--" or not.
	for _, args := range [][]string{
		{"--token", "x"}, {"--config-dir=/tmp"}, {"--", "--token"},
		{"--format", "--", "--config-dir=B"}, {"--json", "--", "--token=x"},
	} {
		if flag, _ := MisplacedPinnedFlag(args, false, nil); flag == "" {
			t.Errorf("MisplacedPinnedFlag(%q, no leading, no lookup) accepted a reserved flag", args)
		}
	}
	for _, args := range [][]string{{"--", "echo"}, {"--format", "json", "web-01"}, {"--token-stdin"}} {
		if flag, _ := MisplacedPinnedFlag(args, false, nil); flag != "" {
			t.Errorf("MisplacedPinnedFlag(%q, no leading, no lookup) = %q, want none", args, flag)
		}
	}
}

// FND-0174: Revoke needed the full bearer secret, which is shown once and
// never stored. RevokeRef also takes the id prefix `token list` shows, the
// at-rest hash or the name, and refuses a reference that is empty, too short
// or shared by more than one token.
func TestRevokeRefWithoutTheSecret(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)
	mk := func(name string) Token {
		t.Helper()
		tok, err := store.Create(Token{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	gone := func(tok Token) bool {
		_, err := store.Get(tok.ID)
		return err != nil
	}

	a := mk("a")
	if got, err := store.RevokeRef(a.ID[:8] + "…"); err != nil || got.Name != "a" || !gone(a) {
		t.Fatalf("by listed prefix: %+v %v", got, err)
	}
	b := mk("b")
	if got, err := store.RevokeRef(strings.ToUpper(b.Hash)); err != nil || got.Name != "b" || !gone(b) {
		t.Fatalf("by at-rest id: %+v %v", got, err)
	}
	c := mk("c")
	if got, err := store.RevokeRef("c"); err != nil || got.Name != "c" || !gone(c) {
		t.Fatalf("by name: %+v %v", got, err)
	}
	d := mk("d")
	if got, err := store.RevokeRef(d.ID); err != nil || got.Name != "d" || got.ID != "" || !gone(d) {
		t.Fatalf("by secret: %+v %v", got, err)
	}

	e := mk("e")
	for _, ref := range []string{"", "  ", "…", e.ID[:4], e.ID[:7], e.ID[:9]} {
		if _, err := store.RevokeRef(ref); err == nil {
			t.Fatalf("RevokeRef(%q) revoked something", ref)
		}
	}
	// Create refuses a second token with a name in use (FND-0179), so the
	// twins are written the way a store from before that check holds them.
	twin1, twin2 := seedTokenRecord(t, dir, "twin"), seedTokenRecord(t, dir, "twin")
	if _, err := store.RevokeRef("twin"); err == nil || !strings.Contains(err.Error(), "2 tokens match") {
		t.Fatalf("a shared name: err = %v, want an ambiguity refusal", err)
	}
	if gone(twin1) || gone(twin2) || gone(e) {
		t.Fatal("a refused revoke removed a token")
	}
	if _, err := store.RevokeRef(twin1.Prefix); err != nil || !gone(twin1) || gone(twin2) {
		t.Fatalf("the twin's own prefix: %v", err)
	}
}

// seedTokenRecord writes a token straight into tokens.json, bypassing
// Create's checks, the way an older store can hold it. It returns the token
// with its bearer secret.
func seedTokenRecord(t *testing.T, dir, name string) Token {
	t.Helper()
	store := NewTokenStore(dir)
	id, err := newTokenID()
	if err != nil {
		t.Fatal(err)
	}
	tok := Token{ID: id, Hash: hashTokenID(id), Prefix: tokenIDPrefix(id), Name: name, Created: time.Now().UTC()}
	doc, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	stored := tok
	stored.ID = ""
	doc.Tokens[tok.Hash] = stored
	if err := store.write(doc); err != nil {
		t.Fatal(err)
	}
	return tok
}

// FND-0175: Create accepted a name with a leading '.', '_' or '-', which the
// CLI then refused on every use. Create now applies the same pattern.
func TestCreateRefusesNamesTheCLIWouldRefuse(t *testing.T) {
	store := NewTokenStore(t.TempDir())
	for _, name := range []string{"_ci", ".deploy", "-x", "", strings.Repeat("a", 65), " ci", "ci ", "a  b", "a\tb", "a/b", "ci\n", "ci (app)", "a:b"} {
		if _, err := store.Create(Token{Name: name}); err == nil {
			t.Errorf("Create(%q) succeeded, want a refusal", name)
		}
	}
	for _, name := range []string{"ci", "0day", "deploy.prod_v2-a", strings.Repeat("a", 64), "Build assistant"} {
		if _, err := store.Create(Token{Name: name}); err != nil {
			t.Errorf("Create(%q): %v", name, err)
		}
	}
	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 5 {
		t.Fatalf("stored %d tokens, want only the 5 valid names", len(list))
	}
}

// FND-0179: the audit log names a token only as "token:<name>", so Create
// refuses a second token with a name in use. Tokens that already share a name
// (written before the check) still authenticate and can be revoked by id.
func TestCreateRefusesDuplicateNames(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)
	first, err := store.Create(Token{Name: "ci", Servers: []string{"web-01"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(Token{Name: "ci"})
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), first.Prefix) {
		t.Fatalf("second Create(ci): err = %v, want a duplicate-name refusal naming the existing id", err)
	}
	if list, _ := store.List(); len(list) != 1 {
		t.Fatalf("a refused Create stored a token: %d tokens", len(list))
	}
	// After the old one is revoked, the name is free again.
	if err := store.Revoke(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(Token{Name: "ci"}); err != nil {
		t.Fatalf("Create(ci) after revoking the old ci: %v", err)
	}

	// Legacy duplicates keep working.
	legacyDir := t.TempDir()
	a, b := seedTokenRecord(t, legacyDir, "old"), seedTokenRecord(t, legacyDir, "old")
	legacy := NewTokenStore(legacyDir)
	for _, tok := range []Token{a, b} {
		if got, err := legacy.Get(tok.ID); err != nil || got.Name != "old" {
			t.Fatalf("Get legacy duplicate: %+v %v", got, err)
		}
	}
	if _, err := legacy.RevokeRef(a.Prefix); err != nil {
		t.Fatalf("revoke a legacy duplicate by id: %v", err)
	}
	if _, err := legacy.Get(b.ID); err != nil {
		t.Fatalf("revoking one duplicate removed the other: %v", err)
	}
}

func TestATokenEndsWhenItsTimeIsOver(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)
	if _, err := store.Create(Token{Name: "late", Expires: time.Now().Add(-time.Minute)}); err == nil {
		t.Error("a token was made that had expired already")
	}
	if _, err := store.Create(Token{Name: "odd", Kind: "robot"}); err == nil {
		t.Error("a token of an unknown kind was made")
	}
	tok, err := store.Create(Token{Name: "ci", Kind: "agent", Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(tok.ID); err != nil || got.Kind != "agent" || !got.Expires.Equal(tok.Expires) {
		t.Fatalf("before its end: %+v, %v", got, err)
	}
	a := Approval{RequestedToken: tok.Hash, RequestedBy: "token:ci"}
	if err := a.tokenStillValid(store); err != nil {
		t.Fatal(err)
	}
	expireToken(t, store, tok.Hash)
	var expired *TokenExpiredError
	if _, err := store.Get(tok.ID); !errors.As(err, &expired) || !strings.Contains(TokenRefusal(err), "expired on") {
		t.Fatalf("after its end: %v", err)
	}
	if err := a.tokenStillValid(store); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("what an expired token asked for can still be approved: %v", err)
	}
	// Who does not have the token is not told that there was one.
	if _, err := store.Get("0000"); err == nil || TokenRefusal(err) != "denied: unknown or revoked token" {
		t.Errorf("an unknown token: %v", err)
	}
}

// expireToken lets the time of a token run out.
func expireToken(t *testing.T, store *TokenStore, hash string) {
	t.Helper()
	doc, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	tok := doc.Tokens[hash]
	tok.Expires = time.Now().Add(-time.Minute)
	doc.Tokens[hash] = tok
	if err := store.write(doc); err != nil {
		t.Fatal(err)
	}
}
