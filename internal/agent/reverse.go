// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// reverseAuthUser encodes the SSH username the reverse agent presents: just the
// server name once enrolled, or "<serverName>:<token>" during first-time
// enrollment so the controller can verify the join token before pinning the key.
func reverseAuthUser(serverName, enrollToken string) string {
	if enrollToken != "" {
		return serverName + ":" + enrollToken
	}
	return serverName
}

type ReverseOptions struct {
	ControllerAddress      string
	ControllerFingerprint  string
	ServerName             string
	EnrollToken            string
	EnrollTokenPath        string
	KnownHostsPath         string
	AcceptNewHostKey       bool
	MinRetryDelay          time.Duration
	MaxRetryDelay          time.Duration
	OfflineMetricsInterval time.Duration
	MetricsQueuePath       string
	NetworkDialContext     func(context.Context, string, string) (net.Conn, error)
	// Log receives a line for each failed connection attempt (rate-limited)
	// and for the recovery after one. Nil means os.Stderr.
	Log io.Writer

	// wait replaces waitForReconnect; set only in tests.
	wait func(context.Context, time.Duration) error
	// onHostKeyAccepted is called when the controller's host key has been
	// accepted (and pinned, if it was not yet).
	onHostKeyAccepted func()
}

// DefaultControllerKnownHostsPath is an absolute path, or "" when the user has
// no home directory; see agentConfigDir. So is DefaultMetricsQueuePath.
func DefaultControllerKnownHostsPath() string {
	return defaultAgentFile("known_hosts")
}

func DefaultMetricsQueuePath() string {
	return defaultAgentFile("reverse-metrics.jsonl")
}

func defaultAgentFile(name string) string {
	dir := agentConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

func RunReverse(ctx context.Context, opts ReverseOptions, server Server) error {
	if opts.ControllerAddress == "" {
		return fmt.Errorf("controller address is required")
	}
	if opts.ServerName == "" {
		hostname, _ := os.Hostname()
		opts.ServerName = hostname
	}
	if opts.KnownHostsPath == "" {
		opts.KnownHostsPath = DefaultControllerKnownHostsPath()
	}
	if opts.KnownHostsPath == "" {
		return errors.New("the user running the agent has no home directory to keep the controller's host key in: give its file with --known-hosts")
	}
	// Absolute from here on, whatever the working directory becomes.
	knownHostsPath, err := filepath.Abs(opts.KnownHostsPath)
	if err != nil {
		return fmt.Errorf("resolve known_hosts path: %w", err)
	}
	opts.KnownHostsPath = knownHostsPath
	if opts.EnrollToken == "" && opts.EnrollTokenPath != "" {
		info, err := os.Lstat(opts.EnrollTokenPath)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read enrollment token file metadata: %w", err)
		}
		if err == nil {
			// Windows has no permission bits: Go reports 0666 for every file
			// there, so the check would refuse each token file.
			if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
				return fmt.Errorf("enrollment token file %s must be a regular owner-only file (mode 0600)", opts.EnrollTokenPath)
			}
			data, err := os.ReadFile(opts.EnrollTokenPath)
			if err != nil {
				return fmt.Errorf("read enrollment token file: %w", err)
			}
			opts.EnrollToken = strings.TrimSpace(string(data))
			if opts.EnrollToken == "" {
				return fmt.Errorf("enrollment token file %s is empty", opts.EnrollTokenPath)
			}
		}
	}
	if opts.MinRetryDelay <= 0 {
		opts.MinRetryDelay = time.Second
	}
	if opts.MaxRetryDelay <= 0 || opts.MaxRetryDelay < opts.MinRetryDelay {
		opts.MaxRetryDelay = 30 * time.Second
	}
	if opts.OfflineMetricsInterval < 0 {
		opts.OfflineMetricsInterval = 0
	}
	if opts.MetricsQueuePath == "" {
		opts.MetricsQueuePath = DefaultMetricsQueuePath()
	}
	if opts.MetricsQueuePath != "" {
		if opts.MetricsQueuePath, err = filepath.Abs(opts.MetricsQueuePath); err != nil {
			return fmt.Errorf("resolve metrics queue path: %w", err)
		}
	}
	if opts.Log == nil {
		opts.Log = os.Stderr
	}
	if strings.TrimSpace(server.ControllerAddress) == "" {
		server.ControllerAddress = opts.ControllerAddress
	}
	if strings.TrimSpace(server.ControllerKnownHostsPath) == "" {
		server.ControllerKnownHostsPath = opts.KnownHostsPath
	}
	if server.MetricsQueue == nil {
		if opts.MetricsQueuePath == "" && opts.OfflineMetricsInterval > 0 {
			fmt.Fprintln(opts.Log, "fleet-agent: metrics are not kept while the controller is unreachable: the user running the agent has no home directory; give a file with --metrics-queue")
		}
		server.MetricsQueue = NewFileMetricsQueue(opts.MetricsQueuePath)
	}
	if server.activity == nil {
		server.activity = &rpcActivity{}
	}
	if server.inboundSlots == nil {
		server.inboundSlots = make(chan struct{}, maxReverseInboundChannels)
	}

	// Offline metrics are queued on their own steady ticker, independent of the
	// reconnect loop, and only while no session is up.
	var connected atomic.Bool
	stopOffline := startOfflineMetrics(ctx, opts.OfflineMetricsInterval, server.metricsCollector(), server.metricsQueue(), &connected, offlineMetricsFailureLog(opts.Log))
	defer stopOffline()

	retry := newReconnectBackoff(opts.MinRetryDelay, opts.MaxRetryDelay)
	attempts := newReconnectLog(opts.Log, opts.ControllerAddress)
	wait := opts.wait
	if wait == nil {
		wait = waitForReconnect
	}
	var hostKeyAccepted atomic.Bool
	opts.onHostKeyAccepted = func() { hostKeyAccepted.Store(true) }

	for {
		var connectedAt time.Time
		authenticated, err := runReverseSession(ctx, opts, server, &connected, func() {
			connectedAt = time.Now()
			attempts.connected()
		})
		var lasted time.Duration
		if !connectedAt.IsZero() {
			lasted = time.Since(connectedAt)
		}
		if authenticated {
			// The controller accepted this agent identity. Never present the one-use
			// credential on later reconnects, and remove the bootstrap file so it is
			// not retained in service argv, unit text, or on disk indefinitely.
			// The session has reported a file it could not remove; that is no
			// reason to stop serving, so just try again.
			opts.EnrollToken = ""
			if opts.EnrollTokenPath != "" {
				_ = os.Remove(opts.EnrollTokenPath)
			}
		}
		// --accept-new-host-key authorizes a one-time re-pin of the controller's
		// host key: on the first attempt that gets to see one. An attempt that
		// never reached the controller does not use it up. Clearing it afterwards
		// means every later reconnect uses strict pinning, so a MITM who shows up
		// at some future reconnect cannot silently swap the controller key —
		// re-trusting a changed key then requires a fresh operator action.
		// (First-use TOFU pinning, when no pin exists yet, happens regardless of
		// this flag, so clearing it never blocks a legitimate initial enrollment.)
		if hostKeyAccepted.Load() {
			opts.AcceptNewHostKey = false
		}
		if ctx.Err() != nil {
			return nil
		}
		// Let requests of the ended session finish before the next one starts,
		// or a request the controller repeats there would run alongside its
		// first try. One that does not stop must not keep the agent offline.
		if !errors.Is(err, errReverseRPCStuck) && !server.activity.wait(reverseRPCDrainTimeout) {
			fmt.Fprintln(opts.Log, "fleet-agent: reconnecting while requests of the previous session are still running")
		}

		delay := retry.next(authenticated, err, lasted)
		attempts.ended(authenticated, err, lasted, delay)
		if err := wait(ctx, delay); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// reconnectLogRepeat is how long an identical failure stays quiet after it
// was last logged, so a long outage costs a line every few minutes rather
// than one per attempt.
const reconnectLogRepeat = 5 * time.Minute

// reconnectLog tells the operator why a reverse agent is not connected: each
// failed attempt with its reason and the next retry delay, identical repeats
// rate-limited, and the recovery once a session is up again. It is used only
// by the RunReverse loop's goroutine.
type reconnectLog struct {
	out        io.Writer
	controller string
	now        func() time.Time
	every      time.Duration
	seen       map[string]*reconnectLogEntry // by failure kind (see logKey)
	failures   int                           // failed attempts since the last session
	closed     reconnectLogEntry             // the last "session ended" line
}

type reconnectLogEntry struct {
	loggedAt   time.Time
	suppressed int
}

func newReconnectLog(out io.Writer, controller string) *reconnectLog {
	return &reconnectLog{out: out, controller: controller, now: time.Now, every: reconnectLogRepeat,
		seen: make(map[string]*reconnectLogEntry)}
}

// ended records how an attempt finished, and for a session how long it lasted.
// A session that ended without an error is a normal disconnect, reported on its
// own terms: a controller that keeps ending sessions right after accepting them
// must not go unnoticed.
func (l *reconnectLog) ended(authenticated bool, err error, lasted, delay time.Duration) {
	if err == nil {
		now := l.now()
		if !l.closed.loggedAt.IsZero() && now.Sub(l.closed.loggedAt) < l.every {
			l.closed.suppressed++
			return
		}
		line := fmt.Sprintf("fleet-agent: the controller ended the session after %s; reconnecting in %s", lasted.Round(10*time.Millisecond), delay.Round(10*time.Millisecond))
		if l.closed.suppressed > 0 {
			line += fmt.Sprintf(" (repeated %d more times since last logged)", l.closed.suppressed)
		}
		if lasted < shortSession {
			line += "; if this goes on, look for another agent with the same host key and server name"
		}
		fmt.Fprintln(l.out, line)
		l.closed = reconnectLogEntry{loggedAt: now}
		return
	}
	l.failures++
	var reason string
	switch {
	case authenticated:
		reason = fmt.Sprintf("reverse session failed: %v", err)
	case strings.Contains(err.Error(), "unable to authenticate"):
		reason = fmt.Sprintf("controller rejected this agent (check --server-name; an agent that is not enrolled needs a fresh enrollment token): %v", err)
	default:
		reason = fmt.Sprintf("connection attempt failed: %v", err)
	}
	key := logKey(reason)
	now := l.now()
	entry := l.seen[key]
	if entry != nil && now.Sub(entry.loggedAt) < l.every {
		entry.suppressed++
		return
	}
	line := fmt.Sprintf("fleet-agent: %s; retrying in %s", reason, delay.Round(10*time.Millisecond))
	if entry != nil && entry.suppressed > 0 {
		line += fmt.Sprintf(" (repeated %d more times since last logged)", entry.suppressed)
	}
	fmt.Fprintln(l.out, line)
	if entry == nil {
		if len(l.seen) >= 32 {
			clear(l.seen) // many distinct failures: forget old ones rather than grow
		}
		entry = &reconnectLogEntry{}
		l.seen[key] = entry
	}
	entry.loggedAt, entry.suppressed = now, 0
}

// connected records that a session is up; after failures it says so.
func (l *reconnectLog) connected() {
	if l.failures > 0 {
		fmt.Fprintf(l.out, "fleet-agent: connected to controller %s after %d failed attempts\n", l.controller, l.failures)
	}
	l.failures = 0
	clear(l.seen)
}

// logKey groups failures that differ only in numbers, such as the local
// port of each attempt in a timeout message, so they are rate-limited as one.
func logKey(reason string) string {
	var b strings.Builder
	digits := false
	for _, r := range reason {
		if r >= '0' && r <= '9' {
			if !digits {
				b.WriteByte('#')
			}
			digits = true
			continue
		}
		digits = false
		b.WriteRune(r)
	}
	return b.String()
}

// reconnectBackoff decides how long the reverse agent waits before its next
// connection attempt.
type reconnectBackoff struct {
	min, max, current time.Duration
	// short counts the sessions in a row that ended cleanly within shortSession.
	short  int
	jitter func(time.Duration) time.Duration
}

func newReconnectBackoff(minDelay, maxDelay time.Duration) *reconnectBackoff {
	return &reconnectBackoff{min: minDelay, max: maxDelay, current: minDelay, jitter: reconnectJitter}
}

// shortSession is how long a session must last to count as a healthy one.
const shortSession = 10 * time.Second

// next returns the delay before the next attempt, given how the last one ended
// and, for a session, how long it lasted.
//
// A session that authenticated and later ended cleanly — the usual picture of
// a controller restart — proves the controller was reachable, so the delay
// starts over from the minimum. The reset used to happen only after the wait
// had already been taken from the old value, so after any earlier outage the
// agent sat out the leftover backoff (up to --retry-max, 30 s by default)
// before reconnecting to a controller that was back within a second. Failed
// attempts keep doubling the delay up to the maximum as before. So do sessions
// that end within shortSession one after the other, without an error: two agents
// that share a host key and server name end each other's session, and used to do
// so about once a second for as long as both ran.
//
// Every delay is jittered by ±20% so a fleet of agents that lost the same
// controller at the same moment does not come back in lockstep.
func (b *reconnectBackoff) next(authenticated bool, err error, lasted time.Duration) time.Duration {
	clean := authenticated && err == nil
	if !clean || lasted >= shortSession {
		b.short = 0
	}
	if clean && b.short == 0 {
		b.current = b.min
	}
	wait := b.current
	if clean && lasted < shortSession {
		b.short++
	}
	if err != nil || b.short > 0 {
		b.current = nextBackoff(b.current, b.max)
	}
	if b.jitter != nil {
		wait = b.jitter(wait)
	}
	return wait
}

// reconnectJitter spreads d uniformly over [0.8d, 1.2d].
var reconnectJitter = func(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	// #nosec G404 -- jitter only de-synchronises reconnect timing; it guards nothing.
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

func runReverseSession(ctx context.Context, opts ReverseOptions, server Server, connected *atomic.Bool, onConnected func()) (bool, error) {
	signer, err := fleetcrypto.EnsureEd25519Signer(server.HostKeyPath)
	if err != nil {
		return false, err
	}

	hostKeyCallback, err := verifiedControllerHostKeyCallback(opts.KnownHostsPath, opts.ControllerFingerprint, opts.AcceptNewHostKey)
	if err != nil {
		return false, err
	}

	config := &ssh.ClientConfig{
		Config: ssh.Config{
			Ciphers:      transport.SupportedCiphers(),
			KeyExchanges: transport.SupportedKEX(),
			MACs:         transport.SupportedMACs(),
		},
		User: reverseAuthUser(opts.ServerName, opts.EnrollToken),
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			err := hostKeyCallback(hostname, remote, key)
			if err == nil && opts.onHostKeyAccepted != nil {
				opts.onHostKeyAccepted()
			}
			return err
		},
		HostKeyAlgorithms: transport.SupportedHostKeyAlgos(),
		Timeout:           10 * time.Second,
	}

	var rawConn net.Conn
	if opts.NetworkDialContext != nil {
		rawConn, err = opts.NetworkDialContext(ctx, "tcp", opts.ControllerAddress)
	} else {
		rawConn, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", opts.ControllerAddress)
	}
	if err != nil {
		return false, fmt.Errorf("dial controller %s: %w", opts.ControllerAddress, err)
	}
	defer rawConn.Close()

	handshakeDeadline := time.Now().Add(config.Timeout)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(handshakeDeadline) {
		handshakeDeadline = deadline
	}
	if err := rawConn.SetDeadline(handshakeDeadline); err != nil {
		return false, fmt.Errorf("set reverse ssh handshake deadline: %w", err)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, opts.ControllerAddress, config)
	if err != nil {
		return false, fmt.Errorf("establish reverse ssh connection to controller %s: %w", opts.ControllerAddress, err)
	}
	if err := rawConn.SetDeadline(time.Time{}); err != nil {
		_ = sshConn.Close()
		return true, fmt.Errorf("clear reverse ssh handshake deadline: %w", err)
	}
	if opts.EnrollTokenPath != "" && opts.EnrollToken != "" {
		// The controller has accepted the token, so the file is worthless now,
		// also to this agent: a controller that knows its key ignores the token.
		if err := os.Remove(opts.EnrollTokenPath); err != nil && !os.IsNotExist(err) && opts.Log != nil {
			fmt.Fprintf(opts.Log, "fleet-agent: warning: could not remove the used enrollment token file: %v; remove it by hand\n", err)
		}
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer client.Close()
	// Probe the controller so a connection whose far end vanished without a
	// FIN (controller host lost, NAT state dropped) is torn down within about a
	// minute and the agent reconnects, instead of waiting on it indefinitely.
	// Every controller answers the probe, older ones included.
	stopKeepalive := transport.StartKeepalive(client, reverseKeepaliveInterval, reverseKeepaliveMaxMissed, nil)
	defer stopKeepalive()

	// Accept extra fleet-rpc channels the controller opens back to us before
	// opening our own, so none is missed in between.
	//
	// SSH channels can be opened from either end. A reverse agent used to open
	// exactly one and serve only that, so every RPC the controller made — every
	// chunk of a file transfer included — had to queue behind one serialised
	// channel. Serving inbound channels lets a reverse transfer use as many
	// streams as a direct-mode one. Rejecting them, as an older agent does,
	// simply leaves the controller on the single-channel path.
	inbound := client.HandleChannelOpen(transport.RPCChannelType)
	go serveReverseInboundChannels(inbound, server)
	if !slices.Contains(server.WithheldCapabilities, proto.CapabilityExecStream) {
		go serveReverseExecChannels(client.HandleChannelOpen(transport.ExecChannelType), server)
	}

	channel, requests, err := client.OpenChannel(transport.RPCChannelType, nil)
	if err != nil {
		return true, fmt.Errorf("open %s channel: %w", transport.RPCChannelType, err)
	}
	go ssh.DiscardRequests(requests)

	server.Mode = transport.ModeReverse
	server.MetricsCollector = server.metricsCollector() // one per connection: see systemMetricsCollector
	if connected != nil {
		connected.Store(true)
		defer connected.Store(false)
	}
	if onConnected != nil {
		onConnected()
	}
	done := make(chan error, 1)
	go func() {
		// A handler panic must end only this session; the reconnect loop then
		// replaces it. done is still signalled, or this function would wait
		// forever and leave the agent running but disconnected.
		var err error
		defer func() { done <- err }()
		defer guardPanicThen("reverse rpc channel", func() { err = errReverseRPCPanic })
		server.serveRPC(channel)
	}()

	// The session also ends when the SSH connection itself dies (keepalive
	// failure, the controller closing it). serveRPC normally notices that
	// too, but not while a handler that ignores cancellation is still
	// running, and waiting on it here used to leave the agent disconnected
	// for good. The handler is left to finish on its own.
	connGone := make(chan struct{})
	go func() {
		_ = client.Wait()
		close(connGone)
	}()

	select {
	case <-ctx.Done():
		_ = client.Close()
		waitReverseRPC(done)
		return true, nil
	case err := <-done:
		return true, err
	case <-connGone:
		select {
		case err := <-done:
			return true, err
		case <-time.After(reverseRPCDrainTimeout):
			return true, errReverseRPCStuck
		}
	}
}

// reverseRPCDrainTimeout is how long a session that has lost its connection
// waits for the RPC loop to finish before reconnecting regardless.
var reverseRPCDrainTimeout = 2 * time.Second

// errReverseRPCStuck ends a reverse session whose connection died while an
// RPC handler was still running.
var errReverseRPCStuck = errors.New("controller connection closed while an RPC handler was still running")

// waitReverseRPC waits a bounded time for the RPC loop after the connection
// was closed on purpose.
func waitReverseRPC(done <-chan error) {
	select {
	case <-done:
	case <-time.After(reverseRPCDrainTimeout):
	}
}

// errReverseRPCPanic ends a reverse session whose RPC handler panicked. The
// panic itself is in the agent's log.
var errReverseRPCPanic = errors.New("rpc handler panicked; see the agent log")

// verifiedControllerHostKeyCallback preserves strict reconnects to an existing
// pin, but refuses to create a first pin unless the presented controller key
// matches an out-of-band fingerprint provisioned by the controller. This closes
// the reverse enrollment MITM window that plain TOFU leaves open.
func verifiedControllerHostKeyCallback(path, expectedFingerprint string, forceReplace bool) (ssh.HostKeyCallback, error) {
	tofu, err := transport.NewTOFUHostKeyCallback(path, forceReplace, &transport.HostKeyState{})
	if err != nil {
		return nil, err
	}
	known, err := fsx.Patiently(func() (ssh.HostKeyCallback, error) { return knownhosts.New(path) })
	if err != nil {
		return nil, fmt.Errorf("load controller known_hosts %s: %w", path, err)
	}
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := known(hostname, remote, key)
		if err == nil {
			return tofu(hostname, remote, key)
		}
		var keyErr *knownhosts.KeyError
		if !errors.As(err, &keyErr) {
			return tofu(hostname, remote, key)
		}
		if len(keyErr.Want) != 0 {
			// Existing-key mismatch is handled by the normal strict/explicit-repin
			// callback so its established behavior is preserved; a rejection
			// names both keys so the operator can tell what changed.
			if err := tofu(hostname, remote, key); err != nil {
				pinned := make([]string, 0, len(keyErr.Want))
				for _, want := range keyErr.Want {
					pinned = append(pinned, ssh.FingerprintSHA256(want.Key))
				}
				keys := fmt.Sprintf("expected %s, presented %s", strings.Join(pinned, " or "), ssh.FingerprintSHA256(key))
				var mismatch *transport.HostKeyMismatchError
				if errors.As(err, &mismatch) {
					// Its own text names the controller's command for re-pinning
					// an agent, which does not change this agent's pin.
					return fmt.Errorf("the host key of controller %s changed (possible MITM): %s; after verifying the new key out of band, restart this agent once with --accept-new-host-key", hostname, keys)
				}
				return fmt.Errorf("%w: %s", err, keys)
			}
			return nil
		}
		if expectedFingerprint == "" {
			return fmt.Errorf("controller %s is not pinned; --controller-fingerprint is required for first enrollment", hostname)
		}
		presented := ssh.FingerprintSHA256(key)
		if subtle.ConstantTimeCompare([]byte(presented), []byte(expectedFingerprint)) != 1 {
			return fmt.Errorf("controller fingerprint mismatch for %s: expected %s, presented %s", hostname, expectedFingerprint, presented)
		}
		return tofu(hostname, remote, key)
	}, nil
}

// maxReverseInboundChannels caps how many controller-opened fleet-rpc channels a
// reverse agent will serve at once. The controller is authenticated and pinned,
// so this is a resource guard rather than a trust boundary — it keeps a buggy or
// runaway controller from spawning unbounded goroutines on the agent. It sits
// comfortably above any transfer's stream count.
const maxReverseInboundChannels = 32

// serveReverseInboundChannels serves fleet-rpc channels opened by the controller
// over an established reverse connection. It returns when the channel-open feed
// closes, which happens when the connection goes away.
func serveReverseInboundChannels(inbound <-chan ssh.NewChannel, server Server) {
	if inbound == nil {
		return // another handler is already registered for this type
	}
	slots := server.inboundSlots
	if slots == nil {
		slots = make(chan struct{}, maxReverseInboundChannels)
	}
	for newChannel := range inbound {
		select {
		case slots <- struct{}{}:
		default:
			_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			<-slots
			continue
		}
		go ssh.DiscardRequests(requests)
		go func() {
			defer func() { <-slots }()
			defer guardPanic("reverse inbound rpc channel")
			server.serveRPC(channel)
		}()
	}
}

// serveReverseExecChannels is serveReverseInboundChannels for streamed
// commands. They have their own slots: they last as long as their commands and
// must not keep the controller's calls out.
func serveReverseExecChannels(inbound <-chan ssh.NewChannel, server Server) {
	slots := make(chan struct{}, maxReverseInboundChannels)
	for newChannel := range inbound {
		select {
		case slots <- struct{}{}:
		default:
			_ = newChannel.Reject(ssh.ResourceShortage, "too many concurrent channels")
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer guardPanic("reverse exec channel")
			server.serveExecStream(newChannel, false, nil)
		}()
	}
}

// Keepalive settings for the agent's connection to the controller; variables so
// tests can shorten them.
var (
	reverseKeepaliveInterval  = transport.DefaultKeepaliveInterval
	reverseKeepaliveMaxMissed = transport.DefaultKeepaliveMaxMissed
)

func waitForReconnect(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// startOfflineMetrics queues one local metrics snapshot per interval for as
// long as the agent has no live session with the controller, so the history the
// controller replays later has the configured resolution.
//
// Snapshots used to be taken inside the reconnect wait: one on every attempt,
// plus one per interval during the wait. With the default --retry-max (30 s)
// shorter than --offline-metrics-interval (1 m) every wait ended before its
// ticker fired, so the queue grew at one snapshot per attempt — twice the
// configured rate, and faster still with shorter retry settings. A steady
// ticker decouples the two.
//
// report is called with every failure to take or queue a snapshot.
func startOfflineMetrics(ctx context.Context, interval time.Duration, collector MetricsCollector, queue MetricsQueue, connected *atomic.Bool, report func(error)) (stop func()) {
	if interval <= 0 || collector == nil || queue == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		queueOfflineMetrics(ctx, ticker.C, collector, queue, connected, report)
	}()
	return func() {
		cancel()
		<-done
	}
}

// queueOfflineMetrics queues a snapshot for every tick without a session, until
// ctx ends.
func queueOfflineMetrics(ctx context.Context, ticks <-chan time.Time, collector MetricsCollector, queue MetricsQueue, connected *atomic.Bool, report func(error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if connected != nil && connected.Load() {
				continue
			}
			if err := collectOfflineMetric(ctx, collector, queue); err != nil && ctx.Err() == nil {
				report(err)
			}
		}
	}
}

func collectOfflineMetric(ctx context.Context, collector MetricsCollector, queue MetricsQueue) error {
	snapshot, err := collector.Collect(ctx)
	if err != nil {
		return fmt.Errorf("collect metrics: %w", err)
	}
	return queue.Enqueue(snapshot)
}

// offlineMetricsFailureLog logs failures to keep offline metrics to out, a
// repeated one only every reconnectLogRepeat.
func offlineMetricsFailureLog(out io.Writer) func(error) {
	var last string
	var loggedAt time.Time
	return func(err error) {
		if key := logKey(err.Error()); key != last || time.Since(loggedAt) >= reconnectLogRepeat {
			last, loggedAt = key, time.Now()
			fmt.Fprintf(out, "fleet-agent: metrics are not being kept while the controller is unreachable: %v\n", err)
		}
	}
}

func nextBackoff(current, maxDelay time.Duration) time.Duration {
	if current <= 0 {
		return time.Second
	}
	next := current * 2
	if next > maxDelay {
		return maxDelay
	}
	return next
}
