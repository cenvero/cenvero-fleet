// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cenvero/fleet/pkg/proto"
)

// ExecInput is what a command is given besides its text.
type ExecInput struct {
	// Env holds extra environment variables, visible to the whole command.
	Env map[string]string
	// Shell runs the command instead of /bin/sh, and Login makes it a login
	// shell (the user's own, without Shell).
	Shell string
	Login bool
	// Stdin is the command's standard input.
	Stdin []byte
	// Script is run instead of the command, with ScriptArgs.
	Script     []byte
	ScriptName string
	ScriptArgs []string
}

// needs names the first option an agent without proto.CapabilityExecInput
// would ignore, or "" when there is none.
func (in ExecInput) needs() string {
	switch {
	case len(in.Script) > 0:
		return "--script"
	case in.Shell != "":
		return "--shell"
	case in.Login:
		return "--login"
	case len(in.Stdin) > 0:
		return "--stdin"
	}
	return ""
}

// AgentTooOldError is returned, before anything runs, for a request that the
// server's agent would not understand.
type AgentTooOldError struct {
	Server string
	Needs  string
}

func (e *AgentTooOldError) Error() string {
	return fmt.Sprintf("the agent on %s is too old for %s; nothing was run. Update it with `fleet update apply --server %s`", e.Server, e.Needs, e.Server)
}

// RequestNotSent reports that nothing reached the server.
func (e *AgentTooOldError) RequestNotSent() bool { return true }

// requireExecInput fails unless the agent on server takes the options of in.
// An agent whose record does not say so is asked, as it may have been updated.
func (a *App) requireExecInput(ctx context.Context, server *ServerRecord, needs string) error {
	if needs == "" || slices.Contains(server.Capabilities, proto.CapabilityExecInput) {
		return nil
	}
	a.refreshAgentCapabilities(ctx, server)
	if slices.Contains(server.Capabilities, proto.CapabilityExecInput) {
		return nil
	}
	return &AgentTooOldError{Server: server.Name, Needs: needs}
}

// HidesVariables reports whether the agent on a server takes variables apart
// from the command, so that no other user of the server can see them.
func (a *App) HidesVariables(ctx context.Context, serverName string) (bool, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return false, err
	}
	if !slices.Contains(server.Capabilities, proto.CapabilityExecEnv) {
		if err := a.askAgent(ctx, &server); err != nil {
			return false, err
		}
	}
	return slices.Contains(server.Capabilities, proto.CapabilityExecEnv), nil
}

// ExecCommandInputContext runs command, or the script in input, on a server.
// The variables of input.Env reach the whole command: an agent advertising
// proto.CapabilityExecEnv sets them on the process, so the values never appear
// on a command line; older POSIX agents get an `export VAR='value'; ` prefix,
// which the returned delivery says, so the caller can tell the operator. Older
// Windows agents run commands through cmd.exe, where no quoting carries
// arbitrary values safely, so the call is refused. Errors name variables only,
// never values. The choice follows what the agent running now says it supports:
// when the server's record does not list a capability (no hello recorded yet,
// or recorded before an agent update), the agent is asked first.
func (a *App) ExecCommandInputContext(ctx context.Context, serverName, command string, input ExecInput) (proto.ExecResult, ExecEnvDelivery, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return proto.ExecResult{}, ExecEnvNone, err
	}
	if err := a.requireExecInput(ctx, &server, input.needs()); err != nil {
		return proto.ExecResult{}, ExecEnvNone, err
	}
	if len(input.Env) > 0 && !slices.Contains(server.Capabilities, proto.CapabilityExecEnv) {
		a.refreshAgentCapabilities(ctx, &server)
	}
	payload, err := execPayloadWithEnv(server, command, input.Env)
	if err != nil {
		return proto.ExecResult{}, ExecEnvNone, err
	}
	delivery := ExecEnvNone
	switch {
	case len(input.Env) == 0:
	case payload.Env != nil:
		delivery = ExecEnvProcess
	default:
		delivery = ExecEnvShellExport
	}
	payload.Shell, payload.Login, payload.Stdin = input.Shell, input.Login, input.Stdin
	if len(input.Script) > 0 {
		payload.Command = ""
		payload.Script, payload.ScriptName, payload.ScriptArgs = input.Script, input.ScriptName, input.ScriptArgs
	}
	result, err := a.execPayloadContext(ctx, server, payload)
	return result, delivery, err
}

// execShellWords returns the words of a shell command line that start a shell
// for input: its program and options, quoted.
func (in ExecInput) execShellWords() string {
	shell := "sh"
	switch {
	case in.Shell != "":
		shell = shellQuote(in.Shell)
	case in.Login:
		shell = `"${SHELL:-/bin/sh}"` // set by every agent that takes Login
	}
	if in.Login {
		shell += " -l"
	}
	return shell
}

// commandLine returns the shell command line that runs command, or the script
// of in stored at scriptPath on the server.
func (in ExecInput) commandLine(command, scriptPath string) string {
	if len(in.Script) == 0 {
		return in.execShellWords() + " -c " + shellQuote(command)
	}
	words := []string{shellQuote(scriptPath)}
	for _, arg := range in.ScriptArgs {
		words = append(words, shellQuote(arg))
	}
	interpreter := proto.ScriptInterpreter(in.Script)
	if in.Shell != "" || interpreter == nil {
		return in.execShellWords() + " " + strings.Join(words, " ")
	}
	for i := range interpreter {
		interpreter[i] = shellQuote(interpreter[i])
	}
	line := strings.Join(append(interpreter, words...), " ")
	if in.Login {
		// The login shell reads the profile, then becomes the interpreter.
		return in.execShellWords() + ` -c 'exec "$@"' sh ` + line
	}
	return line
}
