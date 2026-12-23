// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// typedInputQuiet is how long the terminal has to stay quiet for
// discardTyped to take what was typed before as read.
const typedInputQuiet = 50 * time.Millisecond

// operatorInput is the one reader of standard input of a `fleet ssh`, across
// its reconnects and the host-key question. With a reader per connection, one
// left over from a dropped connection took the next input and lost it. Its
// methods other than close must not be called concurrently.
type operatorInput struct {
	start  sync.Once
	chunks chan []byte // closed when the input ended
	stop   chan struct{}
	rest   []byte // read, not yet delivered
}

func newOperatorInput() *operatorInput {
	return &operatorInput{chunks: make(chan []byte), stop: make(chan struct{})}
}

// read starts the reader when it is first needed. It reads one chunk ahead
// and then waits, so input that arrives while nothing is connected is kept.
func (in *operatorInput) read() <-chan []byte {
	in.start.Do(func() {
		src := os.Stdin
		go func() {
			defer close(in.chunks)
			buf := make([]byte, 32<<10)
			for {
				n, err := src.Read(buf)
				if n > 0 {
					select {
					case in.chunks <- bytes.Clone(buf[:n]):
					case <-in.stop:
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	})
	return in.chunks
}

// close ends the reader once the read it may be waiting in returns.
func (in *operatorInput) close() { close(in.stop) }

// copyTo sends the input to w until the input ends, w fails or done is closed.
// What w did not take is kept for the next connection.
func (in *operatorInput) copyTo(w io.Writer, done <-chan struct{}) {
	chunks := in.read()
	for {
		if len(in.rest) == 0 {
			select {
			case chunk, ok := <-chunks:
				if !ok {
					return
				}
				in.rest = chunk
			case <-done:
				return
			}
		}
		n, err := w.Write(in.rest)
		in.rest = in.rest[n:]
		if err != nil {
			return
		}
	}
}

// discardTyped drops what was typed on a terminal so far, so that it cannot
// answer a question that had not been asked yet. Piped input is kept: it was
// written for the questions to come.
func (in *operatorInput) discardTyped() {
	if !term.IsTerminal(stdinFd()) {
		return
	}
	in.rest = nil
	chunks := in.read()
	for {
		select {
		case _, ok := <-chunks:
			if !ok {
				return
			}
		case <-time.After(typedInputQuiet):
			return
		}
	}
}

// line returns the next line of input, trimmed, or "" when ctx is done first.
func (in *operatorInput) line(ctx context.Context) string {
	chunks := in.read()
	for {
		if line, rest, ok := bytes.Cut(in.rest, []byte("\n")); ok {
			in.rest = rest
			return strings.TrimSpace(string(line))
		}
		select {
		case chunk, ok := <-chunks:
			if !ok {
				line := string(in.rest)
				in.rest = nil
				return strings.TrimSpace(line)
			}
			in.rest = append(in.rest, chunk...)
		case <-ctx.Done():
			return ""
		}
	}
}
