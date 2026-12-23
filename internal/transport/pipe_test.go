// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// tcpPair returns the two ends of one TCP connection.
func tcpPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	near, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	_ = near.SetDeadline(deadline)
	_ = far.SetDeadline(deadline)
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	return near.(*net.TCPConn), far.(*net.TCPConn)
}

func pipeBetween(t *testing.T, gone <-chan struct{}) (client, server *net.TCPConn, done chan struct{}) {
	t.Helper()
	client, a := tcpPair(t)
	b, server := tcpPair(t)
	done = make(chan struct{})
	go func() { defer close(done); Pipe(a, b, gone) }()
	return client, server, done
}

func waitPipe(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Pipe did not return")
	}
}

// FND-0558: a client that sends its request and closes its write side still
// gets the answer, which the server writes only after it has seen the end.
func TestPipeForwardsAHalfClose(t *testing.T) {
	client, server, done := pipeBetween(t, nil)
	if _, err := io.WriteString(client, "request"); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	request, err := io.ReadAll(server)
	if err != nil || string(request) != "request" {
		t.Fatalf("the server got %q, %v", request, err)
	}
	answer := strings.Repeat("answer ", 100_000)
	go func() {
		_, _ = io.WriteString(server, answer)
		_ = server.Close()
	}()
	got, err := io.ReadAll(client)
	if err != nil || string(got) != answer {
		t.Fatalf("the client got %d bytes, %v; want %d", len(got), err, len(answer))
	}
	waitPipe(t, done)
}

// A server that answers early and closes while the client is still sending
// must not lose its answer.
func TestPipeKeepsAnEarlyAnswer(t *testing.T) {
	client, server, done := pipeBetween(t, nil)
	if _, err := io.WriteString(server, "no thanks"); err != nil {
		t.Fatal(err)
	}
	if err := server.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(client)
	if err != nil || string(got) != "no thanks" {
		t.Fatalf("the client got %q, %v", got, err)
	}
	_ = client.Close()
	if _, err := io.ReadAll(server); err != nil {
		t.Fatalf("the server did not see the client leave: %v", err)
	}
	waitPipe(t, done)
}

// A peer that is gone for good, rather than half-closed, does not keep a
// server that never answers.
func TestPipeEndsWhenThePeerIsGone(t *testing.T) {
	gone := make(chan struct{})
	client, server, done := pipeBetween(t, gone)
	if _, err := io.WriteString(client, "last words"); err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	close(gone)
	got, err := io.ReadAll(server) // the server itself stays open
	if err != nil && !errors.Is(err, net.ErrClosed) || string(got) != "last words" {
		t.Fatalf("the server got %q, %v", got, err)
	}
	waitPipe(t, done)
}
