// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/execwire"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func plainShell(srv *agent.Server) { srv.SessionShell = "/bin/sh" }

func withoutExecStream(srv *agent.Server) {
	plainShell(srv)
	srv.WithheldCapabilities = []string{proto.CapabilityExecStream}
}

func checkStreamedExec(t *testing.T, app *App, server string) {
	t.Helper()
	// openInput is an input nobody writes to or closes, like the one ssh gets
	// from Ansible for most commands.
	openInput, unblock := io.Pipe()
	t.Cleanup(func() { _ = unblock.Close() })

	got := streamExec(t, app, server, transport.ExecStreamSpec{Command: "echo out; echo err >&2; exit 7"}, openInput)
	if got.err != nil || got.code != 7 || got.out != "out\n" || got.errOut != "err\n" {
		t.Fatalf("exit code and streams: %+v (%v)", got, got.err)
	}

	// More than any buffer on the way, and every byte value.
	data := make([]byte, 24<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	got = streamExec(t, app, server, transport.ExecStreamSpec{Command: "cat"}, bytes.NewReader(data))
	if got.err != nil || got.code != 0 || sha256.Sum256([]byte(got.out)) != sha256.Sum256(data) {
		t.Fatalf("cat of %d bytes: code %d, err %v, %d bytes back, stderr %q", len(data), got.code, got.err, len(got.out), got.errOut)
	}

	// A command that does not take its input.
	got = streamExec(t, app, server, transport.ExecStreamSpec{Command: "echo done"}, bytes.NewReader(data))
	if got.err != nil || got.code != 0 || got.out != "done\n" {
		t.Fatalf("unread input: %+v (%v)", got, got.err)
	}

	got = streamExec(t, app, server, transport.ExecStreamSpec{Command: "test -t 0 && test -t 1 && stty size", PTY: true, Columns: 91, Rows: 17}, openInput)
	if got.err != nil || got.code != 0 || strings.TrimSpace(got.out) != "17 91" {
		t.Fatalf("terminal: %+v (%v)", got, got.err)
	}

	got = streamExec(t, app, server, transport.ExecStreamSpec{Command: "read -r x; echo \"got $x\"", PTY: true}, strings.NewReader("word\n"))
	if got.err != nil || got.code != 0 || !strings.Contains(got.out, "got word") {
		t.Fatalf("typed input: %+v (%v)", got, got.err)
	}
}

// checkLeftBehind: what a command leaves running does not hold up its result.
// (With the shell channel of older agents it does, as with an SSH server.)
func checkLeftBehind(t *testing.T, app *App, server string) {
	t.Helper()
	start := time.Now()
	got := streamExec(t, app, server, transport.ExecStreamSpec{Command: "sleep 20 & echo started"}, nil)
	if got.err != nil || got.out != "started\n" || time.Since(start) > 10*time.Second {
		t.Fatalf("background process: %+v after %s", got, time.Since(start))
	}
}

func checkStreamCancel(t *testing.T, app *App, server string, pty bool) {
	t.Helper()
	run := testutil.NewShellRun(t, 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	stdin, unblock := io.Pipe()
	defer unblock.Close()
	go func() {
		_, err := app.StreamExec(ctx, server, transport.ExecStreamSpec{Command: run.Command, PTY: pty}, 0,
			transport.ExecStdio{Stdin: stdin, Stdout: io.Discard, Stderr: io.Discard})
		done <- err
	}()
	run.WaitRunning(t)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled command: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a cancelled command did not return")
	}
	run.RequireStopped(t)
}

func TestStreamExecDirect(t *testing.T) {
	f := newRelayFleet(t, plainShell)
	t.Setenv("FLEET_NO_DAEMON_RELAY", "1")
	checkStreamedExec(t, f.cli, "web")
	checkLeftBehind(t, f.cli, "web")
	checkStreamCancel(t, f.cli, "web", false)
	checkStreamCancel(t, f.cli, "web", true)
	if got := streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "kill -TERM $$"}, nil); got.code != 143 || got.err != nil {
		t.Fatalf("killed command: %+v (%v)", got, got.err)
	}
	if f.daemon.sessions.has("web") {
		t.Fatal("the daemon was used although the relay is off")
	}
}

func TestStreamExecThroughDaemon(t *testing.T) {
	f := newRelayFleet(t, plainShell)
	f.cli.DisconnectPooledSessions()
	checkStreamedExec(t, f.cli, "web")
	checkLeftBehind(t, f.cli, "web")
	checkStreamCancel(t, f.cli, "web", false)
	checkStreamCancel(t, f.cli, "web", true)
	if !f.daemon.sessions.has("web") || f.cli.sessions.has("web") {
		t.Fatal("the commands did not go through the daemon's connection")
	}
}

// The daemon may get the end of the request's line apart from the rest, which
// happens for requests as long as its buffer. It is not part of the input.
func TestStreamExecRequestInTwoPieces(t *testing.T) {
	f := newRelayFleet(t, plainShell)
	server, err := f.cli.GetServer("web")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	target := f.cli.directTargetFor(server)
	session, conn, err := f.cli.controlOpen(ctx, controlRequestSpec{
		kind: controlTypeExecStream, server: "web", direct: &target, requireCapability: controlCapExecStream, requireMutualAuth: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	request, err := json.Marshal(reverseControlRequest{ClientProof: session.proof, Type: controlTypeExecStream, Server: "web", Direct: &target,
		Exec: &transport.ExecStreamSpec{Command: "cat"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, piece := range [][]byte{request, []byte("\n")} {
		if _, err := conn.Write(piece); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	decoder := json.NewDecoder(session.reader)
	var response reverseControlResponse
	if err := decoder.Decode(&response); err != nil || response.Error != nil {
		t.Fatalf("%+v, %v", response.Error, err)
	}
	rest, err := afterJSONLine(decoder.Buffered(), session.reader)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code, err := execwire.Run(rest, conn, execwire.Stdio{Stdin: strings.NewReader("all of it"), Stdout: &out, Stderr: &errOut})
	if err != nil || code != 0 || out.String() != "all of it" {
		t.Fatalf("code %d, %q, %q, %v", code, out.String(), errOut.String(), err)
	}
}

func TestStreamExecAgentWithoutExecChannel(t *testing.T) {
	f := newRelayFleet(t, withoutExecStream)
	f.cli.DisconnectPooledSessions()
	checkStreamedExec(t, f.cli, "web")
	checkStreamCancel(t, f.cli, "web", true)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got := streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "echo hi", User: me.Username}, nil); got.err != nil || got.out != "hi\n" {
		t.Fatalf("as the agent's user: %+v (%v)", got, got.err)
	}
	got := streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "echo hi", User: "no-such-user"}, nil)
	if got.err != nil || got.code != 255 || got.out != "" || !strings.Contains(got.errOut, "too old") {
		t.Fatalf("as another user: %+v (%v)", got, got.err)
	}
}

func TestStreamExecRefusals(t *testing.T) {
	f := newRelayFleet(t, plainShell)
	f.cli.DisconnectPooledSessions()
	got := streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "echo hi", User: "no-such-user"}, nil)
	if !isExecRefusal(got.err) || !transport.RequestNotSent(got.err) || got.out != "" {
		t.Fatalf("unknown user: %+v (%v)", got, got.err)
	}
	got = streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: strings.Repeat("x", 300<<10)}, nil)
	if !isExecRefusal(got.err) {
		t.Fatalf("oversized command: %v", got.err)
	}
	// Longer than a program's argument may be: the server says so.
	got = streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: ": " + strings.Repeat("x", 140<<10)}, nil)
	if !isExecRefusal(got.err) && got.code != 0 { // only Linux has this limit
		t.Fatalf("command of 140 KiB: %+v (%v)", got, got.err)
	}
	if _, err := f.cli.StreamExec(context.Background(), "nope", transport.ExecStreamSpec{Command: "true"}, 0, transport.ExecStdio{Stdout: io.Discard, Stderr: io.Discard}); !transport.RequestNotSent(err) {
		t.Fatalf("unknown server: %v", err)
	}
}

// A command holds its connection for as long as it runs, also past the time a
// forgotten lease does.
func TestStreamExecHoldsItsConnection(t *testing.T) {
	entry := &pooledServer{lastUsed: time.Now().Add(-time.Hour), holds: 1}
	if entry.expiredLocked(time.Now().Add(2 * maxLeaseHold)) {
		t.Fatal("a connection with a running command counts as idle")
	}
	entry.holds = 0
	if !entry.expiredLocked(time.Now()) {
		t.Fatal("an idle connection does not count as idle")
	}
}

func TestStreamExecReverse(t *testing.T) {
	for name, adjust := range map[string]func(*agent.Server){"current": plainShell, "old": withoutExecStream} {
		t.Run(name, func(t *testing.T) {
			f := newRelayFleet(t)
			if err := f.cli.AddServer(ServerRecord{Name: "rev", Address: "unknown", Mode: transport.ModeReverse, User: "cenvero-agent", EnrollSecret: testReverseEnroll}); err != nil {
				t.Fatal(err)
			}
			clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:41003", "127.0.0.1:9443")
			go func() { _ = f.hub.ServeConn(serverConn) }()
			srv := agent.Server{Mode: transport.ModeReverse, HostKeyPath: filepath.Join(t.TempDir(), "key")}
			adjust(&srv)
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan struct{})
			options := agent.ReverseOptions{
				EnrollToken: testReverseEnroll, ControllerFingerprint: testControllerFingerprint(t, f.cli),
				ControllerAddress: "127.0.0.1:9443", ServerName: "rev",
				KnownHostsPath:     filepath.Join(t.TempDir(), "known_hosts"),
				MetricsQueuePath:   filepath.Join(t.TempDir(), "metrics.jsonl"),
				NetworkDialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil },
			}
			go func() { defer close(ended); _ = agent.RunReverse(ctx, options, srv) }()
			t.Cleanup(func() { stop(); f.hub.Close(); _ = clientConn.Close(); <-ended })
			waitForReverseSession(t, f.hub, "rev")

			if name == "old" {
				got := streamExec(t, f.cli, "rev", transport.ExecStreamSpec{Command: "echo hi"}, nil)
				var tooOld *AgentTooOldError
				if !errors.As(got.err, &tooOld) || got.out != "" {
					t.Fatalf("an agent that cannot stream: %+v (%v)", got, got.err)
				}
				return
			}
			checkStreamedExec(t, f.cli, "rev")
			checkStreamCancel(t, f.cli, "rev", false)
		})
	}
}
