// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"os"
	"os/signal"
	"syscall"
)

func stdinFd() int {
	return int(os.Stdin.Fd()) //#nosec G115 -- fd fits in int on all supported platforms
}

// localWindowSize returns the size of the terminal fleet runs in.
func localWindowSize() windowSize { return windowSizeOf(os.Stdin, os.Stdout, os.Stderr) }

// windowChanges delivers a value when the terminal may have changed its size,
// until stop is called.
func windowChanges() (changed <-chan os.Signal, stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	return ch, func() { signal.Stop(ch) }
}
