// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// The daemon's control socket is how every other process on this machine — a
// CLI invocation, the web UI, the TUI — reaches the reverse agents connected
// to the daemon, and (see direct_relay.go) the daemon's warm connections to
// direct-mode servers. It listens on loopback only. Both ends know the
// daemon's control token (data/control.token, 0600); nobody else does.
//
// One request per connection. The caller closing its end early cancels the
// call.
//
// Mutual authentication. Anyone on the machine can connect to — or, while the
// daemon is down, listen on — a loopback port, so each end must prove it holds
// the token before the other sends anything of value:
//
//  1. caller → daemon: {"auth":"hmac-sha256-v2","client_nonce":N_c}   (no token)
//  2. daemon → caller: {"auth":…,"server_nonce":N_s,"proof":P_d,"capabilities":…}
//     P_d = HMAC-SHA256(token, "fleet-control-daemon-v2" ‖ 0 ‖ A ‖ 0 ‖ N_c ‖ N_s)
//  3. the caller checks P_d in constant time and gives up unless it matches;
//     only then does it send its request, carrying
//     "client_proof": HMAC-SHA256(token, "fleet-control-client-v2" ‖ 0 ‖ A ‖ 0 ‖ N_s ‖ N_c)
//     in place of the raw token.
//  4. the daemon checks the client proof, then reads and serves the request.
//
// Fresh nonces from both sides make every proof single-use. A is the address
// the caller connected to, which is the one the daemon accepted the
// connection on. A process listening anywhere else, such as on a
// control_address the daemon has not moved to yet, cannot pass a handshake on
// to the daemon and then put its own request behind the caller's proof: the
// two ends would not agree on A.
//
// The handshake of v2.5.0 to v2.7.x ("hmac-sha256-v1") does not include A.
// The daemon still accepts it from a CLI of those releases. A daemon that
// speaks v2 says so in its token (controlTokenBoundSuffix), and a caller
// holding such a token uses nothing else.
//
// Before a caller has proved itself the daemon reads at most
// maxControlPreAuthBytes and waits at most controlAuthTimeout. Any local
// account can connect, so such connections take none of the places meant for
// callers who hold the token: the daemon keeps the
// maxUnauthenticatedControlConnections most recent, dropping the oldest for a
// new one. A caller that does hold the token is done with this phase in
// about a millisecond.
//
// Legacy mode. A CLI from before mutual authentication sends its request with
// the raw token as the first member; the daemon checks that token before
// reading the rest and serves the original request types (call, status,
// disconnect) exactly as before. Every current daemon mints its token with
// controlTokenMutualAuthPrefix; a caller holding such a token only ever uses
// the handshake and never downgrades, so an impostor cannot talk it into
// presenting the token. A token without the prefix was written by a daemon
// from before mutual authentication, which can only be reached with the raw
// token: a current CLI then sends the legacy request for reverse-mode calls
// (the only route they have), exactly as an older CLI does, and does not try
// the direct-mode relay at all.
//
// Binary framing (authenticated mode only): a daemon that lists
// controlCapBinaryFrame in its capabilities accepts "call.framed", where
// BinaryLength says the envelope's attachment follows the request's newline as
// exactly that many raw bytes. A caller that lists controlCapBinaryFrame in
// Accept gets a response attachment the same way instead of base64 in
// ResponseBinary; older callers never ask and keep getting base64.

const (
	maxControlRequestBytes = 32 << 20
	// maxControlPreAuthBytes bounds what the daemon reads from a connection
	// before its peer has proved it holds the token: the auth hello, then the
	// first member of the request (its client proof), or — for a legacy
	// request — the first member carrying the raw token. Each is well under
	// 200 bytes.
	maxControlPreAuthBytes = 4 << 10
	// controlAuthTimeout bounds the unauthenticated phase of a connection.
	controlAuthTimeout = 5 * time.Second
	// maxControlChallengeBytes bounds the daemon's reply to an auth hello as
	// read by a caller (an impostor must not be able to make it buffer much).
	maxControlChallengeBytes = 64 << 10
	// maxUnauthenticatedControlConnections bounds the connections whose peer
	// has not proved itself yet; a further one replaces the oldest.
	maxUnauthenticatedControlConnections = 128
	// maxConcurrentControlConnections bounds how many authenticated callers'
	// requests (up to maxControlRequestBytes each) the daemon reads at once.
	maxConcurrentControlConnections = 32
	// maxQueuedControlConnections bounds how many further authenticated
	// callers may wait for a read slot. Their requests have not been read yet,
	// so each costs a goroutine and a file descriptor, nothing more.
	maxQueuedControlConnections = 256
	// maxInFlightControlCalls bounds authenticated calls in progress. A read
	// slot only covers reading a request; once that is done the slot is handed
	// back and the call runs under this separate, larger bound. Previously a
	// slot was held for the whole call, so 32 slow calls (a batch of `exec --
	// sleep`) starved every other control request, even a status lookup, and
	// later callers were dropped.
	maxInFlightControlCalls = 128
	// maxControlCallDuration caps how long the daemon runs one relayed
	// reverse-mode call. The caller's own deadline applies below it (a call
	// is bounded exactly as it would be made in-process, `fleet exec
	// --timeout` included); this is only a backstop for a call with no
	// deadline or an absurd one. A caller hanging up still cancels at once.
	maxControlCallDuration = 24 * time.Hour
	// controlCallGrace is how long past a call's deadline the daemon keeps
	// the connection open to deliver the reply.
	controlCallGrace = 5 * time.Second
)

const (
	// The handshakes: controlAuthBound ties the proofs to the address the
	// caller dialled; controlAuthUnbound is the one before it.
	controlAuthUnbound = "hmac-sha256-v1"
	controlAuthBound   = "hmac-sha256-v2"
	controlNonceBytes  = 32
	// controlTokenMutualAuthPrefix marks a control token written by a daemon
	// that performs mutual authentication. A caller holding such a token never
	// falls back to sending it in the clear.
	controlTokenMutualAuthPrefix = "ma1-"
	// controlTokenBoundSuffix marks a token whose daemon speaks
	// controlAuthBound. The prefix stays what it was, because a CLI of an
	// earlier release would take any other for a token to send in the clear.
	controlTokenBoundSuffix = "-v2"
)

// controlIOTimeout bounds control-socket I/O that is not waiting for a call
// to finish: the authenticated request read, the caller's handshake and
// request write, writing a reply, and status/disconnect exchanges. A variable
// so tests can shorten it.
var controlIOTimeout = 30 * time.Second

// controlSocketGrace is how far a caller's socket read deadline trails its
// context deadline. The context closes the connection the moment it ends,
// which is what reports context.DeadlineExceeded; the socket deadline trails
// it so it never races that and surfaces a bare "i/o timeout" instead. It
// only matters if the daemon stops answering.
const controlSocketGrace = 2 * time.Second

// controlSlotWait is how long an authenticated caller waits for a read slot,
// or a place for its call, before the daemon answers "busy". Excess connections
// used to be closed on the spot, which reached the caller as a bare EOF —
// indistinguishable from the server being offline. A variable so tests can
// shorten it.
var controlSlotWait = 15 * time.Second

// Control-protocol capabilities a daemon advertises in its auth challenge.
const (
	controlCapBinaryFrame = "binary-frame"
	controlCapDirectCall  = "direct-call"
	controlCapExecStream  = "exec-stream"
)

// Control request types.
const (
	controlTypeCall       = "call"
	controlTypeCallFramed = "call.framed"
	controlTypeCallDirect = "call.direct"
	controlTypeStatus     = "status"
	controlTypeDisconnect = "disconnect"
	controlTypeExecStream = "exec.stream"
)

// controlCapabilities lists what this daemon's control socket understands.
func (h *ReverseHub) controlCapabilities() []string {
	return []string{controlCapBinaryFrame, controlCapDirectCall, controlCapExecStream}
}

// controlAuthHello opens a mutually authenticated exchange. "auth" must stay
// the first member: the daemon tells the modes apart by the first member.
type controlAuthHello struct {
	Auth        string `json:"auth"`
	ClientNonce string `json:"client_nonce"`
}

// controlAuthChallenge is the daemon's answer to an auth hello, or an error.
type controlAuthChallenge struct {
	Auth         string       `json:"auth,omitempty"`
	ServerNonce  string       `json:"server_nonce,omitempty"`
	Proof        string       `json:"proof,omitempty"`
	Capabilities []string     `json:"capabilities,omitempty"`
	Error        *proto.Error `json:"error,omitempty"`
}

// controlAuth is one handshake's terms: its version, and the address of the
// daemon's end of the connection (see controlEndpoint).
type controlAuth struct {
	version  string
	endpoint string
}

func (c controlAuth) mac(token, label string, first, second []byte) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(label))
	if c.version != controlAuthUnbound {
		mac.Write([]byte("-v2\x00" + c.endpoint + "\x00"))
	}
	mac.Write(first)
	mac.Write(second)
	return mac.Sum(nil)
}

// daemonProof is what the daemon sends to prove it holds token.
func (c controlAuth) daemonProof(token string, clientNonce, serverNonce []byte) []byte {
	return c.mac(token, "fleet-control-daemon", clientNonce, serverNonce)
}

// clientProof is what a caller sends to prove it holds token.
func (c controlAuth) clientProof(token string, serverNonce, clientNonce []byte) []byte {
	return c.mac(token, "fleet-control-client", serverNonce, clientNonce)
}

// controlEndpoint is how both ends write down the daemon's end of a
// connection: the caller's remote address, the daemon's local one.
func controlEndpoint(addr net.Addr) string {
	if tcp, ok := addr.(*net.TCPAddr); ok {
		ap := tcp.AddrPort()
		return netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port()).String()
	}
	if addr == nil {
		return ""
	}
	return addr.String()
}

func newControlNonce() ([]byte, error) {
	nonce := make([]byte, controlNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate control nonce: %w", err)
	}
	return nonce, nil
}

func decodeControlNonce(s string) ([]byte, bool) {
	b, err := hex.DecodeString(s)
	return b, err == nil && len(b) == controlNonceBytes
}

// tokenRequiresMutualAuth reports whether token was minted by a daemon that
// performs mutual authentication, so it must never be sent in the clear.
func tokenRequiresMutualAuth(token string) bool {
	return strings.HasPrefix(token, controlTokenMutualAuthPrefix)
}

// controlAuthFor is the handshake to use with the daemon that minted token.
func controlAuthFor(token string) string {
	if strings.HasSuffix(token, controlTokenBoundSuffix) {
		return controlAuthBound
	}
	return controlAuthUnbound
}

// --- daemon side --------------------------------------------------------------

func (h *ReverseHub) ServeControl(ctx context.Context, listener net.Listener) error {
	if err := requireLoopbackListener(listener); err != nil {
		_ = listener.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	return acceptConns(ctx, listener, "control connections", func(conn net.Conn) {
		if oldest := h.controlPreAuth.admit(conn); oldest != nil {
			// Say so rather than closing silently: a caller that sees "busy"
			// knows nothing was done and can fall back (a direct-mode call
			// dials the server itself). The reply fits in an empty socket
			// buffer, so this does not hold up the accept loop.
			rejectControlBusy(oldest, "fleet daemon control socket is overloaded; try again")
		}
		go h.serveControlConn(ctx, conn)
	})
}

// A listener whose Accept fails (the process or the system is out of file
// descriptors, say) is tried again after acceptRetryMin, then ever later up to
// acceptRetryMax, for as long as acceptGiveUp. Variables so tests can shorten
// them.
var (
	acceptRetryMin = 5 * time.Millisecond
	acceptRetryMax = time.Second
	acceptGiveUp   = 5 * time.Minute
)

// acceptConns hands each connection listener accepts to serve, which must not
// block, until ctx ends. An error that may pass costs new connections some
// time, not the daemon with everything connected to it; it is logged once,
// and so is its end.
func acceptConns(ctx context.Context, listener net.Listener, what string, serve func(net.Conn)) error {
	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "%s fleet daemon: "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
	}
	var failingSince time.Time
	var delay time.Duration
	for {
		conn, err := listener.Accept()
		if err == nil {
			if !failingSince.IsZero() {
				logf("accepting %s again", what)
				failingSince, delay = time.Time{}, 0
			}
			serve(conn)
			continue
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, net.ErrClosed):
			return fmt.Errorf("accept %s: %w", what, err)
		case failingSince.IsZero():
			failingSince = time.Now()
			logf("cannot accept %s: %v; trying again", what, err)
		case time.Since(failingSince) > acceptGiveUp:
			return fmt.Errorf("accept %s: still failing after %s: %w", what, acceptGiveUp, err)
		}
		delay = min(max(2*delay, acceptRetryMin), acceptRetryMax)
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
	}
}

// rejectControlBusy answers a connection that will not be served and closes it.
func rejectControlBusy(conn net.Conn, message string) {
	_ = conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	_ = writeControlBusy(conn, message)
	_ = conn.Close()
}

func writeControlBusy(conn net.Conn, message string) error {
	return writeControlResponse(conn, reverseControlResponse{Error: &proto.Error{
		Code: "control_busy", Message: message, Retry: true,
	}}, nil)
}

// controlPreAuth holds the control connections whose peer has not proved yet
// that it holds the token, oldest first.
type controlPreAuth struct {
	mu    sync.Mutex
	conns []net.Conn
}

// admit adds conn. With the list full it takes the oldest off it and returns
// it for the caller to refuse.
func (p *controlPreAuth) admit(conn net.Conn) (oldest net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.conns) >= maxUnauthenticatedControlConnections {
		oldest = p.conns[0]
		p.conns = slices.Delete(p.conns, 0, 1)
	}
	p.conns = append(p.conns, conn)
	return oldest
}

// settle takes conn off the list, because its peer has proved itself or is
// gone. It reports false if conn was not on it any more: it has been refused.
func (p *controlPreAuth) settle(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.Index(p.conns, conn)
	if i < 0 {
		return false
	}
	p.conns = slices.Delete(p.conns, i, i+1)
	return true
}

// serveControlConn serves one control connection that h.controlPreAuth has
// admitted.
func (h *ReverseHub) serveControlConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	defer h.controlPreAuth.settle(conn)
	if !h.trackConn(conn) {
		return
	}
	defer h.untrackConn(conn)
	defer guardPanic("control connection")
	if !h.handleControl(ctx, conn) {
		lingerRefusedControl(conn)
	}
}

// controlRefusedLinger bounds how long a refused connection is kept open for
// its caller to read why.
const controlRefusedLinger = time.Second

// lingerRefusedControl lets the caller of a refused request read the answer.
// Closing a socket that still holds unread input resets the connection, and on
// Windows and macOS the caller then gets that error instead of the answer
// ("unauthorized" makes it try the current token, "busy" to dial the server
// itself). So only the sending side is closed, and what is left of the request
// is read and dropped until the caller hangs up or controlRefusedLinger passes.
func lingerRefusedControl(conn net.Conn) {
	half, ok := conn.(interface{ CloseWrite() error })
	if !ok || half.CloseWrite() != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(controlRefusedLinger))
	_, _ = io.Copy(io.Discard, io.LimitReader(conn, maxControlRequestBytes))
}

// acquireReadSlot waits, for at most controlSlotWait, until an authenticated
// caller's request may be read. release may be called more than once.
func (h *ReverseHub) acquireReadSlot(ctx context.Context) (release func(), ok bool) {
	release = sync.OnceFunc(func() { <-h.controlSlots })
	select {
	case h.controlSlots <- struct{}{}:
		return release, true
	default:
	}
	select {
	case h.controlWaiters <- struct{}{}:
		defer func() { <-h.controlWaiters }()
	default:
		return nil, false
	}
	timer := time.NewTimer(controlSlotWait)
	defer timer.Stop()
	select {
	case h.controlSlots <- struct{}{}:
		return release, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil, false
}

// acquireCallSlot bounds authenticated calls in progress. A direct relay does
// not wait (the caller can simply dial the server itself); a reverse call
// waits up to controlSlotWait, since the daemon is its only route.
func (h *ReverseHub) acquireCallSlot(ctx context.Context, wait bool) (release func(), ok bool) {
	if h.controlCalls == nil {
		return func() {}, true
	}
	select {
	case h.controlCalls <- struct{}{}:
		return func() { <-h.controlCalls }, true
	default:
	}
	if !wait {
		return nil, false
	}
	timer := time.NewTimer(controlSlotWait)
	defer timer.Stop()
	select {
	case h.controlCalls <- struct{}{}:
		return func() { <-h.controlCalls }, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil, false
}

// firstJSONMember reads the opening of a JSON object from r — its first key
// and that key's value — reading no more than max bytes. consumed is every
// byte read from r, so the whole object can be parsed again from the start.
func firstJSONMember(r io.Reader, max int) (key string, value json.RawMessage, consumed []byte, err error) {
	var record bytes.Buffer
	dec := json.NewDecoder(io.TeeReader(io.LimitReader(r, int64(max)), &record))
	tok, err := dec.Token()
	if err != nil {
		return "", nil, record.Bytes(), err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return "", nil, record.Bytes(), fmt.Errorf("control message is not a JSON object")
	}
	tok, err = dec.Token()
	if err != nil {
		return "", nil, record.Bytes(), err
	}
	key, ok := tok.(string)
	if !ok {
		return "", nil, record.Bytes(), fmt.Errorf("control message is empty")
	}
	if err := dec.Decode(&value); err != nil {
		return "", nil, record.Bytes(), err
	}
	return key, value, record.Bytes(), nil
}

type controlAuthMode int

const (
	controlAuthLegacy controlAuthMode = iota + 1
	controlAuthMutual
)

// readControlRequest authenticates the connection and reads the request. On
// failure it has already answered the caller. Once the caller has proved it
// holds the token, and before anything larger than maxControlPreAuthBytes is
// read, it calls authenticated, and gives up without a word if that says no.
// pending holds the bytes already read past the request's JSON value; the
// stream then continues with limited, the size-capped connection reader.
func (h *ReverseHub) readControlRequest(conn net.Conn, authenticated func() bool) (req reverseControlRequest, mode controlAuthMode, pending io.Reader, limited *io.LimitedReader, ok bool) {
	fail := func(code, message string) (reverseControlRequest, controlAuthMode, io.Reader, *io.LimitedReader, bool) {
		_ = writeControlError(conn, code, message)
		return reverseControlRequest{}, 0, nil, nil, false
	}
	key, value, consumed, err := firstJSONMember(conn, maxControlPreAuthBytes)
	if err != nil {
		return fail("decode_error", "invalid control request")
	}
	var stream io.Reader = conn
	switch key {
	case "token":
		// A caller from before mutual authentication. Every such CLI encodes
		// the token as the first member, so it is checked before the rest of
		// the request (up to maxControlRequestBytes) is read.
		var token string
		if json.Unmarshal(value, &token) != nil || subtle.ConstantTimeCompare([]byte(token), []byte(h.controlToken)) != 1 {
			return fail("unauthorized", "invalid control token")
		}
		mode = controlAuthLegacy
	case "auth":
		var hello controlAuthHello
		helloSrc := io.MultiReader(bytes.NewReader(consumed), io.LimitReader(conn, int64(maxControlPreAuthBytes)))
		helloDec := json.NewDecoder(helloSrc)
		if err := helloDec.Decode(&hello); err != nil {
			return fail("decode_error", "invalid control auth hello")
		}
		clientNonce, valid := decodeControlNonce(hello.ClientNonce)
		if (hello.Auth != controlAuthBound && hello.Auth != controlAuthUnbound) || !valid {
			return fail("unauthorized", "unsupported control authentication")
		}
		auth := controlAuth{version: hello.Auth, endpoint: controlEndpoint(conn.LocalAddr())}
		serverNonce, err := newControlNonce()
		if err != nil {
			return fail("internal_error", "could not generate a nonce")
		}
		if err := writeControlMessage(conn, controlAuthChallenge{
			Auth:         auth.version,
			ServerNonce:  hex.EncodeToString(serverNonce),
			Proof:        hex.EncodeToString(auth.daemonProof(h.controlToken, clientNonce, serverNonce)),
			Capabilities: h.controlCapabilities(),
		}, nil); err != nil {
			return reverseControlRequest{}, 0, nil, nil, false
		}
		// The request follows on the same connection; its first member must
		// be the caller's proof. (The stream continues with whatever the hello
		// decoder read ahead, then whatever of its input it has not read yet.)
		stream = io.MultiReader(helloDec.Buffered(), helloSrc, conn)
		key, value, consumed, err = firstJSONMember(stream, maxControlPreAuthBytes)
		if err != nil || key != "client_proof" {
			return fail("unauthorized", "control request did not prove the caller holds the token")
		}
		var proofHex string
		proof, decodeErr := []byte(nil), json.Unmarshal(value, &proofHex)
		if decodeErr == nil {
			proof, decodeErr = hex.DecodeString(proofHex)
		}
		if decodeErr != nil || !hmac.Equal(proof, auth.clientProof(h.controlToken, serverNonce, clientNonce)) {
			return fail("unauthorized", "invalid control proof")
		}
		mode = controlAuthMutual
	default:
		return fail("unauthorized", "control request must authenticate first")
	}

	// Authenticated: the rest of the request may be up to the full size.
	if !authenticated() {
		return reverseControlRequest{}, 0, nil, nil, false
	}
	_ = conn.SetDeadline(time.Now().Add(controlIOTimeout))
	limited = &io.LimitedReader{R: stream, N: maxControlRequestBytes + 1 - int64(len(consumed))}
	recorded := bytes.NewReader(consumed)
	decoder := json.NewDecoder(io.MultiReader(recorded, limited))
	if err := decoder.Decode(&req); err != nil {
		return fail("decode_error", "invalid control request")
	}
	if limited.N <= 0 {
		return fail("request_too_large", "control request exceeds limit or contains trailing data")
	}
	// pending is what has already been read off the connection past the
	// request: the decoder's read-ahead, then whatever firstJSONMember
	// recorded that the decoder has not reached. The stream continues with
	// limited.
	return req, mode, io.MultiReader(decoder.Buffered(), recorded), limited, true
}

// handleControl serves one control connection. It returns false when it refused
// the request, or gave up on it, before reading all of it.
func (h *ReverseHub) handleControl(ctx context.Context, conn net.Conn) bool {
	_ = conn.SetDeadline(time.Now().Add(controlAuthTimeout))

	releaseReadSlot := func() {}
	defer func() { releaseReadSlot() }()
	req, mode, buffered, limited, ok := h.readControlRequest(conn, func() bool {
		if !h.controlPreAuth.settle(conn) {
			return false // refused as busy while it was proving itself
		}
		release, ok := h.acquireReadSlot(ctx)
		if !ok {
			_ = conn.SetWriteDeadline(time.Now().Add(controlIOTimeout))
			_ = writeControlBusy(conn, "fleet daemon control socket is busy; try again")
			return false
		}
		releaseReadSlot = release
		return true
	})
	if !ok {
		return false
	}
	if mode == controlAuthLegacy {
		// Legacy callers only ever used these; everything newer requires the
		// mutually authenticated handshake.
		switch req.Type {
		case controlTypeCall, controlTypeStatus, controlTypeDisconnect:
		default:
			_ = writeControlError(conn, "unsupported_action", fmt.Sprintf("control request %q is not supported", req.Type))
			return false
		}
		if req.BinaryLength != nil {
			_ = writeControlError(conn, "decode_error", "legacy control requests cannot carry a raw attachment")
			return false
		}
	}

	if req.Type == controlTypeExecStream && req.BinaryLength == nil {
		// The command's input follows the request's line. The end of that line
		// may still be on its way: whether it came with the rest depends on how
		// long the request is.
		input, err := afterJSONLine(buffered, conn)
		if err != nil {
			_ = writeControlError(conn, "decode_error", "the control request is not a line")
			return false
		}
		releaseReadSlot()
		h.serveExecStream(ctx, conn, input, req)
		return true
	}

	var attachment []byte
	if req.BinaryLength == nil {
		trailing, _ := io.ReadAll(buffered)
		if len(strings.TrimSpace(string(trailing))) != 0 {
			_ = writeControlError(conn, "request_too_large", "control request exceeds limit or contains trailing data")
			return false
		}
	} else {
		if req.Type != controlTypeCallFramed && req.Type != controlTypeCallDirect {
			_ = writeControlError(conn, "decode_error", fmt.Sprintf("control request %q cannot carry an attachment", req.Type))
			return false
		}
		blob, trailing, err := readControlAttachment(buffered, limited, *req.BinaryLength)
		if err != nil || limited.N <= 0 || len(strings.TrimSpace(string(trailing))) != 0 {
			_ = writeControlError(conn, "request_too_large", "control request attachment is malformed, exceeds limit or has trailing data")
			return false
		}
		attachment = blob
	}
	// The request is fully read and authenticated: hand the read slot back so
	// a slow call does not hold up other callers' requests.
	releaseReadSlot()
	framedResponse := mode == controlAuthMutual && slices.Contains(req.Accept, controlCapBinaryFrame)

	var resp reverseControlResponse
	var respAttachment []byte
	switch req.Type {
	case controlTypeCall, controlTypeCallFramed:
		// The call runs under the caller's deadline (capped), not the
		// socket's I/O timeout, so the connection stays open that long: the
		// hang-up watcher in runControlCall reads it, and a read deadline
		// passing would look like a hang-up.
		deadline := controlCallDeadline(req.Envelope.DeadlineUnixMilli, time.Now())
		_ = conn.SetDeadline(deadline.Add(controlCallGrace))
		env := req.envelope()
		if attachment != nil {
			env.Binary = attachment
		}
		out, err := h.runControlCall(ctx, conn, true, deadline.UnixMilli(), func(ctx context.Context) (proto.Envelope, error) {
			return h.CallContext(ctx, req.Server, env)
		})
		_ = conn.SetWriteDeadline(time.Now().Add(controlIOTimeout))
		if errors.Is(err, errControlCallsFull) {
			resp.Error = &proto.Error{Code: "control_busy", Message: "fleet daemon has too many calls in progress; try again", Retry: true}
			break
		}
		if err != nil {
			code := "reverse_call_failed"
			if transport.RequestNotSent(err) {
				// Tell the caller the request never reached the agent (it is
				// not connected), so it may safely retry.
				code = controlCodeNotSent
			}
			resp.Error = &proto.Error{Code: code, Message: err.Error()}
			break
		}
		respAttachment = resp.setResponseFramed(out, framedResponse)
	case controlTypeCallDirect:
		env := req.envelope()
		if attachment != nil {
			env.Binary = attachment
		}
		// A direct call keeps the semantics it has without the daemon: bounded
		// by the caller's own deadline (if any) and by the caller hanging up,
		// not by the control socket's I/O timeout.
		if deadline := req.Envelope.DeadlineUnixMilli; deadline > 0 {
			_ = conn.SetDeadline(time.UnixMilli(deadline).Add(5 * time.Second))
		} else {
			_ = conn.SetDeadline(time.Time{})
		}
		out, err := h.runControlCall(ctx, conn, false, req.Envelope.DeadlineUnixMilli, func(ctx context.Context) (proto.Envelope, error) {
			return h.app.relayDirectCall(ctx, req.Server, req.Direct, env)
		})
		_ = conn.SetWriteDeadline(time.Now().Add(controlIOTimeout))
		if errors.Is(err, errControlCallsFull) {
			resp.Error = &proto.Error{Code: "control_busy", Message: "fleet daemon has too many calls in progress", Retry: true}
			break
		}
		if err != nil {
			var mismatch *directRelayMismatchError
			if errors.As(err, &mismatch) {
				resp.Error = &proto.Error{Code: "direct_target_mismatch", Message: err.Error()}
				break
			}
			code := "direct_call_failed"
			if transport.RequestNotSent(err) {
				// The daemon could not reach the server (dial or handshake
				// failed) or never wrote the request: safe for the caller to
				// retry.
				code = controlCodeDirectNotSent
			}
			resp.Error = &proto.Error{Code: code, Message: err.Error()}
			break
		}
		respAttachment = resp.setResponseFramed(out, framedResponse)
	case controlTypeStatus:
		info, err := h.Status(req.Server)
		if err != nil {
			resp.Error = &proto.Error{Code: "reverse_status_failed", Message: err.Error()}
			break
		}
		resp.Status = &info
	case controlTypeDisconnect:
		if err := h.Disconnect(req.Server); err != nil {
			resp.Error = &proto.Error{Code: "reverse_disconnect_failed", Message: err.Error()}
			break
		}
	default:
		resp.Error = &proto.Error{Code: "unsupported_action", Message: fmt.Sprintf("control request %q is not supported", req.Type)}
	}

	_ = writeControlResponse(conn, resp, respAttachment)
	return true
}

// controlCallDeadline is when a relayed reverse-mode call must end: the
// caller's deadline (sent in the envelope), but never later than
// maxControlCallDuration from now, which also applies when the caller set none.
func controlCallDeadline(deadlineUnixMilli int64, now time.Time) time.Time {
	limit := now.Add(maxControlCallDuration)
	if deadlineUnixMilli > 0 {
		if requested := time.UnixMilli(deadlineUnixMilli); requested.Before(limit) {
			return requested
		}
	}
	return limit
}

// errControlCallsFull: maxInFlightControlCalls are in progress.
var errControlCallsFull = errors.New("too many control calls in progress")

// runControlCall runs fn, as one of the calls in progress, under the given
// deadline (none when zero). It cancels it if the caller hangs up or the
// daemon stops. wait says whether to wait for a place. The place is given back
// however fn ends: a panic in it is recovered further up, and the daemon goes
// on.
func (h *ReverseHub) runControlCall(ctx context.Context, conn net.Conn, wait bool, deadlineUnixMilli int64, fn func(context.Context) (proto.Envelope, error)) (proto.Envelope, error) {
	release, ok := h.acquireCallSlot(ctx, wait)
	if !ok {
		return proto.Envelope{}, errControlCallsFull
	}
	defer release()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if deadlineUnixMilli > 0 {
		var cancelDeadline context.CancelFunc
		callCtx, cancelDeadline = context.WithDeadline(callCtx, time.UnixMilli(deadlineUnixMilli))
		defer cancelDeadline()
	}
	// The CLI closes this loopback connection when its context is cancelled.
	// Continue reading after the one complete request solely to observe that
	// close and cancel the daemon-side call; otherwise a Ctrl-C would leave
	// the remote process running until its deadline.
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	return fn(callCtx)
}

// setResponseFramed stores env, carrying its attachment raw after the JSON
// when the caller accepts that (returning the bytes to send) or as base64 in
// ResponseBinary otherwise.
func (r *reverseControlResponse) setResponseFramed(env proto.Envelope, framed bool) []byte {
	if !framed || env.Binary == nil {
		r.setResponse(env)
		return nil
	}
	blob := env.Binary
	env.Binary = nil
	r.Response = &env
	n := len(blob)
	r.BinaryLength = &n
	return blob
}

func writeControlError(conn net.Conn, code, message string) error {
	return writeControlResponse(conn, reverseControlResponse{Error: &proto.Error{Code: code, Message: message}}, nil)
}

// writeControlResponse writes the JSON line and, when present, the raw
// attachment after it — in a single writev where the platform allows.
func writeControlResponse(conn net.Conn, resp reverseControlResponse, attachment []byte) error {
	return writeControlMessage(conn, resp, attachment)
}

func writeControlMessage(w io.Writer, message any, attachment []byte) error {
	header, err := json.Marshal(message)
	if err != nil {
		return err
	}
	header = append(header, '\n')
	if attachment == nil {
		_, err = w.Write(header)
		return err
	}
	buffers := net.Buffers{header, attachment}
	_, err = buffers.WriteTo(w)
	return err
}

// readControlAttachment reads the newline that ends a JSON line and the n raw
// attachment bytes after it. buffered is what the JSON decoder read ahead;
// rest is the connection. It also returns whatever the decoder had buffered
// beyond the attachment, so the caller can reject trailing data.
func readControlAttachment(buffered, rest io.Reader, n int) ([]byte, []byte, error) {
	if n < 0 || n > proto.MaxBinaryFrameBytes {
		return nil, nil, fmt.Errorf("control attachment length %d is out of range", n)
	}
	r := io.MultiReader(buffered, rest)
	var sep [1]byte
	if _, err := io.ReadFull(r, sep[:]); err != nil {
		return nil, nil, fmt.Errorf("read control attachment separator: %w", err)
	}
	if sep[0] != '\n' {
		return nil, nil, fmt.Errorf("control attachment is not preceded by a newline")
	}
	blob := make([]byte, n)
	if _, err := io.ReadFull(r, blob); err != nil {
		return nil, nil, fmt.Errorf("read control attachment: %w", err)
	}
	trailing, _ := io.ReadAll(buffered)
	return blob, trailing, nil
}

// --- caller side -------------------------------------------------------------

// controlPeer caches the control token of the daemon behind one control
// address. It used to be re-read from disk on every call.
type controlPeer struct {
	mu        sync.Mutex
	tokenPath string
	token     string
	haveToken bool
}

var controlPeers sync.Map // control address + "\x00" + token path → *controlPeer

func (a *App) controlPeer() *controlPeer {
	tokenPath := a.controlTokenPath()
	key := a.Config.Runtime.ControlAddress + "\x00" + tokenPath
	if peer, ok := controlPeers.Load(key); ok {
		return peer.(*controlPeer)
	}
	peer, _ := controlPeers.LoadOrStore(key, &controlPeer{tokenPath: tokenPath})
	return peer.(*controlPeer)
}

// cachedToken returns the control token, reading it from disk only once.
func (p *controlPeer) cachedToken() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.haveToken {
		return p.token, nil
	}
	token, err := readControlTokenFile(p.tokenPath)
	if err != nil {
		return "", err
	}
	p.token, p.haveToken = token, true
	return token, nil
}

// refreshToken re-reads the token after the daemon could not use the cached
// one (it mints a new token every time it starts) and reports whether it
// changed, i.e. whether retrying can help.
func (p *controlPeer) refreshToken(rejected string) bool {
	token, err := readControlTokenFile(p.tokenPath)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.haveToken = false
		return false
	}
	p.token, p.haveToken = token, true
	return token != rejected
}

var (
	// errControlNotAuthenticated: the daemon answered the auth hello with an
	// error — it predates mutual authentication (or pretends to).
	errControlNotAuthenticated = errors.New("fleet daemon does not support mutual authentication")
	// errControlImpostor: whatever answered could not prove it holds the
	// control token. Nothing but the auth hello was sent to it.
	errControlImpostor = errors.New("the process on the control address could not prove it is the fleet daemon")
	// errControlUnsupported reports that the daemon does not implement a
	// request type (it is older than this CLI).
	errControlUnsupported = errors.New("fleet daemon does not support this control request")
)

// controlDialError means the daemon's control socket could not be reached, so
// nothing was sent.
type controlDialError struct{ err error }

func (e *controlDialError) Error() string { return e.err.Error() }
func (e *controlDialError) Unwrap() error { return e.err }

// controlNotSentError wraps a failure that happened before the request left
// this process: dialling, the authentication handshake, or the daemon lacking
// what the request needs. The caller may safely do the work another way.
type controlNotSentError struct{ err error }

func (e *controlNotSentError) Error() string { return e.err.Error() }
func (e *controlNotSentError) Unwrap() error { return e.err }

// RequestNotSent lets transport.RequestNotSent recognise it, so retry logic
// treats a request that never left this process like one that never reached
// an agent.
func (e *controlNotSentError) RequestNotSent() bool { return true }

// controlResponseError is an error the daemon reported. Its text is the
// "<code>: <message>" form callers have always seen.
type controlResponseError struct {
	Code    string
	Message string
}

func (e *controlResponseError) Error() string { return e.Code + ": " + e.Message }

// controlCodeNotSent is the daemon's answer when a call never reached the
// agent (its reverse session is not connected).
const controlCodeNotSent = "reverse_not_sent"

// controlCodeDirectNotSent is its answer when a relayed direct call never
// reached the server (the daemon could not connect, or never wrote it).
// Older daemons answer direct_call_failed, which stays "may have run".
const controlCodeDirectNotSent = "direct_not_sent"

// RequestNotSent reports the daemon's own "never reached the agent" answers:
// a call for a reverse agent that is not connected, or one the daemon turned
// away as busy before running it. Older daemons answer reverse_call_failed,
// which stays "may have run".
func (e *controlResponseError) RequestNotSent() bool {
	return e.Code == controlCodeNotSent || e.Code == "control_busy"
}

// controlSession is a connection on which the daemon has proved itself and
// which is ready for one request.
type controlSession struct {
	reader io.Reader // what the handshake decoder read ahead, then the connection
	proof  string    // this caller's proof, to send with the request
	caps   []string
}

// controlHandshake runs the caller's side of mutual authentication on conn.
// It sends only a nonce, and returns errControlImpostor unless the peer proves
// it holds token.
func controlHandshake(conn net.Conn, token string) (*controlSession, error) {
	clientNonce, err := newControlNonce()
	if err != nil {
		return nil, err
	}
	auth := controlAuth{version: controlAuthFor(token), endpoint: controlEndpoint(conn.RemoteAddr())}
	if err := writeControlMessage(conn, controlAuthHello{Auth: auth.version, ClientNonce: hex.EncodeToString(clientNonce)}, nil); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(io.LimitReader(conn, maxControlChallengeBytes))
	var challenge controlAuthChallenge
	if err := decoder.Decode(&challenge); err != nil {
		return nil, err
	}
	if challenge.Error != nil {
		if challenge.Error.Code == "control_busy" {
			return nil, &controlResponseError{Code: challenge.Error.Code, Message: challenge.Error.Message}
		}
		return nil, fmt.Errorf("%w (%s: %s)", errControlNotAuthenticated, challenge.Error.Code, challenge.Error.Message)
	}
	serverNonce, valid := decodeControlNonce(challenge.ServerNonce)
	proof, proofErr := hex.DecodeString(challenge.Proof)
	if challenge.Auth != auth.version || !valid || proofErr != nil ||
		!hmac.Equal(proof, auth.daemonProof(token, clientNonce, serverNonce)) {
		return nil, errControlImpostor
	}
	return &controlSession{
		reader: io.MultiReader(decoder.Buffered(), conn),
		proof:  hex.EncodeToString(auth.clientProof(token, serverNonce, clientNonce)),
		caps:   challenge.Capabilities,
	}, nil
}

// controlRequestSpec describes one control exchange.
type controlRequestSpec struct {
	kind   string
	server string
	env    *proto.Envelope // nil for status/disconnect
	direct *controlDirectTarget
	// requireCapability, when set, is a capability the daemon must advertise;
	// without it the request is not sent.
	requireCapability string
	// requireMutualAuth refuses the legacy raw-token fallback.
	requireMutualAuth bool
}

// build assembles the request for a daemon with caps (nil in legacy mode).
func (s controlRequestSpec) build(caps []string, legacy bool) (reverseControlRequest, []byte) {
	req := reverseControlRequest{Type: s.kind, Server: s.server, Direct: s.direct}
	if s.env == nil {
		return req, nil
	}
	req.Envelope = *s.env
	if legacy {
		// Exactly what a CLI from before mutual authentication sends.
		req.EnvelopeBinary = s.env.Binary
		return req, nil
	}
	req.Accept = []string{controlCapBinaryFrame}
	if s.env.Binary == nil {
		return req, nil
	}
	if !slices.Contains(caps, controlCapBinaryFrame) {
		req.EnvelopeBinary = s.env.Binary
		return req, nil
	}
	if req.Type == controlTypeCall {
		req.Type = controlTypeCallFramed
	}
	n := len(s.env.Binary)
	req.BinaryLength = &n
	return req, s.env.Binary
}

// controlDial connects to the daemon's control socket and arms the deadline
// for the handshake and request (kind no longer changes it: a call's reply
// deadline is set by readControlReply). The returned stop releases the
// context hook.
func (a *App) controlDial(ctx context.Context, kind string) (net.Conn, func(), error) {
	address := a.Config.Runtime.ControlAddress
	if err := validateLoopbackControlAddress(address); err != nil {
		return nil, nil, &controlNotSentError{err: err}
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, &controlNotSentError{err: ctx.Err()}
		}
		dialErr := fmt.Errorf("connect to local reverse control at %s: %w", address, err)
		if errors.Is(err, syscall.ECONNREFUSED) {
			dialErr = fmt.Errorf("%w (the fleet daemon is not running; start it with `fleet start`, or run `fleet daemon`)", dialErr)
		}
		return nil, nil, &controlNotSentError{err: &controlDialError{err: dialErr}}
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	// The handshake and the request write are bounded by the I/O timeout (or
	// the caller's earlier deadline) whatever the kind; a call's reply read
	// gets the caller's own deadline once the request is written (see
	// readControlReply).
	deadline := time.Now().Add(controlIOTimeout)
	if requested, ok := ctx.Deadline(); ok && requested.Before(deadline) {
		deadline = requested.Add(controlSocketGrace)
	}
	deadlineErr := conn.SetDeadline(deadline)
	if deadlineErr != nil {
		stopCancel()
		_ = conn.Close()
		return nil, nil, &controlNotSentError{err: fmt.Errorf("set reverse control deadline: %w", deadlineErr)}
	}
	return conn, func() { stopCancel() }, nil
}

// controlExchange performs one control request: mutually authenticated when
// the daemon supports it, or — only for callers that allow it and only with a
// daemon that predates mutual authentication — the legacy raw-token request.
func (a *App) controlExchange(ctx context.Context, spec controlRequestSpec) (reverseControlResponse, []byte, error) {
	peer := a.controlPeer()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		token, err := peer.cachedToken()
		if err != nil {
			return reverseControlResponse{}, nil, &controlNotSentError{err: err}
		}
		resp, blob, err := a.controlExchangeOnce(ctx, spec, token)
		switch {
		case (errors.Is(err, errControlImpostor) || errors.Is(err, errControlNotAuthenticated)) && peer.refreshToken(token):
			// Most likely the daemon restarted (possibly as another version)
			// with a new token; nothing was sent, so try once more with the
			// token now on disk.
			lastErr = err
			continue
		case err == nil && resp.Error != nil && resp.Error.Code == "unauthorized" && peer.refreshToken(token):
			// A legacy daemon rejected a stale token before acting on it.
			lastErr = &controlResponseError{Code: resp.Error.Code, Message: resp.Error.Message}
			continue
		}
		return resp, blob, err
	}
	return reverseControlResponse{}, nil, lastErr
}

func (a *App) controlExchangeOnce(ctx context.Context, spec controlRequestSpec, token string) (reverseControlResponse, []byte, error) {
	if !tokenRequiresMutualAuth(token) {
		// The token was written by a daemon from before mutual authentication
		// (every current daemon marks its token), so whatever answers can
		// only be reached with the raw token, which is all it ever had —
		// exactly the request an older CLI sends. Nothing that needs a
		// daemon which proved itself (the direct-mode relay) is attempted.
		if spec.requireMutualAuth {
			return reverseControlResponse{}, nil, &controlNotSentError{err: errControlNotAuthenticated}
		}
		return a.controlLegacyExchange(ctx, spec, token)
	}
	session, conn, stop, err := a.controlConnect(ctx, spec, token)
	if err != nil {
		return reverseControlResponse{}, nil, err
	}
	defer conn.Close()
	defer stop()
	req, attachment := spec.build(session.caps, false)
	req.ClientProof = session.proof
	return readControlReply(ctx, conn, session.reader, req, attachment)
}

// controlConnect connects to the daemon and has it prove that it holds token
// and has the capability spec needs. Nothing but a nonce has been sent.
func (a *App) controlConnect(ctx context.Context, spec controlRequestSpec, token string) (*controlSession, net.Conn, func(), error) {
	conn, stop, err := a.controlDial(ctx, spec.kind)
	if err != nil {
		return nil, nil, nil, err
	}
	fail := func(err error) (*controlSession, net.Conn, func(), error) {
		stop()
		_ = conn.Close()
		return nil, nil, nil, &controlNotSentError{err: err}
	}
	session, err := controlHandshake(conn, token)
	if err != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		// Never downgrade: the daemon that minted this token authenticates
		// itself, so anything that does not is not that daemon.
		return fail(err)
	}
	if spec.requireCapability != "" && !slices.Contains(session.caps, spec.requireCapability) {
		return fail(fmt.Errorf("%w: %s", errControlUnsupported, spec.requireCapability))
	}
	return session, conn, stop, nil
}

// controlOpen is controlConnect with the token on disk, read again if the
// daemon has been restarted since. Only a daemon that authenticates itself is
// good enough.
func (a *App) controlOpen(ctx context.Context, spec controlRequestSpec) (*controlSession, net.Conn, error) {
	peer := a.controlPeer()
	for attempt := 0; ; attempt++ {
		token, err := peer.cachedToken()
		if err != nil {
			return nil, nil, &controlNotSentError{err: err}
		}
		if !tokenRequiresMutualAuth(token) {
			return nil, nil, &controlNotSentError{err: errControlNotAuthenticated}
		}
		session, conn, stop, err := a.controlConnect(ctx, spec, token)
		if err == nil {
			stop()
			return session, conn, nil
		}
		stale := errors.Is(err, errControlImpostor) || errors.Is(err, errControlNotAuthenticated)
		if attempt > 0 || !stale || !peer.refreshToken(token) {
			return nil, nil, err
		}
	}
}

// controlLegacyExchange sends the request the way a CLI from before mutual
// authentication does.
func (a *App) controlLegacyExchange(ctx context.Context, spec controlRequestSpec, token string) (reverseControlResponse, []byte, error) {
	conn, stop, err := a.controlDial(ctx, spec.kind)
	if err != nil {
		return reverseControlResponse{}, nil, err
	}
	defer conn.Close()
	defer stop()
	req, _ := spec.build(nil, true)
	req.Token = token
	return readControlReply(ctx, conn, conn, req, nil)
}

// readControlReply writes req (and its attachment) and reads the response.
func readControlReply(ctx context.Context, conn net.Conn, reader io.Reader, req reverseControlRequest, attachment []byte) (reverseControlResponse, []byte, error) {
	if err := writeControlMessage(conn, req, attachment); err != nil {
		if ctx.Err() != nil {
			return reverseControlResponse{}, nil, ctx.Err()
		}
		return reverseControlResponse{}, nil, err
	}
	switch req.Type {
	case controlTypeCall, controlTypeCallFramed, controlTypeCallDirect:
		// The reply to a call comes when the call ends, so waiting for it is
		// bounded by the caller's own deadline only (none without one),
		// exactly as the call would be if this process made it itself. The
		// daemon caps a reverse-mode call it relays; one from before that
		// caps it at 30s and answers then.
		replyDeadline := time.Time{}
		if requested, ok := ctx.Deadline(); ok {
			replyDeadline = requested.Add(controlSocketGrace)
		}
		if err := conn.SetReadDeadline(replyDeadline); err != nil {
			return reverseControlResponse{}, nil, err
		}
	}
	decoder := json.NewDecoder(reader)
	var resp reverseControlResponse
	if err := decoder.Decode(&resp); err != nil {
		if ctx.Err() != nil {
			return reverseControlResponse{}, nil, ctx.Err()
		}
		return reverseControlResponse{}, nil, err
	}
	var blob []byte
	if resp.BinaryLength != nil {
		var err error
		blob, _, err = readControlAttachment(decoder.Buffered(), reader, *resp.BinaryLength)
		if err != nil {
			if ctx.Err() != nil {
				return reverseControlResponse{}, nil, ctx.Err()
			}
			return reverseControlResponse{}, nil, err
		}
	}
	return resp, blob, nil
}

// controlCall sends one RPC envelope through the daemon: kind is "call" for a
// reverse agent or "call.direct" for a direct-mode server relayed over the
// daemon's pool (which requires a daemon that proved itself and supports it).
func (a *App) controlCall(ctx context.Context, kind, serverName string, env proto.Envelope, direct *controlDirectTarget) (proto.Envelope, error) {
	// The daemon runs the call under the deadline the envelope carries; make
	// sure it carries this caller's.
	if deadline, ok := ctx.Deadline(); ok {
		if ms := proto.DeadlineMillis(deadline); env.DeadlineUnixMilli <= 0 || ms < env.DeadlineUnixMilli {
			env.DeadlineUnixMilli = ms
		}
	}
	spec := controlRequestSpec{kind: kind, server: serverName, env: &env, direct: direct}
	if kind == controlTypeCallDirect {
		spec.requireMutualAuth = true
		spec.requireCapability = controlCapDirectCall
	}
	resp, blob, err := a.controlExchange(ctx, spec)
	if err != nil {
		return proto.Envelope{}, err
	}
	if resp.Error != nil {
		if resp.Error.Code == "unsupported_action" && kind != controlTypeCall {
			return proto.Envelope{}, fmt.Errorf("%w: %s", errControlUnsupported, resp.Error.Message)
		}
		return proto.Envelope{}, &controlResponseError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	out, ok := resp.responseEnvelope()
	if !ok {
		return proto.Envelope{}, fmt.Errorf("reverse control did not return a response envelope")
	}
	if resp.BinaryLength != nil {
		out.Binary = blob
	}
	return out, nil
}

func (a *App) callReverseControlContext(ctx context.Context, serverName string, env proto.Envelope) (proto.Envelope, error) {
	return a.controlCall(ctx, controlTypeCall, serverName, env, nil)
}

func (a *App) callReverseStatus(serverName string) (ReverseSessionInfo, error) {
	resp, _, err := a.controlExchange(context.Background(), controlRequestSpec{kind: controlTypeStatus, server: serverName})
	if err != nil {
		return ReverseSessionInfo{}, err
	}
	if resp.Error != nil {
		return ReverseSessionInfo{}, fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.Status == nil {
		return ReverseSessionInfo{}, fmt.Errorf("reverse control did not return session status")
	}
	return *resp.Status, nil
}

func (a *App) callReverseDisconnect(serverName string) error {
	resp, _, err := a.controlExchange(context.Background(), controlRequestSpec{kind: controlTypeDisconnect, server: serverName})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
	}
	return nil
}

func (a *App) controlTokenPath() string {
	return controlTokenPath(a.ConfigDir)
}

func controlTokenPath(configDir string) string {
	return filepath.Join(configDir, "data", "control.token")
}

func readControlTokenFile(path string) (string, error) {
	data, err := fsx.ReadFile(path) // path is the controller's own data/control.token
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// The daemon writes this file when it starts and removes it when it
			// stops, so a missing file means no daemon is running.
			return "", fmt.Errorf("the fleet daemon is not running (reverse-mode servers are reached through it); start it with `fleet start`, or run `fleet daemon`: %w", err)
		}
		return "", fmt.Errorf("read control token (is `fleet daemon` running?): %w", err)
	}
	// Trim surrounding whitespace: the token is compared byte-for-byte with a
	// constant-time compare, so a trailing newline introduced by an editor or a
	// manual rewrite of the file would fail authentication with no useful
	// diagnostic. generateControlToken writes no newline, so this is
	// forward-compatible robustness, not a behavior change today.
	return strings.TrimSpace(string(data)), nil
}

// removeControlTokenIfOwned deletes data/control.token on daemon shutdown if
// it still holds this daemon's token, so no process keeps presenting a token
// to whatever might listen on the control address next. A token written by a
// daemon started since is left alone.
func (a *App) removeControlTokenIfOwned(token string) {
	path := a.controlTokenPath()
	if current, err := readControlTokenFile(path); err == nil && subtle.ConstantTimeCompare([]byte(current), []byte(token)) == 1 {
		_ = os.Remove(path)
	}
}
