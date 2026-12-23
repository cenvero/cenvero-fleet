// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/cpu"
)

type Mode string

const (
	ModeReverse Mode = "reverse"
	ModeDirect  Mode = "direct"
	ModePerNode Mode = "per-server"
)

// MaxChannelsPerConn is the number of concurrent fleet-rpc/shell channels one
// SSH connection may have open. The agent enforces it when accepting channel
// opens, and the controller clamps its transfer concurrency against it so a
// configured `parallel_streams` can never plan more channels than the peer will
// accept. Keeping it here — rather than as a local const on each side — is what
// makes the two limits provably consistent instead of coincidentally so.
const MaxChannelsPerConn = 128

func (m Mode) String() string {
	return string(m)
}

func ParseMode(v string) (Mode, error) {
	switch strings.TrimSpace(strings.ToLower(v)) {
	case string(ModeReverse):
		return ModeReverse, nil
	case string(ModeDirect):
		return ModeDirect, nil
	case string(ModePerNode), "none", "decide":
		return ModePerNode, nil
	default:
		return "", fmt.Errorf("invalid transport mode %q", v)
	}
}

// SupportedCiphers returns the curated AEAD ciphers pinned on every fleet SSH
// client config, ordered by what is fastest on THIS machine. A listening side
// uses ServerCiphers.
//
// The set is fixed and deliberately small — both entries are modern AEADs, and
// narrowing it is what stops a downgrade attacker steering onto something weak.
// Only the order is dynamic: SSH negotiation walks the client's list and takes
// the first entry the server also offers.
//
// The order matters a great deal for throughput. On a CPU with AES instructions
// — anything x86 since AES-NI, and ARM64 with the crypto extensions — AES-GCM
// runs several times faster than ChaCha20-Poly1305 (measured on an Apple M4:
// 6.9 GB/s vs 1.4 GB/s). Without those instructions the ranking inverts, which
// is exactly why ChaCha20 exists. Preferring ChaCha20 unconditionally, as this
// did, left most of the transport's headroom unused on typical server hardware.
func SupportedCiphers() []string {
	if hasHardwareAES() {
		return []string{ssh.CipherAES256GCM, ssh.CipherChaCha20Poly1305}
	}
	return []string{ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM}
}

// ServerCiphers returns the ciphers the listening side of a fleet connection
// offers. The client's order decides which one is used, and the client knows
// only its own CPU, so a server without AES hardware offers ChaCha20 alone:
// otherwise a controller with AES-NI would put AES-GCM on, say, an armv7
// agent, which then runs AES from lookup tables. Every fleet client, older
// releases included, offers ChaCha20.
func ServerCiphers() []string {
	return serverCiphers(hasHardwareAES(), ssh.SupportedAlgorithms().Ciphers)
}

func serverCiphers(hardwareAES bool, implemented []string) []string {
	if !hardwareAES && slices.Contains(implemented, ssh.CipherChaCha20Poly1305) {
		return []string{ssh.CipherChaCha20Poly1305}
	}
	return []string{ssh.CipherAES256GCM, ssh.CipherChaCha20Poly1305}
}

// hasHardwareAES reports whether Go's AES-GCM uses this CPU's AES instructions.
//
// This gate is a security requirement as much as a performance one. Hardware AES
// is constant-time; a software AES implementation is the one that has to worry
// about cache-timing side channels, and ChaCha20 is constant-time everywhere by
// construction. So preferring AES-GCM only when the CPU can do it in hardware
// gets the faster cipher exactly where it is also the safe one, and falls back
// to ChaCha20 everywhere else.
func hasHardwareAES() bool {
	return aesGCMAccelerated(runtime.GOARCH, cpuAES{
		x86:   cpu.X86.HasAES && cpu.X86.HasPCLMULQDQ && cpu.X86.HasSSE41 && cpu.X86.HasSSSE3,
		arm64: cpu.ARM64.HasAES && cpu.ARM64.HasPMULL,
		s390x: cpu.S390X.HasAES && cpu.S390X.HasAESCBC && cpu.S390X.HasAESGCM,
	})
}

// cpuAES says which AES-GCM instruction sets the CPU has.
type cpuAES struct{ x86, arm64, s390x bool }

// aesGCMAccelerated follows Go's own choice (crypto/internal/fips140/aes/gcm),
// which depends on the architecture the binary was built for and not only on
// the CPU: 32-bit builds (386, arm) have no AES assembly, so they run the
// table-driven AES even on a CPU with AES instructions.
func aesGCMAccelerated(goarch string, has cpuAES) bool {
	switch goarch {
	case "amd64":
		return has.x86
	case "arm64":
		return has.arm64
	case "s390x":
		return has.s390x
	}
	return false
}

type ServerTarget struct {
	Name    string
	Address string
	Port    int
	Mode    Mode
	User    string
}

type Session struct {
	Mode               Mode
	LocalAddr          net.Addr
	RemoteAddr         net.Addr
	HostKeyFingerprint string
	HostKeyOutcome     string // what DialContext did with the host key: "known", "pinned" or "replaced"
	// KeyExchange is the key-exchange algorithm this session's SSH handshake
	// negotiated ("" when unknown). IsPostQuantumKEX says whether it is the
	// post-quantum hybrid; a classical value means the peer predates it.
	KeyExchange string
	Client      *ssh.Client
	Channel     ssh.Channel
	Closer      io.Closer
	// Conn is the SSH connection Channel runs on, for a session that has no
	// Client and does not own the connection. Close leaves it alone; it is
	// closed only when the peer never lets go of an abandoned channel.
	Conn ssh.Conn
	// childOfClient marks a session that borrows a parent's *ssh.Client (created
	// via OpenChannelSession for parallel transfers). Its Close() must release
	// only its own channel — closing the shared client would kill every sibling
	// channel. The parent session owns the client lifecycle.
	childOfClient bool
	// callSlot admits one logical call at a time (created on first use, so a
	// Session built as a literal works). It is a channel rather than a mutex
	// so a caller queued behind a stuck call gives up when its context ends.
	callOnce sync.Once
	callSlot chan struct{}
	// abandoned is set once a call gave up on the RPC channel mid-exchange
	// (a write or reply that outlived the caller's context). The channel is
	// closed and every later call fails at once, as not sent.
	abandoned atomic.Bool
	// inflight counts the goroutines of Call that read or write the channel.
	inflight sync.WaitGroup
	// stopKeepalive ends the keepalive DialContext started, if it did.
	stopKeepalive func()
	writeMu       sync.Mutex
	capMu         sync.RWMutex
	capabilities  []string
}

type Connector struct {
	Mode           Mode
	Username       string
	PrivateKeyPath string
	// ExtraPrivateKeyPaths are further keys offered, in order, in the same SSH
	// handshake when the agent does not accept PrivateKeyPath: the previous
	// controller key while a fleet is being moved to a new key algorithm.
	ExtraPrivateKeyPaths []string
	KnownHostsPath       string
	AcceptNewHostKey     bool
	PrivateKeyPassphr    []byte
	NetworkDialContext   func(context.Context, string, string) (net.Conn, error)

	// ExpectedHostKeyFingerprint, when set, is the SHA256 fingerprint the
	// operator verified out of band: a new or replacement pin is written only
	// for a key with this fingerprint.
	ExpectedHostKeyFingerprint string
}

func CapabilitySupported(caps []string, capability string) bool {
	for _, candidate := range caps {
		if candidate == capability {
			return true
		}
	}
	return false
}

func (s *Session) SetCapabilities(caps []string) {
	if s == nil {
		return
	}
	s.capMu.Lock()
	s.capabilities = append(s.capabilities[:0], caps...)
	s.capMu.Unlock()
}

func (s *Session) SupportsCapability(capability string) bool {
	if s == nil {
		return false
	}
	s.capMu.RLock()
	defer s.capMu.RUnlock()
	return CapabilitySupported(s.capabilities, capability)
}

func (s *Session) capabilitiesSnapshot() []string {
	if s == nil {
		return nil
	}
	s.capMu.RLock()
	defer s.capMu.RUnlock()
	return append([]string(nil), s.capabilities...)
}

type callContextError struct {
	err           error
	sessionUsable bool
}

func (e *callContextError) Error() string { return e.err.Error() }
func (e *callContextError) Unwrap() error { return e.err }

// requestNotSentError marks a failure that happened before the request reached
// the agent, so the request certainly did not run and may be sent again.
//
// untouched additionally says that nothing at all was written to the RPC
// channel (the caller's context had already ended, the request could not be
// encoded, or Call refused it), so the channel and its connection are exactly
// as they were and stay usable. Without it a "not sent" failure may still have
// left part of a frame on the channel, and the channel must be dropped.
type requestNotSentError struct {
	err       error
	untouched bool
}

func (e *requestNotSentError) Error() string        { return e.err.Error() }
func (e *requestNotSentError) Unwrap() error        { return e.err }
func (e *requestNotSentError) RequestNotSent() bool { return true }

// NotSent marks err as a failure that happened before any request was sent
// (a dial or handshake error, for example), for callers that report such
// failures on Call's behalf.
func NotSent(err error) error {
	if err == nil {
		return nil
	}
	return &requestNotSentError{err: err}
}

// notSentUntouched marks a failure that happened before Call wrote anything
// to the channel: the request did not run and the session is still usable.
func notSentUntouched(err error) error {
	if err == nil {
		return nil
	}
	return &requestNotSentError{err: err, untouched: true}
}

// RequestNotSent reports whether err is from a call whose request never
// reached the agent, so sending it again cannot make it run twice. Any other
// failure after the request was written (a dropped connection while waiting
// for the reply) may mean the agent already ran it. Errors from other layers
// can opt in by implementing RequestNotSent() bool.
func RequestNotSent(err error) bool {
	var ns interface{ RequestNotSent() bool }
	return errors.As(err, &ns) && ns.RequestNotSent()
}

// SessionUsableAfterError reports that the session Call failed on is still
// in a clean state, so it can be kept (returned to its pool, left registered)
// rather than torn down: either Call consumed the cancelled request's
// terminal response, or it failed before writing anything to the channel.
// Every other error means the channel, and possibly the connection, is
// suspect.
func SessionUsableAfterError(err error) bool {
	var callErr *callContextError
	if errors.As(err, &callErr) {
		return callErr.sessionUsable
	}
	var notSent *requestNotSentError
	return errors.As(err, &notSent) && notSent.untouched
}

// Close closes the session. A session that owns its connection closes the
// connection first and the RPC channel after it: closing the channel sends a
// close message through the SSH transport, which waits behind any write
// stalled on a peer that stopped reading, and closing the connection is what
// frees such a write. The other order could block for as long as the peer
// stays silent.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	// A child session shares its parent's client — never close it here.
	if s.childOfClient {
		if s.Channel != nil {
			_ = s.Channel.Close()
		}
		return nil
	}
	if s.stopKeepalive != nil {
		s.stopKeepalive()
	}
	var err error
	switch {
	case s.Client != nil:
		err = s.Client.Close()
	case s.Closer != nil:
		err = s.Closer.Close()
	}
	if s.Channel != nil {
		_ = s.Channel.Close()
	}
	return err
}

// OpenChannelSession opens an additional fleet-rpc channel on this session's
// existing SSH client and wraps it in its own Session. The agent accepts many
// channels per connection (each served by its own goroutine), so N channels on
// one client give N parallel in-flight RPCs without a fresh SSH handshake.
//
// The returned child has its own Call mutex (so calls run concurrently with the
// parent and other children) and closes only its channel — the caller must keep
// the parent session alive for the lifetime of every child and close the parent
// last.
func (s *Session) OpenChannelSession() (*Session, error) {
	if s == nil || s.Client == nil {
		return nil, fmt.Errorf("transport session has no ssh client")
	}
	channel, requests, err := s.Client.OpenChannel(RPCChannelType, nil)
	if err != nil {
		return nil, fmt.Errorf("open extra %s channel: %w", RPCChannelType, err)
	}
	go ssh.DiscardRequests(requests)
	child := &Session{
		Mode:               s.Mode,
		LocalAddr:          s.LocalAddr,
		RemoteAddr:         s.RemoteAddr,
		HostKeyFingerprint: s.HostKeyFingerprint,
		Client:             s.Client,
		Channel:            channel,
		childOfClient:      true,
	}
	child.SetCapabilities(s.capabilitiesSnapshot())
	return child, nil
}

// OpenChannelSessionContext is OpenChannelSession with a bound: it gives up
// after timeout (DefaultChannelOpenTimeout when zero) or when ctx ends. A
// timeout (ErrChannelOpenTimeout) means the connection could not answer a
// channel open and should be retired by its owner; ChannelOpenRejected(err)
// means the peer answered and refused, so the connection itself is fine.
func (s *Session) OpenChannelSessionContext(ctx context.Context, timeout time.Duration) (*Session, error) {
	if s == nil || s.Client == nil {
		return nil, fmt.Errorf("transport session has no ssh client")
	}
	channel, requests, err := OpenChannelTimeout(ctx, s.Client, RPCChannelType, nil, timeout)
	if err != nil {
		return nil, fmt.Errorf("open extra %s channel: %w", RPCChannelType, err)
	}
	go ssh.DiscardRequests(requests)
	child := &Session{
		Mode:               s.Mode,
		LocalAddr:          s.LocalAddr,
		RemoteAddr:         s.RemoteAddr,
		HostKeyFingerprint: s.HostKeyFingerprint,
		Client:             s.Client,
		Channel:            channel,
		childOfClient:      true,
	}
	child.SetCapabilities(s.capabilitiesSnapshot())
	return child, nil
}

// Probe checks that the SSH connection under s still answers, with one
// keepalive round trip bounded by timeout and ctx. It writes nothing to the
// RPC channel, so when it fails no request has been sent and the caller can
// safely dial again. A session with no SSH client (an in-memory test
// session) has nothing to probe.
func (s *Session) Probe(ctx context.Context, timeout time.Duration) error {
	if s == nil || s.Client == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		// The request is answered (true or false) by any live SSH peer; only
		// a broken connection makes it fail. Closing the connection unblocks
		// it when the probe gives up first.
		_, _, err := s.Client.SendRequest(KeepaliveRequest, true, nil)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the connection did not answer a keepalive within %s: %w", timeout, ctx.Err())
	}
}

// StartKeepalive probes the connection this session owns (see the package
// function StartKeepalive). Child sessions share their parent's connection and
// have nothing of their own to probe, so for them this is a no-op. On a
// dialled session it replaces the keepalive DialContext started.
func (s *Session) StartKeepalive(interval time.Duration, maxMissed int, onDead func()) (stop func()) {
	if s == nil || s.Client == nil || s.childOfClient {
		return func() {}
	}
	if s.stopKeepalive != nil {
		s.stopKeepalive()
	}
	return StartKeepalive(s.Client, interval, maxMissed, onDead)
}
