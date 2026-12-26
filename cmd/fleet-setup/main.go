// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Command fleet-setup installs fleet for the desktop apps, which are user
// interface only and carry this small program for it. It prints one JSON object
// per line: the stage it is in, then the result or an error.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/cenvero/fleet/internal/update"
)

type line struct {
	Stage  string                `json:"stage,omitempty"`
	Result *update.InstallResult `json:"result,omitempty"`
	Error  string                `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	out := json.NewEncoder(os.Stdout)
	if len(args) == 0 || args[0] != "install" {
		fmt.Fprintln(os.Stderr, "usage: fleet-setup install [--dir FOLDER] [--channel stable|beta]")
		return 2
	}
	flags := flag.NewFlagSet("fleet-setup install", flag.ContinueOnError)
	dir := flags.String("dir", "", "folder for the program (default: /usr/local/bin if you may write there, else ~/.local/bin)")
	channel := flags.String("channel", "stable", "release channel")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	result, err := update.Install(ctx, update.InstallOptions{Dir: *dir, Channel: *channel, Stage: func(stage string) { _ = out.Encode(line{Stage: stage}) }})
	if err != nil {
		_ = out.Encode(line{Error: err.Error()})
		return 1
	}
	_ = out.Encode(line{Result: &result})
	return 0
}
