// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/spf13/cobra"
)

// The daemon's side of the Mac and Windows apps (docs/app-api.md). This file
// puts together what the endpoint needs from the command line's packages:
// fleet commands as child processes, the command policy and the journal.

// appExtensions lists the packages that add endpoints of their own to the
// app's API.
var appExtensions []func() appapi.Extension

// appExtensionGroups lists those that add several which belong together.
var appExtensionGroups []func() []appapi.Extension

// allAppExtensions returns a new set of all of them.
func allAppExtensions() []appapi.Extension {
	var out []appapi.Extension
	for _, extension := range appExtensions {
		out = append(out, extension())
	}
	for _, group := range appExtensionGroups {
		out = append(out, group()...)
	}
	return out
}

// appEndpoint returns the service with which `fleet daemon` serves the apps.
func appEndpoint(cmd *cobra.Command) appapi.Endpoint {
	return appapi.Endpoint{Wanted: func(configDir string) bool {
		return slices.ContainsFunc(allAppExtensions(), func(e appapi.Extension) bool { return e.Wanted != nil && e.Wanted(configDir) })
	}, Build: func(ctx context.Context, daemon *core.App) (*appapi.API, func(), error) {
		app, err := daemon.LocalView(core.AppAuditSource)
		if err != nil {
			return nil, nil, err
		}
		web, err := newAppWebUI(cmd, app)
		if err != nil {
			_ = app.Close()
			return nil, nil, err
		}
		opts := appapi.Options{
			App: app, Web: web, Command: appFleetCommand(app.ConfigDir),
			Journal: followJournalFor, Policy: appCommandPolicy, Extensions: allAppExtensions(),
		}
		return appapi.New(ctx, opts), func() { _ = app.Close() }, nil
	}}
}

// appUnavailable are commands of the web console that make no sense in an app
// which talks to the daemon.
var appUnavailable = map[string]string{
	"start": "the app is connected to the daemon, so it runs already",
	"stop":  "it would stop the daemon the app is connected to. Run `fleet stop` in a terminal",
}

// newAppWebUI is newConsoleServer for the app: the same commands and
// terminals, whose audit entries name the app.
func newAppWebUI(cmd *cobra.Command, app *core.App) (*webui.Server, error) {
	srv, err := webui.New(app)
	if err != nil {
		return nil, err
	}
	catalog := webConsoleCatalog(cmd.Root())
	for i := range catalog {
		if why, ok := appUnavailable[catalog[i].Path[0]]; ok && len(catalog[i].Path) == 1 {
			catalog[i].Unavailable = why
		}
	}
	run := webConsoleLauncher(cmd.Root(), app.ConfigDir, "", catalog)
	srv.SetConsole(catalog, func(ctx context.Context, path, args []string) (*exec.Cmd, error) {
		return actForApp(run(ctx, path, args))
	})
	terminal := webTerminalLauncher(app.ConfigDir, "")
	srv.SetTerminal(func(ctx context.Context, server string) (*exec.Cmd, error) {
		return actForApp(terminal(ctx, server))
	})
	return srv, nil
}

// actForApp marks the audit entries of a fleet process that is about to start
// as the app's.
func actForApp(cmd *exec.Cmd, err error) (*exec.Cmd, error) {
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, core.AuditSourceEnv+"="+core.AppAuditSource)
	return cmd, nil
}

// appFleetCommand builds fleet commands that run as children of the daemon for
// the app: this binary on this controller, without a token. The arguments are
// the caller's own; what a person typed goes behind "--".
func appFleetCommand(configDir string) func(ctx context.Context, args []string) (*exec.Cmd, error) {
	return func(ctx context.Context, args []string) (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate the fleet binary: %w", err)
		}
		cmd := exec.CommandContext(ctx, exe, append([]string{"--config-dir=" + configDir}, args...)...) // #nosec G204 -- this binary, see above
		cmd.Env = webChildEnv(os.Environ(), "", configDir)
		cmd.Dir = webChildDir(configDir)
		return actForApp(cmd, nil)
	}
}

// appCommandPolicy is enforceCmdPolicy for callers that tell a refusal from a
// question.
func appCommandPolicy(configDir, command string) error {
	policy, err := loadCmdPolicyOrFailClosed(configDir)
	if err != nil || policy == nil {
		return err
	}
	if denied, pattern := policy.MatchDeny(command); denied {
		return &appapi.PolicyError{Pattern: pattern}
	}
	if needs, pattern := policy.MatchConfirm(command); needs {
		return &appapi.PolicyError{Pattern: pattern, Confirm: true}
	}
	return nil
}

// followJournalFor is `fleet journal --follow` for the app.
func followJournalFor(ctx context.Context, app *core.App, server, unit, search string, lines int, out io.Writer) error {
	err := newJournalFollower(journalExecOn(ctx, app, server), out, server, unit, "", search, lines).follow(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

var errAppUnderToken = errors.New("the apps work with your full authority, so this command does not run with --token or FLEET_TOKEN")
