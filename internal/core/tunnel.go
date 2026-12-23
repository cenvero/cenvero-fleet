// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"fmt"
	"net"
	"sync"

	"github.com/cenvero/fleet/internal/transport"
)

// TunnelDialer is a live connection to a server's agent that can open TCP
// connections FROM the server to an arbitrary host:port (SSH direct-tcpip).
//
// It is produced by App.OpenTunnelDialer and MUST be closed by the caller when
// the tunnel is torn down: Close releases the underlying *ssh.Client (and the
// agent RPC channel) created for the tunnel.
//
// Opening a tunnel and the first connection to each target are written to the
// audit log, attributed like any other App action, before they happen; a
// tunnel or target that cannot be audited is refused.
type TunnelDialer struct {
	session *transport.Session
	app     *App
	server  string
	done    chan struct{}

	mu      sync.Mutex
	audited map[string]bool // targets whose first connection was audited
}

// maxAuditedTunnelTargets bounds the per-tunnel memory of audited targets;
// past it each new target is audited on every connection.
const maxAuditedTunnelTargets = 1024

// Dial opens a TCP connection from the server to addr (host:port). The bytes
// travel: caller -> controller -> [SSH] -> server -> target. This is the SSH
// "direct-tcpip" forwarding primitive: the server, not the controller, makes
// the outbound connection, so it reaches hosts that are only routable from the
// server's network (e.g. a private database at 10.0.0.2:5432).
func (d *TunnelDialer) Dial(network, addr string) (net.Conn, error) {
	if d == nil || d.session == nil || d.session.Client == nil {
		return nil, fmt.Errorf("tunnel dialer is not open")
	}
	if err := d.auditTarget(network, addr); err != nil {
		return nil, err
	}
	return d.session.Client.Dial(network, addr)
}

// auditTarget records the first connection to addr through this tunnel.
// Later connections to the same target (a client opening many) are not
// recorded again.
func (d *TunnelDialer) auditTarget(network, addr string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.audited[addr] {
		return nil
	}
	if err := d.app.Audit("tunnel.connect", d.server, fmt.Sprintf("network=%s target=%s", network, addr)); err != nil {
		return fmt.Errorf("refusing tunnel connection to %s: could not write the audit log: %w", addr, err)
	}
	if d.audited == nil {
		d.audited = map[string]bool{}
	}
	if len(d.audited) < maxAuditedTunnelTargets {
		d.audited[addr] = true
	}
	return nil
}

// Done is closed when the SSH connection behind the tunnel has ended.
func (d *TunnelDialer) Done() <-chan struct{} { return d.done }

// Close tears down the SSH client backing the tunnel.
func (d *TunnelDialer) Close() error {
	if d == nil || d.session == nil {
		return nil
	}
	return d.session.Close()
}

// OpenTunnelDialer opens a dedicated direct-mode SSH session to serverName and
// returns a TunnelDialer that forwards new TCP connections from the server.
//
// Only direct mode is supported: the controller holds a live *ssh.Client to the
// agent and can use SSH direct-tcpip. Reverse-mode agents dial the controller
// and are multiplexed through the reverse hub's control socket, which does not
// hand a raw *ssh.Client to the CLI process, so direct-tcpip is not available
// there.
func (a *App) OpenTunnelDialer(ctx context.Context, serverName string) (*TunnelDialer, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return nil, err
	}
	if server.Mode != transport.ModeDirect {
		return nil, fmt.Errorf("tunnel requires a direct-mode server; %q is in %s mode", serverName, server.Mode)
	}
	// ctx bounds the connection setup only; the tunnel outlives it.
	ctx, cancel := context.WithTimeout(ctx, pooledDialHelloTimeoutCap)
	defer cancel()
	session, _, err := a.openDirectSessionContext(ctx, server, false)
	if err != nil {
		return nil, err
	}
	// Nothing has been forwarded yet: record the tunnel before handing it out.
	if err := a.Audit("tunnel.open", serverName, ""); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("refusing to open a tunnel to %s: could not write the audit log: %w", serverName, err)
	}
	d := &TunnelDialer{session: session, app: a, server: serverName, done: make(chan struct{})}
	go func() {
		defer close(d.done)
		_ = session.Client.Wait()
	}()
	return d, nil
}
