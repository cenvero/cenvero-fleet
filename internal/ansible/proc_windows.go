// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package ansible

import (
	"os"
	"os/exec"
)

// Ansible does not run on Windows; Start refuses before any of this is used.

func detach(*exec.Cmd) {}

func interrupt(p *os.Process) { _ = p.Kill() }

func terminate(p *os.Process) { _ = p.Kill() }
