// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// fakeChannel is an ssh.Channel whose writes and reads can be made to fail.
type fakeChannel struct {
	writeErr error
	written  int
}

func (c *fakeChannel) Read([]byte) (int, error) { return 0, io.EOF }
func (c *fakeChannel) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	c.written += len(p)
	return len(p), nil
}
func (c *fakeChannel) Close() error                                   { return nil }
func (c *fakeChannel) CloseWrite() error                              { return nil }
func (c *fakeChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c *fakeChannel) Stderr() io.ReadWriter                          { return nil }

var _ ssh.Channel = (*fakeChannel)(nil)

// A call that fails before its request is written certainly did not run and
// may be retried; one that fails after the request went out (the connection
// dropped while waiting for the reply) may have run and must not be.
func TestRequestNotSentClassifiesCallFailures(t *testing.T) {
	env := proto.Envelope{Action: "shell.exec", Payload: proto.ExecPayload{Command: "true"}}

	unsent := &Session{Channel: &fakeChannel{writeErr: errors.New("broken pipe")}}
	if _, err := unsent.Call(context.Background(), env); err == nil || !RequestNotSent(err) {
		t.Fatalf("a failed write: err = %v, RequestNotSent = %v; want true", err, RequestNotSent(err))
	}

	sentCh := &fakeChannel{}
	sent := &Session{Channel: sentCh}
	if _, err := sent.Call(context.Background(), env); err == nil || RequestNotSent(err) {
		t.Fatalf("EOF after the request was written: err = %v, RequestNotSent = %v; want false", err, RequestNotSent(err))
	}
	if sentCh.written == 0 {
		t.Fatal("the request was not written")
	}

	if RequestNotSent(errors.New("plain")) || !RequestNotSent(NotSent(errors.New("dial failed"))) || NotSent(nil) != nil {
		t.Fatal("NotSent / RequestNotSent do not round-trip")
	}
	var closed *Session
	if _, err := closed.Call(context.Background(), env); !RequestNotSent(err) {
		t.Fatalf("a call on no session: %v, want not sent", err)
	}
}

// stallChannel is an ssh.Channel that models an agent that stops granting
// window: writes numbered stallFrom and later block until the channel is
// closed (as ssh.Channel.Write does while it waits for window). Reads block
// until the channel is closed.
type stallChannel struct {
	mu        sync.Mutex
	writes    int
	stallFrom int
	wrote     chan struct{} // one value per write that went through
	stalled   chan struct{} // one value per write that is blocked
	closed    chan struct{}
	closeOnce sync.Once
}

func newStallChannel(stallFrom int) *stallChannel {
	return &stallChannel{
		stallFrom: stallFrom,
		wrote:     make(chan struct{}, 16),
		stalled:   make(chan struct{}, 16),
		closed:    make(chan struct{}),
	}
}

func (c *stallChannel) Write(p []byte) (int, error) {
	c.mu.Lock()
	n := c.writes
	c.writes++
	c.mu.Unlock()
	if n >= c.stallFrom {
		c.stalled <- struct{}{}
		<-c.closed
		return 0, io.EOF
	}
	c.wrote <- struct{}{}
	return len(p), nil
}

func (c *stallChannel) Read([]byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}

func (c *stallChannel) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}
func (c *stallChannel) CloseWrite() error                              { return nil }
func (c *stallChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c *stallChannel) Stderr() io.ReadWriter                          { return nil }

// callResult runs Call on its own goroutine.
func callAsync(s *Session, ctx context.Context, env proto.Envelope) <-chan error {
	out := make(chan error, 1)
	go func() {
		_, err := s.Call(ctx, env)
		out <- err
	}()
	return out
}

// waitErr waits for a Call that must return; the bound only turns a hang into
// a failure.
func waitErr(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: Call is still blocked long after its context ended", what)
		return nil
	}
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// FND-0076: a request write the agent never accepts (it grants no window)
// must not hold Call past the caller's context, and a caller queued behind
// that call must give up on its own context too.
func TestCallGivesUpOnAWriteTheAgentNeverAccepts(t *testing.T) {
	ch := newStallChannel(0)
	s := &Session{Channel: ch}
	env := proto.Envelope{Action: "service.list"}

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	first := callAsync(s, firstCtx, env)
	waitSignal(t, ch.stalled, "the first request write to stall")

	// Queued behind the stuck call: gives up as "not sent", and the session
	// it never touched is still usable as far as this caller is concerned.
	queuedCtx, cancelQueued := context.WithCancel(context.Background())
	queued := callAsync(s, queuedCtx, env)
	cancelQueued()
	err := waitErr(t, queued, "queued caller")
	if !errors.Is(err, context.Canceled) || !RequestNotSent(err) || !SessionUsableAfterError(err) {
		t.Fatalf("queued caller: err = %v (not sent %v, usable %v); want a cancelled, not-sent, untouched failure",
			err, RequestNotSent(err), SessionUsableAfterError(err))
	}

	cancelFirst()
	err = waitErr(t, first, "stuck caller")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stuck caller: err = %v, want context.Canceled", err)
	}
	// Part of the frame may have gone out: never "not sent", never reusable.
	if RequestNotSent(err) || SessionUsableAfterError(err) {
		t.Fatalf("stuck caller: not sent %v, usable %v; want false, false", RequestNotSent(err), SessionUsableAfterError(err))
	}
	waitSignal(t, ch.closed, "the abandoned channel to be closed")

	// The session is given up: later calls fail at once without writing.
	if _, err := s.Call(context.Background(), env); !RequestNotSent(err) || SessionUsableAfterError(err) {
		t.Fatalf("call on an abandoned session: %v (not sent %v, usable %v)", err, RequestNotSent(err), SessionUsableAfterError(err))
	}
}

// FND-0076: once the caller's context ends, the request.cancel write is
// bounded by the same reply timeout; an agent that stops reading cannot hold
// Call there either.
func TestCallBoundsTheCancelWrite(t *testing.T) {
	restore := cancelReplyTimeout
	cancelReplyTimeout = 50 * time.Millisecond
	defer func() { cancelReplyTimeout = restore }()

	ch := newStallChannel(1) // the request goes out; the cancel frame stalls
	s := &Session{Channel: ch}
	s.SetCapabilities([]string{proto.CapabilityRequestCancel})

	ctx, cancel := context.WithCancel(context.Background())
	result := callAsync(s, ctx, proto.Envelope{Action: "shell.exec", Payload: proto.ExecPayload{Command: "sleep 600"}})
	waitSignal(t, ch.wrote, "the request to be written")
	cancel()
	waitSignal(t, ch.stalled, "the cancel write to stall")
	err := waitErr(t, result, "cancelled caller")
	if !errors.Is(err, context.Canceled) || SessionUsableAfterError(err) || RequestNotSent(err) {
		t.Fatalf("err = %v (usable %v, not sent %v); want a cancelled call on a channel that is given up",
			err, SessionUsableAfterError(err), RequestNotSent(err))
	}
	waitSignal(t, ch.closed, "the channel to be closed")
}

// slowChannel joins two pipes and takes a moment over every write.
type slowChannel struct {
	fakeChannel
	in      io.Reader
	out     io.Writer
	started chan struct{} // closed by the first write
	once    sync.Once
}

func (c *slowChannel) Read(p []byte) (int, error) { return c.in.Read(p) }
func (c *slowChannel) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	time.Sleep(20 * time.Millisecond)
	return c.out.Write(p)
}

// A context that ends while the request is being written cancels that request
// only; the shared session is not given up for it.
func TestCallCancelledDuringTheWriteKeepsTheSession(t *testing.T) {
	restore := writeFinishTimeout
	writeFinishTimeout = 10 * time.Second
	defer func() { writeFinishTimeout = restore }()

	toAgent, fromController := io.Pipe()
	toController, fromAgent := io.Pipe()
	defer fromController.Close()
	defer fromAgent.Close()
	go func() { // an agent that answers a request when it is cancelled
		request, err := proto.Decode(toAgent)
		if err != nil {
			return
		}
		cancelled, err := proto.Decode(toAgent)
		if err != nil || cancelled.Action != proto.ActionRequestCancel {
			return
		}
		_ = proto.Encode(fromAgent, proto.Envelope{
			Type: proto.EnvelopeTypeResponse, ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID: request.RequestID, Action: request.Action,
			Error: &proto.Error{Code: "cancelled", Message: "cancelled"},
		})
	}()
	ch := &slowChannel{in: toController, out: fromController, started: make(chan struct{})}
	s := &Session{Channel: ch}
	s.SetCapabilities([]string{proto.CapabilityRequestCancel})

	ctx, cancel := context.WithCancel(context.Background())
	result := callAsync(s, ctx, proto.Envelope{Action: "service.list"})
	waitSignal(t, ch.started, "the write to start")
	cancel()
	err := waitErr(t, result, "cancelled caller")
	if !errors.Is(err, context.Canceled) || !SessionUsableAfterError(err) {
		t.Fatalf("err = %v, usable %v; want a cancelled call on a session that is kept", err, SessionUsableAfterError(err))
	}
}

// FND-0094: a call refused before anything is written leaves the session as
// it was, so callers keep the shared connection; a write that failed part way
// is still "not sent" but the channel is not reusable.
func TestNotSentSaysWhetherTheChannelWasTouched(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	noDeadline, stop := context.WithCancel(context.Background())
	defer stop()
	oversized := proto.Envelope{Action: "file.write", Binary: make([]byte, proto.MaxBinaryFrameBytes+1)}

	for _, tc := range []struct {
		name string
		ctx  context.Context
		env  proto.Envelope
	}{
		{"context already ended", cancelled, proto.Envelope{Action: "service.list"}},
		{"envelope too large to encode", context.Background(), oversized},
		{"deadline-free exec refused by an agent without request.cancel", noDeadline, proto.Envelope{Action: "shell.exec", Payload: proto.ExecPayload{Command: "true"}}},
	} {
		ch := &fakeChannel{}
		_, err := (&Session{Channel: ch}).Call(tc.ctx, tc.env)
		if err == nil || !RequestNotSent(err) || !SessionUsableAfterError(err) {
			t.Fatalf("%s: err = %v (not sent %v, usable %v); want not sent and usable", tc.name, err, RequestNotSent(err), SessionUsableAfterError(err))
		}
		if ch.written != 0 {
			t.Fatalf("%s: %d bytes written", tc.name, ch.written)
		}
	}

	broken := &fakeChannel{writeErr: errors.New("broken pipe")}
	_, err := (&Session{Channel: broken}).Call(context.Background(), proto.Envelope{Action: "service.list"})
	if !RequestNotSent(err) || SessionUsableAfterError(err) {
		t.Fatalf("failed write: not sent %v, usable %v; want true, false", RequestNotSent(err), SessionUsableAfterError(err))
	}
	if SessionUsableAfterError(NotSent(errors.New("dial failed"))) {
		t.Fatal("a dial failure reported through NotSent says nothing about a session")
	}
}
