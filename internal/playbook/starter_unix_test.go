// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package playbook

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

// The way back of the starter for a release deletes what the release has made,
// and nothing that somebody has put in its place.
func TestReleaseStarterOnlyDeletesWhatItMade(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	var fetch Step
	for _, s := range Starters() {
		if s.ID == "new-version" {
			pb, _, err := Parse(s.Text)
			if err != nil {
				t.Fatal(err)
			}
			fetch = pb.Steps[0]
		}
	}
	base := testutil.CanonicalTempDir(t)
	sh := func(script string, env ...string) (string, error) {
		cmd := exec.Command("sh", "-c", script) // #nosec G204 -- the starter's own commands
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(script string, env ...string) {
		t.Helper()
		if out, err := sh(script, env...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	// An archive as many are: with its top folder, open to everybody, and with
	// names that a pattern can miss.
	must(`set -e; mkdir -p "$base/src/sub/.deep" "$base/bin"; cd "$base/src"
		echo app > app; echo x > .hidden; echo x > ..odd; echo x > sub/.deep/x; echo fake > .complete; chmod 777 .
		tar -czf ../app.tar.gz .
		printf '#!/bin/sh\ncp "$base/app.tar.gz" .archive\n' > ../bin/curl; chmod 755 ../bin/curl`, "base="+base)
	env := func(folder string) []string {
		return []string{"base=" + base, "PATH=" + filepath.Join(base, "bin") + ":" + os.Getenv("PATH"), "folder=" + folder, "version=2.0", "archive=https://example.com/app.tar.gz"}
	}
	release := func(folder string) {
		t.Helper()
		must(fetch.text("apply"), env(folder)...)
		must(fetch.text("check"), env(folder)...)
	}
	back := func(folder string) (string, error) { return sh(fetch.text("rollback"), env(folder)...) }
	there := func(path string) bool {
		_, err := os.Lstat(path)
		return !errors.Is(err, os.ErrNotExist)
	}
	refused := func(folder string) {
		t.Helper()
		if out, err := back(folder); err == nil || !strings.Contains(out, "is not what was made there, so it is left alone") {
			t.Errorf("%v\n%s", err, out)
		}
	}

	app, other := filepath.Join(base, "app"), filepath.Join(base, "other app")
	made := filepath.Join(app, "releases", "2.0")
	must(`mkdir -p "$folder/releases/1.0"; echo old > "$folder/releases/1.0/app"`, env(app)...)
	release(app)
	release(app) // over what is there
	if data, err := os.ReadFile(filepath.Join(made, "app")); err != nil || string(data) != "app\n" {
		t.Fatalf("%q, %v", data, err)
	}
	for range 2 { // also when there is nothing any more
		if out, err := back(app); err != nil || out != "" || there(made) || !there(filepath.Join(app, "releases", "1.0", "app")) {
			t.Fatalf("%v\n%s", err, out)
		}
	}

	// The folder of the releases leads to those of another app now.
	release(app)
	release(other)
	must(`cd "$folder" && mv releases kept && ln -s "$base/other app/releases" releases`, env(app)...)
	refused(app)
	if !there(filepath.Join(other, "releases", "2.0", "sub", ".deep", "x")) {
		t.Fatal("another app was deleted")
	}
	must(`cd "$folder" && rm releases && mv kept releases`, env(app)...)
	// So does the release itself, or it is another folder with a borrowed mark.
	for _, swap := range []string{`ln -s "$base/other app/releases/2.0" 2.0`, `cp -R "$base/other app/releases/2.0" 2.0`, `mkdir 2.0; ln -s ../mine/.complete 2.0/.complete`, `mkdir 2.0; echo x > 2.0/x`, `echo x > 2.0`} {
		must(`cd "$folder/releases" && mv 2.0 mine && `+swap, env(app)...)
		refused(app)
		if !there(made) || !there(filepath.Join(other, "releases", "2.0", "app")) {
			t.Errorf("%s: something was deleted", swap)
		}
		must(`cd "$folder/releases" && rm -rf 2.0 && mv mine 2.0`, env(app)...)
	}
	if out, err := back(app); err != nil || there(made) {
		t.Errorf("%v\n%s", err, out)
	}

	// A folder that is reached through a link all the time is fine.
	link := filepath.Join(base, "link")
	must(`ln -s "$base/app" "$base/link"`, env(app)...)
	release(link)
	if out, err := back(link); err != nil || there(made) {
		t.Errorf("%v\n%s", err, out)
	}
}
