// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"bytes"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// TestReplayBufferSnapshotAndClear proves the scrollback is replayed at most
// once: snapshotAndClear hands back the accumulated bytes and empties the
// buffer, so a later (possibly unrelated) channel attaching to the same
// fingerprint-keyed session does not auto-receive the prior session's
// scrollback. Output produced after the clear is still captured for the next
// reconnect, preserving resume-after-drop.
func TestReplayBufferSnapshotAndClear(t *testing.T) {
	t.Parallel()
	r := &replayBuffer{}
	r.write([]byte("secret command output"))

	// First attach drains and clears.
	if got := string(r.snapshotAndClear()); got != "secret command output" {
		t.Fatalf("first replay = %q, want the buffered scrollback", got)
	}
	// A second attach with no intervening output sees nothing — the prior
	// scrollback is NOT re-served to a new connection.
	if got := r.snapshotAndClear(); len(got) != 0 {
		t.Fatalf("second replay must be empty (no cross-connection leak), got %q", got)
	}
	// Output produced after the clear is still available for the next reconnect.
	r.write([]byte("new output"))
	if got := string(r.snapshotAndClear()); got != "new output" {
		t.Fatalf("post-clear replay = %q, want only the new output", got)
	}
}

// TestReplayBufferCapAfterClear confirms the ring still enforces its size cap
// independently of the clear, so the buffer can't grow without bound.
func TestReplayBufferCapAfterClear(t *testing.T) {
	t.Parallel()
	r := &replayBuffer{}
	r.write(make([]byte, replayBufCap+4096))
	if got := r.snapshot(); len(got) != replayBufCap {
		t.Fatalf("buffer should be capped at %d, got %d", replayBufCap, len(got))
	}
}

// blockingTestChannel is a channel whose peer has gone silent: Read and Write
// block until the test ends, and a local Close does not release them, as
// with an x/crypto/ssh channel on a connection that died without a reset.
type blockingTestChannel struct {
	release chan struct{}
	writing chan struct{} // receives once a write has started
	mu      sync.Mutex
	closed  bool
}

func newBlockingTestChannel(t *testing.T) *blockingTestChannel {
	c := &blockingTestChannel{release: make(chan struct{}), writing: make(chan struct{}, 1)}
	t.Cleanup(func() { close(c.release) })
	return c
}

func (c *blockingTestChannel) Read([]byte) (int, error) { <-c.release; return 0, io.EOF }
func (c *blockingTestChannel) Write([]byte) (int, error) {
	select {
	case c.writing <- struct{}{}:
	default:
	}
	<-c.release
	return 0, io.ErrClosedPipe
}
func (c *blockingTestChannel) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}
func (c *blockingTestChannel) wasClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}
func (*blockingTestChannel) CloseWrite() error                              { return nil }
func (*blockingTestChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*blockingTestChannel) Stderr() io.ReadWriter                          { return &bytes.Buffer{} }

// pipeTestChannel is a live channel: Read returns what the test writes to in.
type pipeTestChannel struct {
	in  *io.PipeReader
	out bytes.Buffer
	mu  sync.Mutex
}

func (c *pipeTestChannel) Read(p []byte) (int, error) { return c.in.Read(p) }
func (c *pipeTestChannel) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.Write(p)
}
func (c *pipeTestChannel) Close() error                                 { return c.in.Close() }
func (*pipeTestChannel) CloseWrite() error                              { return nil }
func (*pipeTestChannel) SendRequest(string, bool, []byte) (bool, error) { return true, nil }
func (*pipeTestChannel) Stderr() io.ReadWriter                          { return &bytes.Buffer{} }

// A newer channel replaces one still attached (the agent has not noticed its
// connection died): the old attachment ends and its channel is closed, and
// the newer one's keystrokes reach the shell.
func TestPersistentSessionNewerAttachmentReplacesStaleOne(t *testing.T) {
	ptmR, ptmW, err := os.Pipe() // stands in for the pty master
	if err != nil {
		t.Fatal(err)
	}
	defer ptmR.Close()
	defer ptmW.Close()
	s := &persistentSession{ptm: ptmW, replay: &replayBuffer{}, done: make(chan struct{})}
	store := &sessionStore{sessions: map[string]*persistentSession{"resume-id": s}}

	stale := newBlockingTestChannel(t)
	first := s.attach(stale, 80, 24, store, "resume-id")

	inR, inW := io.Pipe()
	defer inW.Close()
	fresh := &pipeTestChannel{in: inR}
	second := s.attach(fresh, 80, 24, store, "resume-id")

	select {
	case <-first.gone:
	case <-time.After(10 * time.Second):
		t.Fatal("the replaced attachment did not end")
	}
	if !stale.wasClosed() {
		t.Fatal("the replaced channel was not closed")
	}
	if !s.isActive(second) {
		t.Fatal("the newer channel is not the active one")
	}
	if _, err := inW.Write([]byte("typed\n")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("typed\n"))
	if _, err := io.ReadFull(ptmR, got); err != nil || string(got) != "typed\n" {
		t.Fatalf("shell input = %q, %v; want the newer channel's keystrokes", got, err)
	}
}
