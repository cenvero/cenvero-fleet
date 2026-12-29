// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
)

// InstallOptions says where fleet is installed for the first time.
type InstallOptions struct {
	ManifestURL string
	// Channel is where to look; empty means the channels the version For follows.
	Channel string
	// For is the version of the app that needs fleet. A trial version of the app
	// can need a trial version of fleet.
	For string
	// Dir is the folder the program goes into; empty means DefaultInstallDir.
	Dir string
	// Stage, when set, is told what happens now (see ApplyOptions.Stage).
	Stage func(string)

	// prepare changes the options of the apply; package tests only.
	prepare func(ApplyOptions) ApplyOptions
}

type InstallResult struct {
	Version string `json:"version"`
	Path    string `json:"path"`
	// InPath reports whether the PATH of this process has the folder.
	InPath bool `json:"in_path"`
	// Terminal is what fleet-setup has changed so that new terminals find the
	// program, and TerminalError why it could not.
	Terminal      string `json:"terminal,omitempty"`
	TerminalError string `json:"terminal_error,omitempty"`
}

// DefaultInstallDir is where fleet goes without administrator rights:
// /usr/local/bin when the user may write there, else ~/.local/bin.
func DefaultInstallDir() (string, error) {
	const system = "/usr/local/bin"
	if runtime.GOOS != "windows" {
		if probe, err := os.CreateTemp(system, ".fleet-probe-*"); err == nil {
			_ = probe.Close()
			_ = os.Remove(probe.Name())
			return system, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// Install downloads the current release of fleet and puts it into opts.Dir. It
// goes through Apply, on a stand-in in a private folder, so a first
// installation is checked exactly like an update; only the finished, verified
// program then gets its name.
func Install(ctx context.Context, opts InstallOptions) (result InstallResult, err error) {
	if opts.Dir == "" {
		if opts.Dir, err = DefaultInstallDir(); err != nil {
			return InstallResult{}, err
		}
	}
	if !filepath.IsAbs(opts.Dir) {
		return InstallResult{}, fmt.Errorf("the folder must be an absolute path, not %q", opts.Dir)
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil { // #nosec G301 -- a folder for programs, like /usr/local/bin
		return InstallResult{}, fmt.Errorf("create %s: %w", opts.Dir, err)
	}
	target := filepath.Join(opts.Dir, runtimeExecutableName())
	if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
		return InstallResult{}, fmt.Errorf("%s is not a regular file; remove it first", target)
	}
	// Next to the target, so that the last step is a rename.
	work, err := os.MkdirTemp(opts.Dir, ".fleet-install-*")
	if err != nil {
		return InstallResult{}, fmt.Errorf("prepare the installation: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	state := filepath.Join(work, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		return InstallResult{}, err
	}
	staged := filepath.Join(work, runtimeExecutableName())
	if err := os.WriteFile(staged, nil, 0o755); err != nil { // #nosec G306 -- becomes a program anyone may run
		return InstallResult{}, err
	}
	apply := ApplyOptions{ManifestURL: opts.ManifestURL, Channel: opts.Channel, ConfigDir: state, ExecutablePath: staged, Stage: opts.Stage}
	if opts.prepare != nil {
		apply = opts.prepare(apply)
	}
	if apply.Channel == "" {
		apply.Channel = "stable"
		if names := followedChannels(opts.For); len(names) > 1 {
			// Apply reads and checks the same manifest again.
			manifest, _, _, err := fetchApplyManifest(ctx, apply, apply.trustSet(), state)
			if err != nil {
				return InstallResult{}, err
			}
			apply.Channel = newestChannel(manifest.Channels, names)
		}
	}
	applied, err := Apply(ctx, apply)
	if err != nil {
		return InstallResult{}, err
	}
	if info, err := os.Stat(staged); err != nil || info.Size() == 0 {
		return InstallResult{}, errors.New("the update did not deliver a program")
	}
	if err := fsx.Replace(staged, target); err != nil {
		return InstallResult{}, fmt.Errorf("install %s: %w", target, err)
	}
	return InstallResult{Version: applied.Version, Path: target, InPath: inPath(opts.Dir)}, nil
}

func inPath(dir string) bool {
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry != "" && strings.EqualFold(filepath.Clean(entry), filepath.Clean(dir)) {
			return true
		}
	}
	return false
}
