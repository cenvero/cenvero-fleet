// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package tunnels forwards local ports to what a server can reach: Forward for
// `fleet tunnel`, which lasts as long as the command, and Keeper for the apps,
// whose tunnels the daemon holds open and connects again.
package tunnels

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

// Spec is a parsed `local:host:port` (or `local:port`) forwarding rule.
type Spec struct {
	LocalPort int
	Host      string
	Port      int
}

// ParseSpec parses the forwarding argument of `fleet tunnel`.
//
// Two forms are accepted:
//
//	<localPort>:<targetHost>:<targetPort>   forward to targetHost reachable BY
//	                                         the server (e.g. 15432:10.0.0.2:5432
//	                                         or 15432:[fd00::2]:5432)
//	<localPort>:<targetPort>                shorthand: targetHost = localhost on
//	                                         the server (e.g. 15432:5432)
//
// localPort binds on the controller's loopback only; targetHost:targetPort is
// dialed FROM the server.
func ParseSpec(spec string) (Spec, error) {
	invalid := func(reason string) (Spec, error) {
		return Spec{}, fmt.Errorf("invalid forward spec %q: %s", spec, reason)
	}
	local, target, ok := strings.Cut(spec, ":")
	if !ok {
		return invalid("expected <localPort>:<targetHost>:<targetPort> or <localPort>:<targetPort>")
	}
	host, port := "localhost", target
	if strings.Contains(target, ":") {
		var err error
		if host, port, err = net.SplitHostPort(target); err != nil {
			return invalid("expected <localPort>:<targetHost>:<targetPort>, with an IPv6 target in brackets, e.g. 15432:[fd00::2]:5432")
		}
		if host = strings.TrimSpace(host); host == "" {
			return Spec{}, fmt.Errorf("target host is empty in %q", spec)
		}
	}
	localPort, err := parsePort(local, "local port")
	if err != nil {
		return Spec{}, err
	}
	targetPort, err := parsePort(port, "target port")
	if err != nil {
		return Spec{}, err
	}
	return Spec{LocalPort: localPort, Host: host, Port: targetPort}, nil
}

func parsePort(s, label string) (int, error) {
	s = strings.TrimSpace(s)
	p, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: not a number", label, s)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("invalid %s %d: must be between 1 and 65535", label, p)
	}
	return p, nil
}

// IsLoopback reports whether host names the server's own loopback, which is the
// only target a SERVER-SCOPED token may forward to (a `<localPort>:<port>`
// shorthand resolves to "localhost", and an explicit 127.0.0.1/::1 is equivalent).
// A bare hostname like "localhost" is matched by name; an IP is matched by
// net.IP.IsLoopback so 127.0.0.0/8 and ::1 are all covered. Anything else (a
// routable IP or another hostname) is out of scope.
func IsLoopback(host string) bool {
	h := strings.TrimSpace(host)
	h = strings.Trim(h, "[]") // tolerate a bracketed IPv6 literal
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// Dialer is the part of core.TunnelDialer a tunnel uses.
type Dialer interface {
	Dial(network, addr string) (net.Conn, error)
	Done() <-chan struct{} // closed when the connection to the server ended
	Close() error
}

// ErrLost ends a tunnel whose connection to the server is gone.
var ErrLost = errors.New("the connection to the server was lost; the tunnel is closed")

// acceptor takes the connections made to a local port and closes them all
// together.
type acceptor struct {
	listener net.Listener

	mu     sync.Mutex // guards closed and conns, and what unlessClosed runs
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

func newAcceptor(listener net.Listener) *acceptor {
	return &acceptor{listener: listener, conns: map[net.Conn]struct{}{}}
}

// unlessClosed runs fn before a close or not at all.
func (a *acceptor) unlessClosed(fn func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.closed {
		fn()
	}
}

func (a *acceptor) close() {
	a.mu.Lock()
	a.closed = true
	for c := range a.conns {
		_ = c.Close()
	}
	a.mu.Unlock()
	_ = a.listener.Close()
}

// run calls each with every connection, which it closes afterwards, until
// close, and returns when none is left.
func (a *acceptor) run(ctx context.Context, each func(local net.Conn), failed func(error)) {
	defer a.wg.Wait()
	for {
		local, err := a.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// A passing problem, such as too many open files: the tunnel stays
			// up, but does not spin on it.
			failed(err)
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
			}
			continue
		}

		// A connection accepted after the sweep in close would never be closed.
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = local.Close()
			return
		}
		a.conns[local] = struct{}{}
		a.mu.Unlock()

		a.wg.Go(func() {
			defer func() {
				a.mu.Lock()
				delete(a.conns, local)
				a.mu.Unlock()
				_ = local.Close()
			}()
			each(local)
		})
	}
}

// Forward accepts local connections on listener and proxies each to target,
// dialed FROM the server through dialer. It blocks until ctx is cancelled
// (Ctrl-C), when it returns nil, or until the connection to the server is
// lost. Either way the listener, the dialer and all in-flight connections are
// closed: a dead tunnel does not keep the local port, and a connection still
// being opened through a stalled session does not hold up the exit.
func Forward(ctx context.Context, listener net.Listener, dialer Dialer, target string, out io.Writer) error {
	a := newAcceptor(listener)
	report := func(format string, args ...any) {
		a.unlessClosed(func() { fmt.Fprintf(out, format+"\n", args...) })
	}
	returned := make(chan struct{})
	defer close(returned)
	go func() {
		select {
		case <-ctx.Done():
		case <-dialer.Done():
		case <-returned:
		}
		a.close()
		_ = dialer.Close()
	}()
	a.run(ctx, func(local net.Conn) {
		remote, err := dialer.Dial("tcp", target)
		if err != nil {
			report("dial %s from server failed: %v", target, err)
			return
		}
		transport.Pipe(remote, local, nil)
	}, func(err error) { report("accept error: %v", err) })
	if ctx.Err() == nil {
		return ErrLost
	}
	fmt.Fprintln(out, "tunnel stopped")
	return nil
}
