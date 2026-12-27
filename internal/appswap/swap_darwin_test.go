// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appswap

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// makeApp builds a small signed app that prints its version.
func makeApp(t *testing.T, dir, identifier, version string) string {
	t.Helper()
	app := filepath.Join(dir, "Fleet.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	info := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>%s</string><key>CFBundleExecutable</key><string>Fleet</string><key>CFBundlePackageType</key><string>APPL</string><key>CFBundleShortVersionString</key><string>%s</string></dict></plist>`, identifier, version)
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "MacOS", "Fleet"), []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", app).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v %s", err, out)
	}
	return app
}

func zipped(t *testing.T, app string) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "app.zip")
	if out, err := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", app, file).CombinedOutput(); err != nil {
		t.Fatalf("ditto: %v %s", err, out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func versionOf(t *testing.T, app string) string {
	t.Helper()
	out, err := exec.Command(filepath.Join(app, "Contents", "MacOS", "Fleet")).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestReplaceChangesTheAppInOneStep(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	app := makeApp(t, folder, "org.example.fleet", "1.0.0")
	next := zipped(t, makeApp(t, t.TempDir(), "org.example.fleet", "1.1.0"))
	if err := Replace(context.Background(), app, next, "v1.1.0", ""); err != nil {
		t.Fatal(err)
	}
	if got := versionOf(t, app); got != "1.1.0" {
		t.Errorf("the app is %s now, want 1.1.0", got)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
		t.Errorf("left beside the app: %v, %v", entries, err)
	}
}

func TestReplaceRefusesWhatIsNotTheNextVersion(t *testing.T) {
	t.Parallel()
	damaged := makeApp(t, t.TempDir(), "org.example.fleet", "1.1.0")
	if err := os.WriteFile(filepath.Join(damaged, "Contents", "MacOS", "Fleet"), []byte("#!/bin/sh\necho evil\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, archive := range map[string][]byte{
		"another app":     zipped(t, makeApp(t, t.TempDir(), "org.example.other", "1.1.0")),
		"another version": zipped(t, makeApp(t, t.TempDir(), "org.example.fleet", "1.0.5")),
		"a damaged app":   zipped(t, damaged),
		"no archive":      []byte("not a zip"),
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			app := makeApp(t, folder, "org.example.fleet", "1.0.0")
			if err := Replace(context.Background(), app, archive, "v1.1.0", ""); err == nil {
				t.Error("it was put in place")
			}
			if got := versionOf(t, app); got != "1.0.0" {
				t.Errorf("the app is %s now", got)
			}
			if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
				t.Errorf("left beside the app: %v, %v", entries, err)
			}
		})
	}
}
