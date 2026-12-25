// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"bytes"
	"strings"
)

// CapabilityExecInput is advertised by agents that honour the Shell, Login,
// Stdin, Script, ScriptName and ScriptArgs fields of ExecPayload. Older agents
// would ignore them and run something else than was asked for, so a controller
// must not send them there.
const CapabilityExecInput = "exec.input"

const (
	// MaxExecStdinBytes bounds ExecPayload.Stdin: it travels as base64 in one
	// envelope. Larger data goes through the file transfer.
	MaxExecStdinBytes = 8 << 20
	// MaxExecScriptBytes bounds ExecPayload.Script.
	MaxExecScriptBytes = 1 << 20
)

// ScriptInterpreter returns the interpreter a script's first line names
// ("#!/usr/bin/env python3") and, as the kernel does, everything after it as
// one argument. It is nil when there is no such line.
func ScriptInterpreter(script []byte) []string {
	line, ok := bytes.CutPrefix(script, []byte("#!"))
	if !ok {
		return nil
	}
	line, _, _ = bytes.Cut(line, []byte("\n"))
	program, argument, _ := strings.Cut(strings.TrimSpace(string(line)), " ")
	if program == "" {
		return nil
	}
	if argument = strings.TrimSpace(argument); argument != "" {
		return []string{program, argument}
	}
	return []string{program}
}

// ScriptFileName is the name a script's copy gets on the server, which the
// script sees as the end of its $0: name's last element, if it is a plain one.
func ScriptFileName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	if name == "" || len(name) > 64 || strings.Trim(name, ".") == "" || strings.HasPrefix(name, "-") {
		return "script"
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("._-+", r):
		default:
			return "script"
		}
	}
	return name
}
