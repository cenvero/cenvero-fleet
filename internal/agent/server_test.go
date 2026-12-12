// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"golang.org/x/crypto/ssh"
)

func TestExecRunnerRejectsUnapprovedCommand(t *testing.T) {
	if _, err := (execRunner{}).Run(context.Background(), "sh", "-c", "exit 0"); err == nil {
		t.Fatal("execRunner accepted an executable outside the fixed allowlist")
	}
}

func TestLoadAuthorizedKeysSkipsMalformedLineWithoutCorruptingNextKey(t *testing.T) {
	t.Parallel()

	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	sshPublicKey, err := ssh.NewPublicKey(publicKey)
	if err != nil {
		t.Fatalf("NewPublicKey() error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "authorized_keys")
	data := append([]byte("not-a-valid-authorized-key\n"), ssh.MarshalAuthorizedKey(sshPublicKey)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(authorized_keys) error = %v", err)
	}

	keys, err := loadAuthorizedKeys(path)
	if err != nil {
		t.Fatalf("loadAuthorizedKeys() error = %v", err)
	}
	if _, ok := keys[string(sshPublicKey.Marshal())]; !ok {
		t.Fatalf("expected valid key after malformed line to be loaded")
	}
}

// TestHandshakeSlotsCapDropsExcessConnections proves the listener's connection
// cap (the counting semaphore that guards the Accept loop) is sized to
// maxConcurrentHandshakes and that, once full, a further non-blocking acquire
// fails — which is exactly the close-and-continue path in Serve. This guards
// against an unauthenticated half-open flood exhausting goroutines/fds.
func TestHandshakeSlotsCapDropsExcessConnections(t *testing.T) {
	if cap(handshakeSlots) != maxConcurrentHandshakes {
		t.Fatalf("handshakeSlots cap = %d, want %d", cap(handshakeSlots), maxConcurrentHandshakes)
	}
	// Fill every slot, then assert the next acquire would be dropped (default case).
	for i := 0; i < maxConcurrentHandshakes; i++ {
		select {
		case handshakeSlots <- struct{}{}:
		default:
			t.Fatalf("could not fill slot %d; semaphore not drained between tests", i)
		}
	}
	dropped := false
	select {
	case handshakeSlots <- struct{}{}:
		<-handshakeSlots // undo so we leave the channel as we found it
	default:
		dropped = true
	}
	// Drain back to empty so other tests start clean.
	for i := 0; i < maxConcurrentHandshakes; i++ {
		<-handshakeSlots
	}
	if !dropped {
		t.Fatalf("expected a connection beyond the cap to be dropped")
	}
}

// deadlineRecordingConn is a net.Conn whose Read fails immediately (so the SSH
// handshake aborts fast) and which records the deadlines serveConn sets on it.
type deadlineRecordingConn struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (c *deadlineRecordingConn) Read([]byte) (int, error)         { return 0, errors.New("no handshake bytes") }
func (c *deadlineRecordingConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *deadlineRecordingConn) Close() error                     { return nil }
func (c *deadlineRecordingConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (c *deadlineRecordingConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (c *deadlineRecordingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *deadlineRecordingConn) SetWriteDeadline(time.Time) error { return nil }
func (c *deadlineRecordingConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadlines = append(c.deadlines, t)
	c.mu.Unlock()
	return nil
}

type dummyAddr struct{}

func (dummyAddr) Network() string { return "pipe" }
func (dummyAddr) String() string  { return "pipe" }

// TestServeConnSetsHandshakeDeadline proves serveConn arms a handshake deadline
// before ssh.NewServerConn (so a stalled peer can't pin a goroutine/fd forever)
// — the missing bound that this fix adds. We don't assert it clears the deadline
// here because the handshake fails fast and never reaches the clear; the cap test
// and the build cover the rest.
func TestServeConnSetsHandshakeDeadline(t *testing.T) {
	s := Server{}
	config := &ssh.ServerConfig{}
	hostSigner, signErr := generateTestSigner(t)
	if signErr != nil {
		t.Fatalf("signer: %v", signErr)
	}
	config.AddHostKey(hostSigner)

	conn := &deadlineRecordingConn{}
	// serveConn returns quickly because the conn's Read fails; we only care that a
	// non-zero handshake deadline was set first.
	_ = s.serveConn(conn, config)

	conn.mu.Lock()
	defer conn.mu.Unlock()
	if len(conn.deadlines) == 0 {
		t.Fatalf("serveConn must set a handshake deadline before the SSH handshake")
	}
	if conn.deadlines[0].IsZero() {
		t.Fatalf("first deadline must be a real (non-zero) timeout, got the clear value")
	}
}

func generateTestSigner(t *testing.T) (ssh.Signer, error) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(priv)
}

func TestIdentityConnectionLimiterCapsPerIdentityAndReleases(t *testing.T) {
	limiter := newIdentityConnectionLimiter(3, 2)
	if !limiter.acquire("key-a") {
		t.Fatal("expected first connection for identity to be accepted")
	}
	if !limiter.acquire("key-a") {
		t.Fatal("expected second connection for identity to be accepted")
	}
	if limiter.acquire("key-a") {
		t.Fatal("third connection for one identity must be rejected")
	}
	if !limiter.acquire("key-b") {
		t.Fatal("independent identity should use remaining aggregate capacity")
	}
	if limiter.acquire("key-c") {
		t.Fatal("aggregate post-auth connection cap must be enforced")
	}
	limiter.release("key-a")
	if !limiter.acquire("key-c") {
		t.Fatal("released post-auth capacity should be reusable")
	}
}

func TestShellResumeIdentityRequires256BitsOfHex(t *testing.T) {
	valid := strings.Repeat("ab", 32)
	if !validShellResumeID(valid) {
		t.Fatal("expected 256-bit hex resume identity to be valid")
	}
	for _, invalid := range []string{"", "abcd", strings.Repeat("z", 64), strings.Repeat("ab", 31)} {
		if validShellResumeID(invalid) {
			t.Fatalf("resume identity %q should be rejected", invalid)
		}
	}
}

// chanListener is a net.Listener fed by the test.
type chanListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return dummyAddr{} }

// sourceConn is one end of a pipe that reports remote as its peer.
type sourceConn struct {
	net.Conn
	remote net.Addr
}

func (c sourceConn) RemoteAddr() net.Addr { return c.remote }

// FND-0219: one unauthenticated source holding every pre-auth handshake
// slot used to make Serve close every other new connection, the
// controller's included. Each source now gets at most
// maxHandshakesPerSource slots, so another source still gets through.
func TestOneSourceCannotTakeEveryHandshakeSlot(t *testing.T) {
	signer, line := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listener := newChanListener()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- Server{HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: path}.Serve(ctx, listener)
	}()

	attacker := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1000}
	var silent []net.Conn
	defer func() {
		cancel()
		<-served
		for _, conn := range silent {
			_ = conn.Close()
		}
		// Leave the package-wide slots as we found them for other tests.
		deadline := time.Now().Add(5 * time.Second)
		for len(handshakeSlots) > 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}()
	for i := 0; i < maxConcurrentHandshakes; i++ {
		agentSide, peerSide := net.Pipe()
		silent = append(silent, peerSide)
		listener.conns <- sourceConn{Conn: agentSide, remote: attacker}
	}

	// A buffered pair: the SSH version exchange has both ends write first.
	agentSide, controllerSide := testutil.NewBufferedConnPair("198.51.100.1:2222", "192.0.2.2:2000")
	defer controllerSide.Close()
	listener.conns <- agentSide
	conn, chans, reqs, err := ssh.NewClientConn(controllerSide, "agent", &ssh.ClientConfig{
		User:            "fleet",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- in-memory test connection
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("a second source could not complete its handshake while one source flooded the listener: %v", err)
	}
	go ssh.DiscardRequests(reqs)
	go func() {
		for newChannel := range chans {
			_ = newChannel.Reject(ssh.Prohibited, "test")
		}
	}()
	_ = conn.Close()
}

func TestHandshakeSourceKey(t *testing.T) {
	if got := handshakeSourceKey(&net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 5}); got != "10.1.2.3" {
		t.Errorf("TCP source = %q", got)
	}
	if got := handshakeSourceKey(dummyAddr{}); got != "pipe:pipe" {
		t.Errorf("non-IP source = %q", got)
	}
}
