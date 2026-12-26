// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package tasks

import "os/exec"

func realCommand(command string) *exec.Cmd { return exec.Command("/bin/sh", "-c", command) }
