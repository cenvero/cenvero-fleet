// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package webui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// termSupported reports whether this controller can host terminals.
const termSupported = true

type unixPTY struct {
	f   *os.File
	cmd *exec.Cmd
}

func (p unixPTY) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p unixPTY) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p unixPTY) Close() error                { return p.f.Close() }

// Resize sets the window size; the kernel then sends SIGWINCH to the
// session's foreground process (fleet ssh), which forwards it to the server.
func (p unixPTY) Resize(cols, rows int) error {
	return pty.Setsize(p.f, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}) // #nosec G115 -- clamped to termMaxDimension
}

func (p unixPTY) Wait() (int, error) {
	err := p.cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// startTermPTY starts cmd, which was made with ctx, under a new terminal.
func startTermPTY(_ context.Context, cmd *exec.Cmd, cols, rows int) (termPTY, error) {
	// `fleet ssh` takes SIGTERM as the operator leaving and ends the remote
	// shell; a SIGKILL would look to the agent like a dropped connection and
	// leave the shell running for the reconnect grace. os/exec kills the child
	// if it is still there termStopDelay later.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = termStopDelay
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}) // #nosec G115 -- clamped to termMaxDimension
	if err != nil {
		return nil, err
	}
	return unixPTY{f: f, cmd: cmd}, nil
}
