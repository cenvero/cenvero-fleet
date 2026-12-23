// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"io"
	"time"
)

// pipeDrainTimeout bounds how long Pipe lets b take what is left of a's data
// once a is gone.
const pipeDrainTimeout = 10 * time.Second

// Pipe copies between a and b in both directions and returns, with both
// closed, once both directions have ended. The end of one direction is passed
// on as a half-close (CloseWrite, which TCP connections and SSH channels
// have), so a peer that sends its request, closes its write side and waits
// still gets the answer.
//
// A closed SSH channel reads like a half-closed one. gone, when not nil, is
// closed when a is closed for good, so that b is not kept open for a peer that
// has left.
func Pipe(a, b io.ReadWriteCloser, gone <-chan struct{}) {
	closeBoth := func() {
		_ = a.Close()
		_ = b.Close()
	}
	forward := func(dst, src io.ReadWriteCloser) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			w := &pipeWriter{w: dst}
			_, err := io.Copy(w, src)
			half, ok := dst.(interface{ CloseWrite() error })
			switch {
			case w.failed:
				// dst takes nothing more, but what it sent before may still be
				// on its way to src; that direction ends by itself.
			case err != nil || !ok:
				closeBoth()
			default:
				_ = half.CloseWrite()
			}
		}()
		return done
	}
	aToB, bToA := forward(b, a), forward(a, b)
	select {
	case <-aToB:
		select {
		case <-bToA:
		case <-gone:
		}
	case <-gone:
		drain := time.NewTimer(pipeDrainTimeout)
		defer drain.Stop()
		select {
		case <-aToB:
		case <-drain.C:
		}
	}
	closeBoth()
	<-aToB
	<-bToA
}

// pipeWriter notes that a copy ended because the destination failed, not the
// source.
type pipeWriter struct {
	w      io.Writer
	failed bool
}

func (p *pipeWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.failed = p.failed || err != nil
	return n, err
}
