// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/webui"
)

// FND-0556: the Control view runs only commands on an explicit list. A
// command that is not on it, including any added to the CLI later, is
// unavailable, and the launcher refuses it whatever catalog it is handed.
func TestWebConsoleRunsOnlyAllowListedCommands(t *testing.T) {
	root := NewRootCommand()
	catalog := webConsoleCatalog(root)
	byPath := map[string]webui.CommandSpec{}
	for _, spec := range catalog {
		key := strings.Join(spec.Path, " ")
		byPath[key] = spec
		if spec.Unavailable == "" && !webAllowed[key] {
			t.Errorf("%q is offered to the browser but is not on the allow list", key)
		}
	}
	for key := range webAllowed {
		spec, ok := byPath[key]
		if !ok {
			t.Errorf("the allow list names %q, which is not a command", key)
			continue
		}
		if webUnavailable[key] != "" || spec.Unavailable != "" {
			t.Errorf("%q is both allowed and unavailable", key)
		}
	}
	for _, key := range []string{"notify list", "notify rm", "notify test", "shell-init", "autocomplete install", "skill claude"} {
		if spec, ok := byPath[key]; !ok || spec.Unavailable == "" {
			t.Errorf("%q must be unavailable in the browser", key)
		}
	}

	// Even a catalog that offers everything does not get past the list.
	open := append([]webui.CommandSpec(nil), catalog...)
	for i := range open {
		open[i].Unavailable = ""
	}
	launch := webConsoleLauncher(root, t.TempDir(), "", open)
	if _, err := launch(context.Background(), []string{"notify", "list"}, nil); err == nil {
		t.Fatal("notify list, which prints webhook URLs, ran from the browser")
	}
}

// FND-0556: flags that print a stored or enrolment secret, or turn off the
// release signature check, are never offered to the browser and are refused.
func TestWebConsoleRefusesSecretPrintingFlags(t *testing.T) {
	root := NewRootCommand()
	catalog := webConsoleCatalog(root)
	for _, spec := range catalog {
		key := strings.Join(spec.Path, " ")
		for _, f := range spec.Flags {
			if _, refused := webRefusedFlags[key][f.Name]; refused {
				t.Errorf("%s offers the refused flag --%s", key, f.Name)
			}
		}
	}
	launch := webConsoleLauncher(root, t.TempDir(), "", catalog)
	for _, c := range []struct{ path, args []string }{
		{[]string{"exec"}, []string{"web-01", "--secret", "V=@db", "--", "printenv", "V"}},
		{[]string{"exec"}, []string{"web-01", "--secret=V=@db", "--", "env"}},
		{[]string{"server", "bootstrap"}, []string{"web-01", "--print-script"}},
		{[]string{"update", "apply"}, []string{"--allow-unsigned"}},
	} {
		if _, err := launch(context.Background(), c.path, c.args); err == nil || !strings.Contains(err.Error(), "cannot run from the web UI") {
			t.Errorf("%v %v: err = %v, want a refusal", c.path, c.args, err)
		}
	}
	// The same words as an exec's remote command are not flags.
	if _, err := launch(context.Background(), []string{"exec"}, []string{"web-01", "--", "echo", "--secret"}); err != nil {
		t.Fatalf("a remote command mentioning --secret was refused: %v", err)
	}
}

// FND-0557: a browser-started child runs in the operator's home, never in
// the config dir, where `file download <server> <remote>` with no local path
// would land on the controller's own files. Each also gets the marker that makes
// the child apply the protected-path guard.
func TestWebConsoleChildrenStartInHome(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)
	configDir := t.TempDir()
	root := NewRootCommand()
	launch := webConsoleLauncher(root, configDir, "", webConsoleCatalog(root))
	cmd, err := launch(context.Background(), []string{"file", "download"}, []string{"web-01", "/etc/app/config.toml"})
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.Abs(home); cmd.Dir != want {
		t.Fatalf("child dir = %q, want the operator's home %q", cmd.Dir, want)
	}
	if !strings.Contains(strings.Join(cmd.Env, "\n"), webConsoleRunEnv+"=1") {
		t.Fatal("a file download from the browser does not apply the protected-path guard")
	}
	cmd, err = launch(context.Background(), []string{"version"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Dir == configDir || !strings.Contains(strings.Join(cmd.Env, "\n"), webConsoleRunEnv+"=1") {
		t.Fatalf("version: dir %q env %v", cmd.Dir, cmd.Env)
	}
	term, err := webTerminalLauncher(configDir, "")(context.Background(), "web-01")
	if err != nil {
		t.Fatal(err)
	}
	if term.Dir == configDir {
		t.Fatal("the terminal child starts in the config dir")
	}

	// A home inside the config dir is not used.
	inside := filepath.Join(configDir, "home")
	testutil.SetHome(t, inside)
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if dir := webChildDir(configDir); pathWithin(configDir, dir) {
		t.Fatalf("child dir %q is inside the config dir", dir)
	}
}

// FND-0556: without a token, a browser run cannot use the local side of a
// transfer to read the controller's keys or plant its token, secret or
// policy files: the child applies the same guard a scoped token gets.
func TestWebConsoleRunCannotReachProtectedLocalPaths(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	key := filepath.Join(dir, "keys", "id_ed25519")
	t.Setenv(webConsoleRunEnv, "1")
	for _, c := range []struct {
		name string
		args []string
	}{
		{"upload controller key", []string{"file", "upload", "srv-01", key, "/tmp/k"}},
		{"download over tokens.json", []string{"file", "download", "srv-01", "/tmp/t.json", filepath.Join(dir, "tokens.json")}},
		{"download over cmd-policy", []string{"file", "download", "srv-01", "/tmp/p.json", filepath.Join(dir, "cmd-policy.json")}},
		{"file edit content from key", []string{"file", "edit", "srv-01", "/tmp/k", "--content", key, "--force"}},
		{"exec script", []string{"exec", "--script", key, "srv-01"}},
		{"exec secret file", []string{"exec", "--secret-file", "K=" + key, "srv-01", "true"}},
		{"job script", []string{"job", "run", "--script", key, "srv-01"}},
		{"signing secret", []string{"notify", "add", "webhook", "https://example.com/x", "--on", "offline", "--signing-secret-file", key}},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := fake.calls.Load()
			res := runExecFleet(t, dir, c.args...)
			if res.err == nil || !strings.Contains(res.err.Error(), "denied: the web console cannot read or write") {
				t.Errorf("err = %v, want a web console denial (stderr=%q)", res.err, res.stderr)
			}
			if n := fake.calls.Load() - before; n != 0 {
				t.Errorf("%d RPC(s) reached the server before the denial", n)
			}
		})
	}

	// Every child gets the mark, so that no command can be forgotten.
	root := NewRootCommand()
	catalog := webConsoleCatalog(root)
	launch := webConsoleLauncher(root, dir, "", catalog)
	for _, spec := range catalog {
		if spec.Unavailable != "" {
			continue
		}
		cmd, err := launch(context.Background(), spec.Path, nil)
		if err != nil {
			t.Errorf("%v: %v", spec.Path, err)
		} else if !slices.Contains(cmd.Env, webConsoleRunEnv+"=1") {
			t.Errorf("%v runs without the mark of the web console", spec.Path)
		}
	}
	// The launcher vets some paths before it starts anything.
	for _, c := range []struct{ path, args []string }{
		{[]string{"run"}, []string{filepath.Join(dir, "tokens.json")}},
		{[]string{"logs"}, []string{"--export", filepath.Join(dir, "config.toml")}},
		{[]string{"server", "bootstrap"}, []string{"srv-01", "--agent-binary", key}},
	} {
		if _, err := launch(context.Background(), c.path, c.args); err == nil || !strings.Contains(err.Error(), "configuration directory or key files") {
			t.Errorf("%v %v: err = %v, want a protected-path refusal", c.path, c.args, err)
		}
	}
}

// FND-0556, FND-0522 (D5): enrolment secrets never reach the browser. `server
// show`, `server list` and `server reconnect` leave a pending one out of their
// output, so the browser may run them, and --show-secret is refused there.
func TestWebConsoleServerOutputHasNoEnrolmentSecret(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "rev-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse, EnrollSecret: "pending-join-secret"}); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	root := NewRootCommand()
	launch := webConsoleLauncher(root, dir, "", webConsoleCatalog(root))
	for _, c := range []struct{ path, args []string }{
		{[]string{"server", "show"}, []string{"rev-01"}},
		{[]string{"server", "list"}, []string{"--format", "json"}},
		{[]string{"server", "list"}, nil},
		{[]string{"server", "reconnect"}, []string{"rev-01"}},
	} {
		if _, err := launch(context.Background(), c.path, c.args); err != nil {
			t.Errorf("%v %v refused: %v", c.path, c.args, err)
		}
		if c.path[1] == "reconnect" {
			continue // needs a connected agent
		}
		out, stderr, _, err := runRoot(t, dir, "", append(append([]string{}, c.path...), c.args...)...)
		if err != nil || !strings.Contains(out, "rev-01") {
			t.Errorf("%v %v: %v\n%s", c.path, c.args, err, out)
		}
		if strings.Contains(out+stderr, "pending-join-secret") {
			t.Errorf("%v %v printed the pending enrolment secret", c.path, c.args)
		}
	}
	if _, err := launch(context.Background(), []string{"server", "show"}, []string{"rev-01", "--show-secret"}); err == nil {
		t.Error("server show --show-secret ran from the browser")
	}
}

// A bare `server add` takes the controller's default transport mode, which
// may be reverse, and a reverse add prints a join secret: from the browser it
// needs an explicit --mode direct unless the default is direct. --show-secret
// never runs from the browser. After the browser's own confirmation,
// `update apply` gets --yes when this build's command has it.
func TestWebConsoleServerAddModeShowSecretAndUpdateYes(t *testing.T) {
	root := NewRootCommand()
	for _, c := range []struct {
		def  transport.Mode
		args []string
		ok   bool
	}{
		{transport.ModeReverse, []string{"web-02", "10.0.0.2"}, false},
		{transport.ModeReverse, []string{"web-02", "10.0.0.2", "--mode=direct"}, true},
		{transport.ModeReverse, []string{"web-02", "10.0.0.2", "--mode", "reverse"}, false},
		{transport.ModeDirect, []string{"web-02", "10.0.0.2"}, true},
		{transport.ModeDirect, []string{"web-02", "10.0.0.2", "--mode=per-node"}, false},
	} {
		dir := t.TempDir()
		if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: c.def, CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: "notify-only"}); err != nil {
			t.Fatal(err)
		}
		launch := webConsoleLauncher(root, dir, "", webConsoleCatalog(root))
		_, err := launch(context.Background(), []string{"server", "add"}, c.args)
		if c.ok != (err == nil) {
			t.Errorf("default %s, server add %v: err = %v, want ok=%v", c.def, c.args, err, c.ok)
		}
	}
	// An unreadable config counts as not direct.
	launch := webConsoleLauncher(root, t.TempDir(), "", webConsoleCatalog(root))
	if _, err := launch(context.Background(), []string{"server", "add"}, []string{"web-02", "10.0.0.2"}); err == nil {
		t.Error("server add without --mode ran with no readable default mode")
	}
	if !strings.Contains(webRefusedFlags["server show"]["show-secret"]+webRefusedFlags["server list"]["show-secret"], "enrolment secret") {
		t.Error("--show-secret is not refused for server show and server list")
	}
	// Live once the build's server show/list have --show-secret.
	for _, path := range [][]string{{"server", "show"}, {"server", "list"}} {
		if !webCommandHasFlag(strings.Join(path, " "), "show-secret") {
			continue
		}
		args := []string{"--show-secret"}
		if path[1] == "show" {
			args = []string{"web-02", "--show-secret"}
		}
		if _, err := launch(context.Background(), path, args); err == nil || !strings.Contains(err.Error(), "cannot run from the web UI") {
			t.Errorf("%v --show-secret: err = %v, want a refusal", path, err)
		}
	}

	dir := t.TempDir()
	launch = webConsoleLauncher(root, dir, "", webConsoleCatalog(root))
	cmd, err := launch(context.Background(), []string{"update", "apply"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hasYes := strings.Contains(strings.Join(cmd.Args, " "), " update apply --yes")
	if hasYes != webCommandHasFlag("update apply", "yes") {
		t.Fatalf("update apply args %v: --yes added = %v, the command has --yes = %v", cmd.Args, hasYes, webCommandHasFlag("update apply", "yes"))
	}
	if !webArgsSetFlag([]string{"--yes"}, "yes") || webArgsSetFlag([]string{"--", "--yes"}, "yes") {
		t.Fatal("webArgsSetFlag")
	}
}
