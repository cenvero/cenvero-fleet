// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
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

// TestHandshakeSlotsCapDropsExcessConnections proves that Serve closes a
// connection on arrival once maxConcurrentHandshakes others are still in their
// handshake, and that a slot is free again as soon as one of them ends. This
// guards against an unauthenticated half-open flood exhausting goroutines/fds.
func TestHandshakeSlotsCapDropsExcessConnections(t *testing.T) {
	captureAgentEvents(t)
	waitForHandshakeSlots(t, 0)
	signer, line := testUserKey(t)
	path := writeAuthorizedKeys(t, line)
	listener := newChanListener()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- Server{HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: path}.Serve(ctx, listener)
	}()
	var silent []net.Conn
	defer func() {
		cancel()
		<-served
		for _, conn := range silent {
			_ = conn.Close()
		}
		waitForHandshakeSlots(t, 0)
	}()

	source := func(i int) net.Addr { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(i)), Port: 1000} }
	for i := range maxConcurrentHandshakes {
		agentSide, peerSide := net.Pipe()
		silent = append(silent, peerSide)
		listener.conns <- sourceConn{Conn: agentSide, remote: source(i / maxHandshakesPerSource)}
	}

	agentSide, peerSide := net.Pipe()
	defer peerSide.Close()
	listener.conns <- sourceConn{Conn: agentSide, remote: source(200)}
	_ = peerSide.SetDeadline(time.Now().Add(5 * time.Second))
	if n, err := peerSide.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("a connection beyond the cap read %d bytes, %v; want it closed at once", n, err)
	}

	_ = silent[0].Close()
	waitForHandshakeSlots(t, maxConcurrentHandshakes-1)
	agentConn, controllerConn := testutil.NewBufferedConnPair("198.51.100.1:2222", "192.0.2.201:2000")
	defer controllerConn.Close()
	listener.conns <- agentConn
	conn, _, _, err := ssh.NewClientConn(controllerConn, "agent", &ssh.ClientConfig{
		User:            "fleet",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- in-memory test connection
	})
	if err != nil {
		t.Fatalf("the slot of a connection that ended was not reused: %v", err)
	}
	_ = conn.Close()
}

// waitForHandshakeSlots waits until at most n handshakes are in progress.
func waitForHandshakeSlots(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(handshakeSlots) > n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d handshake slots are still taken, want at most %d", len(handshakeSlots), n)
		}
	}
}

func writeAuthorizedKeys(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// lockedBuffer is a bytes.Buffer safe for concurrent use.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureAgentEvents sends the agent's log to a buffer for this test, with
// nothing counted against the refusal limit yet.
func captureAgentEvents(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	set := func(out io.Writer) (previous io.Writer) {
		agentEvents.mu.Lock()
		defer agentEvents.mu.Unlock()
		previous, agentEvents.out = agentEvents.out, out
		agentEvents.window, agentEvents.refused = time.Time{}, 0
		return previous
	}
	previous := set(buf)
	t.Cleanup(func() { set(previous) })
	return buf
}

// waitForEvent waits for the agent's log to hold every one of parts.
func waitForEvent(t *testing.T, log *lockedBuffer, parts ...string) {
	t.Helper()
	missing := ""
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		missing = ""
		for _, part := range parts {
			if !strings.Contains(log.String(), part) {
				missing = part
			}
		}
		if missing == "" {
			return
		}
	}
	t.Fatalf("the agent's log does not hold %q:\n%s", missing, log.String())
}

// FND-0226: the managed host has its own record of who connected, who was
// refused, and who changed whom it trusts.
func TestAgentRecordsAuthenticationAndTrustChanges(t *testing.T) {
	events := captureAgentEvents(t)
	signer, line := testUserKey(t)
	stranger, strangerLine := testUserKey(t)
	address := startDirectAgent(t, writeAuthorizedKeys(t, line))

	if client, err := dialDirectAgent(t, address, stranger); err == nil {
		_ = client.Close()
		t.Fatal("an unknown key was accepted")
	}
	waitForEvent(t, events, "refused publickey authentication from 127.0.0.1:", ssh.FingerprintSHA256(stranger.PublicKey()))

	client, err := dialDirectAgent(t, address, signer)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	fingerprint := ssh.FingerprintSHA256(signer.PublicKey())
	waitForEvent(t, events, "accepted key "+fingerprint+" from 127.0.0.1:")

	resp, err := callDirectAgent(t, client, proto.Envelope{Action: "auth.update_keys", Payload: proto.AuthorizedKeysPayload{AddKeys: []string{strangerLine}}})
	if err != nil || resp.Error != nil {
		t.Fatalf("auth.update_keys = %+v, %v", resp.Error, err)
	}
	waitForEvent(t, events, "authorized keys update (add: "+ssh.FingerprintSHA256(stranger.PublicKey())+"; remove: none) requested by key "+fingerprint)
}

func TestRefusalEventsAreBoundedAndCleaned(t *testing.T) {
	var buf bytes.Buffer
	now := time.Unix(1000, 0)
	log := &eventLog{out: &buf, now: func() time.Time { return now }}
	for range maxRefusalEventsPerMinute + 5 {
		log.refusal("refused %s", "x\x1b[2J\ny")
	}
	if got := strings.Count(buf.String(), "\n"); got != maxRefusalEventsPerMinute {
		t.Fatalf("%d lines were logged in a minute, want %d", got, maxRefusalEventsPerMinute)
	}
	if strings.Contains(buf.String(), "\x1b") {
		t.Fatalf("a peer's control characters reached the log: %q", buf.String())
	}
	log.event("accepted") // an authorised peer is never held back
	buf.Reset()
	now = now.Add(time.Minute)
	log.refusal("refused again")
	if got := buf.String(); !strings.Contains(got, "5 more refused connections") || !strings.Contains(got, "refused again") {
		t.Fatalf("the next minute logged %q, want the count of dropped lines and the new one", got)
	}
}

// FND-0227: an RSA key authenticates with SHA-2 signatures and not with SHA-1.
func TestRSAUserKeyNeedsSHA2(t *testing.T) {
	captureAgentEvents(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	address := startDirectAgent(t, writeAuthorizedKeys(t, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))))
	for algorithm, want := range map[string]bool{ssh.KeyAlgoRSA: false, ssh.KeyAlgoRSASHA256: true, ssh.KeyAlgoRSASHA512: true} {
		limited, err := ssh.NewSignerWithAlgorithms(signer.(ssh.AlgorithmSigner), []string{algorithm})
		if err != nil {
			t.Fatal(err)
		}
		client, err := dialDirectAgent(t, address, limited)
		if err == nil {
			_ = client.Close()
		}
		if (err == nil) != want {
			t.Errorf("%s: dial error = %v, want accepted = %v", algorithm, err, want)
		}
	}
}

// FND-0072: a host key no controller accepts stops the agent with an error
// that names it, instead of failing every connection.
func TestServeRefusesAnUnusableHostKey(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "host_key")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Server{HostKeyPath: path, AuthorizedKeysPath: "unused"}.Serve(context.Background(), newChanListener())
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "ecdsa") {
		t.Fatalf("Serve() error = %v, want one naming the host key and its type", err)
	}
}

// failingListener fails the first Accept calls with errs.
type failingListener struct {
	*chanListener
	errs []error
}

func (l *failingListener) Accept() (net.Conn, error) {
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept4", err)}
	}
	return l.chanListener.Accept()
}

// FND-0228: running out of descriptors for a moment must not end the agent.
func TestServeSurvivesTemporaryAcceptErrors(t *testing.T) {
	events := captureAgentEvents(t)
	signer, line := testUserKey(t)
	server := Server{HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: writeAuthorizedKeys(t, line)}
	listener := &failingListener{newChanListener(), []error{syscall.EMFILE, syscall.ENFILE, syscall.EMFILE}}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listener) }()

	agentSide, controllerSide := testutil.NewBufferedConnPair("198.51.100.1:2222", "192.0.2.3:2000")
	defer controllerSide.Close()
	select {
	case listener.conns <- agentSide:
	case err := <-served:
		t.Fatalf("Serve ended on a temporary error: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Serve stopped accepting")
	}
	conn, _, _, err := ssh.NewClientConn(controllerSide, "agent", &ssh.ClientConfig{
		User:            "fleet",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- in-memory test connection
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	waitForEvent(t, events, "cannot accept a connection")
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("Serve() after cancel = %v", err)
	}

	broken := &failingListener{newChanListener(), []error{syscall.EINVAL}}
	if err := server.Serve(context.Background(), broken); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("Serve() on a broken listener = %v, want its error", err)
	}
}

// FND-0229: a connection over the per-key limit is told why, and the limit
// leaves room for several operators sharing the controller's key.
func TestConnectionOverThePerKeyLimitIsToldWhy(t *testing.T) {
	events := captureAgentEvents(t)
	if maxConnectionsPerIdentity < 32 {
		t.Errorf("one controller key may hold only %d connections", maxConnectionsPerIdentity)
	}
	signer, line := testUserKey(t)
	address := startDirectAgent(t, writeAuthorizedKeys(t, line))
	identity := ssh.FingerprintSHA256(signer.PublicKey())
	for range maxConnectionsPerIdentity {
		if !directConnectionLimits.acquire(identity) {
			t.Fatal("the limit was reached early")
		}
		defer directConnectionLimits.release(identity)
	}
	client, err := dialDirectAgent(t, address, signer)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _, err = client.OpenChannel(transport.RPCChannelType, nil)
	if !transport.ChannelOpenRejected(err) || !strings.Contains(err.Error(), "too many open connections") {
		t.Fatalf("OpenChannel() error = %v, want the reason", err)
	}
	waitForEvent(t, events, "too many open connections")
}

// panicOnceUpdater panics on the first update and succeeds afterwards.
type panicOnceUpdater struct{ calls *atomic.Int32 }

func (u panicOnceUpdater) Apply(context.Context, proto.UpdateApplyPayload) (UpdateOperation, error) {
	if u.calls.Add(1) == 1 {
		panic("malformed manifest")
	}
	return UpdateOperation{Result: proto.UpdateApplyResult{Version: "v9"}}, nil
}

// FND-0225: a panic while applying an update must not leave every later one
// refused as already in progress.
func TestUpdateWorksAgainAfterAPanic(t *testing.T) {
	captureAgentEvents(t)
	updater := panicOnceUpdater{new(atomic.Int32)}
	call := func() (proto.Envelope, error) {
		controllerSide, agentSide := newPipeRPCChannelPair()
		go func() {
			defer guardPanic("test rpc channel")
			Server{Mode: transport.ModeDirect, Updater: updater}.serveRPC(agentSide)
		}()
		defer controllerSide.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return (&transport.Session{Channel: controllerSide}).Call(ctx, proto.Envelope{Action: "update.apply", Payload: proto.UpdateApplyPayload{}})
	}
	if resp, err := call(); err == nil {
		t.Fatalf("the panicking update was answered: %+v", resp)
	}
	resp, err := call()
	if err != nil || resp.Error != nil {
		t.Fatalf("update after a panic = %+v, %v", resp.Error, err)
	}
}

// blockingReader is a FileManager whose Read runs until it is cancelled.
type blockingReader struct {
	FileManager
	started chan struct{}
}

func (r blockingReader) Read(ctx context.Context, _ proto.FileReadPayload) (proto.FileReadResult, error) {
	close(r.started)
	<-ctx.Done()
	return proto.FileReadResult{}, ctx.Err()
}

// file.read runs with the request's context like every other file action, so
// the controller can cancel it.
func TestFileReadIsCancelled(t *testing.T) {
	controllerSide, agentSide := newPipeRPCChannelPair()
	defer controllerSide.Close()
	reader := blockingReader{started: make(chan struct{})}
	go Server{Mode: transport.ModeDirect, FileManager: reader}.serveRPC(agentSide)
	session := &transport.Session{Channel: controllerSide}
	session.SetCapabilities([]string{proto.CapabilityRequestCancel})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := session.Call(ctx, proto.Envelope{Action: proto.ActionFileRead, Payload: proto.FileReadPayload{Path: "/x"}})
		result <- err
	}()
	<-reader.started
	cancel()
	select {
	case err := <-result:
		// Usable means the agent answered the cancelled request.
		if !errors.Is(err, context.Canceled) || !transport.SessionUsableAfterError(err) {
			t.Fatalf("cancelled file.read: err = %v, session usable = %v", err, transport.SessionUsableAfterError(err))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("file.read did not notice the cancellation")
	}
}

func runAgentCommand(t *testing.T, args ...string) (stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // whatever starts stops at once
	var out, errOut lockedBuffer
	root := NewRootCommand()
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err = root.ExecuteContext(ctx)
	return errOut.String(), err
}

// FND-0124: an empty --listen (an unset variable in a unit file) used to
// listen on every interface, on a random port.
func TestServeRefusesAnEmptyListenAddress(t *testing.T) {
	_, line := testUserKey(t)
	keys, host := writeAuthorizedKeys(t, line), filepath.Join(t.TempDir(), "host_key")
	for _, listen := range []string{"", "  "} {
		if _, err := runAgentCommand(t, "serve", "--listen", listen, "--authorized-keys", keys, "--host-key", host); err == nil || !strings.Contains(err.Error(), "--listen is empty") {
			t.Errorf("--listen %q: error = %v", listen, err)
		}
	}
	if _, err := runAgentCommand(t, "serve", "--listen", "127.0.0.1:0", "--authorized-keys", keys, "--host-key", host); err != nil {
		t.Errorf("a normal address: error = %v", err)
	}
}

// FND-0125: a token on the command line is readable by every local user.
func TestEnrollTokenOnTheCommandLineWarns(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for flag, value := range map[string]string{"--enroll-token": "secret-token", "--enroll-token-file": tokenFile} {
		stderr, err := runAgentCommand(t, "reverse", flag, value, "--controller", "127.0.0.1:1", "--server-name", "web",
			"--host-key", filepath.Join(dir, "host_key"), "--known-hosts", filepath.Join(dir, "known_hosts"), "--metrics-queue", filepath.Join(dir, "queue"))
		if err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		if warned := strings.Contains(stderr, "use --enroll-token-file"); warned != (flag == "--enroll-token") {
			t.Errorf("%s: stderr = %q", flag, stderr)
		}
		if strings.Contains(stderr, "secret-token") {
			t.Errorf("%s: the token was printed: %q", flag, stderr)
		}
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
