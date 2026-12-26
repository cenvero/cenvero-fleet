// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/execwire"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// StreamExec runs one command on a server with its input and output streamed:
// binary-safe, without a size or time limit, ended when ctx ends. It returns
// the command's exit code (128+N if signal N killed it).
//
// Like every call it goes through the daemon's warm connection when a daemon
// runs, and only so for a reverse-mode server. The caller has already decided
// that the command may run. When err says RequestNotSent, it did not.
// connectTimeout bounds setting up a connection to the server, if that is
// needed (0: 45 seconds).
func (a *App) StreamExec(ctx context.Context, serverName string, spec transport.ExecStreamSpec, connectTimeout time.Duration, stdio transport.ExecStdio) (int, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return 0, transport.NotSent(err)
	}
	server.Mode = a.resolvedServerMode(server)
	var code int
	switch server.Mode {
	case transport.ModeDirect:
		handled := false
		if code, handled, err = a.streamExecRelayed(ctx, server, spec, connectTimeout, stdio); !handled {
			code, err = a.streamExecDirect(ctx, server, spec, connectTimeout, stdio)
		}
	case transport.ModeReverse:
		if a.ReverseExecStream != nil {
			code, err = a.ReverseExecStream(ctx, server.Name, spec, stdio)
		} else {
			code, err = a.streamExecControl(ctx, server, nil, spec, 0, stdio)
		}
	default:
		return 0, transport.NotSent(fmt.Errorf("transport mode %q is not implemented for live actions", server.Mode))
	}
	if errors.Is(err, transport.ErrExecStreamUnsupported) {
		err = &AgentTooOldError{Server: server.Name, Needs: "streamed commands, which Ansible playbooks need"}
	}
	return code, err
}

// streamExecDirect runs spec over this process's own pooled connection.
func (a *App) streamExecDirect(ctx context.Context, server ServerRecord, spec transport.ExecStreamSpec, connectTimeout time.Duration, stdio transport.ExecStdio) (int, error) {
	for {
		a.retireIdleOldCredentials(server)
		l, pooled := a.sessions.acquireTargetContext(ctx, server)
		if !pooled {
			dialCtx, cancel := context.WithTimeout(ctx, cmp.Or(connectTimeout, pooledDialHelloTimeoutCap))
			var err error
			l, err = a.dialPooledContext(dialCtx, server)
			cancel()
			if err != nil {
				return 0, transport.NotSent(err)
			}
		}
		hold := l.holdConnection()
		code, err := hold.run(ctx, spec, stdio)
		// Opening the channel failed although the connection looked alive, and
		// nothing ran: the connection is dead, so try once on a new one.
		dead := err != nil && transport.RequestNotSent(err) && ctx.Err() == nil && !isExecRefusal(err)
		hold.release(dead)
		if dead && pooled {
			continue
		}
		return code, err
	}
}

func isExecRefusal(err error) bool {
	var refused *transport.ExecRefusedError
	return errors.As(err, &refused)
}

// connHold keeps a pooled connection from being retired as idle while a
// command runs on it.
type connHold struct {
	conn  ssh.Conn
	pool  *sessionPool
	name  string
	entry *pooledServer
	owned *lease // a connection that is not pooled, closed at the end
}

// holdConnection turns a lease on an RPC channel into one on its connection
// only; the channel goes back to the pool.
func (l *lease) holdConnection() *connHold {
	h := &connHold{conn: l.sess.Conn, pool: l.pool, name: l.name, entry: l.entry}
	if l.sess.Client != nil {
		h.conn = l.sess.Client
	}
	if l.pool == nil || l.entry == nil {
		h.owned = l
		return h
	}
	h.pool.mu.Lock()
	h.entry.holds++
	h.pool.mu.Unlock()
	l.release()
	return h
}

func (h *connHold) release(dead bool) {
	if h.owned != nil {
		h.owned.release()
		return
	}
	h.pool.mu.Lock()
	h.entry.holds--
	h.entry.lastUsed = wallNow()
	h.pool.mu.Unlock()
	if dead {
		h.pool.retire(h.name, h.entry)
	}
}

// run runs spec on the held connection, through the shell channel if the agent
// is from before the exec channel. That is remembered for the connection.
func (h *connHold) run(ctx context.Context, spec transport.ExecStreamSpec, stdio transport.ExecStdio) (int, error) {
	if h.owned != nil || !h.entry.legacyExec.Load() {
		code, err := transport.RunExecStream(ctx, h.conn, spec, stdio)
		if !errors.Is(err, transport.ErrExecStreamUnsupported) {
			return code, err
		}
		if h.owned == nil {
			h.entry.legacyExec.Store(true)
		}
	}
	return transport.RunLegacyExecStream(ctx, h.conn, spec, stdio)
}

// StreamExec runs spec on a connected reverse-mode agent.
func (h *ReverseHub) StreamExec(ctx context.Context, server string, spec transport.ExecStreamSpec, stdio transport.ExecStdio) (int, error) {
	h.mu.RLock()
	current := h.sessions[server]
	h.mu.RUnlock()
	if current == nil || current.session == nil || current.conn == nil {
		return 0, transport.NotSent(fmt.Errorf("reverse session for %q is not connected", server))
	}
	code, err := transport.RunExecStream(ctx, current.conn, spec, stdio)
	if errors.Is(err, transport.ErrChannelOpenTimeout) {
		h.clearSession(server, err.Error(), current.session) // as in CallContext
	}
	return code, err
}

// maxDaemonExecStreams bounds the streamed commands a daemon relays at once.
// They have places of their own: they last as long as their commands and must
// not use up the ones for calls.
const maxDaemonExecStreams = 512

var daemonExecStreams = make(chan struct{}, maxDaemonExecStreams)

// serveExecStream answers an "exec.stream" request on the control socket: one
// response line as for any request, then execwire messages both ways. input is
// what the caller sends after the request.
func (h *ReverseHub) serveExecStream(ctx context.Context, conn net.Conn, input io.Reader, req reverseControlRequest) {
	if req.Exec == nil {
		_ = writeControlError(conn, "decode_error", "the request does not say what to run")
		return
	}
	select {
	case daemonExecStreams <- struct{}{}:
		defer func() { <-daemonExecStreams }()
	default:
		_ = writeControlBusy(conn, "fleet daemon runs too many commands; try again")
		return
	}
	run := func(ctx context.Context, stdio transport.ExecStdio) (int, error) {
		return h.StreamExec(ctx, req.Server, *req.Exec, stdio)
	}
	if req.Direct != nil {
		server, err := h.app.relayTarget(req.Server, req.Direct)
		if err != nil {
			_ = writeControlError(conn, "direct_target_mismatch", err.Error())
			return
		}
		run = func(ctx context.Context, stdio transport.ExecStdio) (int, error) {
			return h.app.streamExecDirect(ctx, server, *req.Exec, time.Duration(req.ConnectTimeoutMS)*time.Millisecond, stdio)
		}
	}
	_ = conn.SetDeadline(time.Time{})
	if writeControlResponse(conn, reverseControlResponse{}, nil) != nil {
		return
	}
	_, _ = ServeExecWire(ctx, input, conn, run)
}

// ServeExecWire is execwire.Serve for a command that StreamExec, or something
// like it, runs.
func ServeExecWire(ctx context.Context, r io.Reader, w io.Writer, run func(context.Context, transport.ExecStdio) (int, error)) (int, error) {
	return execwire.Serve(ctx, r, w, func(ctx context.Context, stdio execwire.Stdio) (int, error) {
		code, err := run(ctx, transport.ExecStdio(stdio))
		if err == nil {
			return code, nil
		}
		failure := &execwire.Error{Code: execwire.CodeLost, Message: err.Error()}
		var tooOld *AgentTooOldError
		switch {
		case errors.As(err, &tooOld), errors.Is(err, transport.ErrExecStreamUnsupported):
			failure.Code = execwire.CodeTooOld
		case isExecRefusal(err):
			failure.Code = execwire.CodeRefused
		case transport.RequestNotSent(err):
			failure.Code = execwire.CodeUnreachable
		}
		return 0, failure
	})
}

// streamExecRelayed hands a direct-mode command to a running daemon. handled is
// false when it did not take it, and nothing ran.
func (a *App) streamExecRelayed(ctx context.Context, server ServerRecord, spec transport.ExecStreamSpec, connectTimeout time.Duration, stdio transport.ExecStdio) (code int, handled bool, err error) {
	if !a.directRelayEnabled(server) || !a.directRelayReachable() {
		return 0, false, nil
	}
	target := a.directTargetFor(server)
	code, err = a.streamExecControl(ctx, server, &target, spec, connectTimeout, stdio)
	var unavailable *controlNotSentError
	var response *controlResponseError
	switch {
	case ctx.Err() != nil:
	case errors.As(err, &unavailable):
		a.directRelayFailed(err)
		return 0, false, nil
	case errors.As(err, &response):
		return 0, false, nil // it refused before doing anything
	}
	return code, true, err
}

// streamExecControl runs spec through the daemon's control socket: over its
// pooled connection when direct says to which target, else on the reverse-mode
// agent connected to it. A *controlNotSentError or *controlResponseError means
// that the daemon did not take it.
func (a *App) streamExecControl(ctx context.Context, server ServerRecord, direct *controlDirectTarget, spec transport.ExecStreamSpec, connectTimeout time.Duration, stdio transport.ExecStdio) (int, error) {
	session, conn, err := a.controlOpen(ctx, controlRequestSpec{
		kind: controlTypeExecStream, server: server.Name, direct: direct,
		requireCapability: controlCapExecStream, requireMutualAuth: true,
	})
	if err != nil {
		if errors.Is(err, errControlUnsupported) || errors.Is(err, errControlNotAuthenticated) {
			return 0, &controlNotSentError{err: fmt.Errorf("the running fleet daemon is from an older release; restart it with `fleet stop` and `fleet start` (%w)", err)}
		}
		return 0, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	req := reverseControlRequest{ClientProof: session.proof, Type: controlTypeExecStream, Server: server.Name, Direct: direct, Exec: &spec, ConnectTimeoutMS: connectTimeout.Milliseconds()}
	if err := writeControlMessage(conn, req, nil); err != nil {
		return 0, &controlNotSentError{err: err}
	}
	var resp reverseControlResponse
	decoder := json.NewDecoder(session.reader)
	if err := decoder.Decode(&resp); err != nil {
		return 0, &controlNotSentError{err: err} // the command starts after the answer
	}
	if resp.Error != nil {
		return 0, &controlResponseError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	_ = conn.SetDeadline(time.Time{})
	rest, err := afterJSONLine(decoder.Buffered(), session.reader)
	if err != nil {
		return 0, &controlNotSentError{err: err}
	}
	code, err := execwire.Run(rest, conn, execwire.Stdio(stdio))
	if err == nil {
		return code, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	var failure *execwire.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case execwire.CodeTooOld:
			return 0, transport.ErrExecStreamUnsupported
		case execwire.CodeRefused:
			return 0, &transport.ExecRefusedError{Message: failure.Message}
		case execwire.CodeUnreachable:
			return 0, transport.NotSent(errors.New(failure.Message))
		}
	}
	return 0, err
}

// afterJSONLine is what follows the newline after a JSON value whose decoder
// had read ahead buffered.
func afterJSONLine(buffered, rest io.Reader) (io.Reader, error) {
	r := io.MultiReader(buffered, rest)
	var newline [1]byte
	if _, err := io.ReadFull(r, newline[:]); err != nil {
		return nil, err
	}
	if newline[0] != '\n' {
		return nil, errors.New("unexpected data from the fleet daemon")
	}
	return r, nil
}

// ServerMode is the transport mode a server is reached with.
func (a *App) ServerMode(server ServerRecord) transport.Mode { return a.resolvedServerMode(server) }

// ExecStreamSupport says how well the agent on server can run playbooks:
// fully (""), or what is missing.
func ExecStreamSupport(server ServerRecord, mode transport.Mode) string {
	switch {
	case transport.CapabilitySupported(server.Capabilities, proto.CapabilityExecStream):
		return ""
	case strings.EqualFold(server.Observed.OS, "windows"):
		return "its agent is too old; update it with `fleet update apply --server " + server.Name + "`"
	case mode == transport.ModeReverse:
		return "its agent is too old for a reverse connection; update it with `fleet update apply --server " + server.Name + "`"
	}
	return ""
}
