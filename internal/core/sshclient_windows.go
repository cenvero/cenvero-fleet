// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"os"
	"time"
)

func stdinFd() int {
	return int(os.Stdin.Fd()) //#nosec G115 -- fd fits in int on all supported platforms
}

// localWindowSize returns the size of the console fleet runs in. Windows knows
// it by the console's output only: asked through standard input it fails, and
// the remote terminal used to stay at 80 columns. CONOUT$ is the console even
// when the output is redirected.
func localWindowSize() windowSize {
	if size := windowSizeOf(os.Stdout, os.Stderr); size != (windowSize{}) {
		return size
	}
	console, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		return windowSize{}
	}
	defer console.Close()
	return windowSizeOf(console)
}

// windowPollInterval is how often the console's size is looked at. Windows has
// no SIGWINCH, and its resize events come with the input, which belongs to the
// remote shell.
const windowPollInterval = 200 * time.Millisecond

// windowChanges delivers a value when it is time to look at the console's size
// again, until stop is called.
func windowChanges() (changed <-chan time.Time, stop func()) {
	ticker := time.NewTicker(windowPollInterval)
	return ticker.C, ticker.Stop
}
