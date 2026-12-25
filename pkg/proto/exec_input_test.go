// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"slices"
	"testing"
)

func TestScriptInterpreter(t *testing.T) {
	t.Parallel()
	for script, want := range map[string][]string{
		"":                               nil,
		"echo hi\n#!/bin/sh":             nil,
		"#!\necho":                       nil,
		"#!/bin/bash":                    {"/bin/bash"},
		"#! /bin/bash -eu \necho":        {"/bin/bash", "-eu"},
		"#!/usr/bin/env -S python3 -u\n": {"/usr/bin/env", "-S python3 -u"},
	} {
		if got := ScriptInterpreter([]byte(script)); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", script, got, want)
		}
	}
}

func TestScriptFileName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"deploy.sh": "deploy.sh", "/a/b/run-1_x.py": "run-1_x.py", `C:\Users\me\up.sh`: "up.sh",
		"": "script", "..": "script", "a/": "script", "-rf": "script", "a b.sh": "script", "x\ny": "script",
	} {
		if got := ScriptFileName(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}
