// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// KEXPostQuantum is the hybrid post-quantum key exchange (ML-KEM-768 combined
// with X25519) that OpenSSH has used by default since 10.0. A session keyed by
// it stays confidential even against an attacker who records it today and
// breaks elliptic-curve Diffie-Hellman with a quantum computer later.
const KEXPostQuantum = ssh.KeyExchangeMLKEM768X25519

// SupportedKEX returns the curated key-exchange algorithms pinned on every
// fleet SSH config (client and server). Pinning these alongside the AEAD cipher
// list means a downgrade attacker cannot steer the handshake onto a weak/legacy
// KEX (e.g. SHA-1 or 1024-bit DH groups) that the Go default set still offers
// for interop. All fleet peers run golang.org/x/crypto/ssh, which supports this
// modern set, so the pin never breaks a fleet-to-fleet handshake.
//
// The post-quantum hybrid comes first, so two current peers always negotiate
// it. The classical entries stay behind it for peers from releases that did
// not offer it (2.7.0 and older); such a session works but is reported as not
// post-quantum (see IsPostQuantumKEX and Session.KeyExchange).
func SupportedKEX() []string {
	return append([]string{KEXPostQuantum}, classicalKEX()...)
}

// classicalKEX is the key-exchange list releases up to 2.7.0 pinned.
func classicalKEX() []string {
	return []string{
		"curve25519-sha256",
		"curve25519-sha256@libssh.org",
		"ecdh-sha2-nistp256",
		"ecdh-sha2-nistp384",
		"ecdh-sha2-nistp521",
		"diffie-hellman-group16-sha512",
		"diffie-hellman-group14-sha256",
	}
}

// IsPostQuantumKEX reports whether a negotiated key-exchange algorithm resists
// a quantum attacker.
func IsPostQuantumKEX(name string) bool {
	return name == KEXPostQuantum
}

// NegotiatedKEX returns the key-exchange algorithm of a completed handshake,
// or "" when the connection does not expose it.
func NegotiatedKEX(conn ssh.ConnMetadata) string {
	// *ssh.ServerConn and *ssh.Client embed the Conn that knows; the wrappers
	// themselves do not expose it.
	switch wrapped := conn.(type) {
	case *ssh.ServerConn:
		conn = wrapped.Conn
	case *ssh.Client:
		conn = wrapped.Conn
	}
	if meta, ok := conn.(ssh.AlgorithmsConnMetadata); ok {
		return meta.Algorithms().KeyExchange
	}
	return ""
}

// SupportedMACs returns the curated MAC algorithms pinned on every fleet SSH
// config. The pinned ciphers are AEAD (chacha20-poly1305 / aes256-gcm) and
// supply their own integrity, so a MAC is not even negotiated with them; this
// list exists purely as defense in depth so that if the cipher set is ever
// widened, integrity cannot be downgraded to SHA-1. Encrypt-then-MAC variants
// are preferred over the plain (encrypt-and-MAC) constructions.
func SupportedMACs() []string {
	return []string{
		"hmac-sha2-256-etm@openssh.com",
		"hmac-sha2-512-etm@openssh.com",
		"hmac-sha2-256",
		"hmac-sha2-512",
	}
}

// SupportedHostKeyAlgos returns the host-key signature algorithms a fleet client
// will accept from a fleet peer. Every fleet host key is Ed25519 (see
// EnsureEd25519Signer / GenerateKeySet), so constraining this prevents a MITM
// from negotiating a weaker host-key type. RSA SHA-2 variants are included only
// for the optional RSA-4096 controller key offered for legacy interop.
//
// The hybrid post-quantum type is accepted too, last: no fleet peer presents
// such a host key yet (host keys stay Ed25519 so existing pins keep working),
// but a peer built from this release can already verify one when a later
// release introduces it. Classical types stay first so a peer offering both
// is still checked against the key that is pinned today.
func SupportedHostKeyAlgos() []string {
	algos := []string{
		ssh.KeyAlgoED25519,
		ssh.KeyAlgoRSASHA512,
		ssh.KeyAlgoRSASHA256,
	}
	if crypto.PostQuantumSignaturesAvailable() {
		algos = append(algos, ssh.KeyAlgoMLDSA44Ed25519)
	}
	return algos
}

// SupportedUserAuthAlgos returns the signature algorithms an agent accepts
// when a controller proves it holds its key. It is what x/crypto implements
// minus the algorithms it calls insecure: with the list left unset, ssh-rsa
// (SHA-1 signatures) would be accepted too. Every key type stays usable; an
// RSA key signs with rsa-sha2-256 or rsa-sha2-512, as fleet's own clients do.
func SupportedUserAuthAlgos() []string {
	return ssh.SupportedAlgorithms().PublicKeyAuths
}

// DefaultAgentPort is the port a direct-mode agent listens on unless told
// otherwise, and the one dialled for a target that names no port.
const DefaultAgentPort = 2222

const RPCChannelType = "fleet-rpc"

// ShellChannelType is the SSH channel type used for interactive shell sessions
// through the fleet agent. Only fleet clients know this type — port scanners
// using standard SSH tooling cannot open a shell even if they somehow have a
// valid key.
const ShellChannelType = "fleet-shell"

// ShellEndRequest is the shell-channel request that tells the agent the
// operator is leaving on purpose, so it ends the remote shell at once instead
// of keeping it for the reconnect grace. Agents that predate it ignore it, and
// the shell then waits out the grace as a dropped one does.
const ShellEndRequest = "fleet-end-session"

// ShellInputRequest is the shell-channel request with which a client asks how
// much of its input the shell has been given. The agent sends a request of the
// same name with a ShellInputPosition and then REFUSES the client's: agents up
// to v2.7.0 accept every request they do not know, so an accepted one means
// that the agent does not count.
const ShellInputRequest = "fleet-input-position"

// ShellInputPosition answers a ShellInputRequest.
type ShellInputPosition struct {
	// Received is how many bytes the shell has been given since it started.
	Received uint64
	// Resumed is false when this connection started the shell.
	Resumed bool
	// Known is false while the number is not final, because the shell is not
	// taking its input. The client asks again.
	Known bool
}

// ShellGraceEnvVar is the variable the controller sends as an SSH "env"
// request to set how many whole seconds the agent keeps the shell after a
// dropped connection; "0" ends it at once. The agent never passes it on to the
// shell.
const ShellGraceEnvVar = "FLEET_SESSION_GRACE"

func (c Connector) DialContext(ctx context.Context, target ServerTarget) (*Session, error) {
	if target.Port == 0 {
		target.Port = DefaultAgentPort
	}
	if target.Port < 1 || target.Port > 65535 {
		return nil, fmt.Errorf("invalid port %d: must be between 1 and 65535", target.Port)
	}
	username := c.Username
	if target.User != "" {
		username = target.User
	}
	if username == "" {
		username = "cenvero-agent"
	}

	signer, err := crypto.LoadPrivateKeySigner(c.PrivateKeyPath, c.PrivateKeyPassphr)
	if err != nil {
		return nil, err
	}
	// Extra keys are offered after the primary one, in order. An agent that
	// does not accept (or cannot parse) the primary key type answers it with an
	// ordinary authentication failure and the next key is tried, so offering a
	// post-quantum key first never costs a connection to an older agent.
	signers, skipped := LoadFallbackSigners(signer, c.ExtraPrivateKeyPaths, c.PrivateKeyPassphr)

	// The host key is checked during key exchange, but a first-use pin or an
	// operator re-pin is only written (pinner.commit below) once the peer has
	// accepted the controller key and opened the fleet RPC channel, so a
	// connection that reaches some other SSH server never leaves a pin behind.
	pinner, err := newHostKeyPinner(c.KnownHostsPath, c.AcceptNewHostKey, c.ExpectedHostKeyFingerprint, &HostKeyState{})
	if err != nil {
		return nil, err
	}

	address := net.JoinHostPort(target.Address, strconv.Itoa(target.Port))
	config := &ssh.ClientConfig{
		Config: ssh.Config{
			Ciphers:      SupportedCiphers(),
			KeyExchanges: SupportedKEX(),
			MACs:         SupportedMACs(),
		},
		User:              username,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyCallback:   pinner.verifyDeferred,
		HostKeyAlgorithms: SupportedHostKeyAlgos(),
		Timeout:           10 * time.Second,
	}

	var rawConn net.Conn
	if c.NetworkDialContext != nil {
		rawConn, err = c.NetworkDialContext(ctx, "tcp", address)
	} else {
		rawConn, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}

	// ssh.ClientConfig.Timeout is not honored by NewClientConn when callers
	// provide an already-dialled net.Conn. Bound the version/KEX/auth exchange on
	// the socket itself, respecting an earlier caller deadline.
	handshakeDeadline := time.Now().Add(config.Timeout)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(handshakeDeadline) {
		handshakeDeadline = deadline
	}
	if err := rawConn.SetDeadline(handshakeDeadline); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("set ssh handshake deadline for %s: %w", address, err)
	}
	// The deadline covers a slow peer; a caller that gives up earlier is
	// noticed by closing the socket, which ends the handshake at once.
	stopCancel := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, address, config)
	if !stopCancel() && err == nil {
		// ctx ended as the handshake finished, so the socket is closed or
		// about to be.
		_ = sshConn.Close()
		return nil, fmt.Errorf("establish ssh connection to %s: %w", address, ctx.Err())
	}
	if err != nil {
		_ = rawConn.Close()
		if ctxErr := ContextError(ctx); ctxErr != nil {
			err = fmt.Errorf("%w: %w", ctxErr, err)
		}
		if skipped != nil {
			// The warning for a fallback key that could not be offered goes
			// with the failure it may explain.
			return nil, fmt.Errorf("establish ssh connection to %s: %w (warning: %v)", address, err, skipped)
		}
		return nil, fmt.Errorf("establish ssh connection to %s: %w", address, err)
	}
	if err := rawConn.SetDeadline(time.Time{}); err != nil {
		_ = sshConn.Close()
		return nil, fmt.Errorf("clear ssh handshake deadline for %s: %w", address, err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	// The handshake deadline was cleared above, so bound the first channel open
	// separately: a peer that authenticates and then never confirms the channel
	// must not pin this dial indefinitely.
	channel, requests, err := OpenChannelTimeout(ctx, client, RPCChannelType, nil, DefaultChannelOpenTimeout)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("open %s channel: %w", RPCChannelType, err)
	}
	go ssh.DiscardRequests(requests)
	if err := pinner.commit(); err != nil {
		_ = channel.Close()
		_ = client.Close()
		return nil, fmt.Errorf("pin host key for %s: %w", address, err)
	}
	hostKey := pinner.snapshot()

	session := &Session{
		Mode:               target.Mode,
		LocalAddr:          sshConn.LocalAddr(),
		RemoteAddr:         sshConn.RemoteAddr(),
		HostKeyFingerprint: hostKey.Fingerprint,
		HostKeyOutcome:     hostKey.Outcome,
		KeyExchange:        NegotiatedKEX(sshConn),
		Client:             client,
		Channel:            channel,
	}
	// A caller without a deadline (a tunnel, key rotation) would otherwise
	// wait for ever on a peer that is gone. An owner that starts a keepalive
	// of its own replaces this one.
	session.stopKeepalive = StartKeepalive(client, dialKeepaliveInterval, dialKeepaliveMaxMissed, nil)
	return session, nil
}

// ContextError is why ctx ended, or nil. A socket whose deadline is that of ctx
// can time out a moment before ctx says so itself, so a deadline that has passed
// counts, too.
func ContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// LoadFallbackSigners returns primary followed by the keys at extraPaths, in
// order, for one handshake. A fallback key that cannot be loaded (wrong
// permissions, a passphrase, a truncated or corrupt file) is left out rather
// than failing the connection: the primary key, and every other fallback,
// must still get their chance. skipped describes the keys left out, or is nil
// when there are none.
func LoadFallbackSigners(primary ssh.Signer, extraPaths []string, passphrase []byte) (signers []ssh.Signer, skipped error) {
	signers = []ssh.Signer{primary}
	var problems []string
	for _, path := range extraPaths {
		extra, err := crypto.LoadPrivateKeySigner(path, passphrase)
		if err != nil {
			problem := err.Error()
			if !strings.Contains(problem, path) {
				problem = path + ": " + problem
			}
			problems = append(problems, problem)
			continue
		}
		signers = append(signers, extra)
	}
	if len(problems) > 0 {
		skipped = fmt.Errorf("fallback key(s) not offered because they cannot be loaded: %s", strings.Join(problems, "; "))
	}
	return signers, skipped
}

// cancelReplyTimeout bounds how long Call waits, once the caller's context has
// ended, for the request.cancel frame to be written and for the cancelled
// request's terminal reply. A variable so tests can shorten it.
var cancelReplyTimeout = 5 * time.Second

// writeFinishTimeout is how long a request that is being written when the
// caller's context ends may take to finish. The write is normally over within
// microseconds, and giving the channel up costs every other user of the shared
// session a new connection. A variable so tests can change it.
var writeFinishTimeout = 250 * time.Millisecond

// errSessionAbandoned is what Call returns on a session whose RPC channel an
// earlier call gave up on.
var errSessionAbandoned = errors.New("transport session was abandoned by an earlier call that outlived its context")

func (s *Session) Call(ctx context.Context, env proto.Envelope) (proto.Envelope, error) {
	if s == nil || s.Channel == nil {
		return proto.Envelope{}, NotSent(fmt.Errorf("transport session is not open"))
	}
	release, err := s.acquireCall(ctx)
	if err != nil {
		return proto.Envelope{}, err
	}
	defer release()
	if s.abandoned.Load() {
		return proto.Envelope{}, NotSent(errSessionAbandoned)
	}
	// Every failure up to the write below happens before anything reaches the
	// channel, so the session stays usable (see SessionUsableAfterError).
	if err := ctx.Err(); err != nil {
		return proto.Envelope{}, notSentUntouched(err)
	}
	if env.RequestID == "" {
		requestID, err := newRequestID()
		if err != nil {
			return proto.Envelope{}, notSentUntouched(err)
		}
		env.RequestID = requestID
	}
	env.Type = proto.EnvelopeTypeRequest
	env.ProtocolVersion = proto.CurrentProtocolVersion
	_, hasDeadline := ctx.Deadline()
	if deadline, ok := ctx.Deadline(); ok {
		env.DeadlineUnixMilli = proto.DeadlineMillis(deadline)
	}

	canCancel := s.SupportsCapability(proto.CapabilityRequestCancel)
	if strings.EqualFold(env.Action, "shell.exec") && ctx.Done() != nil && !hasDeadline && !canCancel {
		return proto.Envelope{}, notSentUntouched(fmt.Errorf("agent does not advertise %s; refusing deadline-free cancellable execution until it is upgraded", proto.CapabilityRequestCancel))
	}

	if ctx.Done() == nil {
		// Background/TODO cannot be cancelled, so avoid goroutines on transfer
		// hot paths: write and read inline.
		if w := s.encode(env); w.err != nil {
			return proto.Envelope{}, s.writeFailure(w)
		}
		return s.decodeReply(env.RequestID)
	}

	// The write runs on its own goroutine so the caller's context bounds it.
	// ssh.Channel.Write waits for the peer to grant window, so an agent that
	// stops reading (or never grants any) could otherwise hold this call, and
	// every caller queued behind it, past any deadline.
	written := make(chan writeResult, 1)
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		written <- s.encode(env)
	}()
	var w writeResult
	select {
	case w = <-written:
	case <-ctx.Done():
		finish := time.NewTimer(writeFinishTimeout)
		defer finish.Stop()
		select {
		case w = <-written:
			// The write finished as the context ended; carry on as for any
			// written request (the cancel path below handles the context).
		case <-finish.C:
			// The write is stuck. Give the channel up (closing it stops any
			// more of the frame from going out). Part of the frame may
			// already be on the wire and there is no telling whether all of
			// it is, so this is not reported as "not sent": the request may
			// have run.
			s.abandon()
			return proto.Envelope{}, &callContextError{err: ctx.Err()}
		}
	}
	if w.err != nil {
		return proto.Envelope{}, s.writeFailure(w)
	}

	// A read goroutine waits for the reply while this method keeps the
	// logical-call slot; request.cancel is the only frame allowed to bypass it.
	type result struct {
		response proto.Envelope
		err      error
	}
	done := make(chan result, 1)
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		resp, err := s.decodeReply(env.RequestID)
		done <- result{response: resp, err: err}
	}()

	select {
	case out := <-done:
		return out.response, out.err
	case <-ctx.Done():
	}
	if !canCancel {
		s.abandon()
		return proto.Envelope{}, &callContextError{err: ctx.Err()}
	}
	cancelEnv := proto.Envelope{
		Type:            proto.EnvelopeTypeEvent,
		ProtocolVersion: proto.CurrentProtocolVersion,
		Action:          proto.ActionRequestCancel,
		Payload:         proto.CancelRequestPayload{RequestID: env.RequestID},
	}
	// The bound starts now and covers the cancel write too: that write waits
	// for window like any other, so it must not get a clock of its own.
	timer := time.NewTimer(cancelReplyTimeout)
	defer timer.Stop()
	cancelWritten := make(chan writeResult, 1)
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		cancelWritten <- s.encode(cancelEnv)
	}()

	// Do not return the channel while the original response is still on the
	// wire, or while the cancel frame is still being written: the next pooled
	// caller could otherwise consume that response, or have its own request
	// interleaved with the cancel. A capable agent kills the process group
	// and replies promptly. If it does not, give the channel up.
	sentCancel, replied := false, false
	for !sentCancel || !replied {
		select {
		case w := <-cancelWritten:
			if w.err != nil {
				s.abandon()
				return proto.Envelope{}, &callContextError{err: ctx.Err()}
			}
			sentCancel = true
		case out := <-done:
			if out.err != nil {
				s.abandon()
				return proto.Envelope{}, &callContextError{err: ctx.Err()}
			}
			replied = true
		case <-timer.C:
			s.abandon()
			return proto.Envelope{}, &callContextError{err: ctx.Err()}
		}
	}
	return proto.Envelope{}, &callContextError{err: ctx.Err(), sessionUsable: true}
}

// acquireCall takes the session's logical-call slot, or gives up when ctx
// ends first. A caller that gives up has sent nothing.
func (s *Session) acquireCall(ctx context.Context) (release func(), err error) {
	s.callOnce.Do(func() { s.callSlot = make(chan struct{}, 1) })
	slot := s.callSlot
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, notSentUntouched(ctx.Err())
	}
}

// abandonedChannelTimeout is how long a peer has to acknowledge the close of
// an abandoned RPC channel. Any SSH peer does so as soon as it sees it. A
// variable so tests can shorten it.
var abandonedChannelTimeout = 60 * time.Second

// abandon gives up on the RPC channel: it marks the session so every later
// call fails at once, and closes the channel in the background (closing waits
// on the SSH transport, which may be the very thing that is stuck).
//
// Closing only sends a message: the abandoned call's reader and writer are
// released when the peer closes its side too. A peer that never does would
// keep them, and whatever they have buffered, for every call given up on, so
// its whole connection is closed then, sibling channels included.
func (s *Session) abandon() {
	if s.abandoned.Swap(true) {
		return
	}
	channel, timeout := s.Channel, abandonedChannelTimeout
	released := make(chan struct{})
	go func() {
		_ = channel.Close()
		s.inflight.Wait()
		close(released)
	}()
	go func() {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-released:
		case <-timer.C:
			s.closeConnection()
		}
	}()
}

// closeConnection closes the SSH connection the RPC channel runs on, when the
// session knows it.
func (s *Session) closeConnection() {
	switch {
	case s.Client != nil:
		_ = s.Client.Close()
	case s.Conn != nil:
		_ = s.Conn.Close()
	case s.Closer != nil:
		_ = s.Closer.Close()
	}
}

// writeFailure classifies a failed request write. Nothing written (the
// envelope could not be marshalled or is too large) leaves the channel as it
// was. A failed write leaves at most a partial frame, which the agent can
// never decode into a request, so it counts as not sent; but the channel is
// no longer in step with the agent, so later calls on it fail at once. The
// caller, told the session is not usable, closes it.
func (s *Session) writeFailure(w writeResult) error {
	err := fmt.Errorf("encode rpc request: %w", w.err)
	if !w.touched {
		return notSentUntouched(err)
	}
	s.abandoned.Store(true)
	return NotSent(err)
}

func (s *Session) decodeReply(requestID string) (proto.Envelope, error) {
	resp, err := proto.Decode(s.Channel)
	if err != nil {
		return proto.Envelope{}, fmt.Errorf("decode rpc response: %w", err)
	}
	if resp.RequestID != "" && resp.RequestID != requestID {
		return proto.Envelope{}, fmt.Errorf("rpc response request id %q does not match %q", resp.RequestID, requestID)
	}
	neutraliseAgentError(resp.Error)
	return resp, nil
}

// writeResult is the outcome of one frame write. touched reports whether
// anything was handed to the channel at all.
type writeResult struct {
	err     error
	touched bool
}

// touchWriter records whether its writer was ever written to.
type touchWriter struct {
	w       io.Writer
	touched bool
}

func (t *touchWriter) Write(p []byte) (int, error) {
	t.touched = true
	return t.w.Write(p)
}

func (s *Session) encode(env proto.Envelope) writeResult {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	w := &touchWriter{w: s.Channel}
	err := proto.Encode(w, env)
	return writeResult{err: err, touched: w.touched}
}

// helloTimeout bounds a hello whatever the caller's context allows. An agent
// answers it from memory, so one that has not by then is not going to. A
// variable so tests can shorten it.
var helloTimeout = 30 * time.Second

func (s *Session) Hello(ctx context.Context, controllerID string) (proto.HelloPayload, error) {
	callCtx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	response, err := s.Call(callCtx, proto.Envelope{
		Action: "hello",
		Payload: map[string]any{
			"controller_id": controllerID,
		},
	})
	if err != nil {
		if ctx.Err() == nil && callCtx.Err() != nil {
			err = fmt.Errorf("the agent did not answer hello within %s: %w", helloTimeout, err)
		}
		return proto.HelloPayload{}, err
	}
	if response.Error != nil {
		return proto.HelloPayload{}, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}
	payload, err := ReadHello(response.Payload)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	s.SetCapabilities(payload.Capabilities)
	return payload, nil
}

// Bounds on text an agent reports about itself and its errors. Nothing a
// genuine agent sends comes close to them; they stop a hostile or compromised
// one from planting megabytes in server records, alerts, notifications and
// the audit log.
const (
	maxAgentErrorCode    = 128
	maxAgentErrorMessage = 64 << 10
	maxHelloField        = 1 << 10
	maxHelloCapabilities = 256
)

// neutraliseAgentError bounds an agent's error code and message and turns any
// terminal control characters in them into visible escapes. Agent error text
// reaches the operator's terminal on every failing command, and alerts,
// notifications and the audit log besides; a hostile agent (or a local user
// on the server whose file names and messages the agent repeats) must not be
// able to drive the terminal through it.
func neutraliseAgentError(e *proto.Error) {
	if e == nil {
		return
	}
	e.Code = safetext.Terminal(safetext.Bound(e.Code, maxAgentErrorCode), false)
	e.Message = safetext.Terminal(safetext.Bound(e.Message, maxAgentErrorMessage), true)
}

// What the short fields of a hello look like. Programs read them, not only
// people: Fleet itself, Ansible, scripts. So they are never free text.
var (
	helloWord       = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)                    // linux, amd64, reverse
	helloVersion    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,127}$`)  // v3.0.0-rc.1+abc
	helloCapability = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`) // file.edit-undo
)

// ReadHello decodes an agent's self-description, which is stored in the server
// record and shown by `server list`, inventory, the dashboard and the web UI. A
// short field that is not what it should be is as good as not said; the others
// are for people, and get the treatment of an error's text.
func ReadHello(payload any) (proto.HelloPayload, error) {
	h, err := proto.DecodeHelloPayload(payload)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	only := func(s string, want *regexp.Regexp) string {
		if s = strings.TrimSpace(s); want.MatchString(s) {
			return s
		}
		return ""
	}
	h.OS, h.Arch, h.Transport = only(h.OS, helloWord), only(h.Arch, helloWord), only(h.Transport, helloWord)
	h.AgentVersion = only(h.AgentVersion, helloVersion)
	field := func(s string) string { return safetext.Terminal(safetext.Bound(s, maxHelloField), false) }
	h.NodeName = field(h.NodeName)
	h.ControllerID = field(h.ControllerID)
	h.System = field(h.System)
	h.FileRoot = field(h.FileRoot)
	h.Capabilities = slices.DeleteFunc(h.Capabilities[:min(len(h.Capabilities), maxHelloCapabilities)], func(c string) bool { return !helloCapability.MatchString(c) })
	return h, nil
}

func newRequestID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate request id: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}
