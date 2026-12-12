// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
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

const RPCChannelType = "fleet-rpc"

// ShellChannelType is the SSH channel type used for interactive shell sessions
// through the fleet agent. Only fleet clients know this type — port scanners
// using standard SSH tooling cannot open a shell even if they somehow have a
// valid key.
const ShellChannelType = "fleet-shell"

func (c Connector) DialContext(ctx context.Context, target ServerTarget) (*Session, error) {
	if target.Port == 0 {
		target.Port = 22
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
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, address, config)
	if err != nil {
		_ = rawConn.Close()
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

	return &Session{
		Mode:               target.Mode,
		LocalAddr:          sshConn.LocalAddr(),
		RemoteAddr:         sshConn.RemoteAddr(),
		HostKeyFingerprint: hostKey.Fingerprint,
		HostKeyOutcome:     hostKey.Outcome,
		KeyExchange:        NegotiatedKEX(sshConn),
		Client:             client,
		Channel:            channel,
	}, nil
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

func (s *Session) Call(ctx context.Context, env proto.Envelope) (proto.Envelope, error) {
	if s == nil || s.Channel == nil {
		return proto.Envelope{}, NotSent(fmt.Errorf("transport session is not open"))
	}
	s.callMu.Lock()
	defer s.callMu.Unlock()
	if err := ctx.Err(); err != nil {
		return proto.Envelope{}, NotSent(err)
	}
	if env.RequestID == "" {
		requestID, err := newRequestID()
		if err != nil {
			return proto.Envelope{}, NotSent(err)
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
		return proto.Envelope{}, NotSent(fmt.Errorf("agent does not advertise %s; refusing deadline-free cancellable execution until it is upgraded", proto.CapabilityRequestCancel))
	}

	// A failed write leaves at most a partial frame, which the agent can never
	// decode into a request, so it counts as not sent.
	if err := s.encode(env); err != nil {
		return proto.Envelope{}, NotSent(fmt.Errorf("encode rpc request: %w", err))
	}

	decode := func() (proto.Envelope, error) {
		resp, err := proto.Decode(s.Channel)
		if err != nil {
			return proto.Envelope{}, fmt.Errorf("decode rpc response: %w", err)
		}
		if resp.RequestID != "" && resp.RequestID != env.RequestID {
			return proto.Envelope{}, fmt.Errorf("rpc response request id %q does not match %q", resp.RequestID, env.RequestID)
		}
		neutraliseAgentError(resp.Error)
		return resp, nil
	}

	// Background/TODO cannot be cancelled, so avoid a goroutine on transfer hot
	// paths. Cancellable calls use a read goroutine while this method retains the
	// logical-call lock; request.cancel is the only frame allowed to bypass it.
	if ctx.Done() == nil {
		return decode()
	}

	type result struct {
		response proto.Envelope
		err      error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := decode()
		done <- result{response: resp, err: err}
	}()

	select {
	case out := <-done:
		return out.response, out.err
	case <-ctx.Done():
		if !canCancel {
			_ = s.Channel.Close()
			go func() { <-done }()
			return proto.Envelope{}, &callContextError{err: ctx.Err()}
		}
		cancelEnv := proto.Envelope{
			Type:            proto.EnvelopeTypeEvent,
			ProtocolVersion: proto.CurrentProtocolVersion,
			Action:          proto.ActionRequestCancel,
			Payload:         proto.CancelRequestPayload{RequestID: env.RequestID},
		}
		if err := s.encode(cancelEnv); err != nil {
			_ = s.Channel.Close()
			go func() { <-done }()
			return proto.Envelope{}, &callContextError{err: ctx.Err()}
		}

		// Do not return while the original response is still on the wire: the next
		// pooled caller could otherwise consume it. A capable agent kills the
		// process group and replies promptly. If it lies about the capability,
		// close only this RPC channel and mark it unusable.
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case out := <-done:
			if out.err != nil {
				return proto.Envelope{}, &callContextError{err: ctx.Err()}
			}
			return proto.Envelope{}, &callContextError{err: ctx.Err(), sessionUsable: true}
		case <-timer.C:
			_ = s.Channel.Close()
			go func() { <-done }()
			return proto.Envelope{}, &callContextError{err: ctx.Err()}
		}
	}
}

func (s *Session) encode(env proto.Envelope) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return proto.Encode(s.Channel, env)
}

func (s *Session) Hello(ctx context.Context, controllerID string) (proto.HelloPayload, error) {
	response, err := s.Call(ctx, proto.Envelope{
		Action: "hello",
		Payload: map[string]any{
			"controller_id": controllerID,
		},
	})
	if err != nil {
		return proto.HelloPayload{}, err
	}
	if response.Error != nil {
		return proto.HelloPayload{}, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}
	payload, err := proto.DecodeHelloPayload(response.Payload)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	payload = neutraliseHello(payload)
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
	maxHelloCapability   = 128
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

// neutraliseHello applies the same treatment to an agent's self-description,
// which is stored in the server record and shown by `server list`, inventory,
// the dashboard and the web UI.
func neutraliseHello(h proto.HelloPayload) proto.HelloPayload {
	field := func(s string) string { return safetext.Terminal(safetext.Bound(s, maxHelloField), false) }
	h.NodeName = field(h.NodeName)
	h.ControllerID = field(h.ControllerID)
	h.AgentVersion = field(h.AgentVersion)
	h.OS = field(h.OS)
	h.Arch = field(h.Arch)
	h.Transport = field(h.Transport)
	h.FileRoot = field(h.FileRoot)
	if len(h.Capabilities) > maxHelloCapabilities {
		h.Capabilities = h.Capabilities[:maxHelloCapabilities]
	}
	for i, c := range h.Capabilities {
		h.Capabilities[i] = safetext.Terminal(safetext.Bound(c, maxHelloCapability), false)
	}
	return h
}

func newRequestID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate request id: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}
