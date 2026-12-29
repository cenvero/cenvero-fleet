// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package execwire carries one running command (its input, output, error
// output and result) over a local connection between two fleet processes. Each
// message is a type byte, a 4-byte big-endian length and that much data.
//
// The side that has the command calls Serve, the side that wants it calls Run.
// Input is sent only against credit, so Serve can always read, and so notices
// at once when the other side has gone, even while the command does not take
// its input.
package execwire

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

type kind byte

const (
	kindStdin kind = iota + 1
	kindStdinEnd
	kindCredit // 4 bytes: how much more input may be sent
	kindStarted
	kindStdout
	kindStderr
	kindExit  // 4 bytes: the exit code
	kindError // an Error as JSON
)

const (
	maxData = 64 << 10
	// inputWindow is how much input may be on its way.
	inputWindow = 1 << 20
)

// Codes of an Error. With every code but CodeLost the command did not run.
const (
	CodeUnreachable = "unreachable" // no connection to the server
	CodeRefused     = "refused"     // the server, or this fleet, will not run it
	CodeTooOld      = "too_old"     // the server's agent cannot
	CodeLost        = "lost"        // the connection ended while it ran
)

// Error is why there is no exit code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// RequestNotSent reports that the command did not run.
func (e *Error) RequestNotSent() bool { return e.Code != CodeLost }

// Stdio is the near end of a command.
type Stdio struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Started        func() // called once the command has started; may be nil
}

type sender struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *sender) send(k kind, data []byte) error {
	buf := make([]byte, 5+len(data))
	buf[0] = byte(k)
	binary.BigEndian.PutUint32(buf[1:], uint32(len(data))) // #nosec G115 -- at most maxData
	copy(buf[5:], data)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.w.Write(buf)
	return err
}

func (s *sender) sendNumber(k kind, n uint32) error {
	return s.send(k, binary.BigEndian.AppendUint32(nil, n))
}

// output is a sender's io.Writer for one kind.
type output struct {
	to   *sender
	kind kind
}

func (o output) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), maxData)
		if err := o.to.send(o.kind, p[:n]); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

type receiver struct {
	r   io.Reader
	buf []byte
}

// next returns the next message; its data is valid until the following call.
func (r *receiver) next() (kind, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r.r, header[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(header[1:])
	if n > maxData {
		return 0, nil, fmt.Errorf("message of %d bytes is too long", n)
	}
	if r.buf == nil {
		r.buf = make([]byte, maxData)
	}
	data := r.buf[:n]
	if _, err := io.ReadFull(r.r, data); err != nil {
		return 0, nil, err
	}
	return kind(header[0]), data, nil
}

func number(data []byte) (uint32, bool) {
	if len(data) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(data), true
}

// input is the command's input on the serving side.
type input struct {
	mu     sync.Mutex
	ready  *sync.Cond
	data   []byte
	ended  bool
	credit func(uint32)
}

func newInput(credit func(uint32)) *input {
	in := &input{credit: credit}
	in.ready = sync.NewCond(&in.mu)
	return in
}

func (in *input) add(p []byte) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.ended || len(in.data)+len(p) > inputWindow {
		return false // the peer ignores its credit, or goes on after the end
	}
	in.data = append(in.data, p...)
	in.ready.Signal()
	return true
}

func (in *input) end() {
	in.mu.Lock()
	in.ended = true
	in.mu.Unlock()
	in.ready.Broadcast()
}

func (in *input) Read(p []byte) (int, error) {
	in.mu.Lock()
	for len(in.data) == 0 && !in.ended {
		in.ready.Wait()
	}
	n := copy(p, in.data)
	in.data = in.data[n:]
	if len(in.data) == 0 {
		in.data = nil
	}
	in.mu.Unlock()
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	in.credit(uint32(n)) // #nosec G115 -- at most inputWindow
	return n, nil
}

// hangUpWait is how long Serve waits for the peer to hang up; tests shorten it.
var hangUpWait = 5 * time.Second

// Serve runs a command for the peer behind r and w, and returns run's result
// once the peer has been told. run's context ends when the peer goes away.
//
// A command may end while its input is still on the way. Whoever closes a TCP
// connection with something unread in it resets it, and the peer loses what it has
// not read yet: the last output and the exit code. So Serve takes what still comes
// until the peer hangs up, as Run's callers do once they have the code.
func Serve(ctx context.Context, r io.Reader, w io.Writer, run func(context.Context, Stdio) (int, error)) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &sender{w: w}
	in := newInput(func(n uint32) { _ = out.sendNumber(kindCredit, n) })
	defer in.end()
	gone := make(chan struct{}) // the peer has hung up
	go func() {
		defer close(gone)
		defer cancel()
		defer in.end()
		messages := receiver{r: r}
		for {
			k, data, err := messages.next()
			if err != nil {
				return
			}
			switch k {
			case kindStdin:
				if !in.add(data) {
					return
				}
			case kindStdinEnd:
				in.end()
			}
		}
	}()
	if err := out.sendNumber(kindCredit, inputWindow); err != nil {
		return 0, err
	}
	code, err := run(ctx, Stdio{
		Stdin:   in,
		Stdout:  output{out, kindStdout},
		Stderr:  output{out, kindStderr},
		Started: func() { _ = out.send(kindStarted, nil) },
	})
	if err != nil {
		var failure *Error
		if !errors.As(err, &failure) {
			failure = &Error{Code: CodeLost, Message: err.Error()}
		}
		if data, jsonErr := json.Marshal(failure); jsonErr == nil && len(data) <= maxData {
			_ = out.send(kindError, data)
		}
	} else {
		_ = out.sendNumber(kindExit, uint32(code)) // #nosec G115 -- an exit code
	}
	limit := time.NewTimer(hangUpWait)
	defer limit.Stop()
	select {
	case <-gone:
	case <-ctx.Done():
	case <-limit.C:
	}
	return code, err
}

// credits counts the input Run may still send.
type credits struct {
	mu    sync.Mutex
	more  *sync.Cond
	n     int
	ended bool
}

// take waits for credit and takes up to limit of it; 0 means that the command
// is over.
func (c *credits) take(limit int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.n == 0 && !c.ended {
		c.more.Wait()
	}
	if c.ended {
		return 0
	}
	n := min(c.n, limit)
	c.n -= n
	return n
}

func (c *credits) give(n int) {
	c.mu.Lock()
	c.n += n
	c.mu.Unlock()
	c.more.Signal()
}

func (c *credits) end() {
	c.mu.Lock()
	c.ended = true
	c.mu.Unlock()
	c.more.Broadcast()
}

// Run connects stdio to the command that the peer behind r and w serves, and
// returns the command's exit code, or an *Error. It does not wait for the
// reading of stdio.Stdin to end.
func Run(r io.Reader, w io.Writer, stdio Stdio) (int, error) {
	out := &sender{w: w}
	window := &credits{}
	window.more = sync.NewCond(&window.mu)
	defer window.end()
	go sendInput(out, window, stdio.Stdin)

	messages := receiver{r: r}
	for {
		k, data, err := messages.next()
		if err != nil {
			return 0, &Error{Code: CodeLost, Message: "fleet ended while the command was running"}
		}
		switch k {
		case kindCredit:
			if n, ok := number(data); ok {
				window.give(int(n))
			}
		case kindStarted:
			if stdio.Started != nil {
				stdio.Started()
			}
		case kindStdout:
			_, err = stdio.Stdout.Write(data)
		case kindStderr:
			_, err = stdio.Stderr.Write(data)
		case kindExit:
			if n, ok := number(data); ok {
				return int(n), nil
			}
		case kindError:
			failure := &Error{}
			if json.Unmarshal(data, failure) != nil {
				failure = &Error{Code: CodeLost, Message: "unreadable error"}
			}
			return 0, failure
		}
		if err != nil {
			return 0, &Error{Code: CodeLost, Message: "the command's output could not be written: " + err.Error()}
		}
	}
}

func sendInput(out *sender, window *credits, stdin io.Reader) {
	buf := make([]byte, maxData)
	for stdin != nil {
		n, err := stdin.Read(buf)
		for data := buf[:n]; len(data) > 0; {
			allowed := window.take(len(data))
			if allowed == 0 || out.send(kindStdin, data[:allowed]) != nil {
				return
			}
			data = data[allowed:]
		}
		if err != nil {
			break
		}
		if n == 0 {
			time.Sleep(time.Millisecond) // a reader that returns nothing, nil
		}
	}
	_ = out.send(kindStdinEnd, nil)
}
