// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Command fleet-setup does for the desktop apps what a user interface should
// not do itself: it installs fleet and updates the app. Both apps carry it. It
// prints one JSON object per line: the stage it is in, then the result or an
// error.
//
//	fleet-setup install [--dir FOLDER] [--for VERSION] [--channel stable|beta] [--terminal]
//	fleet-setup app-check --current VERSION --state FOLDER [--channel ...]
//	fleet-setup app-update --current VERSION --state FOLDER --app PATH [--channel ...]
//	fleet-setup app-ready --app PATH --state FOLDER
//	fleet-setup app-finish --app PATH --state FOLDER --pid PID [--start PROGRAM]
//
// Without --channel a stable version looks for stable ones only, and a trial
// version (1.2.0-beta.1, given with --current or --for) for the newest of both.
//
// With --terminal new terminals find the command fleet: its folder is added to the
// file that the shell reads, or to the user's PATH on Windows.
//
// app-update leaves the new version ready. On macOS it is in place at once; on
// Windows app-finish, started from a copy outside the app's folder, puts it
// there when the app has ended, and starts it. app-ready tells whether one
// waits. Both take only what app-update has noted in the private folder.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"

	"github.com/cenvero/fleet/internal/appswap"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/userpath"
)

type line struct {
	Stage  string                `json:"stage,omitempty"`
	Result *update.InstallResult `json:"result,omitempty"`
	App    *update.AppRelease    `json:"app,omitempty"`
	Error  string                `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	commands := map[string]func(context.Context, []string, func(line)) (line, error){"install": install, "app-check": appCheck, "app-update": appUpdate, "app-ready": appReady, "app-finish": appFinish}
	var command func(context.Context, []string, func(line)) (line, error)
	if len(args) > 0 {
		command = commands[args[0]]
	}
	if command == nil {
		fmt.Fprintln(os.Stderr, "usage: fleet-setup install|app-check|app-update|app-ready|app-finish [options]")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	out := json.NewEncoder(os.Stdout)
	result, err := command(ctx, args[1:], func(l line) { _ = out.Encode(l) })
	if err != nil {
		result = line{Error: err.Error()}
	}
	_ = out.Encode(result)
	if err != nil {
		return 1
	}
	return 0
}

func install(ctx context.Context, args []string, say func(line)) (line, error) {
	flags := flag.NewFlagSet("fleet-setup install", flag.ContinueOnError)
	dir := flags.String("dir", "", "folder for the program (default: /usr/local/bin if you may write there, else ~/.local/bin)")
	app := flags.String("for", "", "version of the app that needs fleet")
	channel := flags.String("channel", "", "release channel (default: what the version follows)")
	terminal := flags.Bool("terminal", false, "have new terminals find the command fleet")
	if err := flags.Parse(args); err != nil {
		return line{}, err
	}
	result, err := update.Install(ctx, update.InstallOptions{Dir: *dir, Channel: *channel, For: *app, Stage: func(stage string) { say(line{Stage: stage}) }})
	if err == nil && *terminal {
		var problem error
		if result.Terminal, problem = userpath.Add(filepath.Dir(result.Path)); problem != nil {
			result.TerminalError = problem.Error() // fleet is there, and the app finds it
		}
	}
	return line{Result: &result}, err
}

// appFlags are the options both app commands have.
func appFlags(name string, say func(line)) (*flag.FlagSet, *update.AppOptions) {
	opts := &update.AppOptions{Target: runtime.GOOS + "-" + runtime.GOARCH, Stage: func(stage string) { say(line{Stage: stage}) }}
	if runtime.GOOS == "darwin" {
		opts.Target = "darwin-universal"
	}
	flags := flag.NewFlagSet("fleet-setup "+name, flag.ContinueOnError)
	flags.StringVar(&opts.CurrentVersion, "current", "", "version of the running app")
	flags.StringVar(&opts.StateDir, "state", "", "private folder that remembers the newest list of releases seen")
	flags.StringVar(&opts.Channel, "channel", "", "release channel (default: what the version follows)")
	return flags, opts
}

func appCheck(ctx context.Context, args []string, say func(line)) (line, error) {
	flags, opts := appFlags("app-check", say)
	if err := flags.Parse(args); err != nil {
		return line{}, err
	}
	release, err := update.CheckApp(ctx, *opts)
	return line{App: &release}, err
}

func appUpdate(ctx context.Context, args []string, say func(line)) (line, error) {
	flags, opts := appFlags("app-update", say)
	app := flags.String("app", "", "the app to replace")
	if err := flags.Parse(args); err != nil {
		return line{}, err
	}
	release, archive, err := update.DownloadApp(ctx, *opts)
	if err != nil || !release.Available {
		return line{App: &release}, err
	}
	say(line{Stage: update.StageInstall})
	return line{App: &release}, appswap.Replace(ctx, *app, archive, release.Version, opts.StateDir)
}

// appReady tells which version waits beside the app and may take its place.
func appReady(_ context.Context, args []string, _ func(line)) (line, error) {
	flags := flag.NewFlagSet("fleet-setup app-ready", flag.ContinueOnError)
	app := flags.String("app", "", "the app to replace")
	state := flags.String("state", "", "private folder with the record of the update")
	if err := flags.Parse(args); err != nil {
		return line{}, err
	}
	version, err := appswap.Prepared(*app, *state)
	return line{App: &update.AppRelease{Version: version, Available: version != ""}}, err
}

func appFinish(ctx context.Context, args []string, _ func(line)) (line, error) {
	flags := flag.NewFlagSet("fleet-setup app-finish", flag.ContinueOnError)
	app := flags.String("app", "", "the app to replace")
	state := flags.String("state", "", "private folder with the record of the update")
	pid := flags.Int("pid", 0, "process of the running app, which is waited for")
	start := flags.String("start", "", "program to start afterwards")
	if err := flags.Parse(args); err != nil {
		return line{}, err
	}
	err := appswap.Finish(ctx, *app, *state, *pid)
	if *start != "" { // the old version when the new one did not make it
		err = errors.Join(err, exec.Command(*start).Start()) // #nosec G204 -- the app names itself
	}
	return line{}, err
}
