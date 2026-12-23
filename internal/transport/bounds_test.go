// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// FND-0077: an agent that takes the hello and never answers must not hold a
// caller that has no deadline of its own (reconnect, tunnel, key rotation).
func TestHelloIsBoundedWithoutACallerDeadline(t *testing.T) {
	restore := helloTimeout
	helloTimeout = 50 * time.Millisecond
	defer func() { helloTimeout = restore }()

	ch := newStallChannel(1) // the request goes out, no reply comes
	result := make(chan error, 1)
	go func() {
		_, err := (&Session{Channel: ch}).Hello(context.Background(), "controller")
		result <- err
	}()
	err := waitErr(t, result, "hello")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not answer hello") {
		t.Fatalf("Hello() error = %v, want one saying the agent did not answer", err)
	}
	waitSignal(t, ch.closed, "the channel to be given up")
}

// clingingChannel is a channel whose peer never acknowledges a close: Close
// sends its message and the reader stays blocked, as in x/crypto, until the
// connection ends.
type clingingChannel struct {
	*stallChannel
	connClosed <-chan struct{}
}

func (c *clingingChannel) Close() error { return nil }
func (c *clingingChannel) Read([]byte) (int, error) {
	<-c.connClosed
	return 0, errors.New("connection closed")
}

// FND-0078: a peer that never lets go of an abandoned channel would keep one
// blocked reader per abandoned call, so it loses the connection; a peer that
// does let go keeps it.
func TestAbandonedChannelClosesTheConnectionOfAPeerThatClingsToIt(t *testing.T) {
	restore := abandonedChannelTimeout
	abandonedChannelTimeout = 100 * time.Millisecond

	conn, goodConn := newStubConn(), newStubConn()
	clinging := &Session{Conn: conn, Channel: &clingingChannel{newStallChannel(1), conn.closed}}
	releasing := &Session{Conn: goodConn, Channel: newStallChannel(1)}
	for _, s := range []*Session{clinging, releasing} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := s.Call(ctx, proto.Envelope{Action: "service.list"})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Call() error = %v, want deadline exceeded", err)
		}
	}
	waitSignal(t, conn.closed, "the connection of the clinging peer to be closed")
	clinging.inflight.Wait() // its reader is gone
	time.Sleep(2 * abandonedChannelTimeout)
	if goodConn.isClosed() {
		t.Fatal("the connection of a peer that released the channel was closed")
	}
	abandonedChannelTimeout = restore
}
