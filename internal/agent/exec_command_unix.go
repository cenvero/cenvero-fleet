// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/sys/unix"
)

// baseExecEnvironment is the agent's own environment with the variables that
// say who the user is, as sshd sets them. A systemd service has no HOME, and
// without one git, npm, pm2 and many others fail or write to odd places.
func baseExecEnvironment() []string {
	env := os.Environ()
	set := func(name, value string) {
		if value != "" && os.Getenv(name) == "" {
			env = append(env, name+"="+value)
		}
	}
	if u, err := user.Current(); err == nil {
		set("HOME", u.HomeDir)
		set("USER", u.Username)
		set("LOGNAME", u.Username)
	}
	set("SHELL", execLoginShell())
	return env
}

// execLoginShell is the user's login shell, or /bin/sh for a service account
// whose login shell only refuses logins.
func execLoginShell() string {
	shell := userShell()
	switch filepath.Base(shell) {
	case "nologin", "false", "true", "sync":
		return "/bin/sh"
	}
	return shell
}

// prepareExec prepares the process for an exec request. remove deletes the
// copy of the script; call it once the process has ended.
func prepareExec(payload proto.ExecPayload) (cmd *exec.Cmd, remove func(), err error) {
	remove = func() {}
	shell := "/bin/sh"
	switch {
	case payload.Shell != "":
		if strings.Contains(payload.Shell, "/") && !filepath.IsAbs(payload.Shell) {
			return nil, remove, &RPCError{Code: "bad_payload", Message: fmt.Sprintf("the shell %q must be a program name or an absolute path", payload.Shell)}
		}
		if shell, err = findProgram(payload.Shell); err != nil {
			return nil, remove, err
		}
	case payload.Login:
		shell = execLoginShell()
	}
	var options []string
	if payload.Login {
		options = []string{"-l"}
	}
	if len(payload.Script) == 0 {
		return exec.Command(shell, append(options, "-c", payload.Command)...), remove, nil // #nosec G204 -- authenticated shell.exec RPC intentionally executes the operator command
	}

	interpreter := proto.ScriptInterpreter(payload.Script)
	if interpreter != nil && payload.Shell == "" {
		if interpreter[0], err = findProgram(interpreter[0]); err != nil {
			return nil, remove, err
		}
	}
	dir, err := os.MkdirTemp("", "fleet-exec-") // mode 0700
	if err != nil {
		return nil, remove, fmt.Errorf("store the script: %w", err)
	}
	remove = func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, proto.ScriptFileName(payload.ScriptName))
	if err := os.WriteFile(path, payload.Script, 0o700); err != nil { // #nosec G306 -- a script, in a directory only this user can enter
		remove()
		return nil, func() {}, fmt.Errorf("store the script: %w", err)
	}
	script := append([]string{path}, payload.ScriptArgs...)
	// The interpreter is given the file, rather than the file being run, so
	// that a temporary directory mounted noexec does not matter.
	switch {
	case payload.Shell != "" || interpreter == nil:
		return exec.Command(shell, append(options, script...)...), remove, nil // #nosec G204 -- as above
	case payload.Login:
		// The login shell reads the profile, then becomes the interpreter.
		args := append([]string{"-l", "-c", `exec "$@"`, "sh"}, interpreter...)
		return exec.Command(shell, append(args, script...)...), remove, nil // #nosec G204 -- as above
	default:
		return exec.Command(interpreter[0], append(interpreter[1:], script...)...), remove, nil // #nosec G204 -- as above
	}
}

func findProgram(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		reason := "is not installed on this server"
		if !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
			reason = "cannot be run on this server"
		}
		return "", &RPCError{Code: "program_not_found", Message: fmt.Sprintf("%q %s", name, reason)}
	}
	return path, nil
}

// signalExit returns the exit code and name for a command that a signal
// ended: 128 plus the signal's number, as a shell reports it.
func signalExit(state *os.ProcessState) (code int, name string, ok bool) {
	status, isWait := state.Sys().(syscall.WaitStatus)
	if !isWait || !status.Signaled() {
		return 0, "", false
	}
	sig := status.Signal()
	if name = unix.SignalName(sig); name == "" {
		name = fmt.Sprintf("signal %d", int(sig))
	}
	return 128 + int(sig), name, true
}
