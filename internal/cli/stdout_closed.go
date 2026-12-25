// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"
)

// closedStdoutExitCode is what a shell reports for a program that SIGPIPE
// killed (128+13): the status of `cat file | head` when head leaves early.
const closedStdoutExitCode = 141

// Execute runs the fleet command line and returns the exit status.
func Execute() int { return exitStatus(NewRootCommand().Execute()) }

// exitCodeError is an error that ends fleet with a status of its own.
type exitCodeError struct {
	code int
	err  error
}

func (e exitCodeError) Error() string { return e.err.Error() }
func (e exitCodeError) Unwrap() error { return e.err }

func exitStatus(err error) int {
	var coded exitCodeError
	switch {
	case err == nil:
		return 0
	case stdoutClosed(err):
		return closedStdoutExitCode
	case errors.As(err, &coded):
		return coded.code
	default:
		return 1
	}
}

// stdoutClosed reports whether err is a write to this process's own stdout
// that failed because its reader has gone (`fleet file cat ... | head`). Only
// that ends quietly. The same error from anywhere else, such as a connection
// to a server that broke, is a failure to report, so the failed write has to
// name stdout itself.
//
// On Unix the Go runtime normally ends the process with SIGPIPE before a
// command sees this error. Windows has no such signal, and it says the same
// thing with two codes of its own.
func stdoutClosed(err error) bool {
	var write *fs.PathError
	if !errors.As(err, &write) || write.Op != "write" || write.Path != os.Stdout.Name() {
		return false
	}
	var errno syscall.Errno
	if !errors.As(write.Err, &errno) {
		return false
	}
	if runtime.GOOS == "windows" {
		const errorBrokenPipe, errorNoData = 109, 232
		return errno == errorBrokenPipe || errno == errorNoData
	}
	return errno == syscall.EPIPE
}

// closedStdoutWriter calls stop when stdout's reader has gone, for a command
// that would otherwise work on with nobody reading what it prints. Every other
// write error is left to the caller, as before.
type closedStdoutWriter struct {
	io.Writer
	stop func()
	err  error
}

func (w *closedStdoutWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if stdoutClosed(err) {
		w.err = err
		w.stop()
	}
	return n, err
}

// installClosedStdoutCheck keeps cobra from printing "Error: write
// /dev/stdout: ..." (and the usage) for a command that stopped because nobody
// reads its output any more. Execute turns the error into the exit status.
func installClosedStdoutCheck(c *cobra.Command) {
	if run := c.RunE; run != nil {
		c.RunE = func(cmd *cobra.Command, args []string) error {
			err := run(cmd, args)
			if stdoutClosed(err) {
				cmd.SilenceErrors, cmd.SilenceUsage = true, true
			}
			return err
		}
	}
	for _, sub := range c.Commands() {
		installClosedStdoutCheck(sub)
	}
}
