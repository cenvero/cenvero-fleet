// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
)

// TestBestEffortTargetServer pins the CRITICAL fix: at controller-enforcement
// time cobra has already consumed the subcommand, so the targeted server is the
// FIRST leaf positional (args[0]) for BOTH top-level server commands and
// subcommand commands. The old code returned args[1] for subcommand commands,
// which mis-targeted (or failed to target) the wrong server.
func TestBestEffortTargetServer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		top  string
		args []string // leaf positionals (no subcommand)
		want string
	}{
		// top-level, server is args[0]
		{"exec", "exec", []string{"web-01", "uptime"}, "web-01"},
		{"journal", "journal", []string{"web-01"}, "web-01"},
		{"guard", "guard", []string{"web-01", "rm -rf /"}, "web-01"},
		{"drift", "drift", []string{"web-01"}, "web-01"},
		{"svc", "svc", []string{"web-01"}, "web-01"},
		// newly-scoped server-first commands (the cron/tunnel/sync bypass fix)
		{"tunnel", "tunnel", []string{"web-01", "8080:80"}, "web-01"},
		{"sync", "sync", []string{"web-01", "./a", "/b"}, "web-01"},
		{"cron add", "cron", []string{"web-01"}, "web-01"}, // sub consumed, server is args[0]
		{"cron list", "cron", []string{"web-01"}, "web-01"},
		// subcommand commands: server is args[0] because the sub was consumed
		{"file rm", "file", []string{"web-01", "/tmp/x"}, "web-01"},
		// combined <server:path> form of file view/edit/download: the scope
		// check vets the server part, exactly what parseServerPath extracts
		{"file edit colon", "file", []string{"web-01:/etc/hosts"}, "web-01"},
		{"file view colon windows path", "file", []string{"win-01:C:\\x.txt"}, "win-01"},
		{"file leading colon", "file", []string{":/etc/hosts"}, ":/etc/hosts"},
		{"firewall enable", "firewall", []string{"web-01"}, "web-01"},
		{"fw enable", "fw", []string{"web-01"}, "web-01"},
		{"server remove", "server", []string{"web-01"}, "web-01"},
		{"port open", "port", []string{"web-01", "80"}, "web-01"},
		{"service start", "service", []string{"web-01", "nginx"}, "web-01"},
		// inventory: optional positional server flows into the scope check
		{"inventory server", "inventory", []string{"web-01"}, "web-01"},
		{"inventory bare", "inventory", nil, ""},
		// commands that do not take a server positional
		{"status", "status", nil, ""},
		{"health", "health", nil, ""},
		// no positional present -> empty (caller fail-closes)
		{"firewall no args", "firewall", nil, ""},
		{"server no args", "server", nil, ""},
		{"tunnel no args", "tunnel", nil, ""},
		{"cron no args", "cron", nil, ""},
	}
	for _, c := range cases {
		if got := bestEffortTargetServer(c.top, c.args); got != c.want {
			t.Errorf("%s: bestEffortTargetServer(%q, %v) = %q, want %q", c.name, c.top, c.args, got, c.want)
		}
	}
}

// executedRootCommand returns the root command after cobra's Execute has added
// the commands it generates itself (help, completion <shell>). `--version`
// returns before any hook runs, so nothing touches a config dir.
func executedRootCommand(t *testing.T) *cobra.Command {
	t.Helper()
	root := NewRootCommand()
	root.SetArgs([]string{"--version"})
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	if err := root.Execute(); err != nil {
		t.Fatalf("fleet --version: %v", err)
	}
	return root
}

// walkRunnable calls fn for every runnable command in the tree.
func walkRunnable(cmd *cobra.Command, fn func(*cobra.Command)) {
	if cmd.Runnable() {
		fn(cmd)
	}
	for _, child := range cmd.Commands() {
		walkRunnable(child, fn)
	}
}

func TestEveryRunnableCommandHasMutationClassification(t *testing.T) {
	// Walk the tree as it is when a command runs, so the leaves cobra adds at
	// Execute time are included (FND-0697).
	root := executedRootCommand(t)
	var unknown []string
	seen := map[string]bool{}
	walkRunnable(root, func(cmd *cobra.Command) {
		path, _, known := classifyLeaf(cmd)
		seen[path] = true
		if !known {
			unknown = append(unknown, path)
		}
	})
	sort.Strings(unknown)
	if len(unknown) != 0 {
		t.Fatalf("runnable Cobra commands lack an explicit RBAC mutation classification: %v", unknown)
	}
	for _, path := range []string{"help", "completion bash", "completion powershell"} {
		if !seen[path] {
			t.Errorf("the walk did not reach cobra's generated %q leaf", path)
		}
	}
	// Cobra adds `__complete` only when it is the command being run, so no
	// walk sees it: pin its classification here.
	if mutating, known := core.ClassifyCommandMutation(cobra.ShellCompRequestCmd, nil); !known || mutating {
		t.Errorf("%q classification = mutating:%v known:%v, want a known read", cobra.ShellCompRequestCmd, mutating, known)
	}
}

func TestMutatingLeavesRequireDestructivePermission(t *testing.T) {
	root := executedRootCommand(t)
	checked := 0
	walkRunnable(root, func(cmd *cobra.Command) {
		// The same classification enforceToken passes to the gate (FND-0698).
		path, mutating, known := classifyLeaf(cmd)
		if !known {
			return
		}
		top := strings.Fields(path)[0]
		token := core.Token{Name: "scoped", AllowCommands: []string{top}}
		err := core.Authorize(token, top, "", mutating, nil, nil)
		switch {
		case mutating && err == nil:
			t.Errorf("%q was allowed without destructive permission", path)
		case !mutating && err != nil:
			t.Errorf("read leaf %q was denied to a token allowed %q: %v", path, top, err)
		}
		if mutating {
			checked++
			token.DestructiveAllowed = true
			if err := core.Authorize(token, top, "", mutating, nil, nil); err != nil {
				t.Errorf("%q denied with destructive permission: %v", path, err)
			}
		}
	})
	if checked == 0 {
		t.Fatal("no mutating runnable leaves were checked")
	}

	// Pin the audit findings whose leaves were previously omitted or classified
	// too coarsely, including the nested defaults leaf and arbitrary execution.
	for _, path := range []string{
		"server add", "server enroll-token", "service add", "file mkdir",
		"file download", "file defaults set", "firewall add", "alerts ack",
		"database shift", "config backup", "exec", "ssh", "job run",
		"notify test", "skill claude", "key migrate", "audit reseal",
	} {
		if mutating, known := core.ClassifyCommandMutation(path, nil); !known || !mutating {
			t.Errorf("%q classification = mutating:%v known:%v, want true,true", path, mutating, known)
		}
	}
	if mutating, known := core.ClassifyCommandMutation("tag", []string{"web-01", "role=web"}); !known || !mutating {
		t.Errorf("mutating tag leaf classification = mutating:%v known:%v, want true,true", mutating, known)
	}
	if _, known := core.ClassifyCommandMutation("future dangerous leaf", nil); known {
		t.Fatal("unknown future command must remain unclassified so enforcement fails closed")
	}
}

func TestServerRecordsForOutputHidesEnrollSecretFromScopedToken(t *testing.T) {
	dir := t.TempDir()
	store := core.NewTokenStore(dir)
	scoped, err := store.Create(core.Token{Name: "reader", AllowCommands: []string{"server"}})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}
	admin, err := store.Create(core.Token{Name: "admin"})
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}
	record := core.ServerRecord{Name: "edge", EnrollSecret: "one-time-join-secret"}

	commandWithToken := func(id string) *cobra.Command {
		cmd := &cobra.Command{Use: "show"}
		cmd.Flags().String("token", "", "")
		if err := cmd.Flags().Set("token", id); err != nil {
			t.Fatalf("set token flag: %v", err)
		}
		return cmd
	}
	got, err := serverRecordForOutput(commandWithToken(scoped.ID), dir, record)
	if err != nil {
		t.Fatalf("scoped projection: %v", err)
	}
	if got.EnrollSecret != "" {
		t.Fatalf("scoped server read leaked EnrollSecret %q", got.EnrollSecret)
	}
	got, err = serverRecordForOutput(commandWithToken(admin.ID), dir, record)
	if err != nil {
		t.Fatalf("admin projection: %v", err)
	}
	if got.EnrollSecret != record.EnrollSecret {
		t.Fatal("unscoped admin output unexpectedly redacted the enrollment secret")
	}
	got, err = serverRecordForOutput(&cobra.Command{Use: "show"}, dir, record)
	if err != nil {
		t.Fatalf("no-token projection: %v", err)
	}
	if got.EnrollSecret != record.EnrollSecret {
		t.Fatal("no-token admin output unexpectedly redacted the enrollment secret")
	}
}

// TestServerRecordsForOutputKeepsToTheTokensScope pins the FND-0506 backstop:
// server records printed for a server-scoped token are only those in scope,
// whichever command prints them.
func TestServerRecordsForOutputKeepsToTheTokensScope(t *testing.T) {
	dir := t.TempDir()
	if err := core.NewTagStore(dir).SetTags("web-02", map[string]string{"role": "web"}); err != nil {
		t.Fatal(err)
	}
	scoped, err := core.NewTokenStore(dir).Create(core.Token{Name: "web", Servers: []string{"web-01"}, Groups: []string{"role=web"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{Use: "list"}
	cmd.Flags().String("token", "", "")
	if err := cmd.Flags().Set("token", scoped.ID); err != nil {
		t.Fatal(err)
	}
	records := []core.ServerRecord{{Name: "web-01", EnrollSecret: "s1"}, {Name: "db-01"}, {Name: "web-02"}}
	got, err := serverRecordsForOutput(cmd, dir, records)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range got {
		names = append(names, r.Name)
		if r.EnrollSecret != "" {
			t.Errorf("%s: enrollment secret printed for a scoped token", r.Name)
		}
	}
	if strings.Join(names, ",") != "web-01,web-02" {
		t.Fatalf("records printed for a token scoped to web-01 and role=web: %v", names)
	}
	if _, err := serverRecordForOutput(cmd, dir, core.ServerRecord{Name: "db-01"}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("out-of-scope record: err = %v, want a denial", err)
	}
}

func TestRedactSecretValuesIncludesShortSecrets(t *testing.T) {
	secrets := []resolvedSecret{{value: "x"}, {value: "on"}, {value: "abc"}, {value: "long-secret"}, {value: ""}}
	got := redactSecretValues("x on abc long-secret safe", secrets)
	for _, leaked := range []string{"x", "on", "abc", "long-secret"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted output %q still contains secret %q", got, leaked)
		}
	}
	if !strings.Contains(got, "safe") {
		t.Fatalf("redaction unexpectedly removed unrelated output: %q", got)
	}
}

// buildFleetBinary builds the controller binary for the subprocess tests. A
// build that fails fails the test: these tests pin security gates, and a skip
// would be reported as a pass.
func buildFleetBinary(t *testing.T) string {
	t.Helper()
	name := "fleet-test-bin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", bin, "../../cmd/fleet")
	cmd.Env = testutil.GoCommandEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("could not build the fleet binary for the subprocess tests: %v\n%s", err, out)
	}
	return bin
}

// initConfigDir runs `fleet init --non-interactive` in a fresh config dir so the
// post-init enforcement path (firewall/server/exec) is reachable. init records
// the directory in the .active-config locator under the user's home, so it
// runs with a home of its own. A failed init fails the test.
func initConfigDir(t *testing.T, bin string) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(bin, "--config-dir", dir, "init", "--non-interactive")
	cmd.Env = testutil.EnvWithHome(t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fleet init failed: %v\n%s", err, out)
	}
	return dir
}

// seedScopeServers registers web-01 and db-01 in dir, at a local port nothing
// listens on: an in-scope command gets past RBAC and then fails fast on the
// connection, and a command that only reads records succeeds.
func seedScopeServers(t *testing.T, dir string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	app, err := core.Open(dir)
	if err != nil {
		t.Fatalf("open config dir: %v", err)
	}
	defer app.Close()
	for _, name := range []string{"web-01", "db-01"} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "127.0.0.1", Port: port, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
}

// runFleetBin runs the controller binary with args, plus any extra environment,
// and returns its combined output and exit code.
func runFleetBin(bin string, env []string, args ...string) (string, int) {
	cmd := exec.Command(bin, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	return string(out), code
}

// assertPastRBAC fails when an in-scope positive control was refused by the
// RBAC layer or did not find its (seeded) server. The command may still fail
// later: the seeded servers have no agent.
func assertPastRBAC(t *testing.T, label, out string) {
	t.Helper()
	lower := strings.ToLower(out)
	if strings.Contains(lower, "denied") || strings.Contains(lower, "not found") {
		t.Errorf("%s: output %q; want it past RBAC (no denial, server found)", label, out)
	}
}

// TestEnforceTokenDeniesOutOfScope exercises the real controller binary: a
// server-scoped token (scope = web-01 only) must be DENIED out-of-scope
// destructive commands and fan-out exec. These are the CRITICAL bugs: with the
// old args-shape assumption these slipped past entirely.
func TestEnforceTokenDeniesOutOfScope(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)

	// Seed the servers so the scope set, the fan-out resolution and the
	// in-scope positive controls have real records (the scope is web-01 and
	// the not-yet-added web-02; db-01 is out of scope).
	seedScopeServers(t, dir)
	store := core.NewTokenStore(dir)
	scoped, err := store.Create(core.Token{
		Name:               "scoped",
		Servers:            []string{"web-01", "web-02"},
		DestructiveAllowed: true, // prove the SCOPE check denies, not the destructive check
	})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}

	run := func(args ...string) (string, int) {
		return runFleetBin(bin, nil, append([]string{"--config-dir", dir, "--token", scoped.ID}, args...)...)
	}

	cases := []struct {
		name string
		args []string
	}{
		// out-of-scope destructive subcommand commands (server is args[0]=db-01)
		{"firewall enable out-of-scope", []string{"firewall", "enable", "db-01"}},
		{"server remove out-of-scope", []string{"server", "remove", "db-01"}},
		// cron/tunnel/sync take a server as the FIRST positional but were MISSING
		// from serverArgCommands, so a server-scoped token ran them against ANY
		// server. They must now be scope-denied out of scope (db-01).
		{"cron add out-of-scope", []string{"cron", "add", "db-01", "--name", "j", "--schedule", "0 3 * * *", "--cmd", "true"}},
		{"cron list out-of-scope", []string{"cron", "list", "db-01"}},
		{"tunnel out-of-scope", []string{"tunnel", "db-01", "8080:80"}},
		{"sync out-of-scope", []string{"sync", "db-01", "./a", "/b"}},
		// ssh/tag/doctor/template were ALSO missing from serverArgCommands (round 2
		// of the audit): ssh opened a root shell on any server, tag retagged any
		// server. They must be scope-denied out of scope now.
		{"ssh out-of-scope", []string{"ssh", "db-01"}},
		{"tag set out-of-scope", []string{"tag", "db-01", "role=admin"}},
		{"doctor out-of-scope", []string{"doctor", "db-01"}},
		{"template apply out-of-scope", []string{"template", "apply", "db-01", "hardening"}},
		// The everyday single-server commands (FND-0700).
		{"exec out-of-scope", []string{"exec", "db-01", "uptime"}},
		{"file rm out-of-scope", []string{"file", "rm", "db-01", "/tmp/x"}},
		{"file list out-of-scope", []string{"file", "list", "db-01"}},
		{"file view server:path out-of-scope", []string{"file", "view", "db-01:/etc/hosts"}},
		{"service start out-of-scope", []string{"service", "start", "db-01", "nginx"}},
		{"port open out-of-scope", []string{"port", "open", "db-01", "8080"}},
		{"svc restart out-of-scope", []string{"svc", "restart", "db-01", "nginx"}},
		{"journal out-of-scope", []string{"journal", "db-01", "--unit", "nginx"}},
		{"drift out-of-scope", []string{"drift", "db-01"}},
		{"drift capture out-of-scope", []string{"drift", "capture", "db-01", "--paths", "/etc/hosts"}},
		{"guard out-of-scope", []string{"guard", "db-01", "--revert-after", "1m", "true"}},
		{"server show out-of-scope", []string{"server", "show", "db-01"}},
		{"server reconnect out-of-scope", []string{"server", "reconnect", "db-01"}},
		// Not server-first commands: the fail-closed backstop denies them.
		{"job run", []string{"job", "run", "db-01", "uptime"}},
		{"logs", []string{"logs"}},
		{"agent update", []string{"agent", "update"}},
		{"agent version", []string{"agent", "version"}},
		// A server scope is a set of names: adding or removing a record would
		// point an in-scope name at another host (FND-0173), so even in-scope
		// names are refused.
		{"server remove in-scope", []string{"server", "remove", "web-01", "--force"}},
		{"server add over an in-scope name", []string{"server", "add", "web-01", "127.0.0.9", "--no-agent"}},
		{"server add an in-scope name", []string{"server", "add", "web-02", "127.0.0.9", "--no-agent"}},
		// FAIL-CLOSED backstop: a controller-management / interactive command that
		// is neither a scoped server command nor an allowed local command must be
		// denied for a server-scoped token (it could reach out-of-scope servers).
		{"backup denied fail-closed", []string{"backup"}},
		{"dashboard denied fail-closed", []string{"dashboard"}},
		{"config show denied fail-closed", []string{"config", "show"}},
		// round-3: automation subcommands previously BYPASSED enforceToken entirely
		// (RC-injection via shell-init: `automation set` plants a script that
		// shell-init eval()s into the operator's shell). They are now token-enforced
		// and a scoped token is denied by the fail-closed backstop. (--file is never
		// read: the RBAC gate fires in PersistentPreRunE before RunE.)
		{"automation set denied", []string{"automation", "set", "evil", "--file", "/dev/null"}},
		// fan-out exec denied for a server-scoped token
		{"exec --all", []string{"exec", "--all", "uptime"}},
		{"exec --group", []string{"exec", "--group", "role=web", "uptime"}},
		// `run` (playbooks) targets multiple servers that can't be vetted by the
		// single-target check, so a server-scoped token is denied it outright. The
		// playbook path need not exist: the RBAC gate fires before the file is read.
		{"run playbook", []string{"run", "playbook.yaml"}},
		{"run playbook --group", []string{"run", "playbook.yaml", "--group", "role=web"}},
		// fleet-wide read fan-outs leak out-of-scope servers; denied for a scoped
		// token (top/health always; bare inventory).
		{"top fleet-wide", []string{"top", "--once"}},
		{"health fleet-wide", []string{"health"}},
		{"inventory fleet-wide", []string{"inventory"}},
		{"server list fleet-wide", []string{"server", "list"}},
	}
	for _, c := range cases {
		out, code := run(c.args...)
		if code != 1 {
			t.Errorf("%s: exit code = %d, want 1 (output: %q)", c.name, code, out)
		}
		if !strings.Contains(strings.ToLower(out), "denied") {
			t.Errorf("%s: output %q does not contain 'denied'", c.name, out)
		}
	}
	// The rebinding attempts changed nothing.
	if out, code := runFleetBin(bin, nil, "--config-dir", dir, "server", "list", "--format", "json"); code != 0 ||
		!strings.Contains(out, `"web-01"`) || strings.Contains(out, "web-02") || strings.Contains(out, "127.0.0.9") {
		t.Errorf("server records changed under a refused add/remove (exit %d): %s", code, out)
	}

	// FND-0506: `server list` ignores positionals, so an in-scope name added
	// as a dummy one passed the scope check and the whole fleet was printed.
	// It is now a usage error, and the out-of-scope record is never printed.
	for _, args := range [][]string{
		{"server", "list", "web-01", "--format", "json"},
		{"template", "list", "web-01"},
	} {
		out, code := run(args...)
		if code == 0 || strings.Contains(out, "db-01") {
			t.Errorf("%v: exit %d, output %q; want a refusal that prints no out-of-scope server", args, code, out)
		}
	}

	// Positive controls: in-scope work must get past RBAC. `server show`
	// only reads the record, so it must succeed outright...
	out, code := run("server", "show", "web-01")
	if code != 0 || !strings.Contains(out, `"web-01"`) {
		t.Errorf("in-scope 'server show web-01': exit %d, output %q; want exit 0 with the record", code, out)
	}
	// ...while commands that need the agent fail on the connection, which
	// nothing is listening on: never with a denial, never for an unknown server.
	for _, args := range [][]string{
		{"firewall", "enable", "web-01"},
		{"exec", "web-01", "uptime"},
		{"file", "list", "web-01"},
	} {
		out, code := run(args...)
		lower := strings.ToLower(out)
		if code == 0 || strings.Contains(lower, "denied") || strings.Contains(lower, "not found") {
			t.Errorf("in-scope %v: exit %d, output %q; want a connection failure, not a denial", args, code, out)
		}
	}
	// A single-server inventory reports the unreachable server and succeeds.
	if out, code := run("inventory", "web-01"); code != 0 || !strings.Contains(out, "web-01") || strings.Contains(out, "db-01") {
		t.Errorf("in-scope 'inventory web-01': exit %d, output %q", code, out)
	}
}

// TestPinnedGlobalFlagsCannotBeOverridden pins FND-0507 (and the CLI side of
// FND-0003): a --token or --config-dir added after the command name, or a
// second copy, used to override the one a wrapper or sudo rule pinned (last
// copy wins), so a scoped caller could switch to an unscoped token or another
// config dir.
func TestPinnedGlobalFlagsCannotBeOverridden(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	seedScopeServers(t, dir)
	other := initConfigDir(t, bin)
	app, err := core.Open(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "only-in-other", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()

	store := core.NewTokenStore(dir)
	scoped, err := store.Create(core.Token{Name: "scoped", Servers: []string{"web-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := store.Create(core.Token{Name: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := core.NewTokenStore(other).Create(core.Token{Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		env  []string
		args []string
	}{
		{"--token after the command", nil, []string{"--config-dir", dir, "--token", scoped.ID, "server", "show", "db-01", "--token", admin.ID}},
		{"--token= after the command", nil, []string{"--config-dir", dir, "--token", scoped.ID, "server", "show", "--token=" + admin.ID, "db-01"}},
		{"--config-dir and --token after the command", nil, []string{"--config-dir", dir, "--token", scoped.ID, "server", "show", "only-in-other", "--config-dir", other, "--token", otherAdmin.ID}},
		{"FLEET_TOKEN overridden after the command", []string{"FLEET_TOKEN=" + scoped.ID}, []string{"--config-dir", dir, "server", "show", "db-01", "--token", admin.ID}},
		{"second leading --token", nil, []string{"--config-dir", dir, "--token", scoped.ID, "--token", admin.ID, "server", "show", "db-01"}},
		// FND-0003 on the command line: --format swallows the "--" and the
		// --config-dir after it is parsed.
		{"--config-dir behind a swallowed --", nil, []string{"--config-dir=" + dir, "server", "list", "--format", "--", "--config-dir=" + other}},
	}
	for _, c := range cases {
		out, code := runFleetBin(bin, c.env, c.args...)
		if code != 1 || strings.Contains(out, "db-01") || strings.Contains(out, "only-in-other") ||
			!(strings.Contains(out, "must come before the command name") || strings.Contains(out, "more than once")) {
			t.Errorf("%s: exit %d, output %q; want the misplaced-flag refusal", c.name, code, out)
		}
	}

	// The pinned flags in front of the command keep working.
	if out, code := runFleetBin(bin, nil, "--config-dir", dir, "--token", scoped.ID, "server", "show", "web-01"); code != 0 || !strings.Contains(out, `"web-01"`) {
		t.Errorf("leading --config-dir/--token: exit %d, output %q", code, out)
	}
	if out, code := runFleetBin(bin, []string{"FLEET_TOKEN=" + scoped.ID}, "--config-dir="+dir, "server", "show", "web-01"); code != 0 || !strings.Contains(out, `"web-01"`) {
		t.Errorf("leading --config-dir= with FLEET_TOKEN: exit %d, output %q", code, out)
	}
}

// TestHelpAndCompletionUnderAToken pins FND-0509: bare `fleet`, `fleet help`
// and shell completion were refused under every token.
func TestHelpAndCompletionUnderAToken(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	seedScopeServers(t, dir)
	store := core.NewTokenStore(dir)
	tokens := map[string]core.Token{}
	for _, tok := range []core.Token{
		{Name: "admin"},
		{Name: "ro", ReadOnlyDefault: true},
		{Name: "exec-only", AllowCommands: []string{"exec"}, DestructiveAllowed: true},
		{Name: "srv", Servers: []string{"web-01"}},
	} {
		created, err := store.Create(tok)
		if err != nil {
			t.Fatal(err)
		}
		tokens[tok.Name] = created
	}
	for name, tok := range tokens {
		for _, args := range [][]string{{}, {"help"}, {"help", "exec"}} {
			full := append([]string{"--config-dir", dir, "--token", tok.ID}, args...)
			if out, code := runFleetBin(bin, nil, full...); code != 0 || !strings.Contains(out, "Usage:") {
				t.Errorf("token %s, fleet %v: exit %d, output %q; want help", name, args, code, out)
			}
		}
	}
	// `__complete` parses no flags (the shell passes the user's line after
	// it), so the token and config dir come from the environment, as they do
	// on a TAB press in a shell that exported FLEET_TOKEN. Completion works
	// under an unscoped token...
	out, code := runFleetBin(bin, []string{"FLEET_CONFIG_DIR=" + dir, "FLEET_TOKEN=" + tokens["admin"].ID}, "__complete", "server", "show", "")
	if code != 0 || !strings.Contains(out, "web-01") {
		t.Errorf("__complete under an unscoped token: exit %d, output %q", code, out)
	}
	// ...but stays closed to a server-scoped token: the completion functions
	// list every server, in scope or not.
	out, code = runFleetBin(bin, []string{"FLEET_CONFIG_DIR=" + dir, "FLEET_TOKEN=" + tokens["srv"].ID}, "__complete", "server", "show", "")
	if code != 1 || strings.Contains(out, "db-01") || !strings.Contains(out, "denied") {
		t.Errorf("__complete under a server-scoped token: exit %d, output %q; want a denial", code, out)
	}
}

// TestServerReconnectHidesEnrollSecret pins FND-0523 and FND-0522: `server
// reconnect` printed the raw record, with the pending enrollment secret that
// `server show` hides.
func TestServerReconnectHidesEnrollSecret(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.Server{
		Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() { stop(); _ = ln.Close(); <-done })

	const secret = "pending-join-secret-0123456789"
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	// A server switched to direct mode keeps its pending enrollment secret.
	if err := app.AddServer(core.ServerRecord{Name: "web", Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	record, err := app.GetServer("web")
	if err != nil {
		t.Fatal(err)
	}
	record.EnrollSecret = secret
	if err := app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()

	store := core.NewTokenStore(configDir)
	scoped, err := store.Create(core.Token{Name: "ops", AllowCommands: []string{"server"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runFleetIn(t, configDir, "--token", scoped.ID, "server", "reconnect", "web")
	if err != nil {
		t.Fatalf("server reconnect: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"web"`) {
		t.Fatalf("reconnect printed no record: %s", out)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("server reconnect showed a scoped token the pending enrollment secret: %s", out)
	}
	// Nor does anyone else, unasked: `server show --show-secret` prints it.
	out, err = runFleetIn(t, configDir, "server", "reconnect", "web")
	if err != nil || !strings.Contains(out, `"web"`) || strings.Contains(out, secret) {
		t.Fatalf("unscoped reconnect: err %v, output %s; want the record without the secret", err, out)
	}
	out, err = runFleetIn(t, configDir, "server", "show", "web", "--show-secret")
	if err != nil || !strings.Contains(out, secret) {
		t.Fatalf("server show --show-secret: err %v, output %s", err, out)
	}
}

// TestCheckPinnedGlobalFlagsFollowsTheLeafsFlags drives the check with the
// real command tree: a "--" ends the flags only where pflag ends them.
func TestCheckPinnedGlobalFlagsFollowsTheLeafsFlags(t *testing.T) {
	root := executedRootCommand(t)
	cases := []struct {
		args []string
		ok   bool
	}{
		{[]string{"--config-dir", "A", "--token", "T", "exec", "web-01", "id"}, true},
		{[]string{"--config-dir", "A", "exec", "web-01", "--", "echo", "--token"}, true},
		{[]string{"--config-dir", "A", "exec", "web-01", "--json", "--", "echo", "--token", "x"}, true},
		{[]string{"--config-dir", "A", "exec", "web-01", "--timeout", "--", "--token", "x", "id"}, false},
		{[]string{"--config-dir", "A", "exec", "web-01", "--token", "x", "id"}, false},
		{[]string{"--config-dir=A", "server", "list", "--format", "--", "--config-dir=B"}, false},
		{[]string{"--config-dir=A", "server", "list", "--format=json", "--", "--config-dir=B"}, true},
		{[]string{"--config-dir=A", "--config-dir=B", "status"}, false},
	}
	for _, c := range cases {
		leaf, _, err := root.Find(c.args)
		if err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if err := checkPinnedGlobalFlags(leaf, c.args); (err == nil) != c.ok {
			t.Errorf("checkPinnedGlobalFlags(%q) = %v, want ok=%v", c.args, err, c.ok)
		}
	}
}

// TestPinnedGlobalFlagsCheckedBeforeAnything runs the check through the root
// command's own pre-run hook, the way main does.
func TestPinnedGlobalFlagsCheckedBeforeAnything(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	// Another initialized controller: without the check, status would run there.
	args := []string{"--config-dir", configDir, "status", "--config-dir", newServerCommandTestConfig(t)}
	saved := invocationArgs
	invocationArgs = func() []string { return args }
	t.Cleanup(func() { invocationArgs = saved })
	root := NewRootCommand()
	root.SetArgs(args)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--config-dir must come before the command name") {
		t.Fatalf("status with a trailing --config-dir: err = %v", err)
	}
}

// TestServerScopedLeavesValidateTheirArgs guards FND-0506's root cause: every
// leaf of a server-first command must validate its positionals, so the name
// the scope check vets is one the command uses. (enforceToken also refuses a
// server-scoped token any such leaf without a validator.)
func TestServerScopedLeavesValidateTheirArgs(t *testing.T) {
	walkRunnable(NewRootCommand(), func(cmd *cobra.Command) {
		path := commandSecurityPath(cmd)
		if serverArgCommands[strings.Fields(path)[0]] && cmd.Args == nil {
			t.Errorf("%q has no Args validator: cobra accepts any positionals for it", path)
		}
	})
}

// TestEnforceTokenDeniesSensitiveLocal proves a scoped token cannot run
// sensitive local-store mutations (secret set/rotate/rm, policy set,
// cmd-policy set) even though those commands work pre-init.
func TestEnforceTokenDeniesSensitiveLocal(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	// secret subcommands work pre-init, but policy/cmd-policy set run their leaf
	// (cmd.Name()=="set") through the init check before enforceToken, so use an
	// initialized config dir to reach the RBAC layer for all of them.
	dir := initConfigDir(t, bin)

	store := core.NewTokenStore(dir)
	scoped, err := store.Create(core.Token{Name: "scoped", AllowCommands: []string{"secret", "policy", "cmd-policy"}})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir, "--token", scoped.ID}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// Arg counts must satisfy each command's cobra Args validator, because that
	// runs BEFORE PersistentPreRunE/enforceToken — otherwise we'd see a cobra
	// usage error instead of the RBAC denial.
	cases := [][]string{
		{"secret", "set", "API", "--value", "v"},  // secret set <name>
		{"secret", "rotate", "API"},               // secret rotate <name>
		{"secret", "rm", "API"},                   // secret rm <name>
		{"policy", "set", "key", "value"},         // policy set <key> <value>
		{"cmd-policy", "set", "deny", "rm -rf /"}, // cmd-policy set <deny|confirm> <patterns>
	}
	for _, args := range cases {
		out, code := run(args...)
		if code != 1 || !strings.Contains(strings.ToLower(out), "denied") {
			t.Errorf("%v: code=%d out=%q, want exit 1 + 'denied'", args, code, out)
		}
	}
}

// TestPerTokenSecretAllowlist pins the FL-004 privesc fix: a SCOPED, exec-capable
// token may resolve `exec --secret VAR=@name` ONLY for secrets in its
// AllowSecrets allowlist — it can no longer read every stored secret by
// injecting an arbitrary `@name`. An UNSCOPED admin token is unrestricted.
func TestPerTokenSecretAllowlist(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	seedScopeServers(t, dir)

	// Seed two secrets: one the scoped token may read, one it may not.
	secrets := core.NewSecretStore(dir)
	if err := secrets.Set("allowed_key", "av"); err != nil {
		t.Fatalf("set allowed secret: %v", err)
	}
	if err := secrets.Set("forbidden_key", "fv"); err != nil {
		t.Fatalf("set forbidden secret: %v", err)
	}

	store := core.NewTokenStore(dir)
	// Scoped (exec-capable) token allowed ONLY allowed_key. Not server-scoped, so
	// the single-server exec passes the RBAC server check and we isolate the
	// secret-authorization behavior.
	scoped, err := store.Create(core.Token{
		Name:               "ci",
		AllowCommands:      []string{"exec"},
		AllowSecrets:       []string{"allowed_key"},
		DestructiveAllowed: true,
	})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}
	// Unscoped admin-equivalent token: unrestricted.
	admin, err := store.Create(core.Token{Name: "admin"})
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}

	run := func(token string, args ...string) (string, int) {
		full := append([]string{"--config-dir", dir, "--token", token}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// The scoped token referencing a secret NOT in its allowlist must be denied at
	// resolution time (before any agent contact), with a non-zero exit.
	out, code := run(scoped.ID, "exec", "web-01", "--secret", "X=@forbidden_key", "echo hi")
	if code == 0 {
		t.Errorf("scoped token read a forbidden secret (privesc!); output: %q", out)
	}
	if !strings.Contains(strings.ToLower(out), "denied") || !strings.Contains(out, "allowed-secrets") {
		t.Errorf("forbidden-secret denial output %q does not report the secret allowlist", out)
	}

	// The scoped token referencing its ALLOWED secret must pass secret
	// authorization (it may still fail later with no live agent, but NOT with a
	// secret-allowlist denial).
	out, _ = run(scoped.ID, "exec", "web-01", "--secret", "X=@allowed_key", "echo hi")
	if strings.Contains(out, "allowed-secrets") {
		t.Errorf("scoped token was wrongly denied its allowed secret: %q", out)
	}
	assertPastRBAC(t, "scoped token, allowed secret", out)

	// The unscoped admin token is unrestricted: referencing any secret must not be
	// denied by the secret allowlist.
	out, _ = run(admin.ID, "exec", "web-01", "--secret", "X=@forbidden_key", "echo hi")
	if strings.Contains(out, "allowed-secrets") {
		t.Errorf("unscoped admin token was wrongly secret-allowlist-denied: %q", out)
	}
	assertPastRBAC(t, "admin token, any secret", out)
}

// TestPlaybookCmdPolicyGate pins the FL-injection fix: `fleet run` (playbooks)
// now applies the cmd-policy deny gate to every step command, so an operator
// can no longer run a denied command through a playbook step. A playbook whose
// step apply matches a deny pattern must be refused before any step runs.
func TestPlaybookCmdPolicyGate(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess cmd-policy test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)

	// Deny any command containing "rm -rf /".
	store, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatalf("NewCmdPolicyStore: %v", err)
	}
	if err := store.SetDenyPatterns([]string{"rm -rf /"}); err != nil {
		t.Fatalf("SetDenyPatterns: %v", err)
	}

	writePlaybook := func(name, apply string) string {
		path := filepath.Join(t.TempDir(), name)
		body := "name: pb\nsteps:\n  - name: do\n    apply: " + apply + "\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write playbook: %v", err)
		}
		return path
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// A denied step command must refuse the whole run, even under --dry-run (so the
	// plan a denied playbook would print still reports the refusal).
	denied := writePlaybook("denied.yaml", "\"rm -rf /\"")
	out, code := run("run", denied, "--dry-run")
	if code == 0 {
		t.Errorf("playbook with a denied step ran (bypass!); output: %q", out)
	}
	if !strings.Contains(out, "cmd-policy deny pattern") {
		t.Errorf("playbook denial output %q does not mention the cmd-policy deny pattern", out)
	}

	// A playbook whose step does NOT match the deny pattern must pass the gate (the
	// dry-run plan prints without a policy refusal).
	ok := writePlaybook("ok.yaml", "uptime")
	out, _ = run("run", ok, "--dry-run")
	if strings.Contains(out, "cmd-policy deny pattern") {
		t.Errorf("a non-denied playbook was wrongly blocked by cmd-policy: %q", out)
	}
}

// TestCmdPolicyGatesNonExecCommands proves the cmd-policy deny gate that `exec`
// enforces also covers the other operator-supplied-command paths — `job run`,
// `guard`, and `cron add` — which previously bypassed it entirely.
func TestCmdPolicyGatesNonExecCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess cmd-policy test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	seedScopeServers(t, dir)

	// Seed a deny pattern that blocks any command containing "rm -rf /".
	store, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatalf("NewCmdPolicyStore: %v", err)
	}
	if err := store.SetDenyPatterns([]string{"rm -rf /"}); err != nil {
		t.Fatalf("SetDenyPatterns: %v", err)
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// Each of these carries a denied command and must be refused by the cmd-policy
	// gate (non-zero exit + the deny-pattern message), NOT executed.
	cases := []struct {
		name string
		args []string
	}{
		{"job run", []string{"job", "run", "web-01", "rm -rf /"}},
		{"guard", []string{"guard", "web-01", "--revert-after", "1m", "rm -rf /"}},
		// The revert command runs on the server too (when the timer fires, or
		// on `fleet revert`), so a denied command cannot hide in it.
		{"guard --revert-cmd", []string{"guard", "web-01", "--revert-after", "1m", "--revert-cmd", "rm -rf /", "true"}},
		{"guard --revert-cmd=", []string{"guard", "web-01", "--revert-after", "1m", "--revert-cmd=rm -rf /", "true"}},
		{"cron add", []string{"cron", "add", "web-01", "--name", "j", "--schedule", "0 3 * * *", "--cmd", "rm -rf /"}},
	}
	for _, c := range cases {
		out, code := run(c.args...)
		if code == 0 {
			t.Errorf("%s: exit 0, want non-zero (command should be blocked); output: %q", c.name, out)
		}
		if !strings.Contains(out, "cmd-policy deny pattern") {
			t.Errorf("%s: output %q does not mention the cmd-policy deny pattern", c.name, out)
		}
	}

	// Positive control: a command that does NOT match the deny pattern must pass
	// the cmd-policy gate (it may still fail later with no live agent, but NOT for
	// a policy reason).
	out, _ := run("job", "run", "web-01", "uptime")
	if strings.Contains(out, "cmd-policy deny pattern") {
		t.Errorf("non-denied 'job run uptime' was wrongly blocked by cmd-policy: %q", out)
	}
	assertPastRBAC(t, "job run uptime", out)
}

// TestCmdPolicyCorruptFailsClosed proves the HIGH fail-open fix: when the
// cmd-policy file EXISTS but cannot be parsed, exec (and the shared gate) refuse
// to run rather than treating it as "no policy" and executing anyway.
func TestCmdPolicyCorruptFailsClosed(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess cmd-policy test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)

	// Write a corrupt (unparseable) cmd-policy.json.
	if err := os.WriteFile(core.CmdPolicyPath(dir), []byte("{ not json"), 0o600); err != nil {
		t.Fatalf("write corrupt cmd-policy: %v", err)
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// exec must FAIL CLOSED: refuse to run with a clear message telling the
	// operator to fix/remove the policy.
	out, code := run("exec", "web-01", "uptime")
	if code == 0 {
		t.Fatalf("exec ran despite a corrupt cmd-policy (fail-open!); output: %q", out)
	}
	if !strings.Contains(out, "refusing to run") || !strings.Contains(out, "command policy") {
		t.Fatalf("exec error %q does not clearly report the corrupt command policy", out)
	}

	// job run goes through the same shared gate and must also refuse.
	out, code = run("job", "run", "web-01", "uptime")
	if code == 0 {
		t.Fatalf("job run ran despite a corrupt cmd-policy (fail-open!); output: %q", out)
	}
	if !strings.Contains(out, "refusing to run") {
		t.Fatalf("job run error %q does not report fail-closed refusal", out)
	}
}

// runFleetSubprocess builds the binary once and returns a closure that runs the
// controller against a fresh initialized config dir, returning combined output +
// exit code (subprocess, so os.Exit(1) denial paths are observable).
func runFleetSubprocess(t *testing.T) (dir string, run func(args ...string) (string, int)) {
	t.Helper()
	bin := buildFleetBinary(t)
	dir = initConfigDir(t, bin)
	seedScopeServers(t, dir)
	run = func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}
	return dir, run
}

// TestSSHRefusedUnderCmdPolicy pins finding #1: `ssh` opens an interactive root
// shell that the cmd-policy deny/confirm gate cannot constrain command-by-command.
// When ANY cmd-policy (deny OR confirm) is configured, `ssh` must be refused
// outright (fail-safe) rather than silently bypassing the policy. With NO policy,
// ssh is allowed (it may still fail later with no live agent, but NOT for a policy
// reason).
func TestSSHRefusedUnderCmdPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	dir, run := runFleetSubprocess(t)

	// With NO cmd-policy, ssh must not be refused for a policy reason (the refusal
	// message is specific to the policy gate).
	out, _ := run("ssh", "web-01")
	if strings.Contains(out, "nobody could check what is typed") {
		t.Errorf("ssh was policy-refused with no cmd-policy configured: %q", out)
	}
	assertPastRBAC(t, "ssh web-01 without a cmd-policy", out)

	// Configure a deny pattern: ssh must now be refused before any agent contact.
	store, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatalf("NewCmdPolicyStore: %v", err)
	}
	if err := store.SetDenyPatterns([]string{"rm -rf /"}); err != nil {
		t.Fatalf("SetDenyPatterns: %v", err)
	}
	out, code := run("ssh", "web-01")
	if code == 0 {
		t.Errorf("ssh ran despite a configured cmd-policy (bypass!); output: %q", out)
	}
	if !strings.Contains(out, "nobody could check what is typed") {
		t.Errorf("ssh refusal %q does not explain the cmd-policy interactive-shell denial", out)
	}
}

// TestSvcActionCmdPolicyGate pins finding #2: `svc <server> stop|disable|...`
// runs systemctl on the server but previously had no cmd-policy gate. A deny
// pattern matching the action (e.g. "systemctl stop") must refuse it before any
// agent contact.
func TestSvcActionCmdPolicyGate(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	dir, run := runFleetSubprocess(t)

	store, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatalf("NewCmdPolicyStore: %v", err)
	}
	if err := store.SetDenyPatterns([]string{"systemctl stop"}); err != nil {
		t.Fatalf("SetDenyPatterns: %v", err)
	}

	// `svc stop web-01 nginx` builds the policy command "systemctl stop nginx",
	// which matches the deny pattern and must be refused. (cobra structure: the
	// `stop` subcommand takes <server> <unit> as its two positionals.)
	out, code := run("svc", "stop", "web-01", "nginx")
	if code == 0 {
		t.Errorf("svc stop ran despite a matching cmd-policy deny pattern (bypass!); output: %q", out)
	}
	if !strings.Contains(out, "cmd-policy deny pattern") {
		t.Errorf("svc stop refusal %q does not mention the cmd-policy deny pattern", out)
	}

	// A different action (`restart`) does not match "systemctl stop" and must pass
	// the gate (it may still fail later with no live agent, but NOT for a policy
	// reason).
	out, _ = run("svc", "restart", "web-01", "nginx")
	if strings.Contains(out, "cmd-policy deny pattern") {
		t.Errorf("svc restart was wrongly blocked by the 'systemctl stop' deny pattern: %q", out)
	}
	assertPastRBAC(t, "svc restart web-01 nginx", out)
}

// TestTunnelTargetScopedToLoopback pins finding #4: enforceToken scope-checks the
// tunnel SERVER, but the dialed targetHost was never checked, so a server-scoped
// token could forward to ANY host the jump server routes to. A server-scoped token
// must be refused a non-loopback target and allowed a loopback one.
func TestTunnelTargetScopedToLoopback(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)
	seedScopeServers(t, dir)

	store := core.NewTokenStore(dir)
	scoped, err := store.Create(core.Token{Name: "scoped", Servers: []string{"web-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir, "--token", scoped.ID}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// In-scope server (web-01) but an ARBITRARY target host (an internal DB) must
	// be refused: the server-scoped token may not forward off the server itself.
	out, code := run("tunnel", "web-01", "15432:10.0.0.2:5432")
	if code != 1 {
		t.Errorf("tunnel to a non-loopback target: exit %d, want 1 (output: %q)", code, out)
	}
	if !strings.Contains(strings.ToLower(out), "denied") || !strings.Contains(out, "loopback") {
		t.Errorf("tunnel target refusal %q does not report the loopback restriction", out)
	}

	// A loopback target (the `<localPort>:<port>` shorthand → localhost on the
	// server) is the legit localhost-forward and must NOT be target-scope-denied.
	out, _ = run("tunnel", "web-01", "8080:80")
	if strings.Contains(out, "may only tunnel to a loopback target") {
		t.Errorf("a loopback tunnel target was wrongly scope-denied: %q", out)
	}
	assertPastRBAC(t, "tunnel web-01 8080:80", out)
}

// TestCommandOnlyTokenBackstop pins finding #7: the fail-closed backstop must
// apply to ANY scoped token (IsScoped), not only a server-scoped one. A token
// scoped ONLY read-only (no Servers/Groups, no AllowCommands) must still be
// confined to the scoped-server-or-safe-local surface, so it cannot run
// dashboard/files/ai/config etc.
func TestCommandOnlyTokenBackstop(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess RBAC test skipped in -short mode")
	}
	bin := buildFleetBinary(t)
	dir := initConfigDir(t, bin)

	store := core.NewTokenStore(dir)
	// Scoped ONLY by read-only default: IsScoped() is true, but serverScoped is
	// false. Before the fix this token skipped the backstop and could open the
	// dashboard / browse files.
	roToken, err := store.Create(core.Token{Name: "ro", ReadOnlyDefault: true})
	if err != nil {
		t.Fatalf("create read-only token: %v", err)
	}

	run := func(args ...string) (string, int) {
		full := append([]string{"--config-dir", dir, "--token", roToken.ID}, args...)
		cmd := exec.Command(bin, full...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		return string(out), code
	}

	// Each of these is neither a scoped server command nor an allowed local command,
	// so the backstop must deny them for a command-only scoped token.
	for _, c := range []struct {
		name string
		args []string
	}{
		{"dashboard", []string{"dashboard"}},
		{"files", []string{"files"}},
		{"config show", []string{"config", "show"}},
	} {
		out, code := run(c.args...)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1 (output: %q)", c.name, code, out)
		}
		if !strings.Contains(strings.ToLower(out), "denied") {
			t.Errorf("%s: output %q does not contain 'denied'", c.name, out)
		}
	}

	// The web file manager reaches the files of the controller's user, so no scoped
	// token opens it, whatever else it may do.
	files, err := store.Create(core.Token{Name: "files", AllowCommands: []string{"file"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out, code := runFleetBin(bin, nil, "--config-dir", dir, "--token", files.ID, "file", "ui", "--open", "no", "--addr", "127.0.0.1:0"); code != 1 || !strings.Contains(out, "cannot open the web file manager") {
		t.Errorf("file ui: exit %d, output %q", code, out)
	}

	// Positive control: `status` is an allowed safe-local command and must NOT be
	// denied by the backstop.
	out, code := run("status")
	if code != 0 || strings.Contains(strings.ToLower(out), "denied") {
		t.Errorf("read-only token 'status': exit %d, output %q; want exit 0", code, out)
	}
}
