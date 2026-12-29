// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/spf13/cobra"
)

// runRoot runs the root command with stdin, capturing stdout, stderr and an
// exitProcess call (-1 when none).
func runRoot(t *testing.T, configDir, stdin string, args ...string) (stdout, stderr string, exitCode int, err error) {
	t.Helper()
	exitCode = -1
	orig := exitProcess
	exitProcess = func(code int) { exitCode = code }
	defer func() { exitProcess = orig }()
	var out, errb bytes.Buffer
	root := NewRootCommand()
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"--config-dir", configDir}, args...))
	err = root.Execute()
	return out.String(), errb.String(), exitCode, err
}

func fakeTerminal(t *testing.T, on bool) {
	t.Helper()
	orig := stdinIsTerminal
	stdinIsTerminal = func() bool { return on }
	t.Cleanup(func() { stdinIsTerminal = orig })
}

// Follow-up (U108): `server list` showed nothing about records it could not
// read (only a stderr warning) and printed the address raw.
func TestServerListShowsUnreadableRecordsAndNeutralisesAddress(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SaveServer(core.ServerRecord{Name: "web", Address: "10.0.0.1\x1b]0;pwned\x07", Port: 2222, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	if err := os.WriteFile(filepath.Join(dir, "servers", "broken.toml"), []byte("name = [unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runFleetIn(t, dir, "server", "list")
	if err != nil {
		t.Fatalf("server list: %v\n%s", err, out)
	}
	if strings.ContainsRune(out, '\x1b') || strings.ContainsRune(out, '\x07') {
		t.Fatalf("address printed raw: %q", out)
	}
	if !strings.Contains(out, "broken") || !strings.Contains(out, "unreadable") || !strings.Contains(out, "fleet server remove broken --force") {
		t.Fatalf("unreadable record not shown:\n%s", out)
	}

	// `server add` must not add over a record it cannot read.
	out, err = runFleetIn(t, dir, "server", "add", "broken", "10.0.0.9", "--mode", "direct", "--no-agent")
	if err == nil || !strings.Contains(err.Error(), "already exists but cannot be read") {
		t.Fatalf("add over an unreadable record: %v\n%s", err, out)
	}
}

// FND-0522: `server show` / `server list --format json` printed a pending
// enrollment secret to anyone, including the web console's run history.
func TestServerShowAndListHideEnrollSecretByDefault(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	const secret = "pending-join-secret-abcdef"
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "edge", Address: "10.0.0.2", Port: 2222, Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	for _, args := range [][]string{{"server", "show", "edge"}, {"server", "list", "--format", "json"}} {
		out, err := runFleetIn(t, dir, args...)
		if err != nil || strings.Contains(out, secret) || !strings.Contains(out, `"edge"`) {
			t.Fatalf("%v: err %v, output %s", args, err, out)
		}
		out, err = runFleetIn(t, dir, append(args, "--show-secret")...)
		if err != nil || !strings.Contains(out, secret) {
			t.Fatalf("%v --show-secret: err %v, output %s", args, err, out)
		}
	}
}

// D9: `server add` without --mode used "direct" whatever the controller's
// default_transport_mode said, and did not say which mode it chose.
func TestServerAddUsesDefaultTransportMode(t *testing.T) {
	dir := t.TempDir()
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	out, err := runFleetIn(t, dir, "server", "add", "edge", "10.0.0.3")
	if err != nil {
		t.Fatalf("server add: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Transport mode: reverse (default_transport_mode") {
		t.Fatalf("mode not printed:\n%s", out)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	rec, err := app.GetServer("edge")
	if err != nil || rec.Mode != transport.ModeReverse {
		t.Fatalf("stored mode %q (%v), want reverse", rec.Mode, err)
	}
}

// FND-0525: the password prompt used fd 0 (wrong on Windows) and fell back to
// an echoed read that also trimmed spaces from the password.
func TestPromptLoginPassword(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	line := func(s string) func() (string, bool) { return func() (string, bool) { return s, true } }

	fakeTerminal(t, false)
	if pw, err := promptLoginPassword(cmd, line("  pass word \r")); err != nil || pw != "  pass word " {
		t.Fatalf("piped password = %q, %v", pw, err)
	}

	fakeTerminal(t, true)
	orig := readTerminalPassword
	t.Cleanup(func() { readTerminalPassword = orig })
	readTerminalPassword = func() ([]byte, error) { return nil, errors.New("not a console") }
	echoed := false
	if _, err := promptLoginPassword(cmd, func() (string, bool) { echoed = true; return "x", true }); err == nil || echoed {
		t.Fatalf("a failed no-echo read fell back to an echoed one (err %v)", err)
	}
	readTerminalPassword = func() ([]byte, error) { return []byte(" s3cret "), nil }
	if pw, err := promptLoginPassword(cmd, line("")); err != nil || pw != " s3cret " {
		t.Fatalf("terminal password = %q, %v", pw, err)
	}
}

// FND-0521: every failed install suggested a bootstrap retry with
// --accept-new-host-key, even after a refused host-key change, and for a
// password install that bootstrap cannot authenticate.
func TestInstallRetryHint(t *testing.T) {
	mismatch := fmt.Errorf("connect: %w", &transport.HostKeyMismatchError{Host: "[h]:22", Presented: "SHA256:presented"})
	hint := installRetryHint(mismatch, "web", "root", "", false, 22, 2222, false)
	if !strings.Contains(hint, "man-in-the-middle") || !strings.Contains(hint, "--accept-new-host-key=SHA256:presented") {
		t.Fatalf("host-key hint = %q", hint)
	}
	hint = installRetryHint(errors.New("exit status 1"), "web", "root", "", true, 22, 2222, true)
	if !strings.Contains(hint, "cannot log in with a password") || strings.Contains(hint, "accept-new-host-key") {
		t.Fatalf("password hint = %q", hint)
	}
	hint = installRetryHint(errors.New("exit status 1"), "web", "root", "/k", false, 22, 2222, true)
	if strings.Contains(hint, "accept-new-host-key") || !strings.Contains(hint, "--login-key /k") {
		t.Fatalf("plain hint = %q", hint)
	}
}

// FND-0082 (CLI part): --accept-new-host-key re-pinned whatever key was
// presented; with a fingerprint it now re-pins only that key.
func TestAcceptNewHostKeyFingerprint(t *testing.T) {
	cases := map[string]struct {
		accept   bool
		expected string
		bad      bool
	}{
		"": {}, "false": {}, "true": {accept: true},
		"SHA256:abc": {accept: true, expected: "SHA256:abc"},
		"abc":        {bad: true}, "SHA256:": {bad: true},
	}
	for in, want := range cases {
		accept, expected, err := parseAcceptNewHostKey(in)
		if (err != nil) != want.bad || accept != want.accept || expected != want.expected {
			t.Errorf("parseAcceptNewHostKey(%q) = %v %q %v", in, accept, expected, err)
		}
	}
	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})
	fn := resolveHostKeyPromptExpecting(cmd, true, "SHA256:good")
	if fn == nil || !fn("h", "SHA256:old", "SHA256:good") || fn("h", "SHA256:old", "SHA256:evil") {
		t.Fatal("fingerprint-bound prompt accepted the wrong key or refused the right one")
	}
	if err := refuseDetachedFingerprint([]string{"web", "SHA256:abc"}); err == nil {
		t.Fatal("a fingerprint given as a positional (bare flag + space) was accepted")
	}
	dir := newServerCommandTestConfig(t)
	if _, err := runFleetIn(t, dir, "server", "add", "web", "--accept-new-host-key", "SHA256:abc", "--no-agent", "--mode", "direct"); err == nil || !strings.Contains(err.Error(), "with '='") {
		t.Fatalf("server add with a detached fingerprint: %v", err)
	}
	root := NewRootCommand()
	for _, path := range [][]string{{"server", "add"}, {"server", "bootstrap"}} {
		c, _, err := root.Find(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Flags().Parse([]string{"--accept-new-host-key=SHA256:x"}); err != nil {
			t.Fatalf("%v: %v", path, err)
		}
		if got := c.Flags().Lookup("accept-new-host-key").Value.String(); got != "SHA256:x" {
			t.Fatalf("%v: flag value %q", path, got)
		}
	}
}

// FND-0528: `fleet logs` matched against each entry's JSON encoding, so text
// with <, >, & or quotes never matched, and --server matched keys, hashes and
// longer names.
func TestLogsFiltersMatchDecodedFields(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	audit := logs.NewAuditLog(filepath.Join(dir, "logs", "_audit.log"))
	for _, e := range []logs.AuditEntry{
		{Action: "exec.run", Target: "web-1", Details: `command="make 2>&1 && echo \"done\"" exit_code=0`},
		{Action: "exec.run", Target: "web-10", Details: `command="uptime" exit_code=0`},
		{Action: "service.restart", Target: "db/nginx", Details: "state=active/running"},
		{Action: "file.copy", Target: "web-1 -> db", Details: "path=/etc/hosts"},
	} {
		if err := audit.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	count := func(args ...string) []logs.AuditEntry {
		t.Helper()
		out, err := runFleetIn(t, dir, append([]string{"logs"}, args...)...)
		if err != nil {
			t.Fatalf("logs %v: %v", args, err)
		}
		var entries []logs.AuditEntry
		if err := json.Unmarshal([]byte(out[strings.Index(out, "["):]), &entries); err != nil {
			t.Fatalf("logs %v: %v\n%s", args, err, out)
		}
		return entries
	}
	if got := count("--search", "2>&1 && echo"); len(got) != 1 || got[0].Target != "web-1" {
		t.Fatalf("--search with shell characters: %+v", got)
	}
	if got := count("--server", "web-1"); len(got) != 2 {
		t.Fatalf("--server web-1 (own entry and a copy from it, not web-10): %+v", got)
	}
	if got := count("--server", "target"); len(got) != 0 {
		t.Fatalf("--server target matched a JSON key: %+v", got)
	}
	if got := count("--service", "nginx"); len(got) != 1 || got[0].Target != "db/nginx" {
		t.Fatalf("--service nginx: %+v", got)
	}
}

// Follow-up (U205) + D1: `update apply` and `sync-agent` with some servers
// failed returned only the error: no JSON result and exit 1.
func TestPartialFailuresPrintTheResultAndExit3(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	origApply, origSync, origMgr := applyFleetUpdate, runAgentSync, runtimeInstallManager
	t.Cleanup(func() { applyFleetUpdate, runAgentSync, runtimeInstallManager = origApply, origSync, origMgr })
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerSelfManaged }
	fakeTerminal(t, false)
	applyFleetUpdate = func(*core.App, context.Context, []string, bool, bool) (core.FleetUpdateResult, error) {
		return core.FleetUpdateResult{Attempted: 2, Succeeded: 1, Failed: 1},
			&core.PartialFailureError{Operation: "update apply", Failed: []string{"db"}, Total: 2, AnySucceeded: true}
	}
	stdout, stderr, code, err := runRoot(t, dir, "", "update", "apply")
	if err != nil || code != 3 || !strings.Contains(stdout, `"failed": 1`) || !strings.Contains(stderr, "1 of 2 server(s) failed: db") {
		t.Fatalf("update apply: err %v exit %d\nstdout %s\nstderr %s", err, code, stdout, stderr)
	}
	if !strings.Contains(stderr, "without --yes in a non-interactive session") {
		t.Fatalf("D8 warning missing: %s", stderr)
	}

	runAgentSync = func(*core.App, context.Context, []string, core.AgentSyncOptions) (core.FleetSyncAgentResult, error) {
		return core.FleetSyncAgentResult{Synced: 1, Failed: 1},
			&core.PartialFailureError{Operation: "agent sync", Failed: []string{"db"}, Total: 2, AnySucceeded: true}
	}
	stdout, _, code, err = runRoot(t, dir, "", "sync-agent")
	if err != nil || code != 3 || !strings.Contains(stdout, `"synced": 1`) {
		t.Fatalf("sync-agent: err %v exit %d\n%s", err, code, stdout)
	}
	runAgentSync = func(*core.App, context.Context, []string, core.AgentSyncOptions) (core.FleetSyncAgentResult, error) {
		return core.FleetSyncAgentResult{Failed: 2},
			&core.PartialFailureError{Operation: "agent sync", Failed: []string{"a", "b"}, Total: 2}
	}
	stdout, _, code, err = runRoot(t, dir, "", "sync-agent")
	if err == nil || code != -1 || !strings.Contains(stdout, `"failed": 2`) {
		t.Fatalf("sync-agent with nothing synced: err %v exit %d\n%s", err, code, stdout)
	}
}

// An interrupted rollout printed only its error, not which servers were done
// and which were left (follow-up of FND-0421).
func TestInterruptedRolloutPrintsWhatWasDone(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	origApply, origSync, origMgr := applyFleetUpdate, runAgentSync, runtimeInstallManager
	t.Cleanup(func() { applyFleetUpdate, runAgentSync, runtimeInstallManager = origApply, origSync, origMgr })
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerSelfManaged }
	fakeTerminal(t, false)
	interrupted := errors.New("stopped before 1 server(s) were started (db)")
	applyFleetUpdate = func(*core.App, context.Context, []string, bool, bool) (core.FleetUpdateResult, error) {
		return core.FleetUpdateResult{Attempted: 1, Succeeded: 1, NotStarted: []string{"db"}}, interrupted
	}
	runAgentSync = func(*core.App, context.Context, []string, core.AgentSyncOptions) (core.FleetSyncAgentResult, error) {
		return core.FleetSyncAgentResult{Synced: 1, NotStarted: []string{"db"}}, interrupted
	}
	for _, args := range [][]string{{"update", "apply"}, {"sync-agent"}} {
		stdout, _, _, err := runRoot(t, dir, "", args...)
		if !errors.Is(err, interrupted) || !strings.Contains(stdout, `"not_started"`) {
			t.Errorf("%v: err %v\n%s", args, err, stdout)
		}
	}
}

// D8: `update apply` asks on a terminal, defaulting to no. (`key rotate`
// gets its prompt in the integration step, on U212's PlanKeyRotation.)
func TestUpdateApplyAsksOnATerminal(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	origApply, origMgr := applyFleetUpdate, runtimeInstallManager
	t.Cleanup(func() { applyFleetUpdate, runtimeInstallManager = origApply, origMgr })
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerSelfManaged }
	applied := 0
	applyFleetUpdate = func(*core.App, context.Context, []string, bool, bool) (core.FleetUpdateResult, error) {
		applied++
		return core.FleetUpdateResult{}, nil
	}
	fakeTerminal(t, true)
	if _, stderr, _, err := runRoot(t, dir, "\n", "update", "apply"); err != nil || !strings.Contains(stderr, "[y/N]") || !strings.Contains(stderr, "Cancelled") {
		t.Fatalf("default answer: err %v\n%s", err, stderr)
	}
	if applied != 0 {
		t.Fatal("update applied without consent")
	}
	if _, _, _, err := runRoot(t, dir, "y\n", "update", "apply"); err != nil {
		t.Fatal(err)
	}
	if _, stderr, _, err := runRoot(t, dir, "", "update", "apply", "--yes"); err != nil || strings.Contains(stderr, "[y/N]") {
		t.Fatalf("--yes: %v\n%s", err, stderr)
	}
	if applied != 2 {
		t.Fatalf("applied %d times, want 2", applied)
	}
}

// D8: `key rotate` shows what it will do and asks on a terminal, defaulting
// to no; --yes skips the question; a non-interactive run without --yes warns
// and goes ahead (this release only).
func TestKeyRotateAsksOnATerminal(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	keyPath := filepath.Join(dir, "keys", "id_ed25519.pub")
	readKey := func() string {
		t.Helper()
		b, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := readKey()

	fakeTerminal(t, true)
	_, stderr, _, err := runRoot(t, dir, "\n", "key", "rotate")
	if err != nil || !strings.Contains(stderr, "[y/N]") || !strings.Contains(stderr, "Cancelled") {
		t.Fatalf("default answer: err %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "id_ed25519") || !strings.Contains(stderr, "0 direct") || !strings.Contains(stderr, "0 reverse") {
		t.Fatalf("the question does not show the plan:\n%s", stderr)
	}
	if readKey() != before {
		t.Fatal("the key was rotated without consent")
	}

	if _, stderr, _, err := runRoot(t, dir, "y\n", "key", "rotate"); err != nil {
		t.Fatalf("answer y: %v\n%s", err, stderr)
	}
	after := readKey()
	if after == before {
		t.Fatal("answer y did not rotate the key")
	}
	if _, stderr, _, err := runRoot(t, dir, "", "key", "rotate", "--yes"); err != nil || strings.Contains(stderr, "[y/N]") {
		t.Fatalf("--yes: %v\n%s", err, stderr)
	}
	if readKey() == after {
		t.Fatal("--yes did not rotate the key")
	}

	fakeTerminal(t, false)
	after = readKey()
	if _, stderr, _, err := runRoot(t, dir, "", "key", "rotate"); err != nil || !strings.Contains(stderr, "without --yes") || strings.Contains(stderr, "[y/N]") {
		t.Fatalf("non-interactive: %v\n%s", err, stderr)
	}
	if readKey() == after {
		t.Fatal("a non-interactive run without --yes did not go ahead")
	}
}

// D8: a plan blocker refuses before asking; an unfinished earlier rotation is
// shown and does not refuse (rotate finishes or rolls it back first).
func TestKeyRotateRefusesOnBlockersAndShowsAnInterruptedRotation(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Crypto.PreviousPrimaryKey = "id_rsa4096"
	if err := core.SaveConfig(core.ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	fakeTerminal(t, true)
	_, stderr, _, err := runRoot(t, dir, "y\n", "key", "rotate")
	if err == nil || !strings.Contains(err.Error(), "fleet key migrate") || strings.Contains(stderr, "[y/N]") {
		t.Fatalf("blocked rotation: err %v\n%s", err, stderr)
	}

	// An unfinished rotation (the journal exists) with the same blocker: the
	// blocker applies only to a new rotation, so `key rotate` (the fix the
	// notices point to) must still offer to finish it. The answer is no, so
	// the command only shows it.
	journal := filepath.Join(dir, "data", "key-rotation.json")
	if err := os.WriteFile(journal, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, _, err = runRoot(t, dir, "\n", "key", "rotate")
	if err != nil || !strings.Contains(stderr, "tries to finish it") || !strings.Contains(stderr, "[y/N]") || !strings.Contains(stderr, "fleet key migrate") {
		t.Fatalf("interrupted rotation: err %v\n%s", err, stderr)
	}
	// Answering yes hands over to RotateKeys, which cannot resume this
	// journal and refuses, keeping it.
	if _, stderr, _, err = runRoot(t, dir, "y\n", "key", "rotate"); err == nil {
		t.Fatalf("an unresumable rotation was accepted:\n%s", stderr)
	}
	if _, statErr := os.Stat(journal); statErr != nil {
		t.Fatalf("the journal was dropped: %v", statErr)
	}
}

// Follow-up (U107): `config restore` did not say where the replaced
// configuration (with the old keys and secrets) was kept.
func TestConfigRestorePrintsThePreviousDirectory(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := core.Backup(dir, core.BackupOptions{OutputPath: archive}); err != nil {
		t.Fatal(err)
	}
	out, err := runFleetIn(t, dir, "config", "restore", archive)
	if err != nil || !strings.Contains(out, ".pre-restore-") {
		t.Fatalf("restore: %v\n%s", err, out)
	}
}

// Somebody whose computer is gone has a backup and a fleet that was never set up.
func TestConfigRestoreWorksWithoutInit(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := core.Backup(dir, core.BackupOptions{OutputPath: archive}); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "new", "fleet")
	out, err := runFleetIn(t, fresh, "config", "restore", archive)
	if err != nil || strings.Contains(out, ".pre-restore-") {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if !core.IsInitialized(fresh) {
		t.Error("the restored folder is no configuration")
	}
	if out, err := runFleetIn(t, fresh, "config", "validate"); err != nil {
		t.Errorf("validate: %v\n%s", err, out)
	}
	if text, err := os.ReadFile(core.ConfigPath(fresh)); err != nil || strings.Contains(string(text), dir) || !strings.Contains(out, dir) {
		t.Errorf("the restored configuration leads to the old computer (%v), or it is not said: %s", err, out)
	}
	// What is no backup leaves nothing behind.
	junk := filepath.Join(t.TempDir(), "junk.tar.gz")
	if err := os.WriteFile(junk, []byte("no archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "fleet")
	if out, err := runFleetIn(t, other, "config", "restore", junk); err == nil {
		t.Errorf("junk was restored: %s", out)
	}
	if core.IsInitialized(other) {
		t.Error("a failed restore left a configuration")
	}
}

// The sudo hints for `update apply` say that a root run against a user's
// config dir has to be rolled back as root too.
func TestUpdateApplySudoNote(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	origApply, origMgr, origSudo := applyFleetUpdate, runtimeInstallManager, runningUnderSudo
	t.Cleanup(func() { applyFleetUpdate, runtimeInstallManager, runningUnderSudo = origApply, origMgr, origSudo })
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerSelfManaged }
	applyFleetUpdate = func(*core.App, context.Context, []string, bool, bool) (core.FleetUpdateResult, error) {
		return core.FleetUpdateResult{}, nil
	}
	runningUnderSudo = func() bool { return true }
	if _, stderr, _, err := runRoot(t, dir, "", "update", "apply", "--yes"); err != nil || !strings.Contains(stderr, "run `fleet update rollback` with sudo") {
		t.Fatalf("sudo apply: %v\n%s", err, stderr)
	}
	t.Setenv("SUDO_USER", "someone")
	t.Setenv("SUDO_HOME", "")
	_, stderr, _, err := runRoot(t, filepath.Join(t.TempDir(), "missing"), "", "update", "apply", "--yes")
	if err == nil || !strings.Contains(stderr, "sudo fleet --config-dir /home/someone/.cenvero-fleet update apply") || !strings.Contains(stderr, "run `fleet update rollback` with sudo") {
		t.Fatalf("not-found sudo hint: %v\n%s", err, stderr)
	}
}

// FND-0291: --skip-unreachable is passed on (it refuses when no server at all
// can be reached), and --catch-up moves servers without rotating.
func TestKeyRotateUnreachableFlags(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	keyPath := filepath.Join(dir, "keys", "id_ed25519.pub")
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(when string) {
		t.Helper()
		if now, err := os.ReadFile(keyPath); err != nil || string(now) != string(before) {
			t.Fatalf("%s: the key was rotated (%v)", when, err)
		}
	}
	if out, _, _, err := runRoot(t, dir, "", "key", "rotate", "--catch-up"); err != nil || strings.TrimSpace(out) != "{}" {
		t.Fatalf("--catch-up with nothing to do: %q, %v", out, err)
	}
	unchanged("--catch-up")
	if _, _, _, err := runRoot(t, dir, "", "key", "rotate", "--catch-up", "--skip-unreachable"); err == nil {
		t.Fatal("--catch-up and --skip-unreachable were accepted together")
	}
	if _, _, _, err := runRoot(t, dir, "", "server", "add", "gone", "127.0.0.1", "--mode", "direct", "--port", "1"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "key", "rotate", "--yes", "--skip-unreachable"); err == nil || !strings.Contains(err.Error(), "no server could be reached") {
		t.Fatalf("--skip-unreachable with no reachable server: %v", err)
	}
	unchanged("--skip-unreachable")
}
