// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

func runExecForTest(t *testing.T, payload proto.ExecPayload) proto.ExecResult {
	t.Helper()
	result, err := runShellExec(context.Background(), payload)
	if err != nil {
		t.Fatalf("%+v: %v", payload, err)
	}
	return result
}

// #98: a systemd service has no HOME, and commands ran without one.
func TestExecKnowsItsUser(t *testing.T) {
	for _, name := range []string{"HOME", "USER", "LOGNAME", "SHELL"} {
		t.Setenv(name, "")
	}
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	got := runExecForTest(t, proto.ExecPayload{Command: `printf '%s|%s|%s|' "$HOME" "$USER" "$LOGNAME"; test -n "$SHELL" && test -x "$SHELL" && echo shell`})
	if want := u.HomeDir + "|" + u.Username + "|" + u.Username + "|shell\n"; got.Stdout != want {
		t.Fatalf("environment = %q, want %q", got.Stdout, want)
	}
	// What the agent was started with, or the controller asks for, wins.
	t.Setenv("HOME", "/somewhere")
	if got := runExecForTest(t, proto.ExecPayload{Command: `echo "$HOME"`}); got.Stdout != "/somewhere\n" {
		t.Fatalf("HOME = %q", got.Stdout)
	}
	if got := runExecForTest(t, proto.ExecPayload{Command: `echo "$HOME"`, Env: map[string]string{"HOME": "/asked"}}); got.Stdout != "/asked\n" {
		t.Fatalf("HOME = %q", got.Stdout)
	}
	if !slices.Contains(DetectCapabilities(), proto.CapabilityExecInput) {
		t.Fatal("the agent does not advertise " + proto.CapabilityExecInput)
	}
}

// #98: a command whose shell was killed said "exit status -1" and no more.
func TestExecNamesTheSignal(t *testing.T) {
	t.Parallel()
	got := runExecForTest(t, proto.ExecPayload{Command: "echo before; kill -TERM $$; echo after"})
	if got.ExitCode != 143 || got.Signal != "SIGTERM" || got.TimedOut || got.Stdout != "before\n" {
		t.Fatalf("result = %+v, want exit 143, SIGTERM", got)
	}
	if got := runExecForTest(t, proto.ExecPayload{Command: "exit 143"}); got.ExitCode != 143 || got.Signal != "" {
		t.Fatalf("a plain exit 143 = %+v, want no signal", got)
	}
}

func TestExecShellLoginAndStdin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("FROM_PROFILE=yes; export FROM_PROFILE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runExecForTest(t, proto.ExecPayload{Command: "cat; echo end", Stdin: []byte("one\ntwo\n")}); got.Stdout != "one\ntwo\nend\n" {
		t.Fatalf("stdin: %+v", got)
	}
	// A command that does not read its input is no failure.
	if got := runExecForTest(t, proto.ExecPayload{Command: "true", Stdin: []byte(strings.Repeat("x", 1<<20))}); got.ExitCode != 0 {
		t.Fatalf("unread stdin: %+v", got)
	}
	if got := runExecForTest(t, proto.ExecPayload{Command: "cat"}); got.Stdout != "" {
		t.Fatalf("no stdin: %+v", got)
	}
	if got := runExecForTest(t, proto.ExecPayload{Shell: "sh", Login: true, Command: `echo "$FROM_PROFILE"`}); got.Stdout != "yes\n" {
		t.Fatalf("a login shell did not read the profile: %+v", got)
	}
	if got := runExecForTest(t, proto.ExecPayload{Shell: "sh", Command: `echo "$FROM_PROFILE"`}); got.Stdout != "\n" {
		t.Fatalf("a plain shell read the profile: %+v", got)
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		for _, shell := range []string{"bash", bash} {
			if got := runExecForTest(t, proto.ExecPayload{Shell: shell, Command: `[[ a == a ]] && cat <(echo hi)`}); got.Stdout != "hi\n" {
				t.Fatalf("%s: %+v", shell, got)
			}
		}
	}
	for _, shell := range []string{"no-such-shell", "/no/such/shell", "./sh"} {
		if _, err := runShellExec(context.Background(), proto.ExecPayload{Shell: shell, Command: "echo ran"}); err == nil || !strings.Contains(err.Error(), shell) {
			t.Fatalf("shell %q: err = %v, want an error that names it", shell, err)
		}
	}
}

func TestExecScript(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("FROM_PROFILE=yes; export FROM_PROFILE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	show := `printf '%s,' "${0##*/}" "$@"; { ls -ld "$0"; ls -ld "$(dirname "$0")"; } | cut -c1-10 | tr '\n' ','; cat`
	for name, tc := range map[string]struct {
		payload proto.ExecPayload
		want    string
	}{
		"plain": {proto.ExecPayload{Script: []byte(show), ScriptName: "deploy.sh", ScriptArgs: []string{"a b", "$HOME"}, Stdin: []byte("in")},
			"deploy.sh,a b,$HOME,-rwx------,drwx------,in"},
		"interpreter": {proto.ExecPayload{Script: []byte("#!/usr/bin/env sh\n" + show), ScriptName: "../../etc/x y"},
			"script,-rwx------,drwx------,"},
		"interpreter with an argument": {proto.ExecPayload{Script: []byte("#!/bin/sh -e\nfalse\necho not reached")}, ""},
		"interpreter and login":        {proto.ExecPayload{Script: []byte("#!/bin/sh\necho $FROM_PROFILE $1"), Login: true, ScriptArgs: []string{"x"}}, ""},
		"shell and login":              {proto.ExecPayload{Script: []byte("echo $FROM_PROFILE $1"), Shell: "sh", Login: true, ScriptArgs: []string{"x"}}, "yes x\n"},
	} {
		got := runExecForTest(t, tc.payload)
		if name == "interpreter and login" {
			// The user's own login shell reads the profile; not every one reads
			// ~/.profile, but each passes the arguments on.
			if !strings.HasSuffix(got.Stdout, "x\n") {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if got.Stdout != tc.want {
			t.Errorf("%s: %+v, want %q", name, got, tc.want)
		}
	}
	if _, err := runShellExec(context.Background(), proto.ExecPayload{Script: []byte("#!/opt/none/python9\n")}); err == nil || !strings.Contains(err.Error(), "/opt/none/python9") {
		t.Errorf("missing interpreter: %v", err)
	}
	// A script that is killed leaves nothing behind either.
	ctx, cancel := context.WithCancel(context.Background())
	started := filepath.Join(home, "started")
	go func() {
		defer cancel()
		waitForFile(started)
	}()
	_, _ = runShellExec(ctx, proto.ExecPayload{Script: []byte(`echo up > "$1"; exec sleep 600`), ScriptArgs: []string{started}})
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Fatalf("left in the temporary directory: %v, %v", left, err)
	}
}
