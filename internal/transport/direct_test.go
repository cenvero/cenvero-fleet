// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestDirectHelloRoundTrip(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	keysDir := filepath.Join(tempDir, "controller-keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatalf("GenerateKeySet() error = %v", err)
	}

	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(tempDir, "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(keysDir, "id_ed25519.pub"),
	}
	clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
	defer clientConn.Close()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ServeConn(serverConn)
	}()

	connector := transport.Connector{
		Mode:             transport.ModeDirect,
		Username:         "cenvero-agent",
		PrivateKeyPath:   filepath.Join(keysDir, "id_ed25519"),
		KnownHostsPath:   filepath.Join(tempDir, "known_hosts"),
		AcceptNewHostKey: false,
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientConn, nil
		},
	}

	session, err := connector.DialContext(context.Background(), transport.ServerTarget{
		Name:    "test-agent",
		Address: "127.0.0.1",
		Port:    2222,
		Mode:    transport.ModeDirect,
		User:    "cenvero-agent",
	})
	if err != nil {
		t.Fatalf("DialContext() error = %v", err)
	}
	defer session.Close()

	hello, err := session.Hello(context.Background(), "controller-1")
	if err != nil {
		t.Fatalf("Hello() error = %v", err)
	}
	if hello.NodeName == "" {
		t.Fatalf("hello payload node name should not be empty")
	}
	if hello.Transport != transport.ModeDirect.String() {
		t.Fatalf("hello transport = %s, want %s", hello.Transport, transport.ModeDirect)
	}
	if session.HostKeyFingerprint == "" {
		t.Fatalf("session host key fingerprint should not be empty")
	}

	oldAgentMarker := filepath.Join(tempDir, "old-agent-must-not-run")
	session.SetCapabilities(nil)
	oldCtx, stopOld := context.WithCancel(context.Background())
	_, oldErr := session.Call(oldCtx, proto.Envelope{
		Action:  "shell.exec",
		Payload: proto.ExecPayload{Command: fmt.Sprintf("touch %q", oldAgentMarker)},
	})
	stopOld()
	if oldErr == nil || !strings.Contains(oldErr.Error(), proto.CapabilityRequestCancel) {
		t.Fatalf("old-agent deadline-free exec error = %v, want capability refusal", oldErr)
	}
	if _, err := os.Stat(oldAgentMarker); !os.IsNotExist(err) {
		t.Fatalf("fail-closed old-agent execution reached remote process: %v", err)
	}
	session.SetCapabilities(hello.Capabilities)

	marker := filepath.Join(tempDir, "must-not-be-created")
	execCtx, cancelExec := context.WithTimeout(context.Background(), 100*time.Millisecond)
	execResp, execErr := session.Call(execCtx, proto.Envelope{
		Action:  "shell.exec",
		Payload: proto.ExecPayload{Command: fmt.Sprintf("sleep 0.5; touch %q", marker)},
	})
	cancelExec()
	// The caller and the agent both hold the deadline, and either may notice
	// it first: the call then ends with the caller's context error, or with
	// the agent's reply that it killed the command at the deadline. Both mean
	// the command timed out; which one wins is scheduling.
	if !errors.Is(execErr, context.DeadlineExceeded) {
		if execErr != nil {
			t.Fatalf("timed exec error = %v, want context deadline exceeded or a timed-out result", execErr)
		}
		res, err := proto.DecodePayload[proto.ExecResult](execResp.Payload)
		if err != nil || !res.TimedOut {
			t.Fatalf("timed exec returned %+v (decode err %v), want a timed-out result or context deadline exceeded", res, err)
		}
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("timed-out remote process group survived and created marker: %v", err)
	}

	cancelMarker := filepath.Join(tempDir, "cancel-must-not-be-created")
	started := filepath.Join(tempDir, "cancel-started")
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelResult := make(chan error, 1)
	go func() {
		_, err := session.Call(cancelCtx, proto.Envelope{
			Action:  "shell.exec",
			Payload: proto.ExecPayload{Command: fmt.Sprintf("touch %q; sleep 0.5; touch %q", started, cancelMarker)},
		})
		cancelResult <- err
	}()
	waitForFile(t, started)
	cancel()
	select {
	case err := <-cancelResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("deadline-free cancelled exec error = %v, want context canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deadline-free cancelled exec did not return")
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(cancelMarker); !os.IsNotExist(err) {
		t.Fatalf("cancelled remote process group survived and created marker: %v", err)
	}

	response, err := session.Call(context.Background(), proto.Envelope{
		Action:  "shell.exec",
		Payload: proto.ExecPayload{Command: "printf reusable"},
	})
	if err != nil {
		t.Fatalf("post-cancellation call failed: %v", err)
	}
	result, err := proto.DecodePayload[proto.ExecResult](response.Payload)
	if err != nil || result.Stdout != "reusable" {
		t.Fatalf("post-cancellation result = %#v, err=%v", result, err)
	}

	data, err := os.ReadFile(filepath.Join(tempDir, "known_hosts"))
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if !strings.Contains(string(data), "127.0.0.1") {
		t.Fatalf("known_hosts should contain localhost entry, got %q", string(data))
	}
	if err := session.Close(); err != nil {
		t.Fatalf("session.Close() error = %v", err)
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("server exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("server did not exit")
	}
}

func TestDialContextBoundsStalledSSHHandshake(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	keysDir := filepath.Join(tempDir, "keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	clientConn, peerConn := net.Pipe()
	defer peerConn.Close()
	connector := transport.Connector{
		PrivateKeyPath: filepath.Join(keysDir, "id_ed25519"),
		KnownHostsPath: filepath.Join(tempDir, "known_hosts"),
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientConn, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := connector.DialContext(ctx, transport.ServerTarget{Address: "127.0.0.1", Port: 2222})
	if err == nil {
		t.Fatal("stalled SSH handshake unexpectedly succeeded")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled handshake ignored deadline and took %s", elapsed)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s was not created before timeout", path)
}

// hostKeyDialFixture is a direct-mode agent on an in-memory connection and a
// connector whose known_hosts starts empty.
type hostKeyDialFixture struct {
	dir            string
	knownHosts     string
	agentHostKey   ssh.PublicKey
	connector      transport.Connector
	authorizedKeys string
}

func newHostKeyDialFixture(t *testing.T) *hostKeyDialFixture {
	t.Helper()
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "controller-keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	hostKeyPath := filepath.Join(dir, "agent_host_key")
	signer, err := fleetcrypto.EnsureEd25519Signer(hostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	f := &hostKeyDialFixture{
		dir:            dir,
		knownHosts:     filepath.Join(dir, "known_hosts"),
		agentHostKey:   signer.PublicKey(),
		authorizedKeys: filepath.Join(keysDir, "id_ed25519.pub"),
	}
	f.connector = transport.Connector{
		Mode:           transport.ModeDirect,
		Username:       "cenvero-agent",
		PrivateKeyPath: filepath.Join(keysDir, "id_ed25519"),
		KnownHostsPath: f.knownHosts,
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
			server := agent.Server{
				Mode:               transport.ModeDirect,
				HostKeyPath:        hostKeyPath,
				AuthorizedKeysPath: f.authorizedKeys,
			}
			go func() { _ = server.ServeConn(serverConn) }()
			t.Cleanup(func() { _ = clientConn.Close() })
			return clientConn, nil
		},
	}
	return f
}

func (f *hostKeyDialFixture) dial(t *testing.T) (*transport.Session, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := f.connector.DialContext(ctx, transport.ServerTarget{Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect})
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

func (f *hostKeyDialFixture) lookup(t *testing.T, key ssh.PublicKey) string {
	t.Helper()
	cb, err := knownhosts.New(f.knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	err = cb("127.0.0.1:2222", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}, key)
	if err == nil {
		return "known"
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		t.Fatal(err)
	}
	if len(keyErr.Want) == 0 {
		return "unknown"
	}
	return "mismatch"
}

// TestDialContextDoesNotPinWhenAuthFails: a first dial that reaches an SSH
// server which then refuses the controller key must not leave that server's
// key pinned (FND-0081).
func TestDialContextDoesNotPinWhenAuthFails(t *testing.T) {
	t.Parallel()
	f := newHostKeyDialFixture(t)
	other := filepath.Join(f.dir, "other-keys")
	if err := fleetcrypto.GenerateKeySet(other, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	f.authorizedKeys = filepath.Join(other, "id_ed25519.pub")

	if _, err := f.dial(t); err == nil {
		t.Fatal("dial with an unauthorized controller key succeeded")
	}
	if got := f.lookup(t, f.agentHostKey); got != "unknown" {
		t.Fatalf("host key after a failed authentication = %s, want unknown (not pinned)", got)
	}
}

// TestDialContextReportsHostKeyOutcome: the session says whether the dial
// pinned the key on first use or found it known (FND-0080).
func TestDialContextReportsHostKeyOutcome(t *testing.T) {
	t.Parallel()
	f := newHostKeyDialFixture(t)
	first, err := f.dial(t)
	if err != nil {
		t.Fatal(err)
	}
	if first.HostKeyOutcome != "pinned" {
		t.Fatalf("first dial outcome = %q, want pinned", first.HostKeyOutcome)
	}
	if got := f.lookup(t, f.agentHostKey); got != "known" {
		t.Fatalf("host key after first dial = %s, want known", got)
	}
	second, err := f.dial(t)
	if err != nil {
		t.Fatal(err)
	}
	if second.HostKeyOutcome != "known" {
		t.Fatalf("second dial outcome = %q, want known", second.HostKeyOutcome)
	}
}

// TestDialContextChangedHostKeyIsTyped: a dial refused for a changed host key
// returns an error callers can recognise with errors.As (FND-0093).
func TestDialContextChangedHostKeyIsTyped(t *testing.T) {
	t.Parallel()
	f := newHostKeyDialFixture(t)
	pub := otherHostKey(t)
	if err := os.WriteFile(f.knownHosts, []byte(knownhosts.Line([]string{"127.0.0.1:2222"}, pub)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.dial(t)
	var mismatch *transport.HostKeyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("dial error %v is not a *transport.HostKeyMismatchError", err)
	}
	if mismatch.Presented != ssh.FingerprintSHA256(f.agentHostKey) {
		t.Fatalf("presented = %s, want %s", mismatch.Presented, ssh.FingerprintSHA256(f.agentHostKey))
	}
}

// TestDialContextRepinRequiresExpectedFingerprint: --accept-new-host-key with
// an expected fingerprint re-pins only the key the operator verified
// (FND-0082).
func TestDialContextRepinRequiresExpectedFingerprint(t *testing.T) {
	t.Parallel()
	f := newHostKeyDialFixture(t)
	old := otherHostKey(t)
	before := []byte(knownhosts.Line([]string{"127.0.0.1:2222"}, old) + "\n")
	if err := os.WriteFile(f.knownHosts, before, 0o600); err != nil {
		t.Fatal(err)
	}
	f.connector.AcceptNewHostKey = true
	f.connector.ExpectedHostKeyFingerprint = ssh.FingerprintSHA256(old)
	if _, err := f.dial(t); err == nil {
		t.Fatal("re-pin accepted a key other than the expected fingerprint")
	}
	if after, _ := os.ReadFile(f.knownHosts); string(after) != string(before) {
		t.Fatalf("known_hosts changed on a refused re-pin: %q", after)
	}

	f.connector.ExpectedHostKeyFingerprint = ssh.FingerprintSHA256(f.agentHostKey)
	session, err := f.dial(t)
	if err != nil {
		t.Fatalf("re-pin of the expected key: %v", err)
	}
	if session.HostKeyOutcome != "replaced" {
		t.Fatalf("outcome = %q, want replaced", session.HostKeyOutcome)
	}
	if got := f.lookup(t, f.agentHostKey); got != "known" {
		t.Fatalf("agent key after re-pin = %s", got)
	}
}

// otherHostKey returns a fresh ed25519 public key that is not the agent's.
func otherHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
