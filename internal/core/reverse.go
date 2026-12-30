// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

type ReverseSessionInfo struct {
	Server             string             `json:"server"`
	Connected          bool               `json:"connected"`
	ConnectedAt        time.Time          `json:"connected_at,omitempty"`
	HostKeyFingerprint string             `json:"host_key_fingerprint,omitempty"`
	Hello              proto.HelloPayload `json:"hello,omitempty"`
	ReplayedMetrics    int                `json:"replayed_metrics,omitempty"`
}

// maxReverseExtraChannels bounds how many additional fleet-rpc channels the
// controller will open back to one reverse agent. It must stay at or below the
// agent's own inbound cap; transfers use far fewer.
const maxReverseExtraChannels = 16

// Reverse connections are probed with SSH keepalives so an agent that vanished
// without a FIN is noticed (and its session cleared) within about a minute, and
// opening an extra channel back to an agent is bounded. Variables so tests can
// shorten them.
var (
	reverseKeepaliveInterval  = transport.DefaultKeepaliveInterval
	reverseKeepaliveMaxMissed = transport.DefaultKeepaliveMaxMissed
	reverseChannelOpenTimeout = transport.DefaultChannelOpenTimeout
)

type reverseSession struct {
	session *transport.Session // the channel the agent opened; always usable
	conn    ssh.Conn           // opens additional channels back to the agent
	info    ReverseSessionInfo

	// multiplex is set when the agent advertised CapabilityReverseMultiplex.
	// Without it the controller never attempts an extra channel and every call
	// serialises on the agent-opened one, exactly as before.
	multiplex bool

	// lanes bounds concurrent calls on a multiplexed session to the channels
	// it can offer: every extra channel plus the primary. A caller beyond that
	// waits here — honouring its context — instead of piling onto the primary
	// channel, where it used to queue invisibly behind whoever held it, past
	// its own deadline, while pinning a daemon control slot.
	lanes chan struct{}
	// done is closed when the session is retired so lane waiters give up at
	// once instead of waiting out their deadline on a dead connection.
	done      chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	idle   []*transport.Session // extra channels free for reuse
	opened int                  // extra channels created so far
}

func newReverseSession(session *transport.Session, conn ssh.Conn, info ReverseSessionInfo) *reverseSession {
	rs := &reverseSession{
		session: session,
		conn:    conn,
		info:    info,
		multiplex: slices.Contains(info.Hello.Capabilities, proto.CapabilityReverseMultiplex) &&
			conn != nil,
		done: make(chan struct{}),
	}
	if rs.multiplex {
		rs.lanes = make(chan struct{}, maxReverseExtraChannels+1)
	}
	return rs
}

// markDone releases anyone waiting for a lane on this session.
func (rs *reverseSession) markDone() {
	if rs == nil || rs.done == nil {
		return
	}
	rs.closeOnce.Do(func() { close(rs.done) })
}

// acquireLane waits for a free channel lane on a multiplexed session. Sessions
// without multiplexing have a single channel whose own lock serialises callers,
// so they need no lane.
func (rs *reverseSession) acquireLane(ctx context.Context) (release func(), err error) {
	if rs.lanes == nil {
		return func() {}, nil
	}
	select {
	case rs.lanes <- struct{}{}:
		return func() { <-rs.lanes }, nil
	case <-rs.done:
		return nil, fmt.Errorf("reverse session for %q closed while waiting for a free channel", rs.info.Server)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// leaseChannel borrows a channel for one RPC. It prefers an idle extra channel,
// then opens a new one, and finally falls back to the agent-opened channel. The
// bool reports whether the caller should return it via releaseChannel; the
// primary channel is shared and must not be pooled. An error means the agent
// connection could not even open a channel in time and should be retired.
func (rs *reverseSession) leaseChannel(ctx context.Context) (*transport.Session, bool, error) {
	if !rs.multiplex || rs.conn == nil {
		return rs.session, false, nil
	}
	rs.mu.Lock()
	if n := len(rs.idle); n > 0 {
		sess := rs.idle[n-1]
		rs.idle = rs.idle[:n-1]
		rs.mu.Unlock()
		return sess, true, nil
	}
	if rs.opened >= maxReverseExtraChannels {
		rs.mu.Unlock()
		// At the cap. The lane this caller holds guarantees the primary channel
		// is the one left free (unless extra opens were refused, in which case
		// callers share it exactly as before).
		return rs.session, false, nil
	}
	rs.opened++
	rs.mu.Unlock()

	// Opening waits for the agent's confirmation, so it happens outside rs.mu
	// and is bounded: without a timeout a half-dead connection held the caller
	// until TCP gave up.
	channel, requests, err := transport.OpenChannelTimeout(ctx, rs.conn, transport.RPCChannelType, nil, reverseChannelOpenTimeout)
	if err != nil {
		rs.mu.Lock()
		if rs.opened > 0 {
			rs.opened--
		}
		rs.mu.Unlock()
		switch {
		case errors.Is(err, transport.ErrChannelOpenTimeout):
			return nil, false, err
		case ctx.Err() != nil:
			return nil, false, ctx.Err()
		}
		// An agent that rejects inbound channels (or a connection on its way
		// out) drops us back to the single-channel path rather than failing.
		return rs.session, false, nil
	}
	go ssh.DiscardRequests(requests)
	sess := &transport.Session{
		Mode:               transport.ModeReverse,
		LocalAddr:          rs.session.LocalAddr,
		RemoteAddr:         rs.session.RemoteAddr,
		HostKeyFingerprint: rs.session.HostKeyFingerprint,
		KeyExchange:        rs.session.KeyExchange,
		Channel:            channel,
		Conn:               rs.conn, // borrowed: closing sess leaves it alone
	}
	sess.SetCapabilities(rs.info.Hello.Capabilities)
	return sess, true, nil
}

func (rs *reverseSession) releaseChannel(sess *transport.Session, healthy bool) {
	if sess == nil {
		return
	}
	if !healthy {
		rs.mu.Lock()
		// closeExtraChannels may have reset the counter while this call was in
		// flight, so floor it rather than letting it drift negative.
		if rs.opened > 0 {
			rs.opened--
		}
		rs.mu.Unlock()
		_ = sess.Close()
		return
	}
	rs.mu.Lock()
	rs.idle = append(rs.idle, sess)
	rs.mu.Unlock()
}

// closeExtraChannels tears down the pooled channels. The primary channel and the
// underlying connection are owned by the caller.
func (rs *reverseSession) closeExtraChannels() {
	rs.markDone()
	rs.mu.Lock()
	idle := rs.idle
	rs.idle = nil
	rs.opened = 0
	rs.mu.Unlock()
	for _, sess := range idle {
		_ = sess.Close()
	}
}

type ReverseHub struct {
	app          *App
	mu           sync.RWMutex
	sessions     map[string]*reverseSession
	controlToken string
	// enrollMu serializes the read-pin → verify-token → write-pin → clear-token
	// enrollment sequence in authorizeAgent. Without it, two connections racing
	// the FIRST enrollment with the same one-time token can both read "no pin",
	// both pass the ConstantTimeCompare, and both write a key — last-writer-wins
	// the pin (and a stolen one-time token could be consumed twice). Holding this
	// across the whole read→verify→write→clear makes token consumption atomic so
	// exactly one connection can enroll. Enrollment is rare and the section is
	// cheap, so a single hub-wide lock is sufficient.
	enrollMu sync.Mutex

	activeMu       sync.Mutex
	activeTotal    int
	activeByServer map[string]int
	// controlPreAuth holds the control connections that have not proved yet
	// that they hold the token.
	controlPreAuth controlPreAuth
	// controlSlots bounds how many authenticated control requests are read at
	// once.
	controlSlots chan struct{}
	// controlWaiters bounds how many authenticated callers may wait for such
	// a slot; a further one is told the daemon is busy.
	controlWaiters chan struct{}
	// controlCalls bounds authenticated control calls in progress.
	controlCalls chan struct{}

	// bg tracks the connections being served (agents signing in, enrolling,
	// registering; control requests) and the goroutines a registered session leaves behind
	// (clearing it when its connection ends, replaying its metrics backlog).
	// They write pins, server records and the audit log, so Close waits for
	// them: before, they could still be writing after the hub and the App
	// were closed and the config directory was gone. bgClosed, under bgMu,
	// stops new ones from starting once Close has begun; conns are the
	// connections being served, which Close ends.
	bgMu     sync.Mutex
	bgClosed bool
	bg       sync.WaitGroup
	conns    map[net.Conn]struct{}

	// refusals bounds the audit entries written for connections that anyone
	// who can reach the listener can cause (refused keys, unknown names), so
	// a flood of them cannot flood the audit log.
	refusals auditRateLimiter

	// replayDone, when set (tests), is called once a connection's queued
	// metrics replay has finished, successfully or not.
	replayDone func(server string, replayed int, err error)
}

// reverseControlRequest is the JSON wrapper a CLI process sends over the local
// control socket so the daemon can relay it to a connected reverse agent.
//
// EnvelopeBinary exists because proto.Envelope.Binary is tagged `json:"-"`: the
// wire codec carries a binary frame itself, outside the JSON. That is right for
// the SSH hop but means a plain json.Marshal of the envelope silently discards a
// file chunk. This hop is a local loopback socket, not the SSH transport, so the
// attachment is carried here as an explicit field. Without it a reverse-mode
// transfer against a binary-frame-capable agent ships chunks with no bytes.
//
// That field is base64 inside JSON, which costs ~30 ms and ~17 MB of garbage
// per 2 MiB chunk on each side. On a mutually authenticated connection, a
// daemon that advertises controlCapBinaryFrame in its auth challenge also
// accepts the "call.framed" request type, where BinaryLength announces that
// the attachment follows the JSON line as raw bytes; and a caller that lists
// controlCapBinaryFrame in Accept gets the response's attachment the same way.
// Legacy (raw-token) requests keep the original base64 encoding both ways.
type reverseControlRequest struct {
	// ClientProof replaces Token on a mutually authenticated connection (see
	// reverse_control.go). It is the first member so the daemon can check it
	// before reading the rest of the request.
	ClientProof string `json:"client_proof,omitempty"`
	// Token is the legacy credential: a caller from before mutual
	// authentication sends it as the first member.
	Token          string         `json:"token,omitempty"`
	Type           string         `json:"type"`
	Server         string         `json:"server"`
	Envelope       proto.Envelope `json:"envelope,omitempty"`
	EnvelopeBinary []byte         `json:"envelope_binary,omitempty"`
	Accept         []string       `json:"accept,omitempty"`
	BinaryLength   *int           `json:"binary_length,omitempty"`
	// Direct identifies the server record the caller resolved for a
	// "call.direct" request, so the daemon only relays over its own pooled
	// connection when both processes agree on where and how to connect.
	Direct *controlDirectTarget `json:"direct,omitempty"`
	// Exec is what an "exec.stream" request runs.
	Exec             *transport.ExecStreamSpec `json:"exec,omitempty"`
	ConnectTimeoutMS int64                     `json:"connect_timeout_ms,omitempty"`
}

func newReverseControlRequest(token, kind, server string, env proto.Envelope) reverseControlRequest {
	return reverseControlRequest{
		Token:          token,
		Type:           kind,
		Server:         server,
		Envelope:       env,
		EnvelopeBinary: env.Binary,
	}
}

// envelope reattaches the binary frame carried alongside the JSON.
func (r reverseControlRequest) envelope() proto.Envelope {
	env := r.Envelope
	if r.EnvelopeBinary != nil {
		env.Binary = r.EnvelopeBinary
	}
	return env
}

type reverseControlResponse struct {
	Response       *proto.Envelope     `json:"response,omitempty"`
	ResponseBinary []byte              `json:"response_binary,omitempty"`
	BinaryLength   *int                `json:"binary_length,omitempty"`
	Status         *ReverseSessionInfo `json:"status,omitempty"`
	Error          *proto.Error        `json:"error,omitempty"`
	// Capabilities answers a "hello": the control-protocol features this daemon
	// understands.
	Capabilities []string `json:"capabilities,omitempty"`
}

// setResponse stores an envelope and lifts its binary frame into a field that
// survives JSON encoding — see the note on reverseControlRequest.
func (r *reverseControlResponse) setResponse(env proto.Envelope) {
	r.Response = &env
	r.ResponseBinary = env.Binary
}

// responseEnvelope returns the stored envelope with its binary frame reattached.
func (r reverseControlResponse) responseEnvelope() (proto.Envelope, bool) {
	if r.Response == nil {
		return proto.Envelope{}, false
	}
	env := *r.Response
	if r.ResponseBinary != nil {
		env.Binary = r.ResponseBinary
	}
	return env, true
}

func NewReverseHub(app *App, controlToken string) *ReverseHub {
	return &ReverseHub{
		app:            app,
		sessions:       make(map[string]*reverseSession),
		controlToken:   controlToken,
		activeByServer: make(map[string]int),
		controlSlots:   make(chan struct{}, maxConcurrentControlConnections),
		controlWaiters: make(chan struct{}, maxQueuedControlConnections),
		controlCalls:   make(chan struct{}, maxInFlightControlCalls),
	}
}

func (h *ReverseHub) Serve(ctx context.Context, listener net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = listener.Close()
		h.Close()
	}()

	return acceptConns(ctx, listener, "reverse agents", func(conn net.Conn) {
		// Bound concurrent pre-auth handshakes: drop (don't queue) excess
		// connections so half-open floods can't exhaust goroutines/fds.
		// Per source as well, so that one host can't take every slot and keep all
		// agents out.
		source := transport.SourceOf(conn.RemoteAddr())
		if !reverseHandshakeSources.Acquire(source) {
			_ = conn.Close()
			h.auditRefusal("server.reverse.refused", "", fmt.Sprintf("remote=%s reason=too many connections that have not signed in", conn.RemoteAddr()))
			return
		}
		go func() {
			releaseHandshake := sync.OnceFunc(func() { reverseHandshakeSources.Release(source) })
			defer releaseHandshake()
			defer guardPanic("reverse agent connection")
			// serveConnAfterAuth audits the failures worth an operator's
			// attention itself (refused keys, enrollment, capacity, a
			// broken controller key); what is left is an ordinary end of a
			// connection or a peer that never got as far as a key.
			_ = h.serveConnAfterAuth(conn, releaseHandshake)
		}()
	})
}

// reverseHandshakeTimeout bounds how long a reverse agent's SSH handshake may
// take before the controller drops the connection.
const reverseHandshakeTimeout = 20 * time.Second

// maxConcurrentReverseHandshakes caps how many inbound reverse connections may be
// in the pre-auth SSH handshake at once. Without it an attacker who can reach the
// listener could open thousands of half-open connections, each pinning a
// goroutine + fd (and a private-key disk read) for up to reverseHandshakeTimeout.
const maxConcurrentReverseHandshakes = 256

// maxReverseHandshakesPerSource is how many of them one host may have. It is higher
// than on an agent (see its maxHandshakesPerSource), as the servers of one site come
// from one address, and all at once when the controller has been away.
const maxReverseHandshakesPerSource = 64

// reverseHandshakeSources counts the handshakes in progress, by host and in all.
var reverseHandshakeSources = transport.NewConnLimiter(maxConcurrentReverseHandshakes, maxReverseHandshakesPerSource)

// reversePostAuthTimeout bounds the synchronous post-auth Hello so a peer that
// completes auth but never answers can't pin the connection goroutine
// indefinitely. (The queued-metrics replay now runs after registration, with a
// timeout per page: see metrics_replay.go.)
const reversePostAuthTimeout = 30 * time.Second

const (
	reverseFirstChannelTimeout     = 15 * time.Second
	maxActiveReverseConnections    = 256
	maxReverseConnectionsPerServer = 2
)

func (h *ReverseHub) acquireAuthenticated(server string) bool {
	h.activeMu.Lock()
	defer h.activeMu.Unlock()
	if server == "" || h.activeTotal >= maxActiveReverseConnections || h.activeByServer[server] >= maxReverseConnectionsPerServer {
		return false
	}
	h.activeTotal++
	h.activeByServer[server]++
	return true
}

func (h *ReverseHub) releaseAuthenticated(server string) {
	h.activeMu.Lock()
	defer h.activeMu.Unlock()
	if h.activeByServer[server] <= 0 {
		return
	}
	h.activeTotal--
	h.activeByServer[server]--
	if h.activeByServer[server] == 0 {
		delete(h.activeByServer, server)
	}
}

func (h *ReverseHub) ServeConn(rawConn net.Conn) error {
	return h.serveConnAfterAuth(rawConn, nil)
}

// errHubClosed refuses a connection that arrives once Close has begun.
var errHubClosed = errors.New("the reverse hub is closed")

// trackConn registers a connection being served, so that Close ends it and
// waits for whoever serves it. It reports false once Close has begun.
func (h *ReverseHub) trackConn(conn net.Conn) bool {
	h.bgMu.Lock()
	defer h.bgMu.Unlock()
	if h.bgClosed {
		return false
	}
	if h.conns == nil {
		h.conns = make(map[net.Conn]struct{})
	}
	h.conns[conn] = struct{}{}
	h.bg.Add(1)
	return true
}

func (h *ReverseHub) untrackConn(conn net.Conn) {
	h.bgMu.Lock()
	delete(h.conns, conn)
	h.bgMu.Unlock()
	h.bg.Done()
}

func (h *ReverseHub) serveConnAfterAuth(rawConn net.Conn, authenticated func()) error {
	defer rawConn.Close()
	if !h.trackConn(rawConn) {
		return errHubClosed
	}
	defer h.untrackConn(rawConn)

	remote := rawConn.RemoteAddr()
	signer, err := fleetcrypto.LoadPrivateKeySigner(h.app.controllerPrivateKeyPath(), nil)
	if err != nil {
		// This fails every reverse connection until it is fixed.
		h.auditRefusal("server.reverse.failed", "", fmt.Sprintf("remote=%s error=controller host key unusable: %v", remote, err))
		return err
	}

	keys := &agentKeyCheck{hub: h}
	config := &ssh.ServerConfig{
		Config: ssh.Config{
			Ciphers:      transport.ServerCiphers(),
			KeyExchanges: transport.SupportedKEX(),
			MACs:         transport.SupportedMACs(),
		},
		PublicKeyAuthAlgorithms:   transport.SupportedUserAuthAlgos(),
		PublicKeyCallback:         keys.check,
		VerifiedPublicKeyCallback: keys.verified,
	}
	config.AddHostKey(signer)

	// Bound the SSH handshake so a stalled or half-open agent can't pin a
	// goroutine and fd open indefinitely (DoS). Cleared once the handshake
	// completes — the established session manages its own lifetime.
	_ = rawConn.SetDeadline(time.Now().Add(reverseHandshakeTimeout))
	conn, chans, reqs, err := ssh.NewServerConn(rawConn, config)
	if err != nil {
		switch {
		case keys.refusal != nil:
			name, _ := splitReverseUser(keys.refusedUser)
			h.auditRefusal("server.reverse.refused", auditableServerName(name),
				fmt.Sprintf("remote=%s user=%s reason=%s", remote, auditText(name), auditText(keys.refusal.Error())))
		case keys.lookups > 0:
			// A key was accepted but authentication still failed: the peer
			// could not sign with it (it holds the public half only).
			name, _ := splitReverseUser(keys.user)
			h.auditRefusal("server.reverse.refused", auditableServerName(name),
				fmt.Sprintf("remote=%s user=%s reason=%s", remote, auditText(name), auditText("authentication failed after the key was accepted: "+err.Error())))
		}
		return err
	}
	if authenticated != nil {
		authenticated()
	}
	serverName := conn.Permissions.Extensions["server"]
	if !h.acquireAuthenticated(serverName) {
		_ = conn.Close()
		err := fmt.Errorf("too many authenticated reverse connections for %q", serverName)
		h.auditRefusal("server.reverse.refused", serverName, fmt.Sprintf("remote=%s reason=%s", remote, err))
		return err
	}
	defer h.releaseAuthenticated(serverName)
	_ = rawConn.SetDeadline(time.Now().Add(reverseFirstChannelTimeout))
	defer conn.Close()
	go ssh.DiscardRequests(reqs)

	registered := false
	for newChannel := range chans {
		if newChannel.ChannelType() != transport.RPCChannelType {
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel type")
			continue
		}
		if registered {
			_ = newChannel.Reject(ssh.ResourceShortage, "reverse session channel already registered")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		registered = true
		_ = rawConn.SetDeadline(time.Time{})
		go ssh.DiscardRequests(requests)

		// authorizeAgent stored the authenticated, colon-stripped server name in
		// permissions; never use the raw SSH username carrying enrollment data.
		session := &transport.Session{
			Mode:               transport.ModeReverse,
			LocalAddr:          conn.LocalAddr(),
			RemoteAddr:         conn.RemoteAddr(),
			HostKeyFingerprint: conn.Permissions.Extensions["fingerprint"],
			KeyExchange:        transport.NegotiatedKEX(conn),
			Channel:            channel,
			Closer:             conn,
		}

		helloCtx, cancelHello := context.WithTimeout(context.Background(), reversePostAuthTimeout)
		hello, err := session.Hello(helloCtx, h.app.Config.InstanceID)
		cancelHello()
		if err != nil {
			_ = session.Close()
			h.auditRefusal("server.reverse.failed", serverName, fmt.Sprintf("remote=%s error=hello: %s", conn.RemoteAddr(), auditText(err.Error())))
			return err
		}

		// A connection admitted by a key that has since been replaced (a
		// re-key while this one was saying hello) must not register and
		// displace the agent that now holds the pin.
		if err := h.stillPinned(serverName, conn.Permissions.Extensions["fingerprint"]); err != nil {
			_ = session.Close()
			h.auditRefusal("server.reverse.refused", serverName, fmt.Sprintf("remote=%s reason=%s", conn.RemoteAddr(), auditText(err.Error())))
			return err
		}

		info := ReverseSessionInfo{
			Server:             serverName,
			Connected:          true,
			ConnectedAt:        time.Now().UTC(),
			HostKeyFingerprint: conn.Permissions.Extensions["fingerprint"],
			Hello:              hello,
		}
		// Register first, replay second. Replaying a long offline backlog used
		// to run before the session existed, so for the whole replay the server
		// looked disconnected and every call to it failed.
		h.setSession(serverName, session, info, conn)

		// Probe the connection so an agent that disappears without closing it
		// (power loss, a NAT dropping state) is cleared within about a minute.
		// Closing the connection ends Wait below, which clears the session.
		stopKeepalive := transport.StartKeepalive(conn, reverseKeepaliveInterval, reverseKeepaliveMaxMissed, nil)
		name, sshConn, capabilities := serverName, conn, hello.Capabilities
		if !h.goTracked(func() {
			_ = sshConn.Wait()
			stopKeepalive()
			h.clearSession(name, "", session)
		}) {
			// The hub closed while this connection was being set up: drop it
			// here rather than leave a session nobody will clean up.
			stopKeepalive()
			h.clearSession(name, "hub closed", session)
			return nil
		}
		h.goTracked(func() { h.replayAfterConnect(name, session, capabilities) })
	}
	return nil
}

// replayAfterConnect drains the agent's offline metrics queue once the
// session is registered and records the outcome.
func (h *ReverseHub) replayAfterConnect(serverName string, session *transport.Session, capabilities []string) {
	defer guardPanic("reverse metrics replay")
	replayed, err := h.replayQueuedMetrics(serverName, session, capabilities)
	if h.replayDone != nil {
		defer h.replayDone(serverName, replayed, err)
	}
	if replayed > 0 {
		h.noteReplayedMetrics(serverName, session, replayed)
	}
	if err != nil {
		_ = h.app.AuditLog.Append(logs.AuditEntry{
			Action:   "metrics.replay.failed",
			Target:   serverName,
			Operator: h.app.operator(),
			Details:  err.Error(),
		})
	}
}

// noteReplayedMetrics records on the live session how many queued snapshots
// its connection replayed, if that session is still the registered one.
func (h *ReverseHub) noteReplayedMetrics(serverName string, session *transport.Session, replayed int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if current := h.sessions[serverName]; current != nil && current.session == session {
		current.info.ReplayedMetrics = replayed
	}
}

// callOn issues one RPC for serverName over the given agent connection. While
// that connection is the registered session the call goes through CallContext,
// so it takes a channel lane like any other caller instead of monopolising the
// agent-opened channel; once the session has been replaced or cleared it fails
// rather than wandering onto a newer connection.
func (h *ReverseHub) callOn(ctx context.Context, serverName string, session *transport.Session, env proto.Envelope) (proto.Envelope, error) {
	h.mu.RLock()
	current := h.sessions[serverName]
	h.mu.RUnlock()
	if current != nil && current.session == session {
		return h.CallContext(ctx, serverName, env)
	}
	if current != nil || session == nil {
		return proto.Envelope{}, fmt.Errorf("reverse session for %q was replaced", serverName)
	}
	// Not registered at all (e.g. called directly by a test): use the channel.
	return session.Call(ctx, env)
}

func (h *ReverseHub) Call(server string, env proto.Envelope) (proto.Envelope, error) {
	return h.CallContext(context.Background(), server, env)
}

func (h *ReverseHub) CallContext(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
	h.mu.RLock()
	current := h.sessions[server]
	h.mu.RUnlock()
	if current == nil || current.session == nil {
		return proto.Envelope{}, transport.NotSent(fmt.Errorf("reverse session for %q is not connected", server))
	}
	// Borrow a channel so concurrent callers do not queue behind one another.
	// Against an agent without CapabilityReverseMultiplex this returns the
	// single agent-opened channel and behaves exactly as it always did.
	releaseLane, err := current.acquireLane(ctx)
	if err != nil {
		// Waiting for a lane sends nothing.
		return proto.Envelope{}, transport.NotSent(err)
	}
	defer releaseLane()
	sess, pooled, err := current.leaseChannel(ctx)
	if err != nil {
		if errors.Is(err, transport.ErrChannelOpenTimeout) {
			// The connection could not answer a channel open: it is dead.
			h.clearSession(server, err.Error(), current.session)
		}
		// No channel, so nothing was sent.
		return proto.Envelope{}, transport.NotSent(err)
	}
	response, err := sess.Call(ctx, env)
	if err != nil {
		// A call that failed before writing anything (the caller's deadline
		// passed while it queued for the channel, the request could not be
		// encoded) leaves the channel as it was: keep it, and the session.
		if transport.SessionUsableAfterError(err) {
			if pooled {
				current.releaseChannel(sess, true)
			}
			return proto.Envelope{}, err
		}
		if pooled {
			current.releaseChannel(sess, false)
			// The caller giving up only cost this extra channel (Call closed
			// it); the connection and its other channels are fine.
			if ctx.Err() != nil {
				return proto.Envelope{}, err
			}
		}
		// A framing or transport failure makes the whole connection suspect.
		h.clearSession(server, err.Error(), current.session)
		return proto.Envelope{}, err
	}
	if pooled {
		current.releaseChannel(sess, true)
	}
	return response, nil
}

func (h *ReverseHub) Status(server string) (ReverseSessionInfo, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	current := h.sessions[server]
	if current == nil {
		return ReverseSessionInfo{}, fmt.Errorf("reverse session for %q is not connected", server)
	}
	return current.info, nil
}

func (h *ReverseHub) Disconnect(server string) error {
	h.mu.RLock()
	current := h.sessions[server]
	h.mu.RUnlock()
	if current == nil || current.session == nil {
		return fmt.Errorf("reverse session for %q is not connected", server)
	}
	return current.session.Close()
}

// Close disconnects every agent, signed in or not, and returns once the
// goroutines serving them have finished, so nothing writes to the App
// afterwards.
func (h *ReverseHub) Close() {
	h.bgMu.Lock()
	h.bgClosed = true
	serving := make([]net.Conn, 0, len(h.conns))
	for conn := range h.conns {
		serving = append(serving, conn)
	}
	h.bgMu.Unlock()

	// Take the sessions out under the lock and close them after it: closing
	// can wait on a connection whose peer stopped reading, and every reverse
	// call, status lookup and registration needs h.mu.
	h.mu.Lock()
	closing := make([]*reverseSession, 0, len(h.sessions))
	for name, session := range h.sessions {
		closing = append(closing, session)
		delete(h.sessions, name)
	}
	h.mu.Unlock()
	for _, session := range closing {
		session.closeExtraChannels()
		if session.session != nil {
			_ = session.session.Close()
		}
	}
	// Those that have not registered a session yet: an unfinished handshake
	// or hello fails at once instead of running into its timeout.
	for _, conn := range serving {
		_ = conn.Close()
	}
	// With its connection closed nothing above keeps running, so this waits
	// only for writes already under way; the bound is for a disk that hangs.
	waitWithin(&h.bg, hubCloseGrace)
}

// hubCloseGrace is well under DaemonStopTimeout, like daemonBackgroundGrace.
const hubCloseGrace = 5 * time.Second

// goTracked runs fn on its own goroutine and makes Close wait for it. Once
// Close has begun it runs nothing and reports false.
func (h *ReverseHub) goTracked(fn func()) bool {
	h.bgMu.Lock()
	defer h.bgMu.Unlock()
	if h.bgClosed {
		return false
	}
	h.bg.Add(1)
	go func() {
		defer h.bg.Done()
		fn()
	}()
	return true
}

// maxReverseKeyLookups bounds how many presented keys one connection may have
// checked. An agent presents exactly one.
const maxReverseKeyLookups = 2

// agentKeyCheck is one connection's public-key callbacks. A client may present
// several keys, each costing a record lookup, and a failed key query costs it
// no authentication attempt, so the lookups are bounded per connection. It
// also remembers the last refusal, for the audit log. The SSH server calls it
// from the connection's handshake goroutine only.
//
// check runs when a key is offered, which may be a mere query that never
// proves the client holds it, so it changes nothing. verified runs once the
// client's signature has been checked; that is where a key is enrolled.
type agentKeyCheck struct {
	hub         *ReverseHub
	lookups     int
	refusal     error
	refusedUser string
	user        string // the username of the last key presented
}

func (c *agentKeyCheck) check(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	c.lookups++
	c.user = meta.User()
	if c.lookups > maxReverseKeyLookups {
		err := fmt.Errorf("too many keys presented on one connection")
		c.refusal, c.refusedUser = err, meta.User()
		return nil, err
	}
	perms, err := c.hub.authorizeAgent(meta, key)
	if err != nil {
		c.refusal, c.refusedUser = err, meta.User()
	}
	return perms, err
}

func (c *agentKeyCheck) verified(meta ssh.ConnMetadata, key ssh.PublicKey, perms *ssh.Permissions, _ string) (*ssh.Permissions, error) {
	perms, err := c.hub.admitAgent(meta, key, perms)
	if err != nil {
		c.refusal, c.refusedUser = err, meta.User()
	}
	return perms, err
}

// splitReverseUser splits the SSH username "<serverName>" or, during
// enrollment, "<serverName>:<enroll-token>". Server names never contain a
// colon, so it splits on the first one.
func splitReverseUser(raw string) (serverName, secret string) {
	serverName = raw
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		serverName, secret = raw[:i], raw[i+1:]
	}
	return serverName, secret
}

// lookupReverseServer reads a server record for the reverse hub. Unlike
// GetServer it never suggests a similar name: the name comes from an
// unauthenticated peer, and a suggestion reads and decodes every record in
// the fleet (and would let the peer time which names exist). Duplicates the
// lookup half of App.GetServer (app.go), which this unit does not own.
func (h *ReverseHub) lookupReverseServer(name string) (ServerRecord, error) {
	if err := validateSafeName(name); err != nil {
		return ServerRecord{}, err
	}
	path := filepath.Join(h.app.ConfigDir, "servers", name+".toml")
	h.app.serverMu.RLock()
	server, err := decodeServerFile(path)
	h.app.serverMu.RUnlock()
	if err != nil {
		if os.IsNotExist(err) {
			return ServerRecord{}, fmt.Errorf("server %q not found", name)
		}
		return ServerRecord{}, &ServerRecordDecodeError{Name: name, Err: err}
	}
	return server, nil
}

func (h *ReverseHub) agentKeyPath(serverName string) string {
	return filepath.Join(h.app.ConfigDir, "keys", "agents", serverName+".pub")
}

// readPinnedAgentKey returns the key pinned for serverName, or nil when none
// is pinned yet.
func (h *ReverseHub) readPinnedAgentKey(serverName string) (ssh.PublicKey, error) {
	data, err := fsx.ReadFile(h.agentKeyPath(serverName)) // path is the controller-configured public key file
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pinned reverse key for %s: %w", serverName, err)
	}
	pinned, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return nil, fmt.Errorf("parse pinned reverse key for %s: %w", serverName, err)
	}
	return pinned, nil
}

// stillPinned reports an error unless fingerprint is the key pinned for
// serverName now.
func (h *ReverseHub) stillPinned(serverName, fingerprint string) error {
	pinned, err := h.readPinnedAgentKey(serverName)
	if err != nil {
		return err
	}
	if pinned == nil || ssh.FingerprintSHA256(pinned) != fingerprint {
		return fmt.Errorf("the key this agent authenticated with is no longer pinned for %s", serverName)
	}
	return nil
}

// checkEnrollSecret verifies a presented enrollment token against the
// record's pending one.
func checkEnrollSecret(server ServerRecord, secret string, now time.Time) error {
	if server.EnrollSecret == "" {
		return fmt.Errorf("server %q has no pending enrollment token — mint one with 'fleet server enroll-token %s' and start the agent with --enroll-token-file (or --enroll-token)", server.Name, server.Name)
	}
	if subtle.ConstantTimeCompare([]byte(secret), []byte(server.EnrollSecret)) != 1 {
		return fmt.Errorf("invalid enrollment token for %s", server.Name)
	}
	// The expiry is read from the record's copy of the token, never from the
	// presented one (they are equal here anyway).
	if expires, ok := EnrollSecretExpiry(server.EnrollSecret); ok && !now.Before(expires) {
		return fmt.Errorf("the enrollment token for %s expired at %s — mint a new one with 'fleet server enroll-token %s'", server.Name, expires.UTC().Format(time.RFC3339), server.Name)
	}
	return nil
}

// authorizeAgent says whether a key an agent offers may sign in. It only
// reads: offering a key proves nothing (see agentKeyCheck).
//
//   - A key that matches the pinned key is accepted, whatever else the
//     username carries.
//   - With no key pinned, it takes a valid pending enrollment token.
//   - A key that does not match the pin is accepted only with a valid pending
//     enrollment token (`fleet server enroll-token`), and then replaces the
//     pin: an agent re-installed after losing its key, or a key that has to
//     be revoked. Without one it is refused.
//
// In the last two cases the permissions are marked enrollmentDue, and
// admitAgent pins the key once the agent has proved it holds it.
func (h *ReverseHub) authorizeAgent(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	// The token rides the already-encrypted SSH auth phase.
	serverName, secret := splitReverseUser(conn.User())
	if serverName == "" {
		return nil, fmt.Errorf("reverse agent must provide a server name as the SSH username")
	}
	// The (attacker-controlled) SSH username becomes a filesystem path
	// (keys/agents/<name>.pub) and a server lookup, so reject path separators /
	// traversal up front.
	if err := validateSafeName(serverName); err != nil {
		return nil, fmt.Errorf("invalid reverse server name: %w", err)
	}
	server, err := h.lookupReverseServer(serverName)
	if err != nil {
		return nil, fmt.Errorf("reverse server %q is not registered: %w", serverName, err)
	}
	// From here on the record's spelling. On a file system that ignores case
	// "WEB1" finds web1's record and pin, and under its own name it would get
	// its own connection quota and a session of its own beside web1's.
	serverName = server.Name
	if server.Mode != transport.ModeReverse && server.Mode != transport.ModePerNode {
		return nil, fmt.Errorf("server %q is not configured for reverse mode", serverName)
	}
	pinned, err := h.readPinnedAgentKey(serverName)
	if err != nil {
		return nil, err
	}
	if pinned != nil && bytes.Equal(pinned.Marshal(), key.Marshal()) {
		return reversePermissions(serverName, key), nil
	}
	if pinned != nil && secret == "" {
		return nil, fmt.Errorf("reverse agent key mismatch for %s", serverName)
	}
	// enrollAgent checks the token again, under the hub-wide enrollment lock;
	// a peer without a valid one never gets that far.
	if err := checkEnrollSecret(server, secret, time.Now()); err != nil {
		if pinned != nil {
			return nil, fmt.Errorf("reverse agent key mismatch for %s, and the enrollment token it presented cannot replace the pinned key: %w", serverName, err)
		}
		return nil, err
	}
	perms := reversePermissions(serverName, key)
	perms.ExtraData = map[any]any{enrollmentDue{}: true}
	return perms, nil
}

// enrollmentDue marks, in ssh.Permissions.ExtraData, a key that authorizeAgent
// accepted for its enrollment token and that is not pinned yet.
type enrollmentDue struct{}

// admitAgent finishes the sign-in of an agent that has proved it holds key:
// it enrolls the key if authorizeAgent said that is due.
func (h *ReverseHub) admitAgent(conn ssh.ConnMetadata, key ssh.PublicKey, perms *ssh.Permissions) (*ssh.Permissions, error) {
	if perms == nil || perms.Extensions["server"] == "" {
		return nil, fmt.Errorf("reverse agent sign-in has no server name")
	}
	if _, due := perms.ExtraData[enrollmentDue{}]; !due {
		return perms, nil
	}
	_, secret := splitReverseUser(conn.User())
	return h.enrollAgent(conn, perms.Extensions["server"], secret, key)
}

func reversePermissions(serverName string, key ssh.PublicKey) *ssh.Permissions {
	return &ssh.Permissions{Extensions: map[string]string{
		"server":      serverName,
		"fingerprint": ssh.FingerprintSHA256(key),
	}}
}

// enrollAgent pins key for serverName on a valid pending enrollment token,
// replacing any pinned key, and consumes the token.
//
// The whole read-pin → verify-token → write-pin → clear-token sequence runs
// under enrollMu, with the record and the pin read again under it, so two
// connections racing the SAME one-time token can't both observe "no pin",
// both pass the token compare, and both write a key (last writer wins): the
// lock makes token consumption atomic, exactly one connection enrolls, and
// the loser sees the freshly written pin (key match) or a consumed token.
// The token is checked BEFORE anything is pinned, so a rogue agent that
// merely knows the server name and can reach the listener cannot win the
// key-pin race.
func (h *ReverseHub) enrollAgent(conn ssh.ConnMetadata, serverName, secret string, key ssh.PublicKey) (*ssh.Permissions, error) {
	h.enrollMu.Lock()
	defer h.enrollMu.Unlock()

	server, err := h.lookupReverseServer(serverName)
	if err != nil {
		return nil, fmt.Errorf("reverse server %q is not registered: %w", serverName, err)
	}
	pinned, err := h.readPinnedAgentKey(serverName)
	if err != nil {
		return nil, err
	}
	if pinned != nil && bytes.Equal(pinned.Marshal(), key.Marshal()) {
		return reversePermissions(serverName, key), nil
	}
	if err := checkEnrollSecret(server, secret, time.Now()); err != nil {
		if pinned != nil {
			return nil, fmt.Errorf("reverse agent key mismatch for %s, and the enrollment token it presented cannot replace the pinned key: %w", serverName, err)
		}
		return nil, err
	}

	path := h.agentKeyPath(serverName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create reverse agent key directory: %w", err)
	}
	if err := writePublicFileAtomic(path, ssh.MarshalAuthorizedKey(key)); err != nil {
		return nil, fmt.Errorf("pin reverse agent key for %s: %w", serverName, err)
	}
	// Consume the one-time token so a stolen token can't be replayed: only
	// the token this agent used, on the record as it is now.
	used := server.EnrollSecret
	if err := h.app.updateExistingServer(serverName, func(s *ServerRecord) bool {
		if s.EnrollSecret != used {
			return false
		}
		s.EnrollSecret = ""
		return true
	}); err != nil {
		return nil, fmt.Errorf("clear enrollment token for %s: %w", serverName, err)
	}

	fingerprint := ssh.FingerprintSHA256(key)
	if pinned == nil {
		h.auditReverse("server.reverse.enroll", serverName, fmt.Sprintf("remote=%s fingerprint=%s", conn.RemoteAddr(), fingerprint))
		return reversePermissions(serverName, key), nil
	}
	h.auditReverse("server.reverse.rekey", serverName, fmt.Sprintf("remote=%s fingerprint=%s replaced=%s",
		conn.RemoteAddr(), fingerprint, ssh.FingerprintSHA256(pinned)))
	// A session still connected with the replaced key must not keep
	// receiving this server's calls until it happens to disconnect.
	h.dropSession(serverName, "agent key replaced by enrollment")
	return reversePermissions(serverName, key), nil
}

// writePublicFileAtomic replaces path with data (mode 0644: a public key) by
// way of a temporary file and a rename, so a reader never sees a torn pin.
func writePublicFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pin-*.pub")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after the rename
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil { // #nosec G302 -- a public key is intentionally world-readable
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsx.Replace(tmpPath, path)
}

// DefaultEnrollSecretTTL is how long a newly minted reverse enrollment token
// stays valid.
const DefaultEnrollSecretTTL = 7 * 24 * time.Hour

// maxEnrollSecretTTL caps a requested token lifetime.
const maxEnrollSecretTTL = 365 * 24 * time.Hour

// GenerateEnrollSecret mints a random reverse-mode enrollment token that
// expires after DefaultEnrollSecretTTL.
func GenerateEnrollSecret() (string, error) {
	return GenerateEnrollSecretTTL(DefaultEnrollSecretTTL)
}

// GenerateEnrollSecretTTL mints a random reverse-mode enrollment token that
// expires after ttl (capped at a year).
//
// The expiry travels inside the token: "<48 hex>.<unix seconds>". The
// controller reads it from its own stored copy, and the agent sends the whole
// token back verbatim, so the agent needs no change and the expiry cannot be
// altered without invalidating the token. Tokens minted before expiry
// existed (48 hex, no suffix) carry none and never expire.
func GenerateEnrollSecretTTL(ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", fmt.Errorf("enrollment token lifetime must be positive")
	}
	ttl = min(ttl, maxEnrollSecretTTL)
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate enrollment secret: %w", err)
	}
	expires := time.Now().Add(ttl).Unix()
	return hex.EncodeToString(raw) + "." + strconv.FormatInt(expires, 10), nil
}

// EnrollSecretExpiry returns when an enrollment token minted by
// GenerateEnrollSecretTTL expires. ok is false for a token that carries no
// expiry.
func EnrollSecretExpiry(secret string) (expires time.Time, ok bool) {
	random, stamp, found := strings.Cut(secret, ".")
	if !found || len(random) != 48 || len(stamp) == 0 || len(stamp) > 12 {
		return time.Time{}, false
	}
	if _, err := hex.DecodeString(random); err != nil {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

// auditReverse records a reverse-hub event caused by an authenticated agent.
func (h *ReverseHub) auditReverse(action, server, details string) {
	if h.app == nil || h.app.AuditLog == nil {
		return
	}
	_ = h.app.AuditLog.Append(logs.AuditEntry{
		Action:   action,
		Target:   server,
		Operator: "system",
		Details:  details,
	})
}

// auditRefusal records a refused or failed agent connection. Anyone who can
// reach the listener can cause these, so they are rate-limited; the next
// entry written says how many were left out.
func (h *ReverseHub) auditRefusal(action, server, details string) {
	allowed, suppressed := h.refusals.allow(time.Now())
	if !allowed {
		return
	}
	if suppressed > 0 {
		details += fmt.Sprintf(" (%d similar entries not recorded)", suppressed)
	}
	h.auditReverse(action, server, details)
}

// auditText bounds and neutralises peer-controlled text for the audit log.
func auditText(s string) string {
	return strconv.Quote(safetext.Bound(s, 256))
}

// auditableServerName returns name if it is a valid server name, or "" (an
// attacker-chosen username is not used as an audit target).
func auditableServerName(name string) string {
	if validateSafeName(name) != nil {
		return ""
	}
	return name
}

// Refusal entries allowed per window, and the window.
const (
	reverseRefusalAuditBurst  = 20
	reverseRefusalAuditWindow = time.Minute
)

// auditRateLimiter allows a burst of entries per fixed window and counts the
// ones it turns away.
type auditRateLimiter struct {
	mu         sync.Mutex
	windowEnds time.Time
	used       int
	suppressed int
}

func (l *auditRateLimiter) allow(now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.windowEnds) {
		l.windowEnds = now.Add(reverseRefusalAuditWindow)
		l.used = 0
	}
	if l.used >= reverseRefusalAuditBurst {
		l.suppressed++
		return false, 0
	}
	l.used++
	suppressed := l.suppressed
	l.suppressed = 0
	return true, suppressed
}

func (h *ReverseHub) setSession(serverName string, session *transport.Session, info ReverseSessionInfo, conn ssh.Conn) {
	if session != nil {
		session.SetCapabilities(info.Hello.Capabilities)
	}
	h.mu.Lock()
	existing := h.sessions[serverName]
	h.sessions[serverName] = newReverseSession(session, conn, info)
	h.mu.Unlock()
	// The replaced session is closed after the lock is released: closing can
	// wait on a connection whose peer stopped reading, and every reverse call
	// to every server needs h.mu.
	if existing != nil {
		existing.closeExtraChannels()
		if existing.session != nil {
			_ = existing.session.Close()
		}
		h.auditReverse("server.reverse.replaced", serverName, fmt.Sprintf("remote=%s fingerprint=%s replaced_by=%s",
			sessionRemote(existing.session), existing.info.HostKeyFingerprint, sessionRemote(session)))
	}

	if err := h.app.updateExistingServer(serverName, func(server *ServerRecord) bool {
		server.Capabilities = info.Hello.Capabilities
		server.Observed = ServerObservation{
			Reachable:          true,
			LastSeen:           time.Now().UTC(),
			LastError:          "",
			NodeName:           info.Hello.NodeName,
			AgentVersion:       info.Hello.AgentVersion,
			OS:                 info.Hello.OS,
			System:             info.Hello.System,
			Arch:               info.Hello.Arch,
			Transport:          info.Hello.Transport,
			FileRoot:           info.Hello.FileRoot,
			HostKeyFingerprint: info.HostKeyFingerprint,
		}
		if session != nil {
			server.Observed.KeyExchange = session.KeyExchange
		}
		return true
	}); errors.Is(err, errServerGone) {
		return
	}
	_ = h.app.AuditLog.Append(logs.AuditEntry{
		Action:   "server.reverse.connect",
		Target:   serverName,
		Operator: h.app.operator(),
		Details:  fmt.Sprintf("remote=%s fingerprint=%s capabilities=%d", sessionRemote(session), info.HostKeyFingerprint, len(info.Hello.Capabilities)),
	})

	// An out-of-date agent goes to the daemon's agent auto-sync, which follows
	// `sync-agent auto` and updates.policy. As for a direct-mode server, there
	// is no other automatic update.
	h.app.queueConnectedAgentSync(serverName, info.Hello.AgentVersion)
}

func (h *ReverseHub) clearSession(serverName, lastError string, expected *transport.Session) {
	h.mu.Lock()
	current := h.sessions[serverName]
	if current == nil || current.session != expected {
		h.mu.Unlock()
		return
	}
	delete(h.sessions, serverName)
	h.mu.Unlock()
	current.closeExtraChannels()
	if current.session != nil {
		_ = current.session.Close()
	}
	reason := lastError
	if reason == "" {
		reason = "connection closed"
	}
	h.auditReverse("server.reverse.disconnect", serverName, fmt.Sprintf("remote=%s fingerprint=%s reason=%s",
		sessionRemote(current.session), current.info.HostKeyFingerprint, auditText(reason)))

	_ = h.app.updateExistingServer(serverName, func(server *ServerRecord) bool {
		// The agent may have connected again since: its new session has
		// recorded the server as reachable, or is about to.
		h.mu.RLock()
		_, reconnected := h.sessions[serverName]
		h.mu.RUnlock()
		if reconnected {
			return false
		}
		server.Observed.Reachable = false
		server.Observed.LastSeen = time.Now().UTC()
		server.Observed.LastError = lastError
		return true
	})
}

// dropSession disconnects whatever session is registered for serverName.
func (h *ReverseHub) dropSession(serverName, reason string) {
	h.mu.RLock()
	current := h.sessions[serverName]
	h.mu.RUnlock()
	if current != nil {
		h.clearSession(serverName, reason, current.session)
	}
}

// sessionRemote is the agent's address on a session, for audit entries.
func sessionRemote(session *transport.Session) string {
	if session == nil || session.RemoteAddr == nil {
		return "unknown"
	}
	return session.RemoteAddr.String()
}

func (a *App) reverseStatus(serverName string) (ReverseSessionInfo, error) {
	if a.ReverseStatusLookup != nil {
		return a.ReverseStatusLookup(serverName)
	}
	return a.callReverseStatus(serverName)
}

func (a *App) reverseDisconnect(serverName string) error {
	if a.ReverseDisconnect != nil {
		return a.ReverseDisconnect(serverName)
	}
	return a.callReverseDisconnect(serverName)
}

func (a *App) generateControlToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate control token: %w", err)
	}
	// The prefix tells callers that this daemon performs mutual
	// authentication, so they never fall back to presenting the token in the
	// clear to whatever answers on the control address; the suffix, that its
	// handshake is bound to that address. Callers from before that treat the
	// whole string as an opaque token, as they always have.
	token := controlTokenMutualAuthPrefix + hex.EncodeToString(raw) + controlTokenBoundSuffix
	tokenPath := a.controlTokenPath()
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o750); err != nil {
		return "", fmt.Errorf("create data dir for control token: %w", err)
	}
	if err := os.WriteFile(tokenPath, []byte(token), 0o600); err != nil {
		return "", fmt.Errorf("write control token: %w", err)
	}
	return token, nil
}

func validateLoopbackControlAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("parse control address %q: %w", address, err)
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("reverse control address %q must bind to a loopback IP", address)
	}
	return nil
}

func requireLoopbackListener(listener net.Listener) error {
	tcp, ok := listener.Addr().(*net.TCPAddr)
	if !ok || tcp.IP == nil || !tcp.IP.IsLoopback() {
		return fmt.Errorf("reverse control listener must be loopback-only (got %s)", listener.Addr())
	}
	return nil
}

func (a *App) RunDaemon(ctx context.Context) error {
	if err := validateLoopbackControlAddress(a.Config.Runtime.ControlAddress); err != nil {
		return err
	}
	reverseListener, err := net.Listen("tcp", a.Config.Runtime.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen for reverse agents on %s: %w", a.Config.Runtime.ListenAddress, err)
	}
	defer reverseListener.Close()

	controlListener, err := net.Listen("tcp", a.Config.Runtime.ControlAddress)
	if err != nil {
		return fmt.Errorf("listen for local control on %s: %w", a.Config.Runtime.ControlAddress, err)
	}
	defer controlListener.Close()
	return a.runDaemonOn(ctx, reverseListener, controlListener)
}

// runDaemonOn is RunDaemon on listeners that are already bound.
func (a *App) runDaemonOn(ctx context.Context, reverseListener, controlListener net.Listener) error {
	// Shut down cleanly on SIGTERM (service managers) as well as the
	// caller's own cancellation, so the token file below is removed.
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stopSignals()

	controlToken, err := a.generateControlToken()
	if err != nil {
		return err
	}
	// Remove the token when the daemon stops. A token left behind is what a
	// process later listening on the control address would be handed by
	// callers that still speak the legacy protocol.
	defer a.removeControlTokenIfOwned(controlToken)

	hub := NewReverseHub(a, controlToken)
	a.useHubInProcess(hub)
	daemonApps.Store(a, struct{}{})
	defer daemonApps.Delete(a)
	defer a.startAgentAutoSync(ctx)() // before agents can connect
	errCh := make(chan error, 2)
	go func() { errCh <- hub.Serve(ctx, reverseListener) }()
	go func() { errCh <- hub.ServeControl(ctx, controlListener) }()
	// The background loops get their own context and are waited for on the
	// way out (deferred after the auto-sync stop, so they stop first). They
	// used to be left running: a metrics poll in flight when the daemon
	// stopped could still raise an alert, writing into the config dir after
	// RunDaemon, and the App's Close, had returned.
	bgCtx, stopBackground := context.WithCancel(ctx)
	var background sync.WaitGroup
	loops := []func(context.Context){a.runMetricsPoller, a.runUpdateChecker, a.runJobLogPruner}
	for _, service := range a.DaemonServices {
		loops = append(loops, func(ctx context.Context) {
			defer guardPanic("a daemon service")
			service(ctx, a)
		})
	}
	for _, loop := range loops {
		background.Add(1)
		go func() {
			defer background.Done()
			loop(bgCtx)
		}()
	}
	defer func() {
		stopBackground()
		waitWithin(&background, daemonBackgroundGrace)
	}()
	notifyDaemonReady(ctx) // listeners are bound: see WithDaemonReady

	select {
	case <-ctx.Done():
		hub.Close()
		return nil
	case err := <-errCh:
		hub.Close()
		return err
	}
}

// daemonBackgroundGrace bounds how long a stopping daemon waits for its
// background loops to finish their current work (a metrics poll, a prune), so
// a server that stopped answering mid-poll cannot hang the shutdown. It stays
// well under DaemonStopTimeout, which `fleet stop` waits before reporting the
// daemon as still running; the loops' RPCs and prunes honour cancellation, so
// they normally end long before this.
const daemonBackgroundGrace = 5 * time.Second

// waitWithin waits for wg, or gives up after d.
func waitWithin(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// useHubInProcess points the daemon's own reverse-mode calls straight at its
// hub. Without this the daemon's metrics poller (and anything else it runs)
// reached its reverse agents the way a separate CLI process does: a TCP
// connection to its own control socket per call, a re-read of control.token
// from disk, JSON (and base64 for any attachment) both ways, and one of the
// socket's limited handler slots — which it then competed for with real CLI and
// web UI callers. Hooks a caller has already installed (tests) are kept.
// Call before starting anything that issues RPCs.
func (a *App) useHubInProcess(hub *ReverseHub) {
	a.daemonHub.Store(hub)
	if a.ReverseRPCContext == nil && a.ReverseRPC == nil {
		a.ReverseRPCContext = hub.CallContext
	}
	if a.ReverseExecStream == nil {
		a.ReverseExecStream = hub.StreamExec
	}
	if a.ReverseStatusLookup == nil {
		a.ReverseStatusLookup = hub.Status
	}
	if a.ReverseDisconnect == nil {
		a.ReverseDisconnect = hub.Disconnect
	}
}

// controllerPrivateKeyPath is the key the controller presents as its SSH host
// key to reverse-mode agents (and whose fingerprint they pin). It is the
// primary key for a classical controller key, and stays a classical key when
// the primary key is post-quantum: see CryptoConfig.HostKey.
func (a *App) controllerPrivateKeyPath() string {
	return filepath.Join(a.ConfigDir, "keys", a.Config.Crypto.hostKeyName())
}

// ControllerHostKeyFingerprint returns the fingerprint agents must verify before
// creating their first controller pin.
func (a *App) ControllerHostKeyFingerprint() (string, error) {
	signer, err := fleetcrypto.LoadPrivateKeySigner(a.controllerPrivateKeyPath(), nil)
	if err != nil {
		return "", err
	}
	return ssh.FingerprintSHA256(signer.PublicKey()), nil
}
