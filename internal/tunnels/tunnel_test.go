// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tunnels

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// FND-0560: an IPv6 target could not be given at all.
func TestParseTunnelSpec(t *testing.T) {
	for spec, want := range map[string]Spec{
		"15432:5432":                {15432, "localhost", 5432},
		"15432:10.0.0.2:5432":       {15432, "10.0.0.2", 5432},
		"15432:db.internal:5432":    {15432, "db.internal", 5432},
		"15432: db.internal :5432":  {15432, "db.internal", 5432},
		"15432:[::1]:5432":          {15432, "::1", 5432},
		"15432:[fd00::2]:5432":      {15432, "fd00::2", 5432},
		"15432:[fe80::1%eth0]:5432": {15432, "fe80::1%eth0", 5432},
	} {
		if got, err := ParseSpec(spec); err != nil || got != want {
			t.Errorf("ParseSpec(%q) = %+v, %v; want %+v", spec, got, err, want)
		}
	}
	for spec, reason := range map[string]string{
		"":                  "expected",
		"5432":              "expected",
		"15432:fd00::2:80":  "brackets",
		"15432:[fd00::2]":   "brackets",
		"15432::80":         "empty",
		"15432:[]:80":       "empty",
		"0:80":              "local port",
		"15432:host:70000":  "target port",
		"15432:host:http":   "target port",
		"x:80":              "local port",
		"15432:a:b:80":      "brackets",
		"127.0.0.1:8080:80": "local port",
	} {
		if got, err := ParseSpec(spec); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("ParseSpec(%q) = %+v, %v; want an error with %q", spec, got, err, reason)
		}
	}
	for host, want := range map[string]bool{"localhost": true, "127.0.0.2": true, "::1": true, "::": false, "0.0.0.0": false, "fd00::2": false, "db": false} {
		if got := IsLoopback(host); got != want {
			t.Errorf("IsLoopback(%q) = %t", host, got)
		}
	}
}

// fakeTunnelDialer dials directly, hangs until it is closed, or finds nobody.
type fakeTunnelDialer struct {
	hang      bool
	nobody    bool
	dialing   chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newFakeTunnelDialer(hang bool) *fakeTunnelDialer {
	return &fakeTunnelDialer{hang: hang, dialing: make(chan struct{}, 8), done: make(chan struct{})}
}

func (d *fakeTunnelDialer) Dial(network, addr string) (net.Conn, error) {
	select {
	case d.dialing <- struct{}{}:
	default: // nobody counts them any more
	}
	if d.nobody {
		return nil, errors.New("connect failed (Connection refused)")
	}
	if d.hang {
		<-d.done
		return nil, io.EOF
	}
	return net.Dial(network, addr)
}
func (d *fakeTunnelDialer) Done() <-chan struct{} { return d.done }
func (d *fakeTunnelDialer) Close() error          { d.closeOnce.Do(func() { close(d.done) }); return nil }

func startTunnel(t *testing.T, dialer Dialer, target string) (addr string, stop context.CancelFunc, result chan error, out *bytes.Buffer) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out = &bytes.Buffer{}
	result = make(chan error, 1)
	go func() { result <- Forward(ctx, ln, dialer, target, out) }()
	return ln.Addr().String(), cancel, result, out
}

func tunnelResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the tunnel did not end")
		return nil
	}
}

func dialLocal(t *testing.T, addr string) *net.TCPConn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.TCPConn)
}

// FND-0558 through Forward: half-close, then read the answer.
func TestTunnelHalfClose(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		c, err := target.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		body, _ := io.ReadAll(c) // answers only once the request has ended
		_, _ = io.WriteString(c, "got "+string(body))
	}()
	addr, stop, result, _ := startTunnel(t, newFakeTunnelDialer(false), target.Addr().String())
	c := dialLocal(t, addr)
	_, _ = io.WriteString(c, "hello")
	_ = c.CloseWrite()
	if answer, err := io.ReadAll(c); err != nil || string(answer) != "got hello" {
		t.Fatalf("answer = %q, %v", answer, err)
	}
	stop()
	if err := tunnelResult(t, result); err != nil {
		t.Fatalf("a stopped tunnel returned %v", err)
	}
}

// FND-0559: a lost connection to the server ends the tunnel and frees the
// port, instead of leaving it accepting connections that all fail.
func TestTunnelEndsWithItsSession(t *testing.T) {
	dialer := newFakeTunnelDialer(false)
	addr, _, result, _ := startTunnel(t, dialer, "127.0.0.1:1")
	_ = dialer.Close()
	if err := tunnelResult(t, result); !errors.Is(err, ErrLost) {
		t.Fatalf("err = %v, want %v", err, ErrLost)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the local port is still held: %v", err)
	}
	_ = ln.Close()
}

// FND-0559: Ctrl-C ends the tunnel although a connection is still being opened
// through a session that has stalled.
func TestTunnelStopsDuringAStalledDial(t *testing.T) {
	dialer := newFakeTunnelDialer(true)
	addr, stop, result, out := startTunnel(t, dialer, "127.0.0.1:1")
	dialLocal(t, addr)
	<-dialer.dialing
	stop()
	if err := tunnelResult(t, result); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got := out.String(); got != "tunnel stopped\n" {
		t.Fatalf("output = %q", got)
	}
}
