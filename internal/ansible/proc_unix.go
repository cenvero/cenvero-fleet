// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package ansible

import (
	"os"
	"os/exec"
	"syscall"
)

// detach gives a child a session of its own: a Ctrl-C in the terminal reaches
// only fleet, which then stops the run in order, and nothing in the run can
// wait for input from the terminal.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func interrupt(p *os.Process) { _ = p.Signal(syscall.SIGINT) }

func terminate(p *os.Process) { _ = p.Signal(syscall.SIGTERM) }
