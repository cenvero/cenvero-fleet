// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
)

// FND-0515: PowerShell also ends a single-quoted string at U+2018-U+201B,
// so those are doubled like the ASCII apostrophe.
func TestPowerShellRemovalCommandDoublesEveryQuote(t *testing.T) {
	path := "C:\\Users\\o'b\u2019r\u2018\u201a\u201b\\fleet.exe"
	got, ok := deferredSelfManagedRemovalCommand("windows", path)
	if !ok {
		t.Fatal("no command for windows")
	}
	want := "Remove-Item -LiteralPath 'C:\\Users\\o''b\u2019\u2019r\u2018\u2018\u201a\u201a\u201b\u201b\\fleet.exe' -Force"
	if got != want {
		t.Fatalf("command = %q\nwant      %q", got, want)
	}
}

// FND-0520: only a higher SemVer is announced as newer.
func TestUpdateCheckComparesVersionOrder(t *testing.T) {
	check := func(current, latest string) string {
		var b bytes.Buffer
		writePackageManagerUpdateCheck(&b, current, latest, "Homebrew", "brew upgrade cenvero-fleet")
		return b.String()
	}
	if out := check("1.5.0", "1.4.0"); strings.Contains(out, "newer version is available") || strings.Contains(out, "brew upgrade") {
		t.Fatalf("an older channel release was announced as newer:\n%s", out)
	}
	if out := check("1.4.0", "1.5.0"); !strings.Contains(out, "A newer version is available") || !strings.Contains(out, "brew upgrade") {
		t.Fatalf("a newer release was not announced:\n%s", out)
	}
	if out := check("v1.5.0", "1.5.0"); !strings.Contains(out, "You are on the latest version.") {
		t.Fatalf("same version:\n%s", out)
	}
	if out := check("dev", "1.5.0"); strings.Contains(out, "A newer version is available") {
		t.Fatalf("a dev build was told a newer version exists:\n%s", out)
	}
	if out := check("1.4.0", "1.5.0\x1b]0;x\x07"); strings.ContainsRune(out, '\x1b') || strings.ContainsRune(out, '\x07') {
		t.Fatalf("manifest version printed raw: %q", out)
	}
}

// FND-0516: `config set` and `config agent-port` write audit entries.
func TestConfigSetAndAgentPortAreAudited(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	if _, _, _, err := runRoot(t, dir, "", "config", "set", "edit-backups", "5"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "config", "agent-port", "2300"); err != nil {
		t.Fatal(err)
	}
	entries := cliAudit(t, dir, "config.set")
	if len(entries) != 2 || entries[0].Target != "edit-backups" || entries[1].Target != "agent-port" {
		t.Fatalf("config.set audit entries = %+v", entries)
	}
}

// FND-0517 and the U216 follow-up: `fleet backup` and `config export` are
// audited, and the export leaves out DSN passwords and enrollment secrets
// unless --show-secrets; an import of a masked export is refused.
func TestBackupAndExportAuditedAndExportHidesSecrets(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.Postgres.DSN = "postgres://fleet:hunter2-pw@db.example/fleet"
	if err := core.SaveConfig(core.ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "rev-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse, EnrollSecret: "pending-join-secret"}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()

	out, _, _, err := runRoot(t, dir, "", "config", "export")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "hunter2-pw") || strings.Contains(out, "pending-join-secret") {
		t.Fatalf("export printed a secret:\n%s", out)
	}
	if !strings.Contains(out, "fleet:***@db.example") || !strings.Contains(out, "rev-01") {
		t.Fatalf("export lost data:\n%s", out)
	}
	masked := filepath.Join(t.TempDir(), "masked.json")
	if err := os.WriteFile(masked, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "config", "import", masked); err == nil || !strings.Contains(err.Error(), "--show-secrets") {
		t.Fatalf("import of a masked export: %v", err)
	}
	if c, _ := core.LoadConfig(core.ConfigPath(dir)); c.Database.Postgres.DSN != cfg.Database.Postgres.DSN {
		t.Fatalf("masked import changed the DSN to %q", c.Database.Postgres.DSN)
	}

	if got := getServerRecord(t, dir, "rev-01").EnrollSecret; got != "pending-join-secret" {
		t.Fatalf("the refused import changed the pending token to %q", got)
	}

	full, _, _, err := runRoot(t, dir, "", "config", "export", "--show-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(full, "hunter2-pw") || !strings.Contains(full, "pending-join-secret") {
		t.Fatalf("--show-secrets export is incomplete:\n%s", full)
	}
	if got := cliAudit(t, dir, "config.export"); len(got) != 2 || got[0].Details != "show_secrets=false" || got[1].Details != "show_secrets=true" {
		t.Fatalf("config.export audit entries = %+v", got)
	}

	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, _, _, err := runRoot(t, dir, "", "backup", "--output", archive); err != nil {
		t.Fatal(err)
	}
	if got := cliAudit(t, dir, "config.backup"); len(got) != 1 || got[0].Target != archive {
		t.Fatalf("config.backup audit entries = %+v", got)
	}
}

// FND-0510: the interactive wizard initializes the directory given with
// --init-config-dir (or --config-dir / FLEET_CONFIG_DIR), not the default.
func TestInitWizardUsesTheGivenConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLEET_CONFIG_DIR", "")
	target := filepath.Join(t.TempDir(), "chosen")
	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader("")) // every later step takes its default
	root.SetArgs([]string{"init", "--init-config-dir", target})
	if err := root.Execute(); err != nil {
		t.Fatalf("init: %v\n%s", err, out.String())
	}
	if !core.IsInitialized(target) {
		t.Fatalf("%s was not initialized:\n%s", target, out.String())
	}
	if !strings.Contains(out.String(), "Initialized") || !strings.Contains(out.String(), target) {
		t.Fatalf("output:\n%s", out.String())
	}
	if r, err := initWizardInput(strings.NewReader(""), "/a\nb"); err == nil || r != nil {
		t.Fatal("a path with a line break must be refused")
	}
}

// FND-0524: a web console run of `server add` never mints and prints a
// reverse-mode join secret, also when the mode comes from the prompt.
func TestServerAddRefusesReverseFromWebConsole(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	t.Setenv(webConsoleRunEnv, "1")
	out, _, _, err := runRoot(t, dir, "10.0.0.5\nreverse\n", "server", "add", "rev-web")
	if err == nil || !strings.Contains(err.Error(), "added in a terminal") {
		t.Fatalf("web console reverse add: %v\n%s", err, out)
	}
	if strings.Contains(out, "enrollment token") {
		t.Fatalf("a join secret was printed:\n%s", out)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if _, err := app.GetServer("rev-web"); err == nil {
		t.Fatal("the server was added")
	}
}

// FND-0526: the teardown prompts share one reader over the command's stdin,
// so every piped answer reaches its prompt; key paths come back absolute.
func TestTeardownPromptsReadEveryAnswer(t *testing.T) {
	fakeTerminal(t, false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)

	cmd.SetIn(strings.NewReader("admin\nk\n~/keys/teardown\n"))
	user, key, pw, err := promptTeardownCredentials(cmd, "", "", "")
	if err != nil || user != "admin" || key != filepath.Join(home, "keys", "teardown") || pw != "" {
		t.Fatalf("key answers: user=%q key=%q pw=%q err=%v", user, key, pw, err)
	}

	cmd.SetIn(strings.NewReader("admin\np\ns3cret pass\n"))
	user, key, pw, err = promptTeardownCredentials(cmd, "", "", "")
	if err != nil || user != "admin" || key != "" || pw != "s3cret pass" {
		t.Fatalf("password answers: user=%q key=%q pw=%q err=%v", user, key, pw, err)
	}

	cmd.SetIn(strings.NewReader("admin\np\n"))
	if _, _, _, err := promptTeardownCredentials(cmd, "", "", ""); err == nil {
		t.Fatal("a password that could not be read must be an error, not an empty password")
	}
}

// FND-0527 and D14: enroll-token is audited (without the token), loads the
// fingerprint before replacing the pending token, and takes --ttl.
func TestEnrollTokenAuditedTTLAndFingerprintFirst(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "rev-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse, EnrollSecret: "old-pending-secret"}); err != nil {
		t.Fatal(err)
	}
	hostKeyName := app.Config.Crypto.HostKey
	if hostKeyName == "" {
		hostKeyName = app.Config.Crypto.PrimaryKey
	}
	hostKey := filepath.Join(dir, "keys", hostKeyName)
	_ = app.Close()

	out, _, _, err := runRoot(t, dir, "", "server", "enroll-token", "rev-01", "--ttl", "2h")
	if err != nil {
		t.Fatalf("enroll-token: %v\n%s", err, out)
	}
	record := getServerRecord(t, dir, "rev-01")
	expires, ok := core.EnrollSecretExpiry(record.EnrollSecret)
	if !ok || time.Until(expires) > 2*time.Hour+time.Minute || time.Until(expires) < 2*time.Hour-time.Minute {
		t.Fatalf("token expiry = %v (ok=%v), want about 2h from now", expires, ok)
	}
	audit := cliAudit(t, dir, "server.enroll_token")
	if len(audit) != 1 || audit[0].Target != "rev-01" || strings.Contains(audit[0].Details, record.EnrollSecret) {
		t.Fatalf("server.enroll_token audit = %+v", audit)
	}

	for _, bad := range []string{"5", "0", "-1h", "400d"} {
		if _, _, _, err := runRoot(t, dir, "", "server", "enroll-token", "rev-01", "--ttl", bad); err == nil {
			t.Fatalf("--ttl %s was accepted", bad)
		}
	}

	// `server show` displays the expiry, with the secret itself left out.
	show, _, _, err := runRoot(t, dir, "", "server", "show", "rev-01")
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(show), &shown); err != nil {
		t.Fatalf("show output: %v\n%s", err, show)
	}
	if shown["enroll_secret_expires"] != expires.UTC().Format(time.RFC3339) || shown["enroll_secret"] != nil || shown["name"] != "rev-01" {
		t.Fatalf("server show = %v", shown)
	}

	// A controller key that cannot be loaded: refused before the pending
	// token is replaced.
	before := record.EnrollSecret
	if err := os.WriteFile(hostKey, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "server", "enroll-token", "rev-01"); err == nil {
		t.Fatal("enroll-token succeeded without a loadable controller key")
	}
	if got := getServerRecord(t, dir, "rev-01").EnrollSecret; got != before {
		t.Fatal("the pending token was replaced although the fingerprint failed")
	}
}

// D14: server add mints a 7-day token by default and honours --ttl; FND-0529:
// --key and --login-key are stored absolute.
func TestServerAddTTLAndAbsoluteKeyPaths(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	out, _, _, err := runRoot(t, dir, "", "server", "add", "rev-a", "10.0.0.7", "--mode", "reverse")
	if err != nil {
		t.Fatalf("add: %v\n%s", err, out)
	}
	expires, ok := core.EnrollSecretExpiry(getServerRecord(t, dir, "rev-a").EnrollSecret)
	if !ok || time.Until(expires) < 7*24*time.Hour-time.Minute || time.Until(expires) > 7*24*time.Hour+time.Minute {
		t.Fatalf("default token expiry = %v (ok=%v)", expires, ok)
	}
	if !strings.Contains(out, "expires ") {
		t.Fatalf("the expiry was not shown:\n%s", out)
	}
	if _, _, _, err := runRoot(t, dir, "", "server", "add", "rev-b", "10.0.0.8", "--mode", "reverse", "--ttl", "30m"); err != nil {
		t.Fatal(err)
	}
	if expires, ok := core.EnrollSecretExpiry(getServerRecord(t, dir, "rev-b").EnrollSecret); !ok || time.Until(expires) > 31*time.Minute {
		t.Fatalf("--ttl 30m expiry = %v", expires)
	}
	if _, _, _, err := runRoot(t, dir, "", "server", "add", "rev-c", "10.0.0.9", "--mode", "reverse", "--ttl", "7"); err == nil {
		t.Fatal("a --ttl without a unit was accepted")
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "server", "add", "dir-a", "10.0.0.10", "--mode", "direct", "--no-agent", "--key", "rel/id_test"); err != nil {
		t.Fatal(err)
	}
	if got := getServerRecord(t, dir, "dir-a").KeyPath; got != filepath.Join(cwd, "rel", "id_test") {
		t.Fatalf("--key stored as %q, want it absolute", got)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, err := expandKeyPath("~/.ssh/id_rsa"); err != nil || got != filepath.Join(home, ".ssh", "id_rsa") {
		t.Fatalf("expandKeyPath(~/.ssh/id_rsa) = %q, %v", got, err)
	}
}

func getServerRecord(t *testing.T, dir, name string) core.ServerRecord {
	t.Helper()
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	record, err := app.GetServer(name)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// FND-0531: `logs --export` never overwrites the controller's own files.
func TestLogsExportRefusesControllerFiles(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	auditPath := filepath.Join(dir, "logs", "_audit.log")
	before, _ := os.ReadFile(auditPath)
	for _, target := range []string{auditPath, filepath.Join(dir, "config.toml")} {
		if _, _, _, err := runRoot(t, dir, "", "logs", "--export", target); err == nil || !strings.Contains(err.Error(), "configuration directory") {
			t.Fatalf("logs --export %s: %v", target, err)
		}
	}
	if after, _ := os.ReadFile(auditPath); !bytes.Equal(before, after) {
		t.Fatal("the audit log was overwritten")
	}
	elsewhere := filepath.Join(t.TempDir(), "audit.json")
	if _, _, _, err := runRoot(t, dir, "", "logs", "--export", elsewhere); err != nil {
		t.Fatalf("export outside the config dir: %v", err)
	}
	// An unreadable server record does not refuse every export path.
	if err := os.WriteFile(filepath.Join(dir, "servers", "broken.toml"), []byte("name = [unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "logs", "--export", elsewhere); err != nil {
		t.Fatalf("export with an unreadable server record: %v", err)
	}
}

// A default (masked) export is refused by import even without a DSN: it
// would clear every pending enrollment token.
func TestImportRefusesMaskedExportWithoutDSN(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "rev-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse, EnrollSecret: "pending-join-secret"}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	out, _, _, err := runRoot(t, dir, "", "config", "export")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "config", "import", file); err == nil || !strings.Contains(err.Error(), "--show-secrets") {
		t.Fatalf("import of a masked export: %v", err)
	}
	if got := getServerRecord(t, dir, "rev-01").EnrollSecret; got != "pending-join-secret" {
		t.Fatalf("pending token after the refused import = %q", got)
	}
	full, _, _, err := runRoot(t, dir, "", "config", "export", "--show-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "config", "import", file); err != nil {
		t.Fatalf("import of a --show-secrets export: %v", err)
	}
	if got := getServerRecord(t, dir, "rev-01").EnrollSecret; got != "pending-join-secret" {
		t.Fatalf("pending token after a full round trip = %q", got)
	}
}

// fixedExecRPC answers every exec with the same result.
func fixedExecRPC(t *testing.T, result proto.ExecResult) {
	t.Helper()
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
			return proto.Envelope{Payload: result}, nil
		}
	}
	t.Cleanup(func() { openAppHook = nil })
}

// FND-0537: a remote exit code that does not fit an exit status becomes 1.
func TestPropagateExitMapsLargeCodesToOne(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"w1": {exit: 256}, "w2": {exit: 512}}, nil)
	if res := runExecFleet(t, dir, "exec", "w1", "true", "--propagate-exit"); res.exitCode != 1 {
		t.Fatalf("single server, exit 256: process exit = %d", res.exitCode)
	}
	if res := runExecFleet(t, dir, "exec", "w1", "true", "--propagate-exit", "--json"); res.exitCode != 1 {
		t.Fatalf("--json, exit 256: process exit = %d", res.exitCode)
	}
	if res := runExecFleet(t, dir, "exec", "--all", "true", "--propagate-exit"); res.exitCode != 1 {
		t.Fatalf("fan-out, exit 256/512: process exit = %d", res.exitCode)
	}
	for code, want := range map[int]int{3: 3, 255: 255, 256: 1, -1: -1, -256: 1, 70000: 1} {
		if got := propagatedExitCode(code); got != want {
			t.Fatalf("propagatedExitCode(%d) = %d, want %d", code, got, want)
		}
	}
}

// FND-0538: a timed-out command's partial output is reported, not dropped.
func TestExecTimeoutKeepsPartialOutput(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"w1": {}, "w2": {}}, nil)
	fixedExecRPC(t, proto.ExecResult{Stdout: "partial-out\n", Stderr: "partial-err\n", ExitCode: -1, TimedOut: true})

	res := runExecFleet(t, dir, "exec", "w1", "--json", "slow")
	var j execJSON
	if err := json.Unmarshal([]byte(res.stdout), &j); err != nil {
		t.Fatalf("json: %v\n%s", err, res.stdout)
	}
	if !j.TimedOut || j.Stdout != "partial-out\n" || j.Stderr != "partial-err\n" || j.ExitCode != 0 {
		t.Fatalf("timed-out result = %+v", j)
	}

	res = runExecFleet(t, dir, "exec", "w1", "slow")
	if !strings.Contains(res.stdout, "partial-out") || !strings.Contains(res.stderr, "partial-err") {
		t.Fatalf("single-server human output lost the partial output:\n%s\n%s", res.stdout, res.stderr)
	}
	res = runExecFleet(t, dir, "exec", "--all", "slow")
	if strings.Count(res.stdout, "partial-out") != 2 {
		t.Fatalf("fan-out human output lost the partial output:\n%s", res.stdout)
	}
}

// FND-0539: a printed fan-out result keeps no copy of its output.
func TestFanoutHumanResultDropsOutput(t *testing.T) {
	j := withoutExecOutput(execJSON{Server: "w1", Stdout: "big", Stderr: "big", ExitCode: 2, OnFail: &execJSON{Stdout: "x", ExitCode: 1}})
	if j.Stdout != "" || j.Stderr != "" || j.ExitCode != 2 || j.OnFail == nil || j.OnFail.Stdout != "" || j.OnFail.ExitCode != 1 {
		t.Fatalf("withoutExecOutput = %+v / %+v", j, j.OnFail)
	}
}

// FND-0540: exec says that piped stdin is not forwarded.
func TestExecWarnsAboutPipedStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if !execStdinHasInput(r) {
		t.Fatal("a pipe is not reported as input")
	}
	if devnull, err := os.Open(os.DevNull); err == nil {
		defer devnull.Close()
		if execStdinHasInput(devnull) {
			t.Fatal("the null device is reported as input")
		}
	}

	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"w1": {}}, nil)
	orig := execStdinHasInput
	execStdinHasInput = func(io.Reader) bool { return true }
	t.Cleanup(func() { execStdinHasInput = orig })
	if res := runExecFleet(t, dir, "exec", "w1", "true"); !strings.Contains(res.stderr, "does not forward standard input") {
		t.Fatalf("no warning about piped stdin:\n%s", res.stderr)
	}
	if !secretFileReadsStdin([]string{"TOKEN=-"}) || secretFileReadsStdin([]string{"TOKEN=/tmp/x"}) {
		t.Fatal("secretFileReadsStdin")
	}
}

// Follow-up (U208): `fleet ssh` ended by a signal exits 128+signal, quietly.
func TestSSHEndedBySignalExitCode(t *testing.T) {
	for cause, want := range map[string]int{"interrupt signal received": 130, "terminated signal received": 143, "hangup signal received": 129, "context canceled": 1} {
		err := fmt.Errorf("%w: %w", core.ErrSSHSessionEnded, errors.New(cause))
		if got := sshEndedExitCode(err); got != want {
			t.Fatalf("%s: exit %d, want %d", cause, got, want)
		}
	}
}

// Follow-up (UPQ1): `fleet key migrate` runs under a context that the
// caller's cancellation (and Ctrl-C) ends.
func TestKeyMigrateStopsWhenCancelled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(parent)
	ctx, stop := keyMigrationContext(cmd)
	defer stop()
	if ctx.Err() == nil {
		t.Fatal("the migration context ignores the caller's cancellation")
	}
}

// Follow-up (U202): the UI authorizer applies the CLI's scoped-token
// backstop, so a command-scoped token is refused `alerts` (as in a terminal)
// while an unscoped one may read it.
func TestUIAuthorizerAppliesScopedBackstop(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	tokens := core.NewTokenStore(dir)
	scoped, err := tokens.Create(core.Token{Name: "noexec", DenyCommands: []string{"exec"}})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := tokens.Create(core.Token{Name: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", scoped.ID)
	auth := uiCommandAuthorizer(&cobra.Command{}, dir)
	if err := auth("alerts"); err == nil {
		t.Fatal("a scoped token may read the fleet-wide alerts in the UI")
	}
	if err := auth("server"); err != nil {
		t.Fatalf("a command-scoped token must still read the server list: %v", err)
	}
	t.Setenv("FLEET_TOKEN", admin.ID)
	if err := uiCommandAuthorizer(&cobra.Command{}, dir)("alerts"); err != nil {
		t.Fatalf("an unscoped token must read alerts: %v", err)
	}
}
