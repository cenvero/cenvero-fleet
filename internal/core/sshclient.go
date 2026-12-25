// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"

	"github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/transport"
)

const (
	sshKeepaliveInterval = 10 * time.Second
	sshKeepaliveTimeout  = 15 * time.Second
	sshMaxRetries        = 3
	// sshEndSessionWait bounds how long ending a session on purpose waits for
	// the agent to confirm. The web terminal kills its `fleet ssh` child 2s
	// after asking it to stop, so this must stay well inside that.
	sshEndSessionWait = time.Second
)

// Variables so tests can shorten them.
var (
	sshReconnectDelay = 5 * time.Second
	// sshHandshakeTimeout bounds the TCP connection and, separately, the SSH
	// handshake on it.
	sshHandshakeTimeout = 15 * time.Second
)

// SSH wire-format structs for PTY and window-change channel requests (RFC 4254).
// These are sent as channel requests on the fleet-shell channel — same wire
// encoding used by standard SSH, but over the fleet agent's own authenticated
// channel type so only fleet clients can open a shell.
type ptyRequestPayload struct {
	Term     string
	Columns  uint32
	Rows     uint32
	Width    uint32
	Height   uint32
	Modelist string
}

// envRequestPayload is the SSH "env" channel request (RFC 4254 §6.4): a single
// name/value pair. The controller uses it to pass FLEET_SESSION_GRACE so the
// agent keeps a dropped session alive for the configured reconnect window.
type envRequestPayload struct {
	Name  string
	Value string
}

// ErrSSHReverseUnsupported is returned for `fleet ssh` to a reverse-mode
// server. Such a server has no address the controller can dial (its record
// holds a placeholder), and dialing one anyway would hand the operator's
// session to whatever listens there.
var ErrSSHReverseUnsupported = errors.New("interactive ssh to reverse-mode servers is not supported; use fleet exec")

// RemoteExitError reports that the remote shell ended with a non-zero exit
// status, which the caller should pass on as its own.
type RemoteExitError struct {
	Code int
}

func (e *RemoteExitError) Error() string {
	return fmt.Sprintf("remote shell exited with status %d", e.Code)
}

// RunSSHSession opens an interactive shell through the fleet agent's own SSH
// transport (fleet-shell channel on the agent port — not port 22).
//
// Security model:
//   - The connection is authenticated with the controller's key.
//   - The channel type "fleet-shell" is unknown to standard SSH clients — a
//     port scanner will see "SSH-2.0-cenvero-fleet-agent" and be unable to open
//     any session without both the correct key and the fleet channel type.
//
// If an established connection drops it retries up to 3 times before giving
// up; a first connection that fails is reported at once. A non-zero remote
// exit status comes back as *RemoteExitError.
//
// SIGINT, SIGTERM and SIGHUP (a closed terminal window, or the web console
// closing its terminal) end the session on purpose: the remote shell is ended
// at once rather than kept for a reconnect (see RunSSHSessionContext).
func (a *App) RunSSHSession(serverName string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return a.RunSSHSessionContext(ctx, serverName, out)
}

// RunSSHSessionContext is RunSSHSession ended by ctx instead of by signals.
// When ctx is done the operator is leaving on purpose: the agent is asked to
// end the remote shell now (only a dropped connection keeps the reconnect
// grace), nothing is retried, and the returned error wraps context.Cause(ctx).
func (a *App) RunSSHSessionContext(ctx context.Context, serverName string, out io.Writer) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	switch server.Mode {
	case transport.ModeDirect:
	case transport.ModeReverse:
		return ErrSSHReverseUnsupported
	default:
		return fmt.Errorf("interactive ssh needs a direct-mode server; %s is in %q mode", serverName, server.Mode)
	}

	// Use the per-server key override if set; fall back to the primary controller key.
	keyPath := a.serverPrivateKeyPath(server)
	signer, err := crypto.LoadPrivateKeySigner(keyPath, nil)
	if err != nil {
		return fmt.Errorf("load private key: %w", err)
	}
	// While the fleet is being moved to a new controller key algorithm, an
	// agent that has not taken the new key yet still accepts the previous one.
	// A previous key that cannot be loaded is skipped with a warning: the
	// primary key must still get its chance.
	signers, skipped := transport.LoadFallbackSigners(signer, a.serverFallbackKeyPaths(server), nil)
	if skipped != nil {
		fmt.Fprintf(out, "warning: %v\n", skipped)
	}

	input := newOperatorInput()
	defer input.close()
	previousKey := "" // the pinned key the operator agreed to replace
	promptFn := func(hostname, oldFP, newFP string) bool {
		input.discardTyped()
		fmt.Fprintf(out, "\n  WARNING: host key for %s has changed!\n", hostname)
		fmt.Fprintf(out, "   Old fingerprint: %s\n", oldFP)
		fmt.Fprintf(out, "   New fingerprint: %s\n", newFP)
		fmt.Fprintf(out, "\nThis could indicate a server rebuild or a man-in-the-middle attack.\n")
		fmt.Fprintf(out, "Accept the new key? Type 'yes' to continue: ")
		// A signal while waiting for the answer rejects the key.
		if !strings.EqualFold(input.line(ctx), "yes") {
			return false
		}
		previousKey = oldFP
		return true
	}

	user := server.User
	if user == "" {
		user = "root"
	}
	port := cmp.Or(server.Port, transport.DefaultAgentPort)
	addr := net.JoinHostPort(server.Address, strconv.Itoa(port))

	// HostKeyCallback is intentionally NOT set here — it is created fresh
	// inside each runSSHOnce call so that reconnect attempts re-read the
	// current known_hosts file and don't re-pin already-known hosts.
	clientConfig := &ssh.ClientConfig{
		Config: ssh.Config{
			Ciphers:      transport.SupportedCiphers(),
			KeyExchanges: transport.SupportedKEX(),
			MACs:         transport.SupportedMACs(),
		},
		User:              user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyAlgorithms: transport.SupportedHostKeyAlgos(),
		Timeout:           sshHandshakeTimeout,
	}

	resumeID, err := newShellResumeID()
	if err != nil {
		return err
	}

	established := false
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if ctx.Err() != nil {
			// Ended while reconnecting: there is no channel to ask the agent
			// to end the shell on, so it keeps the reconnect grace.
			return sshSessionEnded(ctx)
		}
		if attempt > 0 {
			fmt.Fprintf(out, "\r\nReconnecting... (attempt %d/%d)\r\n", attempt, sshMaxRetries)
		}

		connected, err := a.runSSHOnce(ctx, sshAttempt{
			addr: addr, config: clientConfig, prompt: promptFn, resumeID: resumeID, input: input, out: out,
			onHostKey: func(state transport.HostKeyState) {
				a.auditShellHostKey(server.Name, server.Address, port, state, previousKey)
			},
			onConnected: func(kex string) { a.recordKeyExchange(serverName, kex) },
		})
		if err == nil {
			return nil
		}
		var exitErr *RemoteExitError
		if errors.As(err, &exitErr) || isTerminalSSHError(err) || errors.Is(err, ErrSSHSessionEnded) {
			return err
		}
		if ctx.Err() != nil {
			return sshSessionEnded(ctx)
		}
		established = established || connected
		if accepted := previousKey != ""; accepted && !established {
			// The server hung up while the operator was deciding on its new
			// host key, which is trusted now: connect again at once.
			previousKey = ""
			continue
		}
		if !established {
			// Nothing was ever connected, so there is nothing to reconnect to.
			return fmt.Errorf("connect to %s at %s: %w", serverName, addr, err)
		}

		if attempt < sshMaxRetries {
			fmt.Fprintf(out, "\r\nConnection lost. Reconnecting in %s... (%d/%d)\r\n",
				sshReconnectDelay, attempt+1, sshMaxRetries)
			delay := time.NewTimer(sshReconnectDelay)
			select {
			case <-delay.C:
			case <-ctx.Done():
				delay.Stop()
				return sshSessionEnded(ctx)
			}
		}
	}

	return fmt.Errorf("disconnected — could not reconnect after %d attempts", sshMaxRetries)
}

// auditShellHostKey records a host key an interactive session pinned or
// replaced, as openDirectSession does: either changes what fleet trusts for
// this server on every later connection.
func (a *App) auditShellHostKey(name, address string, port int, state transport.HostKeyState, previous string) {
	if state.Outcome != "pinned" && state.Outcome != "replaced" {
		return
	}
	details := fmt.Sprintf("address=%s port=%d host_key=%s", address, port, state.Fingerprint)
	if state.Outcome == "replaced" && previous != "" {
		details += " previous_host_key=" + previous
	}
	_ = a.Audit("server.host_key."+state.Outcome, name, details)
}

// recordKeyExchange stores the key exchange an interactive session
// negotiated with a server, as every other direct-mode connection does, so a
// server that only falls back to a classical key exchange is reported.
func (a *App) recordKeyExchange(serverName, kex string) {
	if kex == "" {
		return
	}
	_ = a.updateExistingServer(serverName, func(s *ServerRecord) bool {
		if s.Observed.KeyExchange == kex {
			return false
		}
		s.Observed.KeyExchange = kex
		return true
	})
}

// ErrSSHSessionEnded marks a session the operator ended on purpose (a signal,
// or the context of RunSSHSessionContext): the remote shell was asked to end.
// The error wraps it together with context.Cause.
var ErrSSHSessionEnded = errors.New("the remote shell was ended")

// sshSessionEnded is the error for a session ended because ctx is done.
func sshSessionEnded(ctx context.Context) error {
	return fmt.Errorf("%w: %w", ErrSSHSessionEnded, context.Cause(ctx))
}

// endRemoteSession asks the agent to end the shell behind channel now, and
// waits at most wait for its answer.
func endRemoteSession(channel ssh.Channel, wait time.Duration) {
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		_, _ = channel.SendRequest(transport.ShellEndRequest, true, nil)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-answered:
	case <-timer.C:
	}
}

// sshAttempt is what one connection of an interactive session needs.
type sshAttempt struct {
	addr     string
	config   *ssh.ClientConfig
	prompt   func(hostname, oldFP, newFP string) bool // asks whether to trust a changed host key
	resumeID string
	input    *operatorInput
	out      io.Writer
	// onHostKey is told what happened to the host key's pin, also when the
	// connection failed afterwards; onConnected the key exchange in use.
	onHostKey   func(state transport.HostKeyState)
	onConnected func(kex string)
}

// sessionGraceValue is the reconnect grace as the agent takes it: whole
// seconds. Less than a second is rounded up, since "0" turns the grace off.
func sessionGraceValue(grace time.Duration) string {
	return strconv.FormatInt(int64(math.Ceil(max(grace, 0).Seconds())), 10)
}

// runSSHOnce runs one connection's worth of the shell. established reports
// whether the shell was actually started, so the caller knows whether there
// is a session to reconnect to. When ctx is done it ends the remote shell and
// returns an error wrapping ErrSSHSessionEnded.
func (a *App) runSSHOnce(ctx context.Context, at sshAttempt) (established bool, err error) {
	// As ssh.Dial, but a done ctx stops the dial and the handshake, and the
	// handshake has a deadline: a peer that accepts and stays silent would
	// otherwise hang it for ever.
	dialer := net.Dialer{Timeout: at.config.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", at.addr)
	if err != nil {
		if ctx.Err() != nil {
			return false, sshSessionEnded(ctx)
		}
		return false, err
	}

	// Fresh callback on every attempt: re-reads known_hosts from disk so a
	// host pinned in attempt N is visible to attempt N+1 and won't be re-pinned.
	//
	// checking is held while the key is checked. If the peer hangs up while
	// the operator is being asked, NewClientConn returns before the answer is
	// in, so the result is only looked at with it held.
	var (
		checking sync.Mutex
		state    transport.HostKeyState
		over     bool // the handshake has ended
	)
	checkHostKey, err := transport.NewInteractiveHostKeyCallback(a.Config.Crypto.KnownHostsPath, func(hostname, oldFP, newFP string) bool {
		if over {
			return false // a later key exchange: the terminal is the shell's now
		}
		// The operator may take longer to answer than a handshake may.
		_ = conn.SetDeadline(time.Time{})
		defer func() { _ = conn.SetDeadline(time.Now().Add(at.config.Timeout)) }()
		return at.prompt(hostname, oldFP, newFP)
	}, &state)
	if err != nil {
		_ = conn.Close()
		return false, fmt.Errorf("known_hosts: %w", err)
	}
	cfg := *at.config
	cfg.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		checking.Lock()
		defer checking.Unlock()
		return checkHostKey(hostname, remote, key)
	}

	_ = conn.SetDeadline(time.Now().Add(cfg.Timeout))
	stopHandshake := context.AfterFunc(ctx, func() { _ = conn.Close() })
	clientConn, chans, globalReqs, err := ssh.NewClientConn(conn, at.addr, &cfg)
	stopHandshake()
	checking.Lock()
	over = true
	pin := state
	checking.Unlock()
	at.onHostKey(pin)
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return false, sshSessionEnded(ctx)
		}
		return false, err
	}
	client := ssh.NewClient(clientConn, chans, globalReqs)
	defer client.Close()
	// Until the shell has started there is no remote shell to end: a done ctx
	// just closes the connection, which unblocks any request still waiting.
	stopSetup := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopSetup()
	at.onConnected(transport.NegotiatedKEX(client))

	// The fingerprint is shown when a host is pinned (TOFU) and when the
	// operator had a changed one replaced; already-known hosts show nothing.
	switch pin.Outcome {
	case "pinned":
		fmt.Fprintf(at.out, "Fingerprint: %s (saved to fleet known hosts)\n", pin.Fingerprint)
	case "replaced":
		fmt.Fprintf(at.out, "Fingerprint: %s (replaced the previous one in fleet known hosts)\n", pin.Fingerprint)
	}

	// Keepalive: ping every 10s; if the server doesn't reply within 15s, close
	// the connection so io.Copy unblocks and the outer loop can reconnect.
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(sshKeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				// AfterFunc closes the connection if SendRequest blocks past the timeout.
				closeTimer := time.AfterFunc(sshKeepaliveTimeout, func() { _ = client.Close() })
				_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				closeTimer.Stop()
				if err != nil {
					_ = client.Close()
					return
				}
			}
		}
	}()

	// Open a fleet-shell channel with a cryptographically random resume identity.
	// The same ID is reused only by this invocation's reconnect attempts, so
	// another connection authenticated by the same controller key cannot attach
	// to or steal this shell.
	channel, reqs, err := client.OpenChannel(transport.ShellChannelType, ssh.Marshal(struct{ ResumeID string }{ResumeID: at.resumeID}))
	if err != nil {
		return false, fmt.Errorf("open fleet-shell channel: %w", err)
	}
	defer channel.Close()

	// Track clean exit: agent sends "exit-status" before closing the channel
	// (SSH protocol ordering). reqsDone is closed when the goroutine has
	// drained all requests — including exit-status — so we wait for it after
	// io.Copy returns instead of racing against it. The status itself is
	// kept so the caller can exit with it.
	cleanExit := make(chan uint32, 1)
	reqsDone := make(chan struct{})
	positions := make(chan transport.ShellInputPosition, 1) // the latest one
	go func() {
		defer close(reqsDone)
		for req := range reqs {
			switch req.Type {
			case "exit-status":
				var status struct{ Status uint32 }
				if ssh.Unmarshal(req.Payload, &status) != nil {
					status.Status = 0 // malformed: treat as the clean exit it announces
				}
				select {
				case cleanExit <- status.Status:
				default:
				}
			case transport.ShellInputRequest:
				var pos transport.ShellInputPosition
				if ssh.Unmarshal(req.Payload, &pos) == nil {
					select {
					case <-positions:
					default:
					}
					positions <- pos
				}
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}()

	fd := stdinFd()
	onTerminal := term.IsTerminal(fd)
	var opened windowSize // what the remote terminal is opened with
	if onTerminal {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return false, fmt.Errorf("make raw terminal: %w", err)
		}
		defer term.Restore(fd, oldState) //nolint:errcheck

		opened = localWindowSize()
		ptyPayload := ssh.Marshal(ptyRequestPayload{
			Term:    "xterm-256color",
			Columns: opened.cols,
			Rows:    opened.rows,
		})
		ok, err := channel.SendRequest("pty-req", true, ptyPayload)
		if err != nil {
			return false, fmt.Errorf("pty-req: %w", err)
		}
		if !ok {
			return false, fmt.Errorf("agent rejected pty-req")
		}
	}

	// Tell the agent how long to keep this session alive after an unexpected
	// disconnect (the configured reconnect grace), so the operator's value takes
	// effect on the next connection with no agent re-bootstrap. Fire-and-forget:
	// older agents ignore an unknown env var, and one that predates "0" keeps
	// its default grace, so this is backward-compatible.
	_, _ = channel.SendRequest("env", false, ssh.Marshal(envRequestPayload{
		Name:  transport.ShellGraceEnvVar,
		Value: sessionGraceValue(a.Config.SessionReconnectGraceDuration()),
	}))

	ok, err := channel.SendRequest("shell", true, nil)
	if err != nil {
		if ctx.Err() != nil {
			return false, sshSessionEnded(ctx)
		}
		return false, fmt.Errorf("shell request: %w", err)
	}
	if !ok {
		return false, fmt.Errorf("agent rejected shell request")
	}
	if onTerminal {
		// Only now: agents up to v2.7.0 drop a new size that arrives before
		// the shell runs.
		changed, stopChanges := windowChanges()
		watched, stopWatch := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(watched)
			watchWindowResize(channel, opened, localWindowSize, changed, stopWatch)
		}()
		defer func() {
			stopChanges()
			close(stopWatch)
			_ = client.Close() // ends a request that is still being written
			<-watched
		}()
	}
	if !stopSetup() {
		// ctx was done while the shell was starting and the connection is
		// closed; the agent keeps the shell for the reconnect grace.
		return true, sshSessionEnded(ctx)
	}

	// From here on the operator leaving (ctx done) ends the remote shell, then
	// closes the connection, which unblocks the copy below.
	go func() {
		select {
		case <-ctx.Done():
			endRemoteSession(channel, sshEndSessionWait)
			_ = channel.Close()
			_ = client.Close()
		case <-done:
		}
	}()

	// Proxy I/O between the local terminal and the remote shell. The input is
	// handed back before the next attempt, or the host-key question, reads it.
	askInput := func() (transport.ShellInputPosition, bool, error) {
		select {
		case <-positions: // left over from a question given up on
		default:
		}
		ok, err := channel.SendRequest(transport.ShellInputRequest, true, nil)
		if err != nil || !ok {
			return transport.ShellInputPosition{}, false, err
		}
		select {
		case pos := <-positions: // sent before the reply
			return pos, true, nil
		case <-reqsDone:
			return transport.ShellInputPosition{}, false, io.EOF
		}
	}
	inputDone, stopInput := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(inputDone)
		at.input.copyTo(channel, askInput, stopInput)
	}()
	defer func() {
		close(stopInput)
		_ = client.Close() // ends a write that is still waiting
		<-inputDone
	}()
	go func() { _, _ = io.Copy(os.Stderr, channel.Stderr()) }()

	// Blocks until the shell exits (channel closed by agent) or the connection drops.
	_, copyErr := io.Copy(os.Stdout, channel)

	// Wait for the reqs goroutine to drain. The agent sends exit-status before
	// closing the channel, so by the time reqs is closed, exit-status has been
	// processed and cleanExit will be set if this was a clean shell exit.
	<-reqsDone

	// Ended on purpose: the agent was asked to end the shell, so its exit
	// status is not the shell's own and nothing is retried.
	if ctx.Err() != nil {
		return true, sshSessionEnded(ctx)
	}

	// If the agent sent exit-status before closing, it was a clean shell exit — no reconnect.
	select {
	case status := <-cleanExit:
		if status != 0 {
			return true, &RemoteExitError{Code: int(status)}
		}
		return true, nil
	default:
	}

	// No exit-status received: connection was dropped.
	if copyErr == nil || strings.Contains(strings.ToLower(copyErr.Error()), "eof") {
		return true, fmt.Errorf("connection dropped")
	}
	return true, copyErr
}

// isTerminalSSHError returns true for errors that will never succeed on retry —
// authentication failures, no algorithm in common, host key rejections. Any
// other failed handshake (the peer went away in the middle of it) is retried.
func isTerminalSSHError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, phrase := range []string{
		"unable to authenticate",
		"no supported methods remain",
		"no common algorithm",
		"host key",
		"permission denied",
	} {
		if strings.Contains(strings.ToLower(msg), phrase) {
			return true
		}
	}
	return false
}

func newShellResumeID() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate shell resume identity: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
