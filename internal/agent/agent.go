// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
)

func DetectCapabilities() []string {
	caps := []string{
		"auth.keys.manage",
		"logs.read",
		"logs.stream",
		"metrics.collect",
		"updates.apply",
		"inventory.report",
		"file.transfer",
		"file.browse",
		// Tells the controller it may ship file chunks as raw binary frames
		// instead of base64 inside the JSON envelope. Controllers that don't
		// see this capability fall back to the original encoding.
		proto.CapabilityBinaryFrames,
		// Reverse connections accept extra fleet-rpc channels from the
		// controller, so reverse transfers are no longer single-streamed.
		proto.CapabilityReverseMultiplex,
		// Long-running RPCs can be cancelled by request ID without tearing down
		// the shared SSH connection or corrupting sibling channels.
		proto.CapabilityRequestCancel,
		// Offline metrics remain queued until the controller explicitly acks the
		// exact batch after durable controller-side persistence.
		proto.CapabilityMetricsPeekAck,
		// shell.exec honours ExecPayload.Env (e.g. --secret values reach the
		// whole command via the process environment, not the command line).
		proto.CapabilityExecEnv,
		proto.CapabilityExecInput,
		proto.CapabilityExecStream,
	}
	// The controller may add its hybrid post-quantum key to this agent's
	// authorized keys only when this build can actually read that key type.
	if fleetcrypto.PostQuantumSignaturesAvailable() {
		caps = append(caps, proto.CapabilityAuthMLDSA44Ed25519)
	}
	caps = append(caps, fileCapabilities()...)
	switch runtime.GOOS {
	case "linux":
		caps = append(caps, "service.manage", "firewall.manage", "port.manage")
	}
	return caps
}

func Hello(mode transport.Mode) proto.HelloPayload {
	hostname, _ := os.Hostname()
	capabilities := DetectCapabilities()
	if mode == transport.ModeReverse {
		// A reverse agent has no authorized_keys file to manage.
		capabilities = slices.DeleteFunc(capabilities, func(c string) bool { return c == "auth.keys.manage" })
	}
	return proto.HelloPayload{
		NodeName:     hostname,
		AgentVersion: version.Version,
		OS:           runtime.GOOS,
		System:       systemName(),
		Arch:         runtime.GOARCH,
		Transport:    mode.String(),
		FileRoot:     nativeFileRoot(),
		Capabilities: capabilities,
	}
}

// nativeFileRoot returns the first normalized configured file root when file
// operations are confined. Otherwise it returns an absolute system root in the
// agent's own path syntax. The optional hello field lets controllers browse a
// Windows system drive that is not C: while remaining backward-compatible with
// older agents.
func nativeFileRoot() string {
	if root := firstAllowedFileRoot(); root != "" {
		return root
	}
	if runtime.GOOS == "windows" {
		drive := strings.TrimSpace(os.Getenv("SystemDrive"))
		if len(drive) >= 2 && drive[1] == ':' {
			return strings.ToUpper(drive[:1]) + `:\`
		}
		return `C:\`
	}
	return "/"
}

func NewRootCommand() *cobra.Command {
	var mode string
	var listenAddress string
	var hostKeyPath string
	var authorizedKeysPath string
	var controllerAddress string
	var serverName string
	var enrollToken string
	var enrollTokenPath string
	var controllerFingerprint string
	var knownHostsPath string
	var acceptNewHostKey bool
	var retryMin time.Duration
	var retryMax time.Duration
	var offlineMetricsInterval time.Duration
	var metricsQueuePath string
	var fileRoots []string

	root := &cobra.Command{
		Use:     "fleet-agent",
		Short:   "Cenvero Fleet agent",
		Version: version.Version,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			return runAgent(mode)
		},
	}
	root.SetVersionTemplate(version.ProductName + " agent {{.Version}}\n")

	root.PersistentFlags().StringVar(&mode, "mode", "direct", "transport mode to advertise")
	root.PersistentFlags().StringVar(&listenAddress, "listen", "127.0.0.1:2222", "agent listen address for direct mode")
	root.PersistentFlags().StringVar(&hostKeyPath, "host-key", DefaultHostKeyPath(), "SSH host key path")
	root.PersistentFlags().StringVar(&authorizedKeysPath, "authorized-keys", "", "authorized_keys file that may connect to the agent")
	root.PersistentFlags().StringVar(&controllerAddress, "controller", "127.0.0.1:9443", "controller address for reverse mode")
	root.PersistentFlags().StringVar(&serverName, "server-name", "", "registered Cenvero Fleet server name for reverse mode")
	root.PersistentFlags().StringVar(&enrollToken, "enroll-token", "", "one-time reverse enrollment token (other local users can read it from the process list: use --enroll-token-file instead)")
	root.PersistentFlags().StringVar(&enrollTokenPath, "enroll-token-file", "", "owner-only file containing the one-time reverse enrollment token; removed after authentication")
	root.PersistentFlags().StringVar(&controllerFingerprint, "controller-fingerprint", "", "verified SHA256 controller host-key fingerprint required on first enrollment")
	root.PersistentFlags().StringVar(&knownHostsPath, "known-hosts", DefaultControllerKnownHostsPath(), "known_hosts file used to pin the controller host key in reverse mode")
	root.PersistentFlags().BoolVar(&acceptNewHostKey, "accept-new-host-key", false, "accept a replacement controller host key after manual verification")
	root.PersistentFlags().DurationVar(&retryMin, "retry-min", time.Second, "minimum reconnect backoff for reverse mode")
	root.PersistentFlags().DurationVar(&retryMax, "retry-max", 30*time.Second, "maximum reconnect backoff for reverse mode")
	root.PersistentFlags().DurationVar(&offlineMetricsInterval, "offline-metrics-interval", time.Minute, "how often to queue local metrics while the controller is unreachable")
	root.PersistentFlags().StringVar(&metricsQueuePath, "metrics-queue", DefaultMetricsQueuePath(), "path used to persist queued reverse-mode metrics while disconnected")
	root.PersistentFlags().StringArrayVar(&fileRoots, "file-root", nil, "confine file operations to these directories (repeatable; default: unrestricted)")
	root.AddCommand(&cobra.Command{
		Use:   "capabilities",
		Short: "Print the detected agent capabilities",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			for _, capability := range DetectCapabilities() {
				fmt.Fprintln(cmd.OutOrStdout(), capability)
			}
			return nil
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "hello",
		Short: "Print the initial hello payload as JSON",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if err := SetAllowedFileRoots(fileRoots); err != nil {
				return err
			}
			parsedMode, err := transport.ParseMode(mode)
			if err != nil {
				return err
			}
			payload, err := json.MarshalIndent(Hello(parsedMode), "", "  ")
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(payload))
			return nil
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "serve",
		Short: "Run the direct-mode SSH transport listener",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if err := SetAllowedFileRoots(fileRoots); err != nil {
				return err
			}
			// An empty address would listen on every interface, on a random port.
			if strings.TrimSpace(listenAddress) == "" {
				return errors.New("--listen is empty: give the address to listen on, for example 127.0.0.1:2222")
			}
			listener, err := net.Listen("tcp", listenAddress)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Cenvero Fleet agent listening on %s\n", listener.Addr())
			warnAuthorizedKeys(cmd.ErrOrStderr(), authorizedKeysPath)
			server := Server{
				Mode:               transport.ModeDirect,
				HostKeyPath:        hostKeyPath,
				AuthorizedKeysPath: authorizedKeysPath,
			}
			return serveUntilStopped(cmd.Context(), server, func(ctx context.Context, server Server) error {
				return server.Serve(ctx, listener)
			})
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "reverse",
		Short: "Connect outward to a reverse-mode controller and serve RPCs over the tunnel",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if err := SetAllowedFileRoots(fileRoots); err != nil {
				return err
			}
			if enrollToken != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: --enroll-token puts the enrollment token on the command line, where every local user can read it and enroll in this server's place; use --enroll-token-file with an owner-only file")
			}
			server := Server{
				Mode:                     transport.ModeReverse,
				HostKeyPath:              hostKeyPath,
				ControllerAddress:        controllerAddress,
				ControllerKnownHostsPath: knownHostsPath,
			}
			opts := ReverseOptions{
				ControllerAddress:      controllerAddress,
				ControllerFingerprint:  controllerFingerprint,
				ServerName:             serverName,
				EnrollToken:            enrollToken,
				EnrollTokenPath:        enrollTokenPath,
				KnownHostsPath:         knownHostsPath,
				AcceptNewHostKey:       acceptNewHostKey,
				MinRetryDelay:          retryMin,
				MaxRetryDelay:          retryMax,
				OfflineMetricsInterval: offlineMetricsInterval,
				MetricsQueuePath:       metricsQueuePath,
			}
			return serveUntilStopped(cmd.Context(), server, func(ctx context.Context, server Server) error {
				return RunReverse(ctx, opts, server)
			})
		},
	})
	root.AddCommand(newHostKeyCommand(&hostKeyPath))
	if undo := newUndoEditCommand(); undo != nil {
		root.AddCommand(undo)
	}
	return root
}

// shutdownGrace is how long a stopping agent waits for running requests to
// wind down: commands to be killed, a file or service change to finish.
const shutdownGrace = 5 * time.Second

// serveUntilStopped runs the agent until serve returns or the process is asked
// to stop with SIGTERM or SIGINT. Stopping closes the connections, which kills
// the commands running on them with everything they started; the default action
// of the signal would leave those running without their timeout. A second
// signal ends the process at once.
func serveUntilStopped(parent context.Context, server Server, serve func(context.Context, Server) error) error {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	server.activity = &rpcActivity{}
	err := serve(ctx, server)
	if ctx.Err() != nil && !server.activity.wait(shutdownGrace) {
		agentEvents.event("stopping with requests still running")
	}
	return err
}

func runAgent(mode string) error {
	parsedMode, err := transport.ParseMode(mode)
	if err != nil {
		return err
	}
	hello := Hello(parsedMode)
	fmt.Printf("%s agent %s on %s/%s\n", version.ProductName, version.Version, hello.OS, hello.Arch)
	fmt.Printf("capabilities: %s\n", strings.Join(hello.Capabilities, ", "))
	fmt.Println("Run `fleet-agent serve` for direct mode or `fleet-agent reverse` for reverse mode; see `fleet-agent --help`.")
	return nil
}

// warnAuthorizedKeys tells the operator, at start-up, when no controller can
// connect yet. The file is re-read on every connection (so an install may write
// it after the agent starts), which is why this warns instead of failing.
func warnAuthorizedKeys(w io.Writer, path string) {
	if path == "" {
		return // Serve reports the missing flag itself
	}
	loose, refused := authorizedKeysTrust(path)
	if refused != nil {
		fmt.Fprintf(w, "warning: %v; every connection will be refused until this is fixed\n", refused)
	}
	for _, problem := range loose {
		fmt.Fprintf(w, "warning: %s\n", problem)
	}
	keys, err := loadAuthorizedKeys(path)
	switch {
	case err != nil:
		fmt.Fprintf(w, "warning: %v; every connection will be refused until it is readable\n", err)
	case len(keys) == 0:
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			fmt.Fprintf(w, "warning: authorized keys file %s does not exist; every connection will be refused until it is written\n", path)
		} else {
			fmt.Fprintf(w, "warning: authorized keys file %s holds no valid keys; every connection will be refused\n", path)
		}
	}
}
