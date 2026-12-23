// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/transport"
)

// shellAgent serves an agent that app may log in to on ln until the test ends
// or stop is called.
func shellAgent(t *testing.T, app *App, ln net.Listener) (stop func()) {
	t.Helper()
	srv := agent.Server{
		Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub"),
		// Never the developer's login shell or home.
		SessionShell: "/bin/sh", SessionHome: t.TempDir(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx, ln) }()
	stop = sync.OnceFunc(func() { cancel(); _ = ln.Close(); <-done })
	t.Cleanup(stop)
	return stop
}

func listenLocal(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func addShellServer(t *testing.T, app *App, addr net.Addr) {
	t.Helper()
	tcp := addr.(*net.TCPAddr)
	if err := app.AddServer(ServerRecord{Name: "web", Address: tcp.IP.String(), Port: tcp.Port,
		Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
}

// shellIO stands in for the terminal of `fleet ssh`: a pipe to type into, and
// what the shell printed.
type shellIO struct {
	in  *os.File
	mu  sync.Mutex
	got bytes.Buffer
}

func newShellIO(t *testing.T) *shellIO {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := &shellIO{in: inW}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(writerFunc(func(p []byte) (int, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.got.Write(p)
		}), outR)
	}()
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = inW.Close()
		_ = outW.Close()
		<-copied
		_ = inR.Close()
		_ = outR.Close()
	})
	return s
}

func (s *shellIO) typeLine(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (s *shellIO) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		s.mu.Lock()
		got := s.got.String()
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the shell did not print %q; it printed %q", want, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func shellResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("RunSSHSession did not return")
		return nil
	}
}

// flakyLink forwards connections to an agent and can break them.
type flakyLink struct {
	mu     sync.Mutex
	refuse int // connections to accept and drop at once
	seen   int
	conns  []net.Conn
}

func newFlakyLink(t *testing.T, target string) (*flakyLink, net.Addr) {
	ln := listenLocal(t, "127.0.0.1:0")
	link := &flakyLink{}
	go func() {
		for {
			near, err := ln.Accept()
			if err != nil {
				return
			}
			link.mu.Lock()
			link.seen++
			if link.refuse > 0 {
				link.refuse--
				link.mu.Unlock()
				_ = near.Close()
				continue
			}
			far, err := net.Dial("tcp", target)
			if err != nil {
				link.mu.Unlock()
				_ = near.Close()
				continue
			}
			link.conns = append(link.conns, near, far)
			link.mu.Unlock()
			go func() { _, _ = io.Copy(near, far); _ = near.Close() }()
			go func() { _, _ = io.Copy(far, near); _ = far.Close() }()
		}
	}()
	t.Cleanup(func() { link.cut(0) })
	return link, ln.Addr()
}

// cut breaks every connection and drops the next refuse ones at once.
func (l *flakyLink) cut(refuse int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuse = refuse
	for _, c := range l.conns {
		_ = c.Close()
	}
	l.conns = nil
}

// FND-0430, FND-0431: input typed while the connection is down reaches the
// shell after the reconnect, and a reconnect that is dropped during its
// handshake is tried again.
func TestSSHReconnectKeepsTypedInput(t *testing.T) {
	old := sshReconnectDelay
	sshReconnectDelay = 200 * time.Millisecond
	t.Cleanup(func() { sshReconnectDelay = old })

	app := sshTestApp(t)
	agentLn := listenLocal(t, "127.0.0.1:0")
	shellAgent(t, app, agentLn)
	link, addr := newFlakyLink(t, agentLn.Addr().String())
	addShellServer(t, app, addr)
	if err := app.ReconnectServer("web", true); err != nil { // pin the host key
		t.Fatal(err)
	}

	tty := newShellIO(t)
	var out bytes.Buffer
	result := make(chan error, 1)
	go func() { result <- app.RunSSHSession("web", &out) }()
	tty.typeLine(t, "echo first-$((40+2))")
	tty.waitFor(t, "first-42")
	link.cut(1)
	tty.typeLine(t, "echo again-$((40+2))")
	tty.waitFor(t, "again-42")
	tty.typeLine(t, "exit 0")
	if err := shellResult(t, result); err != nil {
		t.Fatalf("RunSSHSession() error = %v\n%s", err, out.String())
	}
	if n := strings.Count(out.String(), "Connection lost"); n != 2 {
		t.Fatalf("lost the connection %d times, want 2 (the cut, and the dropped handshake after it):\n%s", n, out.String())
	}
}

// FND-0432: a peer that accepts and says nothing does not hang the connect.
func TestSSHSilentPeerTimesOut(t *testing.T) {
	old := sshHandshakeTimeout
	sshHandshakeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sshHandshakeTimeout = old })

	app := sshTestApp(t)
	ln := listenLocal(t, "127.0.0.1:0") // the kernel accepts; nobody answers
	addShellServer(t, app, ln.Addr())
	newShellIO(t)
	result := make(chan error, 1)
	go func() { result <- app.RunSSHSession("web", io.Discard) }()
	if err := shellResult(t, result); err == nil || !strings.Contains(err.Error(), "connect to web") {
		t.Fatalf("RunSSHSession() error = %v", err)
	}
}

// FND-0433: `fleet ssh` to an IPv6 address.
func TestSSHDialsIPv6(t *testing.T) {
	app := sshTestApp(t)
	ln := listenLocal(t, "[::1]:0")
	shellAgent(t, app, ln)
	addShellServer(t, app, ln.Addr())
	if err := runSSHWithPipedStdin(t, app, "web", "exit 0\n"); err != nil {
		t.Fatalf("RunSSHSession() error = %v", err)
	}
	// The first contact pinned the key, and says so in the audit log.
	if pinned := auditEntries(t, app, "server.host_key.pinned"); len(pinned) != 1 || pinned[0].Target != "web" {
		t.Fatalf("pinned entries = %+v", pinned)
	}
}

// FND-0435: a host key replaced at the prompt is audited with who accepted
// it. What follows the answer in the input goes to the shell.
func TestSSHAuditsAReplacedHostKey(t *testing.T) {
	app := sshTestApp(t)
	app.SetActingOperator("token:ci")
	first := listenLocal(t, "127.0.0.1:0")
	stop := shellAgent(t, app, first)
	addShellServer(t, app, first.Addr())
	if err := app.ReconnectServer("web", true); err != nil {
		t.Fatal(err)
	}
	stop()
	shellAgent(t, app, listenLocal(t, first.Addr().String())) // a new host key

	for _, answer := range []string{"no", "yes"} {
		tty := newShellIO(t)
		tty.typeLine(t, answer)
		tty.typeLine(t, "exit 5")
		result := make(chan error, 1)
		go func() { result <- app.RunSSHSession("web", io.Discard) }()
		err := shellResult(t, result)
		replaced := auditEntries(t, app, "server.host_key.replaced")
		if answer == "no" {
			if err == nil || !strings.Contains(err.Error(), "was rejected") || len(replaced) != 0 {
				t.Fatalf("after %q: err = %v, audit = %+v", answer, err, replaced)
			}
			continue
		}
		var exit *RemoteExitError
		if !errors.As(err, &exit) || exit.Code != 5 {
			t.Fatalf("after %q: err = %v, want the shell's exit status 5", answer, err)
		}
		if len(replaced) != 1 || replaced[0].Operator != "token:ci" || strings.Count(replaced[0].Details, "SHA256:") != 2 {
			t.Fatalf("audit = %+v, want one entry with the old and the new fingerprint", replaced)
		}
	}
}

// FND-0434: a session ended by a signal (its context) leaves the terminal as
// it found it.
func TestSSHRestoresTheTerminal(t *testing.T) {
	app := sshTestApp(t)
	ln := listenLocal(t, "127.0.0.1:0")
	shellAgent(t, app, ln)
	addShellServer(t, app, ln.Addr())
	if err := app.ReconnectServer("web", true); err != nil {
		t.Fatal(err)
	}
	screen := newShellIO(t)
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer ptmx.Close()
	defer tty.Close()
	go func() { _, _ = io.Copy(io.Discard, ptmx) }()
	pipe := os.Stdin
	os.Stdin = tty
	defer func() { os.Stdin = pipe }()
	fd := int(tty.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- app.RunSSHSessionContext(ctx, "web", io.Discard) }()
	if _, err := io.WriteString(ptmx, "echo ready-$((40+2))\r"); err != nil {
		t.Fatal(err)
	}
	screen.waitFor(t, "ready-42")
	if during, err := term.GetState(fd); err != nil || *during == *before {
		t.Fatalf("the terminal is not in raw mode during the session (%v)", err)
	}
	cancel()
	if err := shellResult(t, result); !errors.Is(err, ErrSSHSessionEnded) {
		t.Fatalf("RunSSHSessionContext() error = %v", err)
	}
	if after, err := term.GetState(fd); err != nil || *after != *before {
		t.Fatalf("the terminal was not restored (%v)", err)
	}
}
