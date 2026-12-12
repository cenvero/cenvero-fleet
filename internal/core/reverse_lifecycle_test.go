// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func lifecycleApp(t *testing.T) *App {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

// idleChannel is an ssh.Channel that is never expected to carry anything:
// reads wait for Close, writes are counted. closeEntered (when set) receives
// a value as Close starts, and Close then waits for releaseClose.
type idleChannel struct {
	written      atomic.Int64
	closed       chan struct{}
	closeOnce    sync.Once
	closeEntered chan struct{}
	releaseClose chan struct{}
}

func newIdleChannel() *idleChannel { return &idleChannel{closed: make(chan struct{})} }

func (c *idleChannel) Read([]byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}
func (c *idleChannel) Write(p []byte) (int, error) {
	c.written.Add(int64(len(p)))
	return len(p), nil
}
func (c *idleChannel) Close() error {
	if c.closeEntered != nil {
		c.closeEntered <- struct{}{}
		<-c.releaseClose
	}
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}
func (c *idleChannel) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}
func (c *idleChannel) CloseWrite() error                              { return nil }
func (c *idleChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c *idleChannel) Stderr() io.ReadWriter                          { return nil }

func auditActions(t *testing.T, app *App) []logs.AuditEntry {
	t.Helper()
	entries, err := app.AuditLog.ReadAll()
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	return entries
}

func findAudit(entries []logs.AuditEntry, action, target string) (logs.AuditEntry, bool) {
	for _, e := range entries {
		if e.Action == action && (target == "" || e.Target == target) {
			return e, true
		}
	}
	return logs.AuditEntry{}, false
}

// FND-0396: a reverse call that fails before its request reaches the channel
// (the caller's deadline passed while it queued, the request cannot be
// encoded) must not tear down the agent's whole session.
func TestReverseCallKeepsSessionWhenRequestWasNeverSent(t *testing.T) {
	app := lifecycleApp(t)
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	channel := newIdleChannel()
	hub.sessions["edge"] = &reverseSession{session: &transport.Session{Mode: transport.ModeReverse, Channel: channel}}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	oversized := proto.Envelope{Action: proto.ActionFileWrite, Binary: make([]byte, proto.MaxBinaryFrameBytes+1)}
	for name, call := range map[string]struct {
		ctx context.Context
		env proto.Envelope
	}{
		"deadline already passed": {cancelled, proto.Envelope{Action: "service.list"}},
		"request too large":       {context.Background(), oversized},
	} {
		_, err := hub.CallContext(call.ctx, "edge", call.env)
		if err == nil || !transport.RequestNotSent(err) {
			t.Fatalf("%s: err = %v, want a not-sent failure", name, err)
		}
		if _, err := hub.Status("edge"); err != nil {
			t.Fatalf("%s: the session was torn down for a request that never left: %v", name, err)
		}
	}
	if channel.isClosed() || channel.written.Load() != 0 {
		t.Fatalf("channel closed=%v written=%d; want untouched", channel.isClosed(), channel.written.Load())
	}

	// A caller that gives up waiting for a free lane on a multiplexed session
	// has sent nothing either, and says so.
	busy := &reverseSession{session: &transport.Session{Mode: transport.ModeReverse, Channel: newIdleChannel()}, lanes: make(chan struct{}, 1), done: make(chan struct{})}
	busy.lanes <- struct{}{}
	hub.sessions["busy"] = busy
	waitCtx, stop := context.WithCancel(context.Background())
	stop()
	if _, err := hub.CallContext(waitCtx, "busy", proto.Envelope{Action: "service.list"}); !transport.RequestNotSent(err) {
		t.Fatalf("lane wait: err = %v, want a not-sent failure", err)
	}
}

// FND-0397: replacing or closing a session must not hold the hub-wide lock
// while the old connection closes, or a close stalled on a silent peer
// freezes every reverse call to every server.
func TestReverseHubClosesSessionsOutsideItsLock(t *testing.T) {
	app := lifecycleApp(t)
	hub := NewReverseHub(app, "token")
	hub.sessions["other"] = &reverseSession{session: &transport.Session{Channel: newIdleChannel()}, info: ReverseSessionInfo{Server: "other"}}

	stalled := newIdleChannel()
	stalled.closeEntered = make(chan struct{}, 1)
	stalled.releaseClose = make(chan struct{})
	hub.sessions["edge"] = &reverseSession{session: &transport.Session{Channel: stalled}}

	replaced := make(chan struct{})
	go func() {
		defer close(replaced)
		hub.setSession("edge", &transport.Session{Channel: newIdleChannel()}, ReverseSessionInfo{Server: "edge"}, nil)
	}()
	waitOn(t, stalled.closeEntered, "the replaced session's close to start")
	statusDone := make(chan error, 1)
	go func() {
		_, err := hub.Status("other")
		statusDone <- err
	}()
	select {
	case err := <-statusDone:
		if err != nil {
			t.Fatalf("Status(other) = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Status for another server blocked while a replaced session was closing")
	}
	close(stalled.releaseClose)
	waitOn(t, replaced, "setSession to return")

	// Close does the same for every session.
	stalledAgain := newIdleChannel()
	stalledAgain.closeEntered = make(chan struct{}, 1)
	stalledAgain.releaseClose = make(chan struct{})
	hub.mu.Lock()
	hub.sessions["edge"] = &reverseSession{session: &transport.Session{Channel: stalledAgain}}
	hub.mu.Unlock()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		hub.Close()
	}()
	waitOn(t, stalledAgain.closeEntered, "Close to start closing the session")
	go func() {
		_, err := hub.Status("edge")
		statusDone <- err
	}()
	select {
	case <-statusDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Status blocked while Close was closing a session")
	}
	close(stalledAgain.releaseClose)
	waitOn(t, closed, "Close to return")
}

func waitOn[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// FND-0393: an unauthenticated peer naming an unknown server gets no
// fleet-wide record scan (no "did you mean" suggestion), a pinned agent's
// reconnect takes no hub-wide lock, and one connection gets a bounded number
// of key lookups.
func TestReverseAuthDoesNoFleetWorkForUnauthenticatedPeers(t *testing.T) {
	app := lifecycleApp(t)
	secret, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	key := newReverseTestKey(t)

	_, err = hub.authorizeAgent(enrollFakeConn{user: "revv"}, key)
	if err == nil || strings.Contains(err.Error(), "did you mean") || strings.Contains(err.Error(), `"rev"`) {
		t.Fatalf("unknown name: err = %v; want a refusal that names no other server", err)
	}

	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev:" + secret}, key); err != nil {
		t.Fatalf("enrollment: %v", err)
	}
	// A pinned agent reconnecting does not wait on the enrollment lock.
	hub.enrollMu.Lock()
	reconnected := make(chan error, 1)
	go func() {
		_, err := hub.authorizeAgent(enrollFakeConn{user: "rev"}, key)
		reconnected <- err
	}()
	select {
	case err := <-reconnected:
		if err != nil {
			hub.enrollMu.Unlock()
			t.Fatalf("pinned reconnect: %v", err)
		}
	case <-time.After(5 * time.Second):
		hub.enrollMu.Unlock()
		t.Fatal("a pinned agent's reconnect waited on the hub-wide enrollment lock")
	}
	// Nor does a wrong token.
	wrong := make(chan error, 1)
	go func() {
		_, err := hub.authorizeAgent(enrollFakeConn{user: "rev:wrong"}, newReverseTestKey(t))
		wrong <- err
	}()
	select {
	case err := <-wrong:
		if err == nil {
			t.Error("a wrong token was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Error("a wrong token waited on the hub-wide enrollment lock")
	}
	hub.enrollMu.Unlock()

	check := &agentKeyCheck{hub: hub}
	for i := 0; i < maxReverseKeyLookups; i++ {
		_, _ = check.check(enrollFakeConn{user: "ghost"}, newReverseTestKey(t))
	}
	if _, err := check.check(enrollFakeConn{user: "rev"}, key); err == nil || !strings.Contains(err.Error(), "too many keys") {
		t.Fatalf("lookup %d on one connection: err = %v, want it refused without a lookup", maxReverseKeyLookups+1, err)
	}
}

// FND-0394: a valid pending enrollment token lets an agent replace the pinned
// key (the documented recovery after key loss, and the way to revoke a stolen
// key); the replaced key stops working and its live session is dropped.
func TestReverseEnrollTokenReplacesPinnedKey(t *testing.T) {
	app := lifecycleApp(t)
	first, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: first}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	oldKey, newKey := newReverseTestKey(t), newReverseTestKey(t)
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev:" + first}, oldKey); err != nil {
		t.Fatalf("first enrollment: %v", err)
	}
	// The old key's agent is connected.
	oldChannel := newIdleChannel()
	hub.sessions["rev"] = &reverseSession{session: &transport.Session{Channel: oldChannel}, info: ReverseSessionInfo{Server: "rev"}}

	// Without a token a different key is refused, as before.
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev"}, newKey); err == nil {
		t.Fatal("a different key without a token was accepted")
	}
	// The operator mints a new token (`fleet server enroll-token`).
	second, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.updateExistingServer("rev", func(s *ServerRecord) bool { s.EnrollSecret = second; return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev:wrong"}, newKey); err == nil {
		t.Fatal("a wrong token replaced the pinned key")
	}
	perms, err := hub.authorizeAgent(enrollFakeConn{user: "rev:" + second}, newKey)
	if err != nil {
		t.Fatalf("re-enrollment with a valid token was refused: %v", err)
	}
	if perms.Extensions["fingerprint"] != ssh.FingerprintSHA256(newKey) {
		t.Fatalf("permissions name %q", perms.Extensions["fingerprint"])
	}
	pinned, err := hub.readPinnedAgentKey("rev")
	if err != nil || pinned == nil || ssh.FingerprintSHA256(pinned) != ssh.FingerprintSHA256(newKey) {
		t.Fatalf("pin after re-key = %v (err %v), want the new key", pinned, err)
	}
	if record, _ := app.GetServer("rev"); record.EnrollSecret != "" {
		t.Fatal("the token was not consumed by the re-key")
	}
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev"}, oldKey); err == nil {
		t.Fatal("the replaced key still authenticates")
	}
	if _, err := hub.Status("rev"); err == nil || !oldChannel.isClosed() {
		t.Fatalf("the replaced key's session is still registered (status err %v, closed %v)", err, oldChannel.isClosed())
	}
	entries := auditActions(t, app)
	entry, ok := findAudit(entries, "server.reverse.rekey", "rev")
	if !ok || !strings.Contains(entry.Details, ssh.FingerprintSHA256(oldKey)) || !strings.Contains(entry.Details, ssh.FingerprintSHA256(newKey)) {
		t.Fatalf("re-key audit entry = %+v (found %v)", entry, ok)
	}
	if _, ok := findAudit(entries, "server.reverse.enroll", "rev"); !ok {
		t.Fatal("the first enrollment was not audited")
	}
	if _, ok := findAudit(entries, "server.reverse.disconnect", "rev"); !ok {
		t.Fatal("dropping the replaced key's session was not audited")
	}
}

// D14: enrollment tokens expire (7 days by default); tokens minted before
// expiry existed carry none and keep working.
func TestReverseEnrollTokensExpire(t *testing.T) {
	secret, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	expires, ok := EnrollSecretExpiry(secret)
	if !ok || expires.Before(time.Now().Add(DefaultEnrollSecretTTL-time.Minute)) || expires.After(time.Now().Add(DefaultEnrollSecretTTL+time.Minute)) {
		t.Fatalf("default token %q expires %v (ok %v), want about 7 days from now", secret, expires, ok)
	}
	short, err := GenerateEnrollSecretTTL(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := EnrollSecretExpiry(short); !ok || e.After(time.Now().Add(time.Hour+time.Minute)) {
		t.Fatalf("1h token expires %v (ok %v)", e, ok)
	}
	if _, err := GenerateEnrollSecretTTL(0); err == nil {
		t.Fatal("a zero lifetime was accepted")
	}
	if _, ok := EnrollSecretExpiry("test-reverse-enroll-token"); ok {
		t.Fatal("a token without an expiry reported one")
	}

	app := lifecycleApp(t)
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	expired := hex.EncodeToString(raw) + "." + strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	const legacy = "0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := app.AddServer(ServerRecord{Name: "old", Mode: transport.ModeReverse, EnrollSecret: expired}); err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "legacy", Mode: transport.ModeReverse, EnrollSecret: legacy}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "old:" + expired}, newReverseTestKey(t)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired token: err = %v, want it refused as expired", err)
	}
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "legacy:" + legacy}, newReverseTestKey(t)); err != nil {
		t.Fatalf("token without an expiry: %v", err)
	}
}

// FND-0395: a refused agent connection is audited with the peer's address and
// the reason; the username it chose is quoted, never used as a target.
func TestReverseRefusedConnectionIsAudited(t *testing.T) {
	app := lifecycleApp(t)
	hub := NewReverseHub(app, "token")
	defer hub.Close()

	clientConn, serverConn := testutil.NewBufferedConnPair("192.0.2.7:41000", "127.0.0.1:9443")
	served := make(chan error, 1)
	go func() { served <- hub.ServeConn(serverConn) }()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = ssh.NewClientConn(clientConn, "127.0.0.1:9443", &ssh.ClientConfig{
		User:            "ghost\x1b[2J",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- test client against an in-process hub
	})
	if err == nil {
		t.Fatal("an unknown agent authenticated")
	}
	_ = clientConn.Close()
	waitOn(t, served, "the hub to finish with the connection")

	entry, ok := findAudit(auditActions(t, app), "server.reverse.refused", "")
	if !ok {
		t.Fatal("the refused connection was not audited")
	}
	if entry.Target != "" || !strings.Contains(entry.Details, "192.0.2.7") || strings.Contains(entry.Details, "\x1b") {
		t.Fatalf("refusal entry = %+v; want no target, the remote address and no raw control bytes", entry)
	}
}

// FND-0395: refusal entries are rate-limited, and the next entry written says
// how many were left out.
func TestReverseRefusalAuditIsRateLimited(t *testing.T) {
	var l auditRateLimiter
	start := time.Now()
	for i := 0; i < reverseRefusalAuditBurst; i++ {
		if ok, _ := l.allow(start); !ok {
			t.Fatalf("entry %d of the burst refused", i)
		}
	}
	for i := 0; i < 5; i++ {
		if ok, _ := l.allow(start.Add(time.Second)); ok {
			t.Fatal("an entry beyond the burst was allowed")
		}
	}
	ok, suppressed := l.allow(start.Add(reverseRefusalAuditWindow + time.Second))
	if !ok || suppressed != 5 {
		t.Fatalf("next window: allowed %v, suppressed %d; want true, 5", ok, suppressed)
	}
}

// deadlineEchoFleet runs a ReverseHub with a live control socket and one
// reverse "agent" that answers every request with the deadline it carried.
func deadlineEchoFleet(t *testing.T) *App { return slowDeadlineEchoFleet(t, 0) }

// slowDeadlineEchoFleet is deadlineEchoFleet with an agent that takes delay to
// answer each request (a long-running command).
func slowDeadlineEchoFleet(t *testing.T, delay time.Duration) *App {
	t.Helper()
	configDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "data", "control.token"), []byte(benchControlToken), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{ConfigDir: configDir}
	app.Config.Runtime.ControlAddress = listener.Addr().String()
	hub := NewReverseHub(app, benchControlToken)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = hub.ServeControl(ctx, listener) }()

	client, agentSide := newPipeChannelPair()
	go func() {
		defer agentSide.Close()
		for {
			req, err := proto.Decode(agentSide)
			if err != nil {
				return
			}
			if delay > 0 {
				time.Sleep(delay) // the command runs this long
			}
			resp := proto.Envelope{Type: proto.EnvelopeTypeResponse, RequestID: req.RequestID, Action: req.Action,
				Payload: map[string]int64{"deadline": req.DeadlineUnixMilli}}
			if err := proto.Encode(agentSide, resp); err != nil {
				return
			}
		}
	}()
	session := &transport.Session{Mode: transport.ModeReverse, Channel: client}
	hub.sessions["rev"] = &reverseSession{session: session, info: ReverseSessionInfo{Server: "rev", Connected: true}}
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
	})
	return app
}

func agentSeenDeadline(t *testing.T, resp proto.Envelope) time.Time {
	t.Helper()
	payload, err := proto.DecodePayload[map[string]int64](resp.Payload)
	if err != nil {
		t.Fatalf("decode echo: %v", err)
	}
	if payload["deadline"] <= 0 {
		t.Fatal("the agent saw no deadline")
	}
	return time.UnixMilli(payload["deadline"])
}

// FND-0388: a reverse-mode call relayed through the daemon's control socket
// runs under the caller's deadline, not a fixed 30 seconds; with no deadline
// it is capped by a generous backstop, and the caller hanging up still
// cancels it.
func TestReverseControlCallKeepsTheCallersDeadline(t *testing.T) {
	app := deadlineEchoFleet(t)

	want := time.Now().Add(10 * time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()
	resp, err := app.callReverseControlContext(ctx, "rev", proto.Envelope{Action: "shell.exec"})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if got := agentSeenDeadline(t, resp); got.Before(want.Add(-time.Second)) || got.After(want.Add(time.Second)) {
		t.Fatalf("the agent saw deadline %v, want the caller's %v (not about %v)", got, want, time.Now().Add(controlIOTimeout))
	}

	resp, err = app.callReverseControlContext(context.Background(), "rev", proto.Envelope{Action: "shell.exec"})
	if err != nil {
		t.Fatalf("call without a deadline: %v", err)
	}
	if got := agentSeenDeadline(t, resp); got.Before(time.Now().Add(maxControlCallDuration - time.Minute)) {
		t.Fatalf("a call with no deadline was cut to %v", time.Until(got).Round(time.Second))
	}

	// A deadline beyond the backstop is capped.
	far := time.Now().Add(10 * maxControlCallDuration)
	if got := controlCallDeadline(far.UnixMilli(), time.Now()); got.After(time.Now().Add(maxControlCallDuration)) {
		t.Fatalf("a far deadline was not capped: %v", got)
	}
}

// FND-0388: a relayed reverse call that runs longer than the control socket's
// I/O timeout completes: neither the daemon (whose hang-up watcher reads the
// connection) nor the caller (waiting for the reply) is cut off by it.
func TestReverseControlCallOutlivesTheSocketIOTimeout(t *testing.T) {
	restore := controlIOTimeout
	controlIOTimeout = 300 * time.Millisecond
	defer func() { controlIOTimeout = restore }()
	app := slowDeadlineEchoFleet(t, 3*controlIOTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := app.callReverseControlContext(ctx, "rev", proto.Envelope{Action: "shell.exec"}); err != nil {
		t.Fatalf("a call longer than the socket I/O timeout failed: %v", err)
	}
}

// splitSigner presents one public key but signs with another key, like a
// peer that knows an agent's public key but not its private key.
type splitSigner struct {
	public ssh.PublicKey
	ssh.Signer
}

func (s splitSigner) PublicKey() ssh.PublicKey { return s.public }

// FND-0395: a peer that offers the pinned public key but cannot sign with it
// is audited too.
func TestReverseFailedSignatureIsAudited(t *testing.T) {
	app := lifecycleApp(t)
	secret, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	_, pinnedPriv, _ := ed25519.GenerateKey(rand.Reader)
	pinnedSigner, _ := ssh.NewSignerFromKey(pinnedPriv)
	if _, err := hub.authorizeAgent(enrollFakeConn{user: "rev:" + secret}, pinnedSigner.PublicKey()); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(otherPriv)

	clientConn, serverConn := testutil.NewBufferedConnPair("192.0.2.8:41000", "127.0.0.1:9443")
	served := make(chan error, 1)
	go func() { served <- hub.ServeConn(serverConn) }()
	_, _, _, err = ssh.NewClientConn(clientConn, "127.0.0.1:9443", &ssh.ClientConfig{
		User:            "rev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(splitSigner{public: pinnedSigner.PublicKey(), Signer: otherSigner})},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- test client against an in-process hub
	})
	if err == nil {
		t.Fatal("a peer without the private key authenticated")
	}
	_ = clientConn.Close()
	waitOn(t, served, "the hub to finish with the connection")
	entry, ok := findAudit(auditActions(t, app), "server.reverse.refused", "rev")
	if !ok || !strings.Contains(entry.Details, "192.0.2.8") {
		t.Fatalf("failed signature audit = %+v (found %v)", entry, ok)
	}
}
