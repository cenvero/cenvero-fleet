// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// windowSize is a terminal's size in character cells. The zero value means
// that it is not known.
type windowSize struct{ cols, rows uint32 }

// windowChangePayload is the SSH "window-change" channel request (RFC 4254 §6.7).
type windowChangePayload struct {
	Columns uint32
	Rows    uint32
	Width   uint32
	Height  uint32
}

// windowSizeOf returns the size of the first of files that is a terminal which
// tells it.
func windowSizeOf(files ...*os.File) windowSize {
	for _, f := range files {
		if f == nil {
			continue
		}
		w, h, err := term.GetSize(int(f.Fd())) //#nosec G115 -- fd fits in int on all supported platforms
		if err == nil && w > 0 && h > 0 {
			return windowSize{cols: clampSSHDimension(w), rows: clampSSHDimension(h)}
		}
	}
	return windowSize{}
}

// watchWindowResize keeps the remote terminal at the size read returns, from
// size, which it was opened with, until done closes. It looks at once, because
// the window may have changed while the session was being set up, and then
// after every value of changed.
func watchWindowResize[T any](channel ssh.Channel, size windowSize, read func() windowSize, changed <-chan T, done <-chan struct{}) {
	for {
		if now := read(); now != (windowSize{}) && now != size {
			size = now
			_, _ = channel.SendRequest("window-change", false, ssh.Marshal(windowChangePayload{Columns: now.cols, Rows: now.rows}))
		}
		select {
		case <-done:
			return
		case <-changed:
		}
	}
}
