// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appswap puts a new version of the desktop app in the place of the
// running one.
package appswap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Replace unpacks archive, a zip with one .app in it, and puts that app where
// app is. The two change places in one step, so there is a complete app at any
// moment, and the running one keeps its files until it ends. The archive was
// verified by the caller; here the app inside must be the same app, of the
// version that was announced, with an intact code signature by the same
// developer.
func Replace(ctx context.Context, app string, archive []byte, version, _ string) (err error) {
	info, err := os.Lstat(app)
	if err != nil {
		return err
	}
	if !info.IsDir() || filepath.Ext(app) != ".app" {
		return fmt.Errorf("%s is not an app", app)
	}
	folder := filepath.Dir(app)
	// Next to the app: only within one disk can the two change places.
	work, err := os.MkdirTemp(folder, ".fleet-update-*")
	if err != nil {
		return fmt.Errorf("you may not change the folder %s; move the app to your Applications folder: %w", folder, err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	zip, fresh := filepath.Join(work, "app.zip"), filepath.Join(work, "new")
	if err := os.WriteFile(zip, archive, 0o600); err != nil {
		return err
	}
	// ditto keeps what makes up an app: links, permissions, signatures.
	if _, err := run(ctx, "/usr/bin/ditto", "-x", "-k", zip, fresh); err != nil {
		return fmt.Errorf("unpack the update: %w", err)
	}
	next, err := onlyApp(fresh)
	if err != nil {
		return err
	}
	if err := sameApp(ctx, app, next, version); err != nil {
		return err
	}
	if err := unix.RenamexNp(next, app, unix.RENAME_SWAP); err != nil {
		return fmt.Errorf("put the update in place: %w", err)
	}
	return nil // the old app is in work now, and goes with it
}

// Finish has nothing left to do on macOS: Replace did it all.
func Finish(context.Context, string, string, int) error { return nil }

// Prepared has nothing to tell on macOS: no update ever waits beside the app.
func Prepared(string, string) (string, error) { return "", nil }

func onlyApp(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var app string
	for _, entry := range entries {
		if entry.Name() == "__MACOSX" {
			continue
		}
		if app != "" || !entry.IsDir() || filepath.Ext(entry.Name()) != ".app" {
			return "", fmt.Errorf("the update holds something unexpected: %q", entry.Name())
		}
		app = filepath.Join(dir, entry.Name())
	}
	if app == "" {
		return "", errors.New("the update holds no app")
	}
	return app, nil
}

func sameApp(ctx context.Context, old, next, version string) error {
	for _, key := range []string{"CFBundleIdentifier", "CFBundleExecutable"} {
		want, err := plist(ctx, old, key)
		if err != nil {
			return err
		}
		if got, err := plist(ctx, next, key); err != nil || got != want {
			return errors.Join(fmt.Errorf("the update is another app (%s is %q, not %q)", key, got, want), err)
		}
	}
	got, err := plist(ctx, next, "CFBundleShortVersionString")
	if err != nil {
		return err
	}
	if got != strings.TrimPrefix(version, "v") {
		return fmt.Errorf("the update holds version %s, not %s", got, version)
	}
	if _, err := run(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", next); err != nil {
		return fmt.Errorf("the update's code signature is damaged: %w", err)
	}
	// An app that a developer signed is only replaced by one the same signed.
	if want := team(ctx, old); want != "" {
		if got := team(ctx, next); got != want {
			return fmt.Errorf("the update is signed by %q, not by %q", got, want)
		}
	}
	return nil
}

func plist(ctx context.Context, app, key string) (string, error) {
	return run(ctx, "/usr/bin/plutil", "-extract", key, "raw", "-o", "-", filepath.Join(app, "Contents", "Info.plist"))
}

// team is the developer team that signed app, or "" for a local build.
func team(ctx context.Context, app string) string {
	text, _ := run(ctx, "/usr/bin/codesign", "-dv", app)
	for line := range strings.Lines(text) {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "TeamIdentifier="); ok && id != "not set" {
			return id
		}
	}
	return ""
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() // #nosec G204 -- fixed system tools with paths this package made or the caller's own app
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%s: %w: %s", filepath.Base(name), err, text)
	}
	return text, nil
}
