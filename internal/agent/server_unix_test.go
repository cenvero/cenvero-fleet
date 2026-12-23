// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// FND-0123: SIGTERM stops the agent through its shutdown path, which kills the
// commands it is running instead of leaving them behind without a timeout.
func TestSIGTERMStopsTheAgentAndItsCommands(t *testing.T) {
	captureAgentEvents(t)
	signer, line := testUserKey(t)
	server := Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: writeAuthorizedKeys(t, line)}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() {
		stopped <- serveUntilStopped(context.Background(), server, func(ctx context.Context, server Server) error {
			return server.Serve(ctx, listener)
		})
	}()
	client, err := dialDirectAgent(t, listener.Addr().String(), signer)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	channel, requests, err := client.OpenChannel(transport.RPCChannelType, nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(requests)
	pidFile := filepath.Join(t.TempDir(), "pid")
	if err := proto.Encode(channel, proto.Envelope{Type: proto.EnvelopeTypeRequest, Action: "shell.exec", RequestID: "r1",
		Payload: proto.ExecPayload{Command: fmt.Sprintf("echo $$ > %q; sleep 60", pidFile)}}); err != nil {
		t.Fatal(err)
	}
	pid := 0
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(5 * time.Millisecond) {
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("the agent stopped with %v", err)
		}
	case <-time.After(shutdownGrace + 10*time.Second):
		t.Fatal("the agent did not stop on SIGTERM")
	}
	// The shell was the agent's child and has been waited for, so it is gone.
	if err := syscall.Kill(pid, 0); err == nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		t.Fatal("the running command outlived the agent")
	}
}

// FND-0221: an authorized_keys file anyone can write grants nobody access; one
// that a particular group can write is reported and keeps working.
func TestAuthorizedKeysTrust(t *testing.T) {
	captureAgentEvents(t)
	signer, line := testUserKey(t)
	path := writeAuthorizedKeys(t, line)
	dir := filepath.Dir(path)
	address := startDirectAgent(t, path)
	for _, c := range []struct {
		name          string
		file, dir     os.FileMode
		wantRefused   bool
		wantInWarning string
	}{
		{"private", 0o600, 0o700, false, ""},
		{"readable by all", 0o644, 0o755, false, ""},
		{"world-writable file", 0o606, 0o700, true, path},
		{"world-writable directory", 0o600, 0o777, true, dir},
		{"sticky world-writable directory", 0o600, 0o777 | os.ModeSticky, false, ""},
	} {
		if err := os.Chmod(path, c.file); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, c.dir); err != nil {
			t.Fatal(err)
		}
		client, err := dialDirectAgent(t, address, signer)
		if err == nil {
			_ = client.Close()
		}
		if (err != nil) != c.wantRefused {
			t.Errorf("%s: dial error = %v, want refused = %v", c.name, err, c.wantRefused)
		}
		var warning strings.Builder
		warnAuthorizedKeys(&warning, path)
		if refused := strings.Contains(warning.String(), "every connection will be refused"); refused != c.wantRefused || !strings.Contains(warning.String(), c.wantInWarning) {
			t.Errorf("%s: start-up warning = %q", c.name, warning.String())
		}
	}
}
