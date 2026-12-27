// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
)

// FND-0534: a --secret value that is the start of a later, longer one used to
// leave the longer one's tail in the output (strings.Replacer tries the old
// strings in argument order).
func TestRedactSecretValuesLongestFirst(t *testing.T) {
	secrets := []resolvedSecret{{name: "A", value: "admin"}, {name: "B", value: "admin-2024!"}}
	got := redactSecretValues("login admin-2024! as admin", secrets)
	if strings.Contains(got, "-2024!") || strings.Contains(got, "admin") {
		t.Fatalf("redacted output still shows part of a secret: %q", got)
	}
}

// FND-0534: the configured patterns used to run before the exact secret
// scrub; the URL-credential default stops at the first '@', so a password
// with an '@' in it left "ssw0rd@db/x" behind.
func TestExecScrubsSecretsBeforePatterns(t *testing.T) {
	const password = "p@ssw0rd"
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{
		"web": {stdout: "connecting to postgres://app:" + password + "@db/x\n"},
	}, nil)
	rs, err := core.NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.SetDefaults(true); err != nil {
		t.Fatal(err)
	}
	if err := core.NewSecretStore(dir).Set("dbpw", password); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "exec", "--secret", "PW=@dbpw", "web", "connect")
	if r.err != nil {
		t.Fatalf("exec: %v\n%s", r.err, r.combined)
	}
	if strings.Contains(r.combined, "ssw0rd") || strings.Contains(r.combined, password) {
		t.Fatalf("part of the secret survived redaction:\n%s", r.combined)
	}
}

// FND-0535: the dry-run line, its JSON "command" and the human on-fail echo
// printed the command without redaction.
func TestExecDryRunAndOnFailEchoAreRedacted(t *testing.T) {
	const secret = "hunter2-value"
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web": {exit: 1}}, nil)
	if err := core.NewSecretStore(dir).Set("pw", secret); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "exec", "--dry-run", "--secret", "PW=@pw", "web", "echo", secret)
	if r.err != nil || strings.Contains(r.combined, secret) {
		t.Fatalf("dry-run printed the secret (err %v):\n%s", r.err, r.combined)
	}
	r = runExecFleet(t, dir, "exec", "--json", "--dry-run", "--secret", "PW=@pw", "web", "echo", secret)
	if r.err != nil || strings.Contains(r.combined, secret) {
		t.Fatalf("dry-run --json printed the secret (err %v):\n%s", r.err, r.combined)
	}
	r = runExecFleet(t, dir, "exec", "--secret", "PW=@pw", "--on-fail", "echo undo "+secret, "web", "false")
	if strings.Contains(r.combined, secret) {
		t.Fatalf("on-fail echo printed the secret:\n%s", r.combined)
	}
	if !strings.Contains(r.combined, "--- on-fail: echo undo "+core.RedactPlaceholder) {
		t.Fatalf("on-fail echo missing:\n%s", r.combined)
	}
}

func auditEntries(t *testing.T, dir string) []logs.AuditEntry {
	t.Helper()
	entries, err := logs.NewAuditLog(filepath.Join(dir, "logs", "_audit.log")).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// FND-0541: exec.run was written only after the command returned, and a
// literal --secret equal to the command text turned the entry into
// "X=*** ***REDACTED***".
func TestExecAuditsBeforeRunAndKeepsTheCommandText(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web": {}}, nil)
	r := runExecFleet(t, dir, "exec", "--secret", "X=uptime", "web", "uptime")
	if r.err != nil {
		t.Fatalf("exec: %v\n%s", r.err, r.combined)
	}
	var start, done int = -1, -1
	for i, e := range auditEntries(t, dir) {
		switch e.Action {
		case "exec.run.start":
			start = i
			if e.Details != `command="X=*** uptime"` {
				t.Errorf("exec.run.start details = %q", e.Details)
			}
		case "exec.run":
			done = i
			if !strings.Contains(e.Details, `command="X=*** uptime" exit_code=0`) {
				t.Errorf("exec.run details = %q: the caller's own literal hid the command", e.Details)
			}
		}
	}
	if start < 0 || done < 0 || start > done {
		t.Fatalf("want exec.run.start before exec.run; got start=%d run=%d", start, done)
	}
	// The literal on the command line is warned about.
	if !strings.Contains(r.stderr, "warning: --secret X takes its value from the command line") {
		t.Fatalf("no warning for a literal --secret:\n%s", r.stderr)
	}
}

// FND-0536: a malformed --secret was echoed whole, value included; and there
// was no way to pass a value off the command line other than the store.
func TestSecretSpecsKeepValuesOffTheCommandLineAndOutOfErrors(t *testing.T) {
	if _, err := parseSecretSpec("=hunter2", nil, nil); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("malformed spec error = %v; it must not echo the value", err)
	}

	const secret = "from-a-file-value"
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web": {stdout: "saw " + secret + "\n"}}, nil)
	file := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "exec", "--secret-file", "PW="+file, "web", "run")
	if r.err != nil {
		t.Fatalf("exec --secret-file: %v\n%s", r.err, r.combined)
	}
	if strings.Contains(r.combined, secret) || !strings.Contains(r.stdout, "saw "+core.RedactPlaceholder) {
		t.Fatalf("--secret-file value not scrubbed:\n%s", r.combined)
	}
	got, err := readSecretFiles([]string{"PW=-"}, strings.NewReader(" spaced value \r\n"), nil)
	if err != nil || len(got) != 1 || got[0].value != " spaced value " || got[0].display != "PW=***" {
		t.Fatalf("stdin secret = %+v, %v", got, err)
	}
	if _, err := readSecretFiles([]string{"A=-", "B=-"}, strings.NewReader("x"), nil); err == nil {
		t.Fatal("two secrets from standard input were accepted")
	}
	r = runExecFleet(t, dir, "exec", "--require-approval", "--secret-file", "PW="+file, "web", "run")
	if r.err == nil || !strings.Contains(r.err.Error(), "--require-approval only supports stored secrets") {
		t.Fatalf("--require-approval with --secret-file: %v", r.err)
	}
}

// notSentErr is a transport failure before the request was written.
type notSentErr struct{}

func (notSentErr) Error() string        { return "dial tcp: connection refused" }
func (notSentErr) RequestNotSent() bool { return true }

// FND-0532: a cache hit always exited 0, and a failure that never reached the
// server was cached, so a retry neither ran nor failed.
func TestExecIdempotencyReplaysExitCodeAndDoesNotCacheUnsentFailures(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"web": {exit: 3}}, nil)
	first := runExecFleet(t, dir, "exec", "--propagate-exit", "--idempotency-key", "k1", "web", "deploy")
	if first.exitCode != 3 {
		t.Fatalf("first run exit = %d, want 3\n%s", first.exitCode, first.combined)
	}
	second := runExecFleet(t, dir, "exec", "--propagate-exit", "--idempotency-key", "k1", "web", "deploy")
	if second.exitCode != 3 || !strings.Contains(second.combined, "cached result") {
		t.Fatalf("cached replay exit = %d, want 3\n%s", second.exitCode, second.combined)
	}
	if fake.calls.Load() != 1 {
		t.Fatalf("agent called %d times, want 1 (second run is a cache hit)", fake.calls.Load())
	}
	third := runExecFleet(t, dir, "exec", "--json", "--idempotency-key", "k1", "web", "deploy")
	var j execJSON
	if err := json.Unmarshal([]byte(third.stdout), &j); err != nil || j.Status != execStatusCached || j.ExitCode != 3 {
		t.Fatalf("cached --json = %+v (%v)\n%s", j, err, third.stdout)
	}

	fake.mu.Lock()
	fake.behave["web"] = fakeExecBehavior{err: notSentErr{}}
	fake.mu.Unlock()
	before := fake.calls.Load()
	r := runExecFleet(t, dir, "exec", "--idempotency-key", "k2", "web", "deploy")
	if r.err == nil {
		t.Fatal("unsent request reported success")
	}
	fake.mu.Lock()
	fake.behave["web"] = fakeExecBehavior{}
	fake.mu.Unlock()
	r = runExecFleet(t, dir, "exec", "--idempotency-key", "k2", "web", "deploy")
	if r.err != nil || fake.calls.Load() != before+2 {
		t.Fatalf("retry after an unsent failure: err %v, agent calls %d (want %d)\n%s", r.err, fake.calls.Load(), before+2, r.combined)
	}
}

// FND-0533: --json never reported the on-fail result, and a blocked on-fail
// printed no JSON at all although the main command ran.
func TestExecJSONReportsOnFail(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web": {exit: 1}}, nil)
	r := runExecFleet(t, dir, "exec", "--json", "--on-fail", "echo undo", "web", "deploy")
	var j execJSON
	if err := json.Unmarshal([]byte(r.stdout), &j); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, r.stdout)
	}
	if j.OnFail == nil || !strings.Contains(j.OnFail.Stdout, `ran "echo undo"`) {
		t.Fatalf("on_fail missing from --json: %s", r.stdout)
	}

	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetDenyPatterns([]string{"rm *"}); err != nil {
		t.Fatal(err)
	}
	r = runExecFleet(t, dir, "exec", "--json", "--on-fail", "rm -rf /tmp/x", "web", "deploy")
	if r.err == nil {
		t.Fatal("blocked on-fail did not fail")
	}
	j = execJSON{}
	if err := json.Unmarshal([]byte(r.stdout), &j); err != nil {
		t.Fatalf("blocked on-fail printed no JSON: %v\n%s", err, r.combined)
	}
	if j.ExitCode != 1 || !strings.Contains(j.Stdout, `ran "deploy"`) || !strings.Contains(j.Error, "on-fail blocked") {
		t.Fatalf("blocked on-fail JSON = %+v", j)
	}
}

// FND-0093: a host-key mismatch arrives wrapped in a dial error and was
// labelled "unreachable" or "auth".
func TestClassifyAgentErrorHostKey(t *testing.T) {
	mismatch := &transport.HostKeyMismatchError{Host: "[10.0.0.5]:2222", Presented: "SHA256:new"}
	wrapped := fmt.Errorf("dial tcp 10.0.0.5:2222: ssh: handshake failed: %w", mismatch)
	if got := classifyAgentError(wrapped); got != "host-key" {
		t.Fatalf("classifyAgentError(wrapped mismatch) = %q, want host-key", got)
	}
	if got := classifyAgentErrorStr("dial tcp: ssh: handshake failed: host key changed for [h]:22: possible MITM"); got != "host-key" {
		t.Fatalf("string form = %q, want host-key", got)
	}
	if got := classifyAgentErrorStr("ssh: handshake failed: unable to authenticate"); got != "auth" {
		t.Fatalf("auth failure = %q, want auth", got)
	}
}

// FND-0511: config show / database show printed DSN passwords.
func TestConfigAndDatabaseShowMaskDSNPasswords(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.Postgres.DSN = "postgres://app:p@ss-W0rd@db.internal:5432/fleet?sslmode=require"
	cfg.Database.MySQL.DSN = "app:my-S3cret@tcp(db:3306)/fleet"
	cfg.Database.MariaDB.DSN = "host=db user=app password='mari adb-pw' dbname=fleet"
	if err := core.SaveConfig(core.ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	secrets := []string{"p@ss-W0rd", "ss-W0rd", "my-S3cret", "mari adb-pw", "adb-pw"}
	for _, args := range [][]string{{"config", "show"}, {"database", "show"}} {
		out, err := runFleetIn(t, dir, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Fatalf("%v printed %q:\n%s", args, s, out)
			}
		}
		if !strings.Contains(out, "postgres://app:***@db.internal:5432/fleet") || !strings.Contains(out, "app:***@tcp(db:3306)/fleet") {
			t.Fatalf("%v: masked DSNs missing:\n%s", args, out)
		}
		out, err = runFleetIn(t, dir, append(args, "--show-secrets")...)
		if err != nil || !strings.Contains(out, "my-S3cret") {
			t.Fatalf("%v --show-secrets: %v\n%s", args, err, out)
		}
	}
}

func TestMaskDSNForms(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:pw@h/db":                   "postgres://u:***@h/db",
		"postgresql://u:p@w@h/db?password=x&a=1": "postgresql://u:***@h/db?password=***&a=1",
		"u:pw@tcp(h:3306)/db?parseTime=true":     "u:***@tcp(h:3306)/db?parseTime=true",
		"u@tcp(h)/db":                            "u@tcp(h)/db",
		"host=h user=u password=pw dbname=d":     "host=h user=u password=*** dbname=d",
		"host=h password = 'a b' dbname=d":       "host=h password = *** dbname=d",
		"https://example.org/manifest.json":      "https://example.org/manifest.json",
		"https://user:tok@example.org/m.json":    "https://user:***@example.org/m.json",
		"":                                       "",
	} {
		if got := maskDSN(in); got != want {
			t.Errorf("maskDSN(%q) = %q, want %q", in, got, want)
		}
	}
}

// FND-0508 / FND-0518: DSNs could only be given on the command line, and
// init printed the DSN in its JSON result.
func TestDSNFromFileAndInitResultMasked(t *testing.T) {
	cmd := &cobra.Command{}
	var stderr strings.Builder
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader("postgres://u:pw@h/db\n"))
	dsn, err := dsnFromFlags(cmd, "dsn", "", "dsn-file", "-")
	if err != nil || dsn != "postgres://u:pw@h/db" {
		t.Fatalf("dsn from stdin = %q, %v", dsn, err)
	}
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("u:pw@tcp(h)/db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dsn, err = dsnFromFlags(cmd, "dsn", "", "dsn-file", file); err != nil || dsn != "u:pw@tcp(h)/db" {
		t.Fatalf("dsn from file = %q, %v", dsn, err)
	}
	if _, err = dsnFromFlags(cmd, "dsn", "x", "dsn-file", file); err == nil {
		t.Fatal("--dsn and --dsn-file together were accepted")
	}
	if _, err = dsnFromFlags(cmd, "dsn", "postgres://u:pw@h/db", "dsn-file", ""); err != nil || !strings.Contains(stderr.String(), "prefer --dsn-file") {
		t.Fatalf("no warning for a password on the command line: %v %q", err, stderr.String())
	}

	cfg := core.Config{}
	cfg.Database.Backend = store.BackendPostgres
	cfg.Database.Postgres.DSN = "postgres://u:pw@h/db"
	shown := configForDisplay(cfg, false)
	if strings.Contains(shown.Database.Postgres.DSN, "pw") || cfg.Database.Postgres.DSN != "postgres://u:pw@h/db" {
		t.Fatalf("configForDisplay: shown %q, original %q", shown.Database.Postgres.DSN, cfg.Database.Postgres.DSN)
	}
}

// The init flag that takes a DSN has a file form, and --passphrase is refused
// with nothing created (D15: Fleet cannot load passphrase-protected keys).
func TestInitDSNFileFlagAndPassphraseRefusal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ctl")
	root := NewRootCommand()
	var out, errb strings.Builder
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetArgs([]string{"--config-dir", dir, "init", "--non-interactive", "--init-config-dir", dir, "--crypto", "ed25519", "--passphrase", "x"})
	testutil.SetHome(t, t.TempDir())
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "passphrase-protected controller keys are not supported yet") {
		t.Fatalf("init --passphrase: err %v\n%s", err, errb.String())
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("a refused init created %s: %v", dir, statErr)
	}
	if root, _, err := NewRootCommand().Find([]string{"init"}); err != nil || root.Flags().Lookup("db-dsn-file") == nil {
		t.Fatal("init has no --db-dsn-file")
	}
	for _, path := range [][]string{{"database", "shift"}, {"recover"}} {
		c, _, err := NewRootCommand().Find(path)
		if err != nil {
			t.Fatal(err)
		}
		if c.Flags().Lookup("dsn-file") == nil && c.Flags().Lookup("db-dsn-file") == nil {
			t.Fatalf("%v has no DSN file flag", path)
		}
	}
}

// A scoped token must not read the controller's key files into a remote
// command's environment with --secret-file.
func TestSecretFileRefusesProtectedPathsForScopedToken(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"web": {}}, nil)
	tok, err := core.NewTokenStore(dir).Create(core.Token{Name: "ci", AllowCommands: []string{"exec"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "keys", "id_ed25519")
	r := runExecFleet(t, dir, "--token", tok.ID, "exec", "--secret-file", "K="+key, "web", "true")
	if r.err == nil || !strings.Contains(r.err.Error(), "denied: a scoped token cannot read or write") {
		t.Fatalf("scoped --secret-file of the controller key: %v\n%s", r.err, r.combined)
	}
	if fake.calls.Load() != 0 {
		t.Fatal("the command ran")
	}
}
