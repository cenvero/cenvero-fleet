// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// runReverseAttempts runs RunReverse without real waits until dial has been
// called attempts times and the last session has ended.
func runReverseAttempts(t *testing.T, opts ReverseOptions, server Server, attempts int, dial func(n int) (net.Conn, error)) {
	t.Helper()
	const address = "127.0.0.1:9443"
	n := 0
	opts.ControllerAddress, opts.ServerName = address, "rev"
	opts.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		n++
		return dial(n)
	}
	opts.wait = func(context.Context, time.Duration) error {
		if n >= attempts {
			return errStopReverse
		}
		return nil
	}
	server.Mode = transport.ModeReverse
	server.HostKeyPath = filepath.Join(t.TempDir(), "agent_key")
	if err := RunReverse(context.Background(), opts, server); !errors.Is(err, errStopReverse) {
		t.Fatalf("RunReverse stopped by itself: %v", err)
	}
}

func fakeControllerConn(hostKey ssh.Signer) (net.Conn, error) {
	clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:41000", "127.0.0.1:9443")
	go serveFakeController(serverConn, hostKey)
	return clientConn, nil
}

// FND-0197: --accept-new-host-key is not used up by an attempt that never got
// to see the controller's key, and is once a key has been accepted.
func TestAcceptNewHostKeySurvivesFailedDials(t *testing.T) {
	oldKey, newKey, laterKey := newTestHostSigner(t), newTestHostSigner(t), newTestHostSigner(t)
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	pin, err := transport.NewTOFUHostKeyCallback(knownHosts, false, &transport.HostKeyState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pin("127.0.0.1:9443", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9443}, oldKey.PublicKey()); err != nil {
		t.Fatal(err)
	}
	var log syncBuffer
	runReverseAttempts(t, ReverseOptions{KnownHostsPath: knownHosts, AcceptNewHostKey: true, Log: &log}, Server{}, 4, func(n int) (net.Conn, error) {
		switch n {
		case 1, 2:
			return nil, errors.New("controller offline")
		case 3:
			return fakeControllerConn(newKey)
		default:
			return fakeControllerConn(laterKey)
		}
	})
	assertPinnedKeyIs(t, knownHosts, "127.0.0.1:9443", newKey.PublicKey(), oldKey.PublicKey())
	assertPinnedKeyIs(t, knownHosts, "127.0.0.1:9443", newKey.PublicKey(), laterKey.PublicKey())
	if !strings.Contains(log.String(), "changed (possible MITM)") {
		t.Fatalf("the later key was not refused:\n%s", log.String())
	}
}

// FND-0196: an enrollment token file that cannot be removed is reported, and
// the agent serves and reconnects all the same.
func TestReverseServesWhenTheTokenFileCannotBeRemoved(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user cannot remove files from")
	}
	hostKey := newTestHostSigner(t)
	dir := t.TempDir()
	token := filepath.Join(dir, "enroll.token")
	if err := os.WriteFile(token, []byte("one-use-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	var log syncBuffer
	sessions := 0
	runReverseAttempts(t, ReverseOptions{
		KnownHostsPath:        filepath.Join(t.TempDir(), "known_hosts"),
		ControllerFingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()),
		EnrollTokenPath:       token,
		Log:                   &log,
	}, Server{}, 3, func(int) (net.Conn, error) {
		sessions++
		return fakeControllerConn(hostKey)
	})
	if sessions != 3 {
		t.Fatalf("%d sessions, want 3", sessions)
	}
	if n := strings.Count(log.String(), "could not remove the used enrollment token file"); n != 1 {
		t.Fatalf("the leftover token file was reported %d times, want once:\n%s", n, log.String())
	}
}

// FND-0199: requests still running on channels the controller opened are given
// time to end before the next session starts, and one that does not end is
// reported and does not keep the agent offline.
func TestReverseWaitsForInboundHandlersBeforeReconnecting(t *testing.T) {
	old := reverseRPCDrainTimeout
	reverseRPCDrainTimeout = 200 * time.Millisecond
	t.Cleanup(func() { reverseRPCDrainTimeout = old })

	hostKey := newTestHostSigner(t)
	stuck := newBlockingCollector(true)
	t.Cleanup(func() { close(stuck.release) })
	var log syncBuffer
	runReverseAttempts(t, ReverseOptions{
		KnownHostsPath:        filepath.Join(t.TempDir(), "known_hosts"),
		ControllerFingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()),
		Log:                   &log,
	}, Server{MetricsCollector: stuck}, 2, func(n int) (net.Conn, error) {
		if n > 1 {
			return nil, errors.New("controller offline")
		}
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:41000", "127.0.0.1:9443")
		ready := startFakeController(serverConn, hostKey)
		go func() {
			controller := <-ready
			if controller == nil {
				return
			}
			defer controller.conn.Close()
			// The agent's own channel stays idle; the request goes over one
			// the controller opens.
			main, mainReqs, err := (<-controller.chans).Accept()
			if err != nil {
				return
			}
			defer main.Close()
			go ssh.DiscardRequests(mainReqs)
			ch, reqs, err := controller.conn.OpenChannel(transport.RPCChannelType, nil)
			if err != nil {
				return
			}
			go ssh.DiscardRequests(reqs)
			_ = proto.Encode(ch, proto.Envelope{Type: proto.EnvelopeTypeRequest, RequestID: "stuck", Action: "metrics.collect"})
			<-stuck.started
		}()
		return clientConn, nil
	})
	if !strings.Contains(log.String(), "requests of the previous session are still running") {
		t.Fatalf("the running request was not waited for:\n%s", log.String())
	}
}

// FND-0195: without HOME the agent's own files are still at absolute paths, and
// paths given as relative ones are made absolute.
func TestDefaultPathsAreAbsoluteWithoutHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME is not used")
	}
	t.Setenv("HOME", "")
	t.Chdir(t.TempDir())
	for _, path := range []string{DefaultControllerKnownHostsPath(), DefaultMetricsQueuePath(), DefaultHostKeyPath(), agentConfigDir()} {
		// "" when the test user has no home directory in the user database.
		if path != "" && !filepath.IsAbs(path) {
			t.Errorf("default path %q depends on the working directory", path)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunReverse(ctx, ReverseOptions{ControllerAddress: "127.0.0.1:9443", ServerName: "rev", KnownHostsPath: "hosts", MetricsQueuePath: "queue", Log: io.Discard},
		Server{HostKeyPath: filepath.Join(t.TempDir(), "agent_key")}); err != nil {
		t.Fatalf("relative paths: %v", err)
	}
}
