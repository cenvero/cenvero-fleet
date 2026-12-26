// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"os"
	"os/exec"
	"syscall"
)

// realCommand runs a command the way the agent does.
func realCommand(command string) *exec.Cmd {
	cmd := exec.Command(os.Getenv("ComSpec"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}
	return cmd
}
