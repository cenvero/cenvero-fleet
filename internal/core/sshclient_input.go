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

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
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
	rest   []byte // read, not yet sent
	// counted is set once the agent has said how much input the shell got.
	// sent is then the position in the shell's input up to which it has been
	// sent, and log the end of that which the agent has not confirmed.
	counted bool
	sent    uint64
	log     []byte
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

// askPosition asks the agent how much input the shell has been given. It
// reports false when the agent does not count, and an error when the
// connection has ended.
type askPosition func() (transport.ShellInputPosition, bool, error)

// inputAnswerTimeout bounds the wait for the answer of an agent that has
// refused the question, which sends its answer first.
const inputAnswerTimeout = 5 * time.Second

// askInputPosition is askPosition over a shell channel. positions delivers the
// ShellInputRequests of the agent, until ended is closed.
func askInputPosition(channel ssh.Channel, positions <-chan transport.ShellInputPosition, ended <-chan struct{}) askPosition {
	return func() (transport.ShellInputPosition, bool, error) {
		select {
		case <-positions: // left over from a question given up on
		default:
		}
		accepted, err := channel.SendRequest(transport.ShellInputRequest, true, nil)
		if err != nil || accepted {
			return transport.ShellInputPosition{}, false, err
		}
		timer := time.NewTimer(inputAnswerTimeout)
		defer timer.Stop()
		select {
		case pos := <-positions:
			return pos, true, nil
		case <-timer.C:
			return transport.ShellInputPosition{}, false, nil
		case <-ended:
			return transport.ShellInputPosition{}, false, io.EOF
		}
	}
}

// maxUnconfirmedInput bounds the input kept because the shell may not have got
// it. At that point the agent is asked before more is sent.
const maxUnconfirmedInput = 256 << 10

// inputAskAgain is the pause before an agent that was busy is asked again.
const inputAskAgain = 20 * time.Millisecond

// connect prepares the input for a new connection: what was sent on the last
// one and never reached the shell is sent again, before anything newer.
//
// A connection that has died still takes input for a while, up to half a
// minute until the keepalive notices, and TCP does not say what arrived.
// Sending all of it again could run a command twice, so the agent, which
// counts, decides. With one that does not count only what no connection took
// is kept. It reports false when the connection has ended.
func (in *operatorInput) connect(ask askPosition, done <-chan struct{}) bool {
	for {
		pos, ok, err := ask()
		switch {
		case err != nil:
			return false
		case !ok:
			in.log, in.counted = nil, false // an agent that does not count
			return true
		case pos.Known:
			in.resumeFrom(pos)
			return true
		}
		if !pause(inputAskAgain, done) {
			return false
		}
	}
}

func (in *operatorInput) resumeFrom(pos transport.ShellInputPosition) {
	// In a new shell the old one's input has no place: it may have run.
	if pos.Resumed {
		in.rest = append(bytes.Clone(in.unreceived(pos.Received)), in.rest...)
	}
	in.sent, in.log, in.counted = pos.Received, nil, true
}

// unreceived returns the sent input from position received on.
func (in *operatorInput) unreceived(received uint64) []byte {
	from := in.sent - uint64(len(in.log))
	if received < from || received > in.sent {
		return nil // not a position in this input
	}
	return in.log[received-from:]
}

// confirm waits until the agent has received enough of the sent input to send
// more. It reports false when the connection has ended.
func (in *operatorInput) confirm(ask askPosition, done <-chan struct{}) bool {
	for {
		pos, ok, err := ask()
		if err != nil {
			return false
		}
		if !ok {
			in.log, in.counted = nil, false
			return true
		}
		if pos.Known {
			if in.log = bytes.Clone(in.unreceived(pos.Received)); len(in.log) < maxUnconfirmedInput {
				return true
			}
		}
		if !pause(inputAskAgain, done) {
			return false
		}
	}
}

// pause waits for d, or returns false when done is closed first.
func pause(d time.Duration, done <-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-done:
		return false
	}
}

// copyTo sends the input to w until the input ends, w fails or done is closed.
// What w did not take, and what the shell may not have got (see connect), is
// kept for the next connection.
func (in *operatorInput) copyTo(w io.Writer, ask askPosition, done <-chan struct{}) {
	if !in.connect(ask, done) {
		return
	}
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
		n, err := w.Write(in.rest[:min(len(in.rest), maxUnconfirmedInput/2)])
		if in.counted {
			in.log = append(in.log, in.rest[:n]...)
			in.sent += uint64(n) // #nosec G115 -- a write returns 0 or more
		}
		in.rest = in.rest[n:]
		if err != nil {
			return
		}
		if len(in.log) >= maxUnconfirmedInput && !in.confirm(ask, done) {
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
