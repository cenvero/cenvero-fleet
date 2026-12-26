// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
)

// setupRealAgent makes a controller whose server "box" is an agent in this
// process, which runs commands in a real shell.
func setupRealAgent(t *testing.T) string {
	t.Helper()
	t.Setenv("FLEET_TOKEN", "")
	dir := newServerCommandTestConfig(t)
	srv := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(dir, "keys", "id_ed25519.pub"),
	}
	openAppHook = func(a *core.App) {
		a.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
			client, server := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
			go func() { _ = srv.ServeConn(server) }()
			return client, nil
		}
	}
	t.Cleanup(func() { openAppHook = nil })
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(core.ServerRecord{Name: "box", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeLocalScript(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// #98 and #99: scripts, input, shells and variables reach the command as they
// were given.
func TestExecRunsScriptsAndInput(t *testing.T) {
	dir := setupRealAgent(t)
	script := writeLocalScript(t, "deploy.sh", "printf '%s|' \"${0##*/}\" \"$@\" \"$WHO\"\ncat\n")

	for name, tc := range map[string]struct {
		input string
		args  []string
		want  string
	}{
		"script with arguments": {"", []string{"exec", "box", "--script", script, "--env", "WHO=a b", "--", "v2", "--force", "it's $HOME"},
			"deploy.sh|v2|--force|it's $HOME|a b|"},
		"script from standard input":   {"echo from-input $1", []string{"exec", "--script", "-", "box", "x"}, "from-input x\n"},
		"script with input":            {"data", []string{"exec", "--script", script, "--stdin", "box"}, "deploy.sh||data"},
		"script on every server":       {"", []string{"exec", "--all", "--script", script}, "=== box [exit 0] ===\ndeploy.sh||"},
		"command with input":           {"echo got-$1\n", []string{"exec", "box", "--stdin", "sh -s"}, "got-\n"},
		"flags after a quoted command": {"in", []string{"exec", "box", "cat; echo $X", "--stdin", "--env", "X=1"}, "in1\n"},
		"an option after one word":     {"", []string{"exec", "box", "true", "--propagate-exit"}, ""},
		"--all after one word":         {"", []string{"exec", "true", "--all"}, "=== box [exit 0] ===\n"},
		"options of the command":       {"", []string{"exec", "box", "--", "printf", "%s,", "--env", "A=1", "--shell"}, "--env,A=1,--shell,"},
	} {
		if res := runFleetWithInput(t, dir, tc.input, tc.args...); res.err != nil || res.stdout != tc.want {
			t.Errorf("%s: %q, err %v (%s); want %q", name, res.stdout, res.err, res.stderr, tc.want)
		}
	}
	if _, err := exec.LookPath("bash"); err == nil {
		if res := runExecFleet(t, dir, "exec", "box", "--shell", "bash", "[[ a == a ]] && cat <(echo hi)"); res.err != nil || res.stdout != "hi\n" {
			t.Errorf("--shell bash: %q, %v", res.stdout, res.err)
		}
	}

	big := writeLocalScript(t, "big.sh", strings.Repeat("#", 1<<20+1))
	for name, tc := range map[string]struct {
		input string
		args  []string
		want  string
	}{
		"options inside the command": {"", []string{"exec", "box", "docker", "run", "--env", "A=1", "app"}, "stands inside the remote command"},
		"a flag inside the command":  {"", []string{"exec", "box", "su", "--login", "deploy"}, "stands inside the remote command"},
		"fan-out":                    {"", []string{"exec", "--all", "docker", "--env", "A=1", "app"}, "stands inside the remote command"},
		"--all of the command":       {"", []string{"exec", "box", "docker", "ps", "--all"}, "stands inside the remote command"},
		"an older option":            {"", []string{"exec", "box", "docker", "inspect", "--json", "app"}, "stands inside the remote command"},
		"job run":                    {"", []string{"job", "run", "box", "make", "all", "--name", "x"}, "stands inside the remote command"},
		"no such shell":              {"", []string{"exec", "box", "--shell", "no-such-shell", "echo hi"}, `"no-such-shell" is not installed`},
		"shell with options":         {"", []string{"exec", "box", "--shell", "bash -x", "echo hi"}, "takes one program"},
		"input used twice":           {"x", []string{"exec", "box", "--stdin", "--script", "-"}, "already used by another option"},
		"no script":                  {"", []string{"exec", "box", "--script", filepath.Join(t.TempDir(), "none.sh")}, "none.sh"},
		"a directory":                {"", []string{"exec", "box", "--script", t.TempDir()}, "is not a file"},
		"an empty script":            {" \n", []string{"exec", "box", "--script", "-"}, "is empty"},
		"a program":                  {"\x7fELF\x00\x01", []string{"exec", "box", "--script", "-"}, "is a program"},
		"Windows line endings":       {"#!/bin/sh\r\necho hi\r\n", []string{"exec", "box", "--script", "-"}, "CRLF"},
		"a big script":               {"", []string{"exec", "box", "--script", big}, "larger than 1 MiB"},
		"a bad variable":             {"", []string{"exec", "box", "--env", "A-B=1", "echo hi"}, "A-B"},
		"no variable value":          {"", []string{"exec", "box", "--env", "A", "echo hi"}, "expected NAME=VALUE"},
		"no command":                 {"", []string{"exec", "box"}, "usage: fleet exec"},
	} {
		if res := runFleetWithInput(t, dir, tc.input, tc.args...); res.err == nil || !strings.Contains(res.err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, res.err, tc.want)
		}
	}
}

// #98: a killed command says which signal killed it, in every form of output.
func TestExecReportsTheSignal(t *testing.T) {
	dir := setupRealAgent(t)
	const command = "echo before; kill -TERM $$"
	res := runExecFleet(t, dir, "exec", "box", command)
	if res.err == nil || !strings.Contains(res.err.Error(), "killed by signal 15 (SIGTERM)") || res.stdout != "before\n" {
		t.Fatalf("text: %v, %q", res.err, res.stdout)
	}
	res = runExecFleet(t, dir, "exec", "box", "--json", "--propagate-exit", command)
	var got execJSON
	if err := json.Unmarshal([]byte(res.stdout), &got); err != nil || got.Signal != "SIGTERM" || got.ExitCode != 143 || got.AgentError != "" || res.exitCode != 143 {
		t.Fatalf("json: %+v, %v, exit %d", got, err, res.exitCode)
	}
	if res := runExecFleet(t, dir, "exec", "--all", command); !strings.Contains(res.stdout, "=== box [killed by SIGTERM] ===") {
		t.Fatalf("fan-out: %q", res.stdout)
	}
	if res := runExecFleet(t, dir, "exec", "box", "--json", "exit 3"); strings.Contains(res.stdout, "signal") {
		t.Fatalf("a plain exit has a signal: %s", res.stdout)
	}
}

// The command policy and the guard see what really runs: a script and piped
// input would otherwise be a way around them.
func TestPolicyCoversScriptsAndInput(t *testing.T) {
	dir := setupRealAgent(t)
	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(policy.SetDenyPatterns([]string{"wipe-disk"}), policy.SetConfirmPatterns([]string{"restart-all"})); err != nil {
		t.Fatal(err)
	}
	denied := writeLocalScript(t, "ok.sh", "echo ran\nwipe-disk   now\n")
	confirm := writeLocalScript(t, "ok.sh", "echo ran # restart-all\n")
	for name, tc := range map[string]struct {
		input string
		args  []string
		want  string
	}{
		"exec --script":           {"", []string{"exec", "box", "--script", denied}, "wipe-disk"},
		"exec --script argument":  {"echo ran", []string{"exec", "box", "--script", "-", "--", "wipe-disk"}, "wipe-disk"},
		"exec --stdin":            {"wipe-disk", []string{"exec", "box", "--stdin", "sh -s"}, "wipe-disk"},
		"exec needs --confirm":    {"", []string{"exec", "box", "--script", confirm}, "--confirm"},
		"job run --script":        {"", []string{"job", "run", "box", "--script", denied}, "wipe-disk"},
		"job run needs --confirm": {"", []string{"job", "run", "box", "--script", confirm}, "restart-all"},
		"guard":                   {"iptables -P INPUT DROP", []string{"exec", "box", "--guard", "--stdin", "sh -s"}, "blocked by --guard"},
	} {
		if res := runFleetWithInput(t, dir, tc.input, tc.args...); res.err == nil || !strings.Contains(res.err.Error(), tc.want) || strings.Contains(res.stdout, "ran") {
			t.Errorf("%s: err = %v, stdout %q; want it refused for %q", name, res.err, res.stdout, tc.want)
		}
	}
	if res := runExecFleet(t, dir, "exec", "box", "--confirm", "--script", confirm); res.err != nil || res.stdout != "ran\n" {
		t.Errorf("confirmed script: %q, %v", res.stdout, res.err)
	}
}
