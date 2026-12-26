// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

func runShellInit(t *testing.T, shell string, args ...string) string {
	t.Helper()
	t.Setenv("SHELL", shell)
	cmd := newShellInitCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("shell-init %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func useTempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	testutil.SetHome(t, home)
	return home
}

// FND-0587: for fish, --install writes fish syntax to config.fish (a POSIX
// if/then/fi there is a parse error that makes fish skip the whole file).
func TestShellInitInstallWritesFishSyntaxForFish(t *testing.T) {
	home := useTempHome(t)
	rc := filepath.Join(home, ".config", "fish", "config.fish")
	if err := os.MkdirAll(filepath.Dir(rc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rc, []byte("set -gx EDITOR vim\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runShellInit(t, "/usr/local/bin/fish", "deploy", "--install")
	data, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.HasPrefix(text, "set -gx EDITOR vim\n") {
		t.Fatalf("existing config.fish content changed:\n%s", text)
	}
	assertFishLoader(t, text, "deploy")

	// A second install finds the loader and adds nothing.
	out := runShellInit(t, "/usr/local/bin/fish", "deploy", "--install")
	if !strings.Contains(out, "already present") {
		t.Fatalf("second install output: %s", out)
	}
	again, _ := os.ReadFile(rc)
	if string(again) != text {
		t.Fatalf("second install changed config.fish:\n%s", again)
	}
}

// FND-0587: the printed snippet follows $SHELL too, so `fleet shell-init |
// source` works in fish.
func TestShellInitPrintsTheSnippetForTheCurrentShell(t *testing.T) {
	useTempHome(t)
	assertFishLoader(t, runShellInit(t, "fish"), "default")

	for _, shell := range []string{"/bin/bash", "/bin/zsh", "/bin/sh", ""} {
		posix := runShellInit(t, shell, "deploy")
		if posix != shellInitSnippet("deploy") || !strings.Contains(posix, `eval "$(fleet automation get deploy 2>/dev/null)"`) {
			t.Fatalf("%q got a non-POSIX snippet:\n%s", shell, posix)
		}
		if runtime.GOOS != "windows" {
			if out, err := exec.Command("/bin/sh", "-n", "-c", posix).CombinedOutput(); err != nil {
				t.Fatalf("POSIX snippet does not parse: %v\n%s", err, out)
			}
		}
	}
}

func assertFishLoader(t *testing.T, text, name string) {
	t.Helper()
	marker := shellInitMarker(name)
	if !strings.Contains(text, "# >>> "+marker+" >>>") || !strings.Contains(text, "# <<< "+marker+" <<<") {
		t.Fatalf("fish loader lacks its markers:\n%s", text)
	}
	if !strings.Contains(text, "if type -q fleet\n") || !strings.Contains(text, "  fleet automation get "+name+" 2>/dev/null | source\n") || !strings.Contains(text, "\nend\n") {
		t.Fatalf("fish loader is not fish syntax:\n%s", text)
	}
	for _, posix := range []string{"then", "fi\n", "$(", "eval "} {
		if strings.Contains(text, posix) {
			t.Fatalf("fish loader contains POSIX-only %q:\n%s", posix, text)
		}
	}
	// Every block that opens closes.
	ifs, ends := 0, 0
	for _, line := range strings.Split(text, "\n") {
		switch fields := strings.Fields(line); {
		case len(fields) > 0 && fields[0] == "if":
			ifs++
		case len(fields) == 1 && fields[0] == "end":
			ends++
		}
	}
	if ifs != 1 || ends != 1 {
		t.Fatalf("fish loader has %d if and %d end:\n%s", ifs, ends, text)
	}
	if fish, err := exec.LookPath("fish"); err == nil {
		if out, err := exec.Command(fish, "--no-execute", "-c", text).CombinedOutput(); err != nil {
			t.Fatalf("fish cannot parse the loader: %v\n%s", err, out)
		}
	}
}

// FND-0587: a config.fish that already holds the POSIX block an older fleet
// wrote gets it replaced by the fish block, keeping everything around it.
func TestShellInitInstallRepairsAnOldPOSIXBlockInConfigFish(t *testing.T) {
	home := useTempHome(t)
	rc := filepath.Join(home, ".config", "fish", "config.fish")
	if err := os.MkdirAll(filepath.Dir(rc), 0o700); err != nil {
		t.Fatal(err)
	}
	before, after := "set -gx EDITOR vim\n\n", "\nalias ll 'ls -l'\n"
	if err := os.WriteFile(rc, []byte(before+shellInitSnippet("deploy")+after), 0o640); err != nil {
		t.Fatal(err)
	}
	out := runShellInit(t, "fish", "deploy", "--install")
	if !strings.Contains(out, "replaced") {
		t.Fatalf("install output: %s", out)
	}
	data, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != before+shellInitSnippetFor("fish", "deploy")+after {
		t.Fatalf("config.fish after repair:\n%s", data)
	}
	assertFishLoader(t, string(data), "deploy")
	if info, err := os.Stat(rc); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o640) {
		t.Fatalf("config.fish mode changed: %v, %v", info.Mode(), err)
	}
	// Repaired once; the next run finds the fish block.
	if out := runShellInit(t, "fish", "deploy", "--install"); !strings.Contains(out, "already present") {
		t.Fatalf("second install output: %s", out)
	}
}
