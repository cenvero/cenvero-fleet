// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/cenvero/fleet/internal/tunnels"
	"github.com/spf13/cobra"
)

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
			spec, err := tunnels.ParseSpec(args[1])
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
			if tok != nil && (len(tok.Servers) > 0 || len(tok.Groups) > 0) && !tunnels.IsLoopback(spec.Host) {
				return fmt.Errorf("denied: a server-scoped token may only tunnel to a loopback target on the server (got %q); forwarding to arbitrary hosts is out of scope in RBAC v1", spec.Host)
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

			localAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(spec.LocalPort))
			listener, err := net.Listen("tcp", localAddr)
			if err != nil {
				return fmt.Errorf("listen on %s: %w", localAddr, err)
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// A second Ctrl-C ends fleet at once.
			context.AfterFunc(ctx, stop)

			out := cmd.OutOrStdout()
			target := net.JoinHostPort(spec.Host, strconv.Itoa(spec.Port))
			fmt.Fprintf(out, "forwarding %s -> %s -> %s (Ctrl-C to stop)\n", localAddr, serverName, target)

			return tunnels.Forward(ctx, listener, dialer, target, out)
		},
	}
	return cmd
}
