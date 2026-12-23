// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/spf13/cobra"
)

// tunnelSpec is a parsed `local:host:port` (or `local:port`) forwarding rule.
type tunnelSpec struct {
	localPort  int
	targetHost string
	targetPort int
}

// parseTunnelSpec parses the forwarding argument into a tunnelSpec.
//
// Two forms are accepted:
//
//	<localPort>:<targetHost>:<targetPort>   forward to targetHost reachable BY
//	                                         the server (e.g. 15432:10.0.0.2:5432
//	                                         or 15432:[fd00::2]:5432)
//	<localPort>:<targetPort>                shorthand: targetHost = localhost on
//	                                         the server (e.g. 15432:5432)
//
// localPort binds on the controller's loopback only; targetHost:targetPort is
// dialed FROM the server.
func parseTunnelSpec(spec string) (tunnelSpec, error) {
	invalid := func(reason string) (tunnelSpec, error) {
		return tunnelSpec{}, fmt.Errorf("invalid forward spec %q: %s", spec, reason)
	}
	local, target, ok := strings.Cut(spec, ":")
	if !ok {
		return invalid("expected <localPort>:<targetHost>:<targetPort> or <localPort>:<targetPort>")
	}
	host, port := "localhost", target
	if strings.Contains(target, ":") {
		var err error
		if host, port, err = net.SplitHostPort(target); err != nil {
			return invalid("expected <localPort>:<targetHost>:<targetPort>, with an IPv6 target in brackets, e.g. 15432:[fd00::2]:5432")
		}
		if host = strings.TrimSpace(host); host == "" {
			return tunnelSpec{}, fmt.Errorf("target host is empty in %q", spec)
		}
	}
	localPort, err := parsePort(local, "local port")
	if err != nil {
		return tunnelSpec{}, err
	}
	targetPort, err := parsePort(port, "target port")
	if err != nil {
		return tunnelSpec{}, err
	}
	return tunnelSpec{localPort: localPort, targetHost: host, targetPort: targetPort}, nil
}

// isLoopbackTunnelTarget reports whether host names the server's own loopback —
// the only target a SERVER-SCOPED token may forward to (a `<localPort>:<port>`
// shorthand resolves to "localhost", and an explicit 127.0.0.1/::1 is equivalent).
// A bare hostname like "localhost" is matched by name; an IP is matched by
// net.IP.IsLoopback so 127.0.0.0/8 and ::1 are all covered. Anything else (a
// routable IP or another hostname) is out of scope.
func isLoopbackTunnelTarget(host string) bool {
	h := strings.TrimSpace(host)
	h = strings.Trim(h, "[]") // tolerate a bracketed IPv6 literal
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func parsePort(s, label string) (int, error) {
	s = strings.TrimSpace(s)
	p, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: not a number", label, s)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("invalid %s %d: must be between 1 and 65535", label, p)
	}
	return p, nil
}

func newTunnelCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tunnel <server> <localPort>:<targetHost>:<targetPort>",
		Short: "Forward a local port to a host:port reachable by the server",
		Long: "Open a TCP tunnel that forwards a local loopback port to a host:port that is\n" +
			"reachable BY THE SERVER, using SSH direct-tcpip over the agent transport. The\n" +
			"server (not your controller) makes the outbound connection, so you can reach\n" +
			"hosts that only the server can route to — a private database, an internal\n" +
			"admin port, another host on the server's VPC.\n\n" +
			"The local port binds 127.0.0.1 only. Multiple concurrent connections are\n" +
			"supported. Press Ctrl-C to stop; in-flight connections are closed.\n\n" +
			"Spec forms:\n" +
			"  <localPort>:<targetHost>:<targetPort>   forward to targetHost from the server\n" +
			"  <localPort>:<targetPort>                shorthand for targetHost = localhost\n" +
			"  An IPv6 targetHost goes in brackets: 15432:[fd00::2]:5432\n\n" +
			"Examples:\n" +
			"  fleet tunnel web-01 15432:10.0.0.2:5432   # reach a private DB via web-01\n" +
			"  fleet tunnel web-01 8080:80               # reach web-01's own localhost:80",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			serverName := args[0]
			spec, err := parseTunnelSpec(args[1])
			if err != nil {
				return err
			}

			// FL-030 tunnel-target scoping: enforceToken (PersistentPreRunE) already
			// scope-checks the SERVER (args[0]), but the dialed targetHost:targetPort is
			// dialed FROM that server and was never checked — a SERVER-SCOPED token could
			// forward to ANY host the jump server routes to (an internal DB,
			// 169.254.169.254, another VPC host). Confine a server-scoped token to a
			// LOOPBACK target on the server itself (the legit localhost-forward use). An
			// unscoped/command-only token is unaffected.
			tok, terr := currentVerifiedToken(cmd, *configDir)
			if terr != nil {
				return terr
			}
			if tok != nil && (len(tok.Servers) > 0 || len(tok.Groups) > 0) && !isLoopbackTunnelTarget(spec.targetHost) {
				return fmt.Errorf("denied: a server-scoped token may only tunnel to a loopback target on the server (got %q); forwarding to arbitrary hosts is out of scope in RBAC v1", spec.targetHost)
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			dialer, err := app.OpenTunnelDialer(cmd.Context(), serverName)
			if err != nil {
				return err
			}
			defer dialer.Close()

			localAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(spec.localPort))
			listener, err := net.Listen("tcp", localAddr)
			if err != nil {
				return fmt.Errorf("listen on %s: %w", localAddr, err)
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// A second Ctrl-C ends fleet at once.
			context.AfterFunc(ctx, stop)

			out := cmd.OutOrStdout()
			target := net.JoinHostPort(spec.targetHost, strconv.Itoa(spec.targetPort))
			fmt.Fprintf(out, "forwarding %s -> %s -> %s (Ctrl-C to stop)\n", localAddr, serverName, target)

			return runTunnel(ctx, listener, dialer, target, out)
		},
	}
	return cmd
}

// tunnelDialer is the part of core.TunnelDialer runTunnel uses.
type tunnelDialer interface {
	Dial(network, addr string) (net.Conn, error)
	Done() <-chan struct{} // closed when the connection to the server ended
	Close() error
}

// errTunnelLost ends a tunnel whose connection to the server is gone.
var errTunnelLost = errors.New("the connection to the server was lost; the tunnel is closed")

// runTunnel accepts local connections on listener and proxies each to target,
// dialed FROM the server through dialer. It blocks until ctx is cancelled
// (Ctrl-C), when it returns nil, or until the connection to the server is
// lost. Either way the listener, the dialer and all in-flight connections are
// closed: a dead tunnel does not keep the local port, and a connection still
// being opened through a stalled session does not hold up the exit.
func runTunnel(ctx context.Context, listener net.Listener, dialer tunnelDialer, target string, out io.Writer) error {
	var (
		mu      sync.Mutex // guards stopped, conns and out
		stopped bool
		conns   = map[net.Conn]struct{}{} // in-flight local connections
		wg      sync.WaitGroup
	)
	report := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			fmt.Fprintf(out, format+"\n", args...)
		}
	}

	returned := make(chan struct{})
	defer close(returned)
	go func() {
		select {
		case <-ctx.Done():
		case <-dialer.Done():
		case <-returned:
		}
		mu.Lock()
		stopped = true
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		_ = listener.Close()
		_ = dialer.Close()
	}()

	for {
		local, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			break
		}
		if err != nil {
			// A passing problem, such as too many open files: the tunnel stays
			// up, but does not spin on it.
			report("accept error: %v", err)
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
			}
			continue
		}

		// A connection accepted after the sweep above would never be closed.
		mu.Lock()
		if stopped {
			mu.Unlock()
			_ = local.Close()
			break
		}
		conns[local] = struct{}{}
		mu.Unlock()

		wg.Go(func() {
			defer func() {
				mu.Lock()
				delete(conns, local)
				mu.Unlock()
				_ = local.Close()
			}()
			remote, err := dialer.Dial("tcp", target)
			if err != nil {
				report("dial %s from server failed: %v", target, err)
				return
			}
			transport.Pipe(remote, local, nil)
		})
	}

	wg.Wait()
	if ctx.Err() == nil {
		return errTunnelLost
	}
	fmt.Fprintln(out, "tunnel stopped")
	return nil
}
