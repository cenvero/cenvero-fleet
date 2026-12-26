// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

// Values of appConnection.Status.
const (
	appReady          = "ready"
	appNotInitialized = "not-initialized"
	appDisabled       = "disabled"
	appFailed         = "error"
)

// appConnection is what `fleet app connect` and `fleet app status` print.
type appConnection struct {
	Status         string `json:"status"`
	Socket         string `json:"socket"`
	API            int    `json:"api"`
	Version        string `json:"version"`
	DaemonVersion  string `json:"daemon_version"`
	ConfigDir      string `json:"config_dir"`
	RestartPending bool   `json:"restart_pending"`
	Message        string `json:"message"`
}

const (
	// appConnectWait is how long connect waits for a daemon's endpoint.
	appConnectWait = 15 * time.Second
	// appHelloWait bounds one question to the endpoint. The first one builds
	// the API, which takes a moment on a slow machine.
	appHelloWait = 10 * time.Second
	appPollEvery = 100 * time.Millisecond
)

func newAppCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Connect the Mac and Windows apps to this controller",
		Long: "The Fleet apps for Mac and Windows are user interface only: they work through the\n" +
			"fleet daemon on the same machine, over a local socket that only you can use. The\n" +
			"apps run these commands themselves.\n\n" +
			"  fleet app connect   start the daemon if needed and say where its socket is\n" +
			"  fleet app status    the same without starting anything\n" +
			"  fleet app setup     first-time setup without questions\n\n" +
			"`fleet config set app.enabled off` turns the socket off.",
		Args: noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(
		newAppConnectionCommand(configDir, "connect", "Start the daemon if needed and say how to reach it", connectApp),
		newAppConnectionCommand(configDir, "status", "Say how the apps reach the daemon, without starting anything",
			func(_ *cobra.Command, configDir string) appConnection { return inspectApp(configDir) }),
		newAppSetupCommand(configDir),
	)
	return cmd
}

func newAppConnectionCommand(configDir *string, name, short string, find func(*cobra.Command, string) appConnection) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: name, Short: short, Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if resolveTokenID(cmd) != "" {
				return errAppUnderToken
			}
			c := find(cmd, *configDir)
			if asJSON {
				if err := writeJSON(cmd, c); err != nil {
					return err
				}
				if c.Status == appFailed {
					cmd.SilenceErrors = true // the JSON says it
					return errors.New(c.Message)
				}
				return nil
			}
			return printAppConnection(cmd.OutOrStdout(), c)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print a JSON object")
	return cmd
}

func printAppConnection(out io.Writer, c appConnection) error {
	switch c.Status {
	case appReady:
		fmt.Fprintf(out, "ready: the daemon (%s) serves the apps at %s\n", c.DaemonVersion, c.Socket)
		if c.RestartPending {
			fmt.Fprintln(out, c.Message)
		}
	case appFailed:
		return errors.New(c.Message)
	default:
		fmt.Fprintf(out, "%s: %s\n", c.Status, c.Message)
	}
	return nil
}

func newAppConnection(configDir string) appConnection {
	return appConnection{Version: version.Version, ConfigDir: configDir}
}

func (c appConnection) with(status, message string) appConnection {
	c.Status, c.Message = status, message
	return c
}

func (c appConnection) failed(err error) appConnection { return c.with(appFailed, err.Error()) }

// appConfig returns the controller's config, or what connect answers without
// one.
func appConfig(configDir string) (core.Config, appConnection, bool) {
	c := newAppConnection(configDir)
	if !core.IsInitialized(configDir) {
		return core.Config{}, c.with(appNotInitialized, "fleet is not set up yet; run `fleet app setup` or `fleet init`"), false
	}
	cfg, err := core.LoadConfigShared(core.ConfigPath(configDir))
	if err != nil {
		return cfg, c.failed(err), false
	}
	if !cfg.App.EndpointEnabled() {
		return cfg, c.with(appDisabled, "the connection for the apps is turned off; `fleet config set app.enabled on` turns it on"), false
	}
	return cfg, c, true
}

// inspectApp is `fleet app status`.
func inspectApp(configDir string) appConnection {
	cfg, c, ok := appConfig(configDir)
	if !ok {
		return c
	}
	state := core.DaemonStatus(configDir, cfg.Runtime.ControlAddress)
	c.DaemonVersion = state.Version
	if !state.Running {
		return c.with(appFailed, state.Describe())
	}
	found, err := askEndpoint(configDir, state.PID)
	if err != nil {
		return c.failed(err)
	}
	found.fill(&c)
	if olderDaemon(state) {
		c.RestartPending = true
		c.Message = "the daemon still runs " + daemonRelease(state) + "; `fleet app connect` restarts it"
	}
	return c
}

// connectApp is `fleet app connect`. It can run more than once at the same
// time; whoever comes second finds the other's daemon.
func connectApp(cmd *cobra.Command, configDir string) appConnection {
	cfg, c, ok := appConfig(configDir)
	if !ok {
		return c
	}
	app, err := openApp(configDir)
	if err != nil {
		return c.failed(err)
	}
	defer app.Close()

	pending := ""
	state := core.DaemonStatus(configDir, cfg.Runtime.ControlAddress)
	if state.Unknown != "" {
		return c.with(appFailed, state.Describe())
	}
	if state.Running && olderDaemon(state) {
		found, err := askEndpoint(configDir, state.PID)
		switch {
		case err == nil && found.Busy.Any():
			pending = "the daemon still runs " + daemonRelease(state) + ", because it is busy; the next `fleet app connect` restarts it once it is not"
		default:
			// A release from before the endpoint cannot say whether it is
			// busy. It never served an app, so no app loses anything.
			if _, err := core.StopDaemon(configDir, cfg.Runtime.ControlAddress, core.DaemonStopTimeout); err != nil {
				return c.failed(fmt.Errorf("the daemon still runs %s and could not be restarted: %w", daemonRelease(state), err))
			}
		}
	}
	if pending == "" {
		if state, err = ensureDaemon(app); err != nil {
			return c.failed(err)
		}
	}
	c.DaemonVersion = state.Version
	found, err := awaitEndpoint(cmd.Context(), configDir, state.PID, appConnectWait)
	if err != nil {
		return c.failed(err)
	}
	found.fill(&c)
	c.RestartPending, c.Message = pending != "", pending
	return c
}

// ensureDaemon starts the daemon unless it runs, and returns its state. A
// service manager, or another connect, may start one at the same moment; then
// that one is used.
func ensureDaemon(app *core.App) (core.DaemonState, error) {
	result, err := core.StartDaemon(daemonStartOptions(app))
	if err == nil {
		if !result.AlreadyRunning {
			_ = app.StateDB.PutState("controller.start", time.Now().UTC().Format(time.RFC3339)) // as `fleet start`
		}
		return result.State, nil
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(appPollEvery) {
		if state := core.DaemonStatus(app.ConfigDir, app.Config.Runtime.ControlAddress); state.Running && state.PID > 0 {
			return state, nil
		}
	}
	return core.DaemonState{}, err
}

// olderDaemon reports whether the running daemon should be replaced by one of
// this binary: it is of another release that is not newer. Releases up to
// v2.7 do not record what they are.
func olderDaemon(state core.DaemonState) bool {
	if !state.Running || state.PID == 0 {
		return false
	}
	if state.Version == "" {
		return true
	}
	if state.OtherVersion() == "" {
		return false
	}
	theirs, ours := version.Canonical(state.Version), version.Canonical(version.Version)
	return !semver.IsValid(theirs) || !semver.IsValid(ours) || semver.Compare(theirs, ours) < 0
}

func daemonRelease(state core.DaemonState) string {
	if state.Version == "" {
		return "an older release"
	}
	return state.Version
}

// endpointAnswer is where an endpoint is and what it said of itself.
type endpointAnswer struct {
	socket  string
	API     int         `json:"api"`
	Version string      `json:"version"`
	Busy    appapi.Busy `json:"busy"`
}

func (e endpointAnswer) fill(c *appConnection) {
	c.Status, c.Socket, c.API, c.DaemonVersion = appReady, e.socket, e.API, e.Version
}

// errNoEndpointYet says that the daemon has not recorded an endpoint. It may be
// about to.
var errNoEndpointYet = errors.New("the fleet daemon does not serve the apps yet")

// askEndpoint finds the endpoint of the daemon with that pid and asks it who
// it is.
func askEndpoint(configDir string, pid int) (endpointAnswer, error) {
	info, err := appsock.ReadInfo(configDir)
	switch {
	case errors.Is(err, os.ErrNotExist) || (err == nil && info.PID != pid):
		return endpointAnswer{}, errNoEndpointYet
	case err != nil:
		return endpointAnswer{}, err
	case info.Error != "":
		return endpointAnswer{}, fmt.Errorf("the fleet daemon runs, but the apps cannot connect: %s", info.Error)
	case info.Socket == "":
		return endpointAnswer{}, errNoEndpointYet
	}
	ctx, cancel := context.WithTimeout(context.Background(), appHelloWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://fleet/api/app/hello", nil)
	if err != nil {
		return endpointAnswer{}, err
	}
	resp, err := appsock.Client(info.Socket).Do(req)
	var dial *net.OpError
	if errors.As(err, &dial) && dial.Op == "dial" {
		// The daemon opens the socket again when it finds the file gone.
		return endpointAnswer{}, fmt.Errorf("%w: %w", errNoEndpointYet, err)
	}
	if err != nil {
		return endpointAnswer{}, fmt.Errorf("the fleet daemon runs, but does not answer on %s: %w", info.Socket, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return endpointAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return endpointAnswer{}, fmt.Errorf("the fleet daemon answered with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	answer := endpointAnswer{socket: info.Socket}
	if err := json.Unmarshal(body, &answer); err != nil {
		return endpointAnswer{}, fmt.Errorf("read the fleet daemon's answer: %w", err)
	}
	return answer, nil
}

// awaitEndpoint is askEndpoint for a daemon that has just started. An endpoint
// that says it cannot serve is not waited for.
func awaitEndpoint(ctx context.Context, configDir string, pid int, wait time.Duration) (endpointAnswer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(wait)
	for {
		found, err := askEndpoint(configDir, pid)
		if !errors.Is(err, errNoEndpointYet) {
			return found, err
		}
		if time.Now().After(deadline) {
			return found, fmt.Errorf("%w; see %s", err, core.DaemonLogPath(configDir))
		}
		select {
		case <-ctx.Done():
			return found, ctx.Err()
		case <-time.After(appPollEvery):
		}
	}
}

// ---- setup ----

// Values of appSetupResult.Status, besides appFailed.
const (
	appInitialized        = "initialized"
	appAlreadyInitialized = "already-initialized"
)

type appSetupResult struct {
	Status    string `json:"status"`
	ConfigDir string `json:"config_dir"`
	Mode      string `json:"mode"`
	Message   string `json:"message"`
}

func newAppSetupCommand(configDir *string) *cobra.Command {
	var (
		asJSON        bool
		mode          string
		agentPort     int
		listenAddress string
		operator      string
	)
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Set fleet up for the first time, without questions",
		Long: "Create the controller's configuration and keys with the recommended settings, for\n" +
			"the welcome screen of the apps. It does what `fleet init --non-interactive` does,\n" +
			"but servers are reached directly unless you say otherwise: a computer with an app\n" +
			"is rarely one that servers can connect to. On a controller that is set up\n" +
			"already it changes nothing.",
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if resolveTokenID(cmd) != "" {
				return errAppUnderToken
			}
			result, err := setUpForApp(*configDir, core.InitOptions{DefaultAgentPort: agentPort, ListenAddress: listenAddress, Operator: strings.TrimSpace(operator)}, mode)
			if err != nil {
				result.Status, result.Message = appFailed, err.Error()
			}
			if !asJSON {
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", result.Status, result.ConfigDir)
				return nil
			}
			if werr := writeJSON(cmd, result); werr != nil {
				return werr
			}
			cmd.SilenceErrors = true // the JSON says it
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print a JSON object")
	cmd.Flags().StringVar(&mode, "mode", string(transport.ModeDirect), "how servers are reached unless they say otherwise: direct, reverse or per-node")
	cmd.Flags().IntVar(&agentPort, "agent-port", 0, "SSH port of the agents in direct mode (0 = 2222)")
	cmd.Flags().StringVar(&listenAddress, "listen-address", "", "address on which agents in reverse mode reach this controller (e.g. 0.0.0.0:9443)")
	cmd.Flags().StringVar(&operator, "operator-name", "", "who the audit log names (default: your user name)")
	return cmd
}

func setUpForApp(configDir string, opts core.InitOptions, mode string) (appSetupResult, error) {
	result := appSetupResult{ConfigDir: configDir}
	if core.IsInitialized(configDir) {
		cfg, err := core.LoadConfigShared(core.ConfigPath(configDir))
		result.Status, result.Mode = appAlreadyInitialized, string(cfg.DefaultMode)
		return result, err
	}
	parsed, err := transport.ParseMode(mode)
	if err != nil {
		return result, err
	}
	opts.ConfigDir, opts.DefaultMode = configDir, parsed
	opts.ExecutablePath, _ = os.Executable()
	done, err := core.Initialize(opts)
	if err != nil {
		return result, err
	}
	result.Status, result.ConfigDir, result.Mode = appInitialized, done.Config.ConfigDir, string(done.Config.DefaultMode)
	if err := core.SaveActiveConfigDir(done.Config.ConfigDir); err != nil {
		return result, fmt.Errorf("save active config directory: %w", err)
	}
	return result, nil
}
