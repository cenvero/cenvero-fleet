// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// globalUpdateMu ensures only one update.apply runs at a time across all
// concurrent RPC connections. TryLock returns false immediately if another
// update is already in progress, so the caller gets an error rather than
// waiting (which would stall the service restart).
var globalUpdateMu sync.Mutex

// handshakeTimeout bounds how long the agent waits for an inbound SSH handshake
// to complete before dropping the raw connection. Without it an unauthenticated
// peer can open a TCP connection and never finish the handshake, pinning a
// goroutine and fd indefinitely (a cheap half-open DoS). Mirrors
// reverseHandshakeTimeout on the controller side.
const handshakeTimeout = 20 * time.Second

// maxConcurrentHandshakes caps only unauthenticated SSH handshakes on the
// direct-mode listener. The slot is released immediately after authentication;
// established connections are governed by aggregate and per-key limits below.
const maxConcurrentHandshakes = 256

// handshakeSlots is a counting semaphore buffered to maxConcurrentHandshakes.
var handshakeSlots = make(chan struct{}, maxConcurrentHandshakes)

// maxHandshakesPerSource caps the handshakes one source address may have in
// progress at once. Without it a single unauthenticated host holding
// maxConcurrentHandshakes silent connections (re-opening each as its deadline
// frees it) kept every slot, and every other new connection — the
// controller's included — was closed on arrival. A handshake takes well under a
// second, so a controller does not get near it with its usual connections.
const maxHandshakesPerSource = 16

// handshakeSources counts in-progress handshakes per source address.
var handshakeSources = newIdentityConnectionLimiter(maxConcurrentHandshakes, maxHandshakesPerSource)

// handshakeSourceKey is the source an inbound connection is counted under:
// its IP address, or the whole address when it has none.
func handshakeSourceKey(addr net.Addr) string {
	if ip := remoteIP(addr); ip != nil {
		return ip.String()
	}
	if addr == nil {
		return "unknown"
	}
	return addr.Network() + ":" + addr.String()
}

const (
	firstChannelTimeout        = 15 * time.Second
	maxActiveDirectConnections = 256
	// maxConnectionsPerIdentity caps the live connections of one key. A
	// controller has one key for every operator, shell, tunnel and pooled
	// connection it makes, so this has to leave room for all of them, and for
	// connections whose peer vanished and has not been noticed yet.
	maxConnectionsPerIdentity = 64
)

// agentKeepaliveInterval and agentKeepaliveMaxMissed are how the agent notices
// that the controller of a direct connection is gone. They are patient: an
// answer can queue behind a download on a slow link.
const (
	agentKeepaliveInterval  = 30 * time.Second
	agentKeepaliveMaxMissed = 4
)

// overLimitGrace is how long a connection refused by a limit stays open for
// the controller to read the reason.
const overLimitGrace = 5 * time.Second

// maxRefusalEventsPerMinute bounds the log lines that peers without an
// authorised key can cause.
const maxRefusalEventsPerMinute = 30

// agentEvents is where the agent records who connected, who was refused, and
// what changed whom it trusts, so the managed host has a trace of its own and
// not only the controller. It goes to stderr (the journal under systemd).
var agentEvents = &eventLog{out: os.Stderr, now: time.Now}

type eventLog struct {
	mu      sync.Mutex
	out     io.Writer
	now     func() time.Time
	window  time.Time // when the current minute of refusals began
	refused int       // refusals in it, logged or not
}

func (l *eventLog) writeLocked(format string, args ...any) {
	// Parts of the text (user names, errors) come from the peer.
	line := safetext.Terminal(safetext.Bound(fmt.Sprintf(format, args...), 2048), false)
	_, _ = fmt.Fprintln(l.out, "fleet-agent: "+line)
}

// event records something an authorised peer did.
func (l *eventLog) event(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writeLocked(format, args...)
}

// refusal records something anyone who can reach the port can cause, at most
// maxRefusalEventsPerMinute times a minute; the rest are only counted.
func (l *eventLog) refusal(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.window) >= time.Minute {
		if dropped := l.refused - maxRefusalEventsPerMinute; dropped > 0 {
			l.writeLocked("%d more refused connections were not logged", dropped)
		}
		l.window, l.refused = now, 0
	}
	l.refused++
	if l.refused <= maxRefusalEventsPerMinute {
		l.writeLocked(format, args...)
	}
}

// rpcActivity counts the RPC channels being served, so that a stopping agent
// can let them wind down.
type rpcActivity struct {
	mu sync.Mutex
	n  int
}

func (a *rpcActivity) add(n int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.n += n
	a.mu.Unlock()
}

// wait returns once no RPC channel is served any more, or after timeout.
func (a *rpcActivity) wait(timeout time.Duration) (idle bool) {
	for deadline := time.Now().Add(timeout); ; time.Sleep(10 * time.Millisecond) {
		a.mu.Lock()
		n := a.n
		a.mu.Unlock()
		if n == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

type identityConnectionLimiter struct {
	mu       sync.Mutex
	total    int
	byID     map[string]int
	maxTotal int
	maxPerID int
}

func newIdentityConnectionLimiter(maxTotal, maxPerID int) *identityConnectionLimiter {
	return &identityConnectionLimiter{byID: make(map[string]int), maxTotal: maxTotal, maxPerID: maxPerID}
}

func (l *identityConnectionLimiter) acquire(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id == "" || l.total >= l.maxTotal || l.byID[id] >= l.maxPerID {
		return false
	}
	l.total++
	l.byID[id]++
	return true
}

func (l *identityConnectionLimiter) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID[id] <= 0 {
		return
	}
	l.total--
	l.byID[id]--
	if l.byID[id] == 0 {
		delete(l.byID, id)
	}
}

var directConnectionLimits = newIdentityConnectionLimiter(maxActiveDirectConnections, maxConnectionsPerIdentity)

type Server struct {
	Mode                     transport.Mode
	HostKeyPath              string
	AuthorizedKeysPath       string
	ControllerAddress        string
	ControllerKnownHostsPath string
	AuthorizedKeysMgr        AuthorizedKeysManager
	ControllerKnownHostsMgr  ControllerKnownHostsManager
	ServiceManager           ServiceManager
	FirewallManager          FirewallManager
	LogReader                LogReader
	MetricsCollector         MetricsCollector
	MetricsQueue             MetricsQueue
	Updater                  Updater
	FileManager              FileManager
	// ReportedVersion, when set, is the agent version reported in hello
	// instead of this build's. Like the managers above it is an injection
	// point: in-process tests use it to stand in for an agent of another
	// version. Empty (always, in a real agent) means version.Version.
	ReportedVersion string
	// SessionShell and SessionHome, when set, are the shell an interactive or
	// exec session runs and the HOME it gets, in place of the user's login
	// shell and home directory. Like ReportedVersion they are injection
	// points: in-process tests use them so a session never runs the
	// developer's own login shell and dotfiles. A client cannot set them.
	// Empty (always, in a real agent) means the user's own.
	SessionShell string
	SessionHome  string
	// WithheldCapabilities are left out of the capabilities reported in
	// hello. Another injection point: in-process tests use it to stand in for
	// an older agent that lacks a feature. Empty in a real agent.
	WithheldCapabilities []string

	// shellExec runs a shell.exec request; nil means runShellExec. Tests set it.
	shellExec func(context.Context, proto.ExecPayload) (proto.ExecResult, error)
	// activity, when set, counts the RPC channels being served.
	activity *rpcActivity
	// inboundSlots, when set, bounds the channels a reverse agent serves at
	// once, over all its sessions.
	inboundSlots chan struct{}
	// peer describes the authenticated controller of this connection in the
	// agent's log. Empty for a reverse connection, which has one controller.
	peer string
}

// serverConfig is the SSH configuration of the direct-mode listener.
func (s Server) serverConfig() (*ssh.ServerConfig, error) {
	signer, err := fleetcrypto.EnsureEd25519Signer(s.HostKeyPath)
	if err != nil {
		return nil, err
	}
	if err := fleetcrypto.CheckHostKeyType(s.HostKeyPath, signer); err != nil {
		return nil, err
	}
	if s.AuthorizedKeysPath == "" {
		return nil, fmt.Errorf("--authorized-keys path is required for direct mode")
	}
	config := &ssh.ServerConfig{
		Config: ssh.Config{
			Ciphers:      transport.ServerCiphers(),
			KeyExchanges: transport.SupportedKEX(),
			MACs:         transport.SupportedMACs(),
		},
		PublicKeyAuthAlgorithms: transport.SupportedUserAuthAlgos(),
		// Identifies this port as a Cenvero Fleet agent to anyone who scans it.
		// Standard SSH clients cannot open sessions anyway — they don't know the
		// fleet-rpc / fleet-shell channel types.
		ServerVersion: "SSH-2.0-cenvero-fleet-agent",
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if _, err := authorizedKeysTrust(s.AuthorizedKeysPath); err != nil {
				return nil, err
			}
			permissions, err := authorizePublicKey(s.AuthorizedKeysPath, conn, key, time.Now())
			if err != nil {
				return nil, fmt.Errorf("key %s: %w", ssh.FingerprintSHA256(key), err)
			}
			return permissions, nil
		},
		AuthLogCallback: func(conn ssh.ConnMetadata, method string, err error) {
			// Every client starts by asking for the methods with "none".
			// Accepted keys are logged once the handshake is complete.
			if err != nil && method != "none" {
				agentEvents.refusal("refused %s authentication from %s: %v", method, conn.RemoteAddr(), err)
			}
		},
	}
	config.AddHostKey(signer)
	return config, nil
}

// temporaryAcceptError reports whether accepting may work again shortly: the
// process or the system is out of descriptors or memory for the moment, or the
// peer went away before it was accepted.
func temporaryAcceptError(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED, syscall.ECONNRESET, syscall.EINTR} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// Serve accepts and serves direct-mode connections until ctx ends. It then
// closes the listener and every connection, which cancels the requests running
// on them, and returns nil without waiting for those to finish.
func (s Server) Serve(ctx context.Context, listener net.Listener) error {
	config, err := s.serverConfig()
	if err != nil {
		return err
	}

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	const minAcceptDelay, maxAcceptDelay = 5 * time.Millisecond, time.Second
	acceptDelay := minAcceptDelay
	for {
		rawConn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if !temporaryAcceptError(err) {
				return fmt.Errorf("accept transport connection: %w", err)
			}
			// Exiting would end every live shell, command and transfer over
			// what is usually a passing shortage of descriptors.
			agentEvents.refusal("cannot accept a connection, retrying in %s: %v", acceptDelay, err)
			select {
			case <-time.After(acceptDelay):
			case <-ctx.Done():
				return nil
			}
			acceptDelay = min(2*acceptDelay, maxAcceptDelay)
			continue
		}
		acceptDelay = minAcceptDelay
		// Bound concurrent in-handshake connections, per source and in total:
		// take both tokens or drop this connection and keep accepting. Taken
		// before the handshake so a flood of half-open peers can't pin unbounded
		// goroutines/fds, and per source so one peer can't take every slot.
		source := handshakeSourceKey(rawConn.RemoteAddr())
		if !handshakeSources.acquire(source) {
			agentEvents.refusal("dropped a connection from %s: too many handshakes in progress from this address", rawConn.RemoteAddr())
			_ = rawConn.Close()
			continue
		}
		select {
		case handshakeSlots <- struct{}{}:
		default:
			handshakeSources.release(source)
			agentEvents.refusal("dropped a connection from %s: too many handshakes in progress", rawConn.RemoteAddr())
			_ = rawConn.Close()
			continue
		}
		go func() {
			var once sync.Once
			releaseHandshake := func() {
				once.Do(func() {
					<-handshakeSlots
					handshakeSources.release(source)
				})
			}
			defer releaseHandshake()
			defer guardPanic("inbound connection")
			defer context.AfterFunc(ctx, func() { _ = rawConn.Close() })()
			_ = s.serveConnAfterAuth(rawConn, config, releaseHandshake)
		}()
	}
}

func (s Server) ServeConn(rawConn net.Conn) error {
	config, err := s.serverConfig()
	if err != nil {
		return err
	}
	return s.serveConn(rawConn, config)
}

func (s Server) serveConn(rawConn net.Conn, config *ssh.ServerConfig) error {
	return s.serveConnAfterAuth(rawConn, config, nil)
}

func (s Server) serveConnAfterAuth(rawConn net.Conn, config *ssh.ServerConfig, authenticated func()) error {
	defer rawConn.Close()

	// Bound the SSH handshake so a stalled or half-open peer can't pin a goroutine
	// and fd open indefinitely (DoS). Mirrors ReverseHub.ServeConn.
	_ = rawConn.SetDeadline(time.Now().Add(handshakeTimeout))
	conn, chans, reqs, err := ssh.NewServerConn(rawConn, config)
	if err != nil {
		// Refused keys are logged by AuthLogCallback, and a peer that just
		// connects and leaves (a port check) is not worth a line.
		var authErr *ssh.ServerAuthError
		if !errors.As(err, &authErr) && !errors.Is(err, io.EOF) {
			agentEvents.refusal("handshake with %s failed: %v", rawConn.RemoteAddr(), err)
		}
		return err
	}
	if authenticated != nil {
		authenticated()
	}

	identity := conn.Permissions.Extensions[permKeyFingerprint]
	s.peer = fmt.Sprintf("key %s from %s", identity, conn.RemoteAddr())
	s.MetricsCollector = s.metricsCollector() // one per connection: see systemMetricsCollector
	if !directConnectionLimits.acquire(identity) {
		agentEvents.event("closed a connection of %s: too many open connections (at most %d for one key, %d in all)", s.peer, maxConnectionsPerIdentity, maxActiveDirectConnections)
		refuseOverLimit(rawConn, conn, chans, reqs)
		return fmt.Errorf("too many authenticated connections for identity %q", identity)
	}
	defer directConnectionLimits.release(identity)
	agentEvents.event("accepted %s", s.peer)

	// Keys are checked only during the handshake, so remember which key this
	// connection used: removing that key (auth.update_keys) closes it, and so
	// does the key's expiry-time passing.
	untrack := trackDirectConn(&liveDirectConn{conn: conn, path: s.AuthorizedKeysPath, fingerprint: identity, remote: conn.RemoteAddr()})
	defer untrack()
	if expires, err := strconv.ParseInt(conn.Permissions.Extensions[permExpiresUnixSecond], 10, 64); err == nil {
		expiry := time.AfterFunc(time.Until(time.Unix(expires, 0)), func() { _ = conn.Close() })
		defer expiry.Stop()
	}
	noPortForwarding := conn.Permissions.Extensions[permNoPortForwarding] != ""
	noPTY := conn.Permissions.Extensions[permNoPTY] != ""

	// Authentication alone must not buy an indefinitely idle connection. Require
	// the first accepted application channel promptly; established sessions then
	// manage their own lifetime.
	_ = rawConn.SetDeadline(time.Now().Add(firstChannelTimeout))
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	// Without this a connection whose controller vanished counts against the
	// key's limit until TCP gives up on it. Every SSH client answers.
	defer transport.StartKeepalive(conn, agentKeepaliveInterval, agentKeepaliveMaxMissed, nil)()

	// Cap concurrent RPC/shell channels per connection so a peer can't fork-bomb
	// the agent with unbounded channel opens (direct-tcpip has its own tunnelSlots
	// cap). Each handler releases its slot when it returns.
	const maxChannelsPerConn = transport.MaxChannelsPerConn
	chanSlots := make(chan struct{}, maxChannelsPerConn)
	var firstAccepted sync.Once
	markFirstAccepted := func() {
		firstAccepted.Do(func() { _ = rawConn.SetDeadline(time.Time{}) })
	}
	for newChannel := range chans {
		switch newChannel.ChannelType() {
		case transport.RPCChannelType:
			select {
			case chanSlots <- struct{}{}:
			default:
				_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
				continue
			}
			channel, requests, err := newChannel.Accept()
			if err != nil {
				<-chanSlots
				continue
			}
			markFirstAccepted()
			go ssh.DiscardRequests(requests)
			go func() {
				defer func() { <-chanSlots }()
				defer guardPanic("rpc channel")
				s.serveRPC(channel)
			}()
		case transport.ExecChannelType:
			if slices.Contains(s.WithheldCapabilities, proto.CapabilityExecStream) {
				_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel type")
				continue
			}
			select {
			case chanSlots <- struct{}{}:
			default:
				_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
				continue
			}
			go func() {
				defer func() { <-chanSlots }()
				defer guardPanic("exec channel")
				s.serveExecStream(newChannel, noPTY, markFirstAccepted)
			}()
		case transport.ShellChannelType:
			if noPTY {
				_ = newChannel.Reject(ssh.Prohibited, "interactive sessions are disabled for this key (no-pty or restrict in authorized_keys)")
				continue
			}
			select {
			case chanSlots <- struct{}{}:
			default:
				_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
				continue
			}
			var resume shellResumeExtraData
			if err := ssh.Unmarshal(newChannel.ExtraData(), &resume); err != nil || !validShellResumeID(resume.ResumeID) {
				<-chanSlots
				_ = newChannel.Reject(ssh.Prohibited, "a valid random shell resume identity is required")
				continue
			}
			channel, requests, err := newChannel.Accept()
			if err != nil {
				<-chanSlots
				continue
			}
			markFirstAccepted()
			sessionID := conn.Permissions.Extensions[permKeyFingerprint] + "\x00" + resume.ResumeID
			go func() {
				defer func() { <-chanSlots }()
				defer guardPanic("shell channel")
				serveShell(channel, requests, sessionID, s.SessionShell, s.SessionHome)
			}()
		case directTCPIPChannelType:
			if noPortForwarding {
				_ = newChannel.Reject(ssh.Prohibited, "tunnels are disabled for this key (no-port-forwarding or restrict in authorized_keys)")
				continue
			}
			// Take a per-connection slot like the other channel types. Without
			// this, direct-tcpip opens bypassed maxChannelsPerConn entirely and
			// only the global tunnel cap applied — and that was acquired inside
			// the goroutine, after the spawn, so a peer could still churn
			// unbounded transient goroutines.
			select {
			case chanSlots <- struct{}{}:
			default:
				_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
				continue
			}
			go func() {
				defer func() { <-chanSlots }()
				defer guardPanic("direct-tcpip channel")
				serveDirectTCPIP(newChannel, markFirstAccepted)
			}()
		default:
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel type")
		}
	}
	return nil
}

// refuseOverLimit turns away an authenticated connection that is over a limit.
// It answers the first channel the controller opens with the reason, which the
// operator then sees, instead of just closing the connection.
func refuseOverLimit(rawConn net.Conn, conn *ssh.ServerConn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request) {
	defer conn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(overLimitGrace))
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		_ = newChannel.Reject(ssh.ResourceShortage, fmt.Sprintf(
			"too many open connections to this agent (at most %d for one controller key, %d in all); close some and try again",
			maxConnectionsPerIdentity, maxActiveDirectConnections))
	}
}

// shellResumeExtraData is authenticated as part of the SSH channel open. A
// controller generates one 256-bit value per interactive invocation and reuses
// it only for that invocation's reconnect attempts.
type shellResumeExtraData struct {
	ResumeID string
}

func validShellResumeID(id string) bool {
	if len(id) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 32
}

// directTCPIPChannelType is the standard SSH channel type a client opens to
// request the server make an outbound TCP connection on its behalf — the
// primitive behind `fleet tunnel`. The Go SSH client's Client.Dial("tcp", addr)
// opens exactly this channel type (RFC 4254 §7.2).
const directTCPIPChannelType = "direct-tcpip"

// tunnelDialTimeout bounds how long the agent waits when dialing a tunnel
// target. Without it a controller could open many channels to unroutable or
// black-holed host:ports and pin a goroutine + fd per channel until the OS
// connect timeout (minutes), a cheap fd/goroutine DoS.
const tunnelDialTimeout = 10 * time.Second

// maxConcurrentTunnels caps how many direct-tcpip channels may be live at once
// across the whole agent. Each live tunnel holds an fd to the target plus two
// copy goroutines; bounding the count prevents an authenticated controller from
// exhausting file descriptors or goroutines by opening unbounded channels.
// Requests beyond the cap are rejected (the controller can retry).
const maxConcurrentTunnels = 64

// tunnelSlots is a counting semaphore: a token is acquired before a tunnel is
// served and released when it tears down. Buffered to maxConcurrentTunnels.
var tunnelSlots = make(chan struct{}, maxConcurrentTunnels)

// directTCPIPExtraData is the channel-open extra data for a "direct-tcpip"
// request, per RFC 4254 §7.2: the host/port the server should connect to,
// followed by the originator's host/port (informational only).
//
// The field order and wire types match what golang.org/x/crypto/ssh's
// Client.dial marshals, so ssh.Unmarshal decodes it directly.
type directTCPIPExtraData struct {
	HostToConnect  string
	PortToConnect  uint32
	OriginatorIP   string
	OriginatorPort uint32
}

// serveDirectTCPIP fulfills an SSH "direct-tcpip" channel: it parses the
// requested destination, dials it FROM the agent, accepts the channel, and
// pipes bytes both ways until both sides have finished (see transport.Pipe).
//
// SECURITY: this lets an authenticated controller reach any host:port the agent
// can route to — that is the entire point of `fleet tunnel` (e.g. reaching a
// private DB that only the server can see). It is deliberately NOT restricted by
// the agent's --file-root: --file-root scopes filesystem access for file.*
// transfers and has no meaning for TCP destinations, and a network tunnel is a
// distinct capability from file access. The only gate is the existing SSH
// public-key authentication (PublicKeyCallback) — by the time a channel is
// opened the controller's key is already authorized, which is the same trust
// boundary that grants shell.exec and firewall control. No new authorization is
// added here; anyone able to open a fleet-shell/fleet-rpc channel can already
// run arbitrary commands on the agent, so tunneling grants no additional power.
func serveDirectTCPIP(newChannel ssh.NewChannel, accepted func()) {
	var req directTCPIPExtraData
	if err := ssh.Unmarshal(newChannel.ExtraData(), &req); err != nil {
		_ = newChannel.Reject(ssh.ConnectionFailed, "malformed direct-tcpip request")
		return
	}

	// Bound concurrent tunnels: grab a semaphore token or reject. Done before the
	// dial so we cap in-flight dials too, not just established tunnels.
	select {
	case tunnelSlots <- struct{}{}:
		defer func() { <-tunnelSlots }()
	default:
		_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent tunnels")
		return
	}

	dest := net.JoinHostPort(req.HostToConnect, strconv.Itoa(int(req.PortToConnect)))
	// DialTimeout, not Dial: a black-holed target must not pin a goroutine + fd
	// for the OS-default connect timeout (minutes).
	remote, err := net.DialTimeout("tcp", dest, tunnelDialTimeout)
	if err != nil {
		_ = newChannel.Reject(ssh.ConnectionFailed, fmt.Sprintf("dial %s: %v", dest, err))
		return
	}

	channel, requests, err := newChannel.Accept()
	if err != nil {
		_ = remote.Close()
		return
	}
	if accepted != nil {
		accepted()
	}
	// The channel's requests end when the channel, or its whole connection, is
	// closed.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		ssh.DiscardRequests(requests)
	}()
	transport.Pipe(channel, remote, gone)
}

// rpcReadAhead bounds how many requests a channel's reader may decode ahead
// of the handler. A controller makes one call at a time per channel, so in
// practice at most one request waits here.
const rpcReadAhead = 16

// rpcRequest is a decoded request and the moment the agent received it.
type rpcRequest struct {
	env      proto.Envelope
	received time.Time
	// ctx is cancelled by request.cancel (when registered) and, by scope,
	// by the channel closing; cancel releases it.
	ctx    context.Context
	cancel context.CancelFunc
	// registered: ctx is in the channel's active map under the request ID.
	// duplicate: the ID was already in use (by a running shell.exec).
	registered bool
	duplicate  bool
}

// serveRPC serves one fleet-rpc channel.
//
// A reader goroutine decodes requests while the handler runs, so a request
// that is still running can always be cancelled: request.cancel is acted on
// by the reader itself, and the channel closing (EOF, a broken connection)
// cancels everything in flight. Requests are still handled one at a time and
// in order on each channel — the controller relies on that, for example for a
// file upload's open/write/finalize — except shell.exec, which runs in its own
// goroutine as before. Every handler gets a context carrying the request's
// deadline (see rpcCancelScopeFor for the few that are not stopped by a
// disconnect).
func (s Server) serveRPC(channel ssh.Channel) {
	s.activity.add(1)
	defer s.activity.add(-1)
	channelCtx, cancelChannel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	// Every reply goes through one encoder, which serialises writes and answers
	// with an error envelope when a reply cannot be sent (see replyEncoder).
	encode := (&replyEncoder{channel: channel}).encode
	var activeMu sync.Mutex
	active := make(map[string]context.CancelFunc)
	defer func() {
		cancelChannel()
		activeMu.Lock()
		for _, cancel := range active {
			cancel()
		}
		activeMu.Unlock()
		workers.Wait()
		// Closing the channel also unblocks the reader if it is still in
		// Decode (when this returns because a handler panicked).
		_ = channel.Close()
	}()

	requests := make(chan rpcRequest, rpcReadAhead)
	go func() {
		defer close(requests)
		// A channel that ends or breaks cancels every request still running.
		defer cancelChannel()
		defer guardPanic("rpc reader")
		for {
			request, err := proto.Decode(channel)
			if err != nil {
				if err != io.EOF && channelCtx.Err() == nil {
					_ = encode(proto.Envelope{
						Type:            proto.EnvelopeTypeResponse,
						ProtocolVersion: proto.CurrentProtocolVersion,
						Action:          "error",
						Error: &proto.Error{
							Code:    "decode_error",
							Message: err.Error(),
						},
					})
				}
				return
			}
			lowerAction := strings.ToLower(request.Action)
			if lowerAction == proto.ActionRequestCancel {
				payload, err := proto.DecodePayload[proto.CancelRequestPayload](request.Payload)
				if err != nil || payload.RequestID == "" {
					continue // events are one-way; malformed/guessed IDs cancel nothing
				}
				activeMu.Lock()
				cancel := active[payload.RequestID]
				activeMu.Unlock()
				if cancel != nil {
					cancel()
				}
				continue
			}

			// The request's context is made, and registered for
			// request.cancel, as it is read, so a cancel that follows it
			// on the wire always finds it. See rpcCancelScopeFor.
			item := rpcRequest{env: request, received: time.Now()}
			scope := rpcCancelScopeFor(lowerAction)
			parent := channelCtx
			if scope != rpcCancelAll {
				parent = context.WithoutCancel(channelCtx)
			}
			item.ctx, item.cancel = context.WithCancel(parent)
			if request.RequestID != "" && scope != rpcCancelNever {
				activeMu.Lock()
				if _, exists := active[request.RequestID]; exists {
					item.duplicate = true
				} else {
					active[request.RequestID] = item.cancel
					item.registered = true
				}
				activeMu.Unlock()
			}
			select {
			case requests <- item:
			case <-channelCtx.Done():
				item.cancel()
				return
			}
		}
	}()

	for item := range requests {
		request := item.env
		// Actions are matched without regard to case. Every decision below uses
		// lowerAction; replies echo request.Action as sent.
		lowerAction := strings.ToLower(request.Action)
		release := func() {
			if item.registered {
				activeMu.Lock()
				delete(active, request.RequestID)
				activeMu.Unlock()
			}
			item.cancel()
		}
		if lowerAction == "shell.exec" {
			payload, err := proto.DecodePayload[proto.ExecPayload](request.Payload)
			if err != nil {
				release()
				_ = encode(proto.Envelope{
					Type:            proto.EnvelopeTypeResponse,
					ProtocolVersion: proto.CurrentProtocolVersion,
					RequestID:       request.RequestID,
					Action:          request.Action,
					Error: &proto.Error{
						Code:    "bad_payload",
						Message: err.Error(),
					},
				})
				continue
			}
			if request.RequestID == "" {
				release()
				_ = encode(errorEnvelope(request, fmt.Errorf("shell.exec requires a request id")))
				continue
			}
			if item.duplicate {
				release()
				_ = encode(errorEnvelope(request, fmt.Errorf("duplicate request id %q", request.RequestID)))
				continue
			}
			execCtx, cancelExec := requestDeadlineContextAt(item.ctx, request, item.received)

			workers.Add(1)
			go func(request proto.Envelope, payload proto.ExecPayload, execCtx context.Context, cancelExec, release context.CancelFunc) {
				defer workers.Done()
				defer func() {
					cancelExec()
					release()
				}()
				// This goroutine runs outside the channel's own panic guard, and the
				// controller is waiting on its reply.
				defer guardPanicThen("shell.exec", func() {
					_ = encode(errorEnvelope(request, errShellExecPanic))
				})
				// The slot is held until the reply is sent, not just until the
				// command ends: until then the output is still in memory.
				releaseSlot, err := acquireExecSlot(execCtx)
				if err != nil {
					_ = encode(errorEnvelope(request, err))
					return
				}
				defer releaseSlot()
				result, err := s.runExec(execCtx, payload)
				if err != nil {
					_ = encode(errorEnvelope(request, err))
					return
				}
				_ = encode(execResponse(request, result))
			}(request, payload, execCtx, cancelExec, release)
			continue
		}

		// Every other action runs here, in order, with the context the
		// reader made for it (cancelled by request.cancel and, unless its
		// scope says otherwise, by the channel closing) bounded by the
		// request's deadline. update.apply runs without one.
		if rpcCancelScopeFor(lowerAction) == rpcCancelNever {
			request.DeadlineUnixMilli = 0
		}
		ctx, cancel := requestDeadlineContextAt(item.ctx, request, item.received)
		func() {
			defer func() {
				cancel()
				release()
			}()
			s.handleRPC(ctx, encode, request, lowerAction)
		}()
	}
}

// rpcCancelScope says what may stop a running request.
type rpcCancelScope int

const (
	// rpcCancelAll: the request's deadline, request.cancel, and the channel
	// closing. Used for everything that only reads or whose interruption
	// leaves nothing half-done.
	rpcCancelAll rpcCancelScope = iota
	// rpcCancelExplicit: the deadline and request.cancel, but not the channel
	// closing. Used for actions that change the system (service, firewall and
	// port changes, key updates, file changes): such a change can itself cut
	// the controller's connection, and killing it half-way on that disconnect
	// would be worse than finishing it.
	rpcCancelExplicit
	// rpcCancelNever: runs to completion. update.apply replaces the agent's
	// own binary; stopping it past its commit point would leave the agent
	// half-updated, and its Finalize must always run.
	rpcCancelNever
)

func rpcCancelScopeFor(lowerAction string) rpcCancelScope {
	switch lowerAction {
	case "update.apply":
		return rpcCancelNever
	case "service.control", "firewall.enable", "firewall.disable", "firewall.add_rule", "port.set",
		"auth.update_keys", "auth.update_controller_host_keys",
		proto.ActionFileOpenWrite, proto.ActionFileWrite, proto.ActionFileFinalize, proto.ActionFileMkdir,
		proto.ActionFileDelete, proto.ActionFileRename, proto.ActionFileChmod, proto.ActionFilePut, proto.ActionFileCopy, proto.ActionFileEdit:
		return rpcCancelExplicit
	}
	return rpcCancelAll
}

// handleRPC runs one request (any action but shell.exec and request.cancel)
// and writes its reply. ctx ends when the request may no longer run (see
// serveRPC). A panic propagates to the channel's guard, which closes the
// channel without a reply.
func (s Server) handleRPC(ctx context.Context, encode func(proto.Envelope) error, request proto.Envelope, lowerAction string) {
	switch lowerAction {
	case "hello", "inventory":
		hello := Hello(s.Mode)
		if s.ReportedVersion != "" {
			hello.AgentVersion = s.ReportedVersion
		}
		if len(s.WithheldCapabilities) > 0 {
			hello.Capabilities = slices.DeleteFunc(slices.Clone(hello.Capabilities), func(c string) bool {
				return slices.Contains(s.WithheldCapabilities, c)
			})
		}
		hello.ControllerID = controllerIDFromPayload(request.Payload)
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Capabilities:    hello.Capabilities,
			Payload:         hello,
		})
	case "service.list":
		services, err := s.serviceManager().List(ctx)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         services,
		})
	case "service.control":
		action, err := proto.DecodePayload[proto.ServiceActionPayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		info, err := s.serviceManager().Control(ctx, action.Service, action.Action)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         info,
		})
	case "auth.update_keys":
		payload, err := proto.DecodePayload[proto.AuthorizedKeysPayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		result, err := s.authorizedKeysManager().Update(ctx, payload)
		s.logChange(fmt.Sprintf("authorized keys update (add: %s; remove: %s)", keyFingerprints(payload.AddKeys), keyFingerprints(payload.RemoveKeys)), err)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         result,
		})
		// The reply is out; now close every live connection whose key the
		// file no longer authorises (a removed key, or one now outside its
		// from= or expiry-time). Keys are checked only at the handshake, so
		// without this a revoked key kept its open connections indefinitely.
		closeRevokedDirectConns(s.AuthorizedKeysPath, time.Now())
		endRemovedKeySessions(s.AuthorizedKeysPath, payload.RemoveKeys)
	case "auth.update_controller_host_keys":
		payload, err := proto.DecodePayload[proto.ControllerKnownHostsPayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		result, err := s.controllerKnownHostsManager().Update(ctx, payload)
		s.logChange(fmt.Sprintf("controller host key update (add: %s; remove: %s)", keyFingerprints(payload.AddKeys), keyFingerprints(payload.RemoveKeys)), err)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         result,
		})
	case "metrics.collect":
		snapshot, err := s.metricsCollector().Collect(ctx)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         snapshot,
		})
	case proto.ActionMetricsPeekQueue:
		batch, err := s.peekMetricsQueue(request.Payload)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload: proto.MetricsReplayResult{
				BatchID:   batch.ID,
				Snapshots: batch.Snapshots,
				More:      batch.More,
			},
		})
	case proto.ActionMetricsAckQueue:
		payload, err := proto.DecodePayload[proto.MetricsReplayAck](request.Payload)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		if err := s.metricsQueue().Acknowledge(payload.BatchID); err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
		})
	case "log.read":
		payload, err := proto.DecodePayload[proto.LogReadPayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		result, err := s.logReader().Read(ctx, payload)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         result,
		})
	case "firewall.status":
		info, err := s.firewallManager().Status(ctx)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         info,
		})
	case "firewall.enable", "firewall.disable":
		info, err := s.firewallManager().Enable(ctx, lowerAction == "firewall.enable")
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         info,
		})
	case "firewall.add_rule":
		rule, err := proto.DecodePayload[proto.FirewallRulePayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		info, err := s.firewallManager().AddRule(ctx, rule.Rule)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         info,
		})
	case "port.list":
		ports, err := s.firewallManager().ListOpenPorts(ctx)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         ports,
		})
	case "port.set":
		payload, err := proto.DecodePayload[proto.PortActionPayload](request.Payload)
		if err != nil {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		info, err := s.firewallManager().SetPort(ctx, payload.Port, payload.Open)
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         info,
		})
	case "update.apply":
		if !globalUpdateMu.TryLock() {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "update_in_progress",
					Message: "an update or sync is already in progress on this agent — try again in a moment",
				},
			})
			return
		}
		op, badPayload, err := s.applyUpdateLocked(ctx, request)
		if badPayload {
			_ = encode(proto.Envelope{
				Type:            proto.EnvelopeTypeResponse,
				ProtocolVersion: proto.CurrentProtocolVersion,
				RequestID:       request.RequestID,
				Action:          request.Action,
				Error: &proto.Error{
					Code:    "bad_payload",
					Message: err.Error(),
				},
			})
			return
		}
		if err != nil {
			_ = encode(errorEnvelope(request, err))
			return
		}
		encErr := encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Payload:         op.Result,
		})
		// Always run Finalize regardless of whether the encode succeeded.
		// Finalize triggers the service restart; skipping it on a dropped
		// connection would leave the agent in a broken mid-update state.
		if op.Finalize != nil {
			_ = op.Finalize()
		}
		if encErr != nil {
			return
		}
	case proto.ActionFileList:
		handleFileRPCContext(ctx, encode, request, s.fileManager().List)
	case proto.ActionFileStat:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Stat)
	case proto.ActionFileRead:
		handleFileReadContext(ctx, encode, request, s.fileManager())
	case proto.ActionFileOpenWrite:
		handleFileRPCContext(ctx, encode, request, s.fileManager().OpenWrite)
	case proto.ActionFileWrite:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Write)
	case proto.ActionFileFinalize:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Finalize)
	case proto.ActionFileProbe:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Probe)
	case proto.ActionFileMkdir:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Mkdir)
	case proto.ActionFileDelete:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Delete)
	case proto.ActionFileRename:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Rename)
	case proto.ActionFileChmod:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Chmod)
	case proto.ActionFilePut:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Put)
	case proto.ActionFileCopy:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Copy)
	case proto.ActionFileTree:
		handleFileRPCContext(ctx, encode, request, s.fileManager().Tree)
	case proto.ActionFileEdit:
		if editor, ok := s.fileManager().(fileEditor); ok {
			handleFileRPCContext(ctx, encode, request, editor.Edit)
		} else {
			_ = encode(errorEnvelope(request, &RPCError{Code: "unsupported_action", Message: "this agent's file manager does not support file.edit"}))
		}
	case proto.ActionFileLook:
		if looker, ok := s.fileManager().(fileLooker); ok {
			handleFileRPCContext(ctx, encode, request, looker.Look)
		} else {
			_ = encode(errorEnvelope(request, &RPCError{Code: "unsupported_action", Message: "this agent's file manager does not support file.look"}))
		}
	default:
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Error: &proto.Error{
				Code:    "unsupported_action",
				Message: fmt.Sprintf("action %q is not supported by the agent yet", request.Action),
			},
		})
	}
}

// applyUpdateLocked runs update.apply. The caller has taken globalUpdateMu;
// it is released here even if the updater panics, or every later update would
// be refused as already in progress until the agent restarts.
func (s Server) applyUpdateLocked(ctx context.Context, request proto.Envelope) (op UpdateOperation, badPayload bool, err error) {
	defer globalUpdateMu.Unlock()
	payload, err := proto.DecodePayload[proto.UpdateApplyPayload](request.Payload)
	if err != nil {
		return UpdateOperation{}, true, err
	}
	op, err = s.updater().Apply(ctx, payload)
	if err != nil || op.Result.Applied {
		s.logChange(fmt.Sprintf("agent update (from %q to %q)", op.Result.CurrentVersion, op.Result.Version), err)
	}
	return op, false, err
}

// logChange records a request that changes whom this agent trusts or what it
// runs, and how it ended.
func (s Server) logChange(what string, err error) {
	peer := s.peer
	if peer == "" {
		peer = "the controller"
	}
	if err != nil {
		agentEvents.event("%s requested by %s failed: %v", what, peer, err)
		return
	}
	agentEvents.event("%s requested by %s done", what, peer)
}

// keyFingerprints lists the fingerprints of authorized_keys or known_hosts
// style key lines for the log.
func keyFingerprints(lines []string) string {
	if len(lines) == 0 {
		return "none"
	}
	fingerprints := make([]string, 0, len(lines))
	for _, line := range lines {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			fingerprints = append(fingerprints, "an unreadable key")
			continue
		}
		fingerprints = append(fingerprints, ssh.FingerprintSHA256(pub))
	}
	return strings.Join(fingerprints, ", ")
}

// errShellExecPanic is the reply to a shell.exec whose handler panicked. The
// details are in the agent's log.
var errShellExecPanic = errors.New("the agent hit an internal error running this command; see the agent log")

func requestDeadlineContext(parent context.Context, request proto.Envelope) (context.Context, context.CancelFunc) {
	return requestDeadlineContextAt(parent, request, time.Now())
}

// requestDeadlineContextAt bounds a request the agent received at received.
//
// DeadlineUnixMilli is a time on the controller's clock, and so is the
// envelope's Timestamp (stamped when the controller sent it). Their difference
// is the time the controller granted, whatever either clock says; it is
// applied from the moment the request arrived, on the agent's own monotonic
// clock. Taking the deadline as a time on the agent's clock instead shortened
// every request by the agent's clock skew, and expired it on arrival when the
// agent ran ahead by more than the timeout. An envelope without a Timestamp
// keeps the absolute deadline.
func requestDeadlineContextAt(parent context.Context, request proto.Envelope, received time.Time) (context.Context, context.CancelFunc) {
	if request.DeadlineUnixMilli <= 0 {
		return context.WithCancel(parent)
	}
	deadline := time.UnixMilli(request.DeadlineUnixMilli)
	if !request.Timestamp.IsZero() {
		return context.WithDeadline(parent, received.Add(deadline.Sub(request.Timestamp)))
	}
	return context.WithDeadline(parent, deadline)
}

// maxConcurrentExecs bounds how many shell.exec commands may run at once across
// the whole agent. Each one buffers up to 16 MiB of stdout and of stderr, so
// without a total the channel limit would let a peer pin gigabytes. With it, exec
// output takes at most about 256 MiB. Further commands wait for a slot; they do
// not fail.
const maxConcurrentExecs = 8

// execSlots is a counting semaphore: a token is held from before an exec starts
// until its reply has been sent.
var execSlots = make(chan struct{}, maxConcurrentExecs)

// acquireExecSlot waits for a free exec slot and returns the function that gives
// it back. A request that ends while waiting is not run.
func acquireExecSlot(ctx context.Context) (release func(), err error) {
	select {
	case execSlots <- struct{}{}:
		return func() { <-execSlots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("the command was not started: %w", ctx.Err())
	}
}

func (s Server) runExec(ctx context.Context, payload proto.ExecPayload) (proto.ExecResult, error) {
	if s.shellExec != nil {
		return s.shellExec(ctx, payload)
	}
	return runShellExec(ctx, payload)
}

func (s Server) serviceManager() ServiceManager {
	if s.ServiceManager != nil {
		return s.ServiceManager
	}
	return defaultServiceManager()
}

func (s Server) logReader() LogReader {
	if s.LogReader != nil {
		return s.LogReader
	}
	return defaultLogReader()
}

func (s Server) firewallManager() FirewallManager {
	if s.FirewallManager != nil {
		return s.FirewallManager
	}
	return defaultFirewallManager()
}

func (s Server) metricsCollector() MetricsCollector {
	if s.MetricsCollector != nil {
		return s.MetricsCollector
	}
	return defaultMetricsCollector()
}

func (s Server) metricsQueue() MetricsQueue {
	if s.MetricsQueue != nil {
		return s.MetricsQueue
	}
	return noopMetricsQueue{}
}

func (s Server) updater() Updater {
	if s.Updater != nil {
		return s.Updater
	}
	return defaultUpdater()
}

func (s Server) fileManager() FileManager {
	if s.FileManager != nil {
		return s.FileManager
	}
	return defaultFileManager()
}

func errorEnvelope(request proto.Envelope, err error) proto.Envelope {
	code := "internal_error"
	message := err.Error()
	if rpcErr, ok := err.(*RPCError); ok {
		code = rpcErr.Code
		message = rpcErr.Message
	}
	return proto.Envelope{
		Type:            proto.EnvelopeTypeResponse,
		ProtocolVersion: proto.CurrentProtocolVersion,
		RequestID:       request.RequestID,
		Action:          request.Action,
		Error: &proto.Error{
			Code:    code,
			Message: message,
		},
	}
}

// handleFileRPCContext decodes the request payload as T, runs the manager method
// with the request's context, and encodes the typed response (or an error
// envelope). It collapses the per-action decode/dispatch/encode boilerplate
// shared by every file.* handler.
func handleFileRPCContext[T any, R any](ctx context.Context, encode func(proto.Envelope) error, request proto.Envelope, fn func(context.Context, T) (R, error)) {
	payload, err := proto.DecodePayload[T](request.Payload)
	if err != nil {
		_ = encode(proto.Envelope{
			Type:            proto.EnvelopeTypeResponse,
			ProtocolVersion: proto.CurrentProtocolVersion,
			RequestID:       request.RequestID,
			Action:          request.Action,
			Error:           &proto.Error{Code: "bad_payload", Message: err.Error()},
		})
		return
	}
	// A chunk that arrived as a binary frame is carried outside the JSON, so put
	// it back on the payload before the handler sees it.
	proto.AttachBinary(&payload, request)

	result, err := fn(ctx, payload)
	if err != nil {
		_ = encode(errorEnvelope(request, err))
		return
	}
	response := proto.Envelope{
		Type:            proto.EnvelopeTypeResponse,
		ProtocolVersion: proto.CurrentProtocolVersion,
		RequestID:       request.RequestID,
		Action:          request.Action,
		Payload:         &result,
	}
	// Reply with a binary frame only when the controller has shown it speaks
	// them — either by framing its own request, or by asking explicitly. An
	// older controller keeps getting base64 inside the envelope.
	if proto.PeerWantsBinary(request, payload) {
		response = proto.DetachBinary(response)
	}
	_ = encode(response)
}

// controllerIDFromPayload extracts the controller_id a hello request carries.
//
// Payloads off the wire arrive as json.RawMessage (Envelope.UnmarshalJSON keeps
// them raw), so a plain map[string]any assertion never matched and the echoed
// ControllerID was always empty. DecodePayload handles the raw bytes as well as
// an in-process map or struct.
func controllerIDFromPayload(payload any) string {
	decoded, err := proto.DecodePayload[struct {
		ControllerID string `json:"controller_id"`
	}](payload)
	if err != nil {
		return ""
	}
	return decoded.ControllerID
}

// DefaultHostKeyPath is "" when the user has no home directory; see
// agentConfigDir. An agent started without HOME used to keep its key in the
// working directory; it keeps its identity when that was "/".
func DefaultHostKeyPath() string {
	if os.Getenv("HOME") == "" {
		if path := existingInRootWorkingDir("fleet-agent-hostkey"); path != "" {
			return path
		}
	}
	dir := agentConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "ssh_host_ed25519_key")
}
