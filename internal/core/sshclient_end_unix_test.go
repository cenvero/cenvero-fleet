// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/transport"
)

// FND-0063 / D16: when `fleet ssh` is ended on purpose (a signal, or the web
// console closing its terminal, both of which cancel the context), the remote
// shell ends at once instead of waiting out the reconnect grace.
func TestSSHContextCancelEndsRemoteShell(t *testing.T) {
	app := sshTestApp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.Server{
		Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub"),
		// Never the developer's login shell or home.
		SessionShell: "/bin/sh", SessionHome: t.TempDir(),
	}
	agentCtx, stopAgent := context.WithCancel(context.Background())
	agentDone := make(chan struct{})
	go func() { defer close(agentDone); _ = srv.Serve(agentCtx, ln) }()
	t.Cleanup(func() { stopAgent(); <-agentDone })
	if err := app.AddServer(ServerRecord{Name: "web", Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port,
		Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	if err := app.ReconnectServer("web", true); err != nil { // pin the host key
		t.Fatalf("ReconnectServer: %v", err)
	}

	// Piped stdin (kept open, so the session does not end by itself) and a
	// pipe for the shell's output.
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinR, stdoutW
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = stdinW.Close()
		_ = stdinR.Close()
		_ = stdoutW.Close()
		_ = stdoutR.Close()
	})
	pidCh := make(chan int, 1)
	go func() {
		re := regexp.MustCompile(`shell-pid-(\d+)`)
		sc := bufio.NewScanner(stdoutR)
		sc.Split(bufio.ScanRunes)
		var seen bytes.Buffer
		for sc.Scan() {
			seen.Write(sc.Bytes())
			if m := re.FindSubmatch(seen.Bytes()); m != nil && !bytes.HasSuffix(seen.Bytes(), m[1]) {
				pid, _ := strconv.Atoi(string(m[1]))
				pidCh <- pid
				return
			}
		}
	}()
	if _, err := stdinW.WriteString("echo shell-pid-$$\n"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- app.RunSSHSessionContext(ctx, "web", &bytes.Buffer{}) }()

	var pid int
	select {
	case pid = <-pidCh:
	case <-time.After(30 * time.Second):
		t.Fatal("the remote shell printed no PID")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, ErrSSHSessionEnded) || !errors.Is(err, context.Canceled) {
			t.Fatalf("RunSSHSessionContext() error = %v, want the session ended by the context", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunSSHSessionContext did not return after its context was cancelled")
	}

	// The agent ends the shell and reaps it. Well inside the 10-minute grace.
	deadline := time.Now().Add(10 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("remote shell %d still running after the session was ended", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
