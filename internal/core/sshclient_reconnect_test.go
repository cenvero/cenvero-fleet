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
	"golang.org/x/crypto/ssh"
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
	mu sync.Mutex
	// While set, bytes in that direction vanish, as on a network that has
	// gone without a word; vanished counts them.
	loseInput, loseOutput bool
	vanished              int
	refuse                int // connections to accept and drop at once
	seen                  int
	conns                 []net.Conn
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
			go func() { _, _ = io.Copy(link.lossy(near, &link.loseOutput), far); _ = near.Close() }()
			go func() { _, _ = io.Copy(link.lossy(far, &link.loseInput), near); _ = far.Close() }()
		}
	}()
	t.Cleanup(func() { link.cut(0) })
	return link, ln.Addr()
}

func (l *flakyLink) lossy(w io.Writer, lose *bool) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		l.mu.Lock()
		lost := *lose
		if lost {
			l.vanished += len(p)
		}
		l.mu.Unlock()
		if lost {
			return len(p), nil
		}
		return w.Write(p)
	})
}

func (l *flakyLink) goSilent(input, output bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loseInput, l.loseOutput, l.vanished = input, output, 0
}

func (l *flakyLink) lost() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.vanished
}

// cut breaks every connection and drops the next refuse ones at once.
func (l *flakyLink) cut(refuse int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuse, l.loseInput, l.loseOutput = refuse, false, false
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

// A connection that dies without a word still takes what is typed until it is
// found dead. That input reaches the shell after the reconnect, once: neither
// lost, nor run a second time when only the answer had been lost.
func TestSSHInputOnADeadConnectionRunsOnce(t *testing.T) {
	old := sshReconnectDelay
	sshReconnectDelay = 50 * time.Millisecond
	t.Cleanup(func() { sshReconnectDelay = old })

	app := sshTestApp(t)
	agentLn := listenLocal(t, "127.0.0.1:0")
	shellAgent(t, app, agentLn)
	link, addr := newFlakyLink(t, agentLn.Addr().String())
	addShellServer(t, app, addr)
	if err := app.ReconnectServer("web", true); err != nil { // pin the host key
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	runs := func() string {
		data, _ := os.ReadFile(ran)
		return strings.ReplaceAll(string(data), "\n", " ")
	}

	tty := newShellIO(t)
	var out bytes.Buffer
	result := make(chan error, 1)
	go func() { result <- app.RunSSHSession("web", &out) }()
	tty.typeLine(t, "echo first-$((40+2))")
	tty.waitFor(t, "first-42")

	// What is typed never arrives.
	link.goSilent(true, false)
	tty.typeLine(t, "echo one >> "+ran)
	waitFor(t, "the input to vanish", func() bool { return link.lost() > 0 })
	link.cut(0)
	waitFor(t, "the lost command to run", func() bool { return runs() == "one " })

	// It arrives and runs, but nothing comes back.
	tty.typeLine(t, "echo ready-$((40+3))")
	tty.waitFor(t, "ready-43")
	link.goSilent(false, true)
	tty.typeLine(t, "echo two >> "+ran)
	waitFor(t, "the second command to run", func() bool { return runs() == "one two " })
	link.cut(0)
	tty.typeLine(t, "echo three >> "+ran)
	waitFor(t, "the third command to run", func() bool { return strings.HasSuffix(runs(), "three ") })
	if got := runs(); got != "one two three " {
		t.Fatalf("commands that ran: %q, want each one once", got)
	}
	tty.typeLine(t, "exit 0")
	if err := shellResult(t, result); err != nil {
		t.Fatalf("RunSSHSession() error = %v\n%s", err, out.String())
	}
}

// What is sent again after a reconnect, by what the agent says it has.
func TestOperatorInputResume(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pos  transport.ShellInputPosition
		want string
	}{
		"nothing arrived":              {transport.ShellInputPosition{Received: 4, Resumed: true}, "efgh|new"},
		"part of it arrived":           {transport.ShellInputPosition{Received: 6, Resumed: true}, "gh|new"},
		"all of it arrived":            {transport.ShellInputPosition{Received: 8, Resumed: true}, "|new"},
		"a new shell":                  {transport.ShellInputPosition{}, "|new"},
		"older than what is kept":      {transport.ShellInputPosition{Received: 2, Resumed: true}, "|new"},
		"a number that cannot be true": {transport.ShellInputPosition{Received: 99, Resumed: true}, "|new"},
	} {
		in := &operatorInput{counted: true, sent: 8, log: []byte("efgh"), rest: []byte("new")}
		in.resumeFrom(tc.pos)
		again, fresh, _ := strings.Cut(tc.want, "|")
		if string(in.rest) != again+fresh || in.sent != tc.pos.Received || len(in.log) != 0 {
			t.Errorf("%s: sends %q from %d with %q kept, want %q from %d", name, in.rest, in.sent, in.log, again+fresh, tc.pos.Received)
		}
	}

	// An agent that does not count: nothing is kept that a connection took.
	refuse := func() (transport.ShellInputPosition, bool, error) {
		return transport.ShellInputPosition{}, false, nil
	}
	in := newOperatorInput()
	in.rest = []byte("typed")
	close(in.chunks)
	in.start.Do(func() {})
	var sent bytes.Buffer
	in.copyTo(&sent, refuse, nil)
	if sent.String() != "typed" || len(in.log) != 0 || len(in.rest) != 0 {
		t.Errorf("without a count: sent %q, kept %q and %q", sent.String(), in.log, in.rest)
	}

	// Much input waits for the agent rather than being kept without bound.
	in = newOperatorInput()
	in.rest = bytes.Repeat([]byte("x"), 3*maxUnconfirmedInput)
	close(in.chunks)
	in.start.Do(func() {})
	sent.Reset()
	most := 0
	in.copyTo(&sent, func() (transport.ShellInputPosition, bool, error) {
		most = max(most, len(in.log))
		return transport.ShellInputPosition{Received: uint64(sent.Len()), Known: true}, true, nil
	}, nil)
	if sent.Len() != 3*maxUnconfirmedInput || most > 2*maxUnconfirmedInput {
		t.Errorf("sent %d bytes and kept up to %d", sent.Len(), most)
	}
}

// answeringChannel answers every channel request with accept, after calling
// before.
type answeringChannel struct {
	ssh.Channel
	accept bool
	before func()
}

func (c answeringChannel) SendRequest(string, bool, []byte) (bool, error) {
	c.before()
	return c.accept, nil
}

// Agents up to v2.7.0 say yes to every request, known or not, and send no
// position: the client must not wait for one, or nothing typed is ever sent.
func TestInputPositionOfReleasedAgents(t *testing.T) {
	t.Parallel()
	positions := make(chan transport.ShellInputPosition, 1)
	released := answeringChannel{accept: true, before: func() {}}
	in := newOperatorInput()
	in.rest = []byte("typed")
	close(in.chunks)
	in.start.Do(func() {})
	var sent bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		in.copyTo(&sent, askInputPosition(released, positions, nil), nil)
	}()
	select {
	case <-copied:
	case <-time.After(inputAnswerTimeout / 2):
		t.Fatal("the input waits for a position that a released agent never sends")
	}
	if sent.String() != "typed" || in.counted {
		t.Fatalf("sent %q, counted %v", sent.String(), in.counted)
	}

	// An agent that counts sends the position and refuses. One that is busy
	// is asked again.
	asked := 0
	counting := answeringChannel{before: func() {
		asked++
		positions <- transport.ShellInputPosition{Received: 7, Resumed: true, Known: asked == 3}
	}}
	in = &operatorInput{counted: true, sent: 9, log: []byte("ab")}
	if !in.connect(askInputPosition(counting, positions, nil), nil) || asked != 3 || string(in.rest) != "ab" {
		t.Fatalf("asked %d times, sends %q again; want 3 and %q", asked, in.rest, "ab")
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
