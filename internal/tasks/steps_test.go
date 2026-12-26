// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

func TestValidPackageAndPath(t *testing.T) {
	for name, good := range map[string]bool{"nginx": true, "libc6:amd64": true, "g++": true, "python3.12": true, "": false, "-y": false, "a b": false, "a;b": false, "$(x)": false, "a'": false, "a/b": false, "a=1": false} {
		if ValidPackage(name) != good {
			t.Errorf("package %q: %v", name, !good)
		}
	}
	for path, good := range map[string]bool{"/etc/a": true, "/a b'c": true, `C:\a\b`: true, "C:/a/b": true, "a": false, "": false, "/a/../b": false, "/a//b": false, "/a/": false, "/a\nb": false, "~/a": false, `C:\a?`: false} {
		if ValidPath(path) != good {
			t.Errorf("path %q: %v", path, !good)
		}
	}
}

// cmd.exe reads double quotes and percent signs wherever they are, and ends a
// command at the end of the line.
func TestWindowsStepsAreOneLine(t *testing.T) {
	name := "it's 100% \"odd\""
	for what, command := range map[string]string{
		"state": ServiceState("windows", name), "change": ChangeService("windows", name, "start", "stop", "restart", "enable", "disable"),
		"restart": NeedsRestart("windows"), "port": PortInUse("windows", 443), "url": AskURL("windows", "http://a/?b=%20"),
	} {
		body, ok := strings.CutPrefix(command, psBegin)
		if body = strings.TrimSuffix(body, `"`); !ok || strings.ContainsAny(body, "\"%\r\n") || !strings.HasSuffix(command, `"`) {
			t.Errorf("%s: %s", what, command)
		}
	}
}

func TestShellStepsAreValid(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	commands := []string{PackageVersions([]string{"a", "b"}), NeedsRestart("linux"), NeedsRestart("darwin"), PortInUse("linux", 80), PortInUse("darwin", 80), AskURL("linux", "http://a/"), SetOwner("a", "b", "/it's"), ServiceState("linux", "a"), ChangeService("linux", "a", "enable", "reload")}
	for state := range packageChanges {
		commands = append(commands, ChangePackages(state, []string{"a"}))
	}
	for _, command := range commands {
		if out, err := exec.Command("/bin/sh", "-n", "-c", command).CombinedOutput(); err != nil { // #nosec G204 -- reads it only
			t.Errorf("%v: %s\n%s", err, out, command)
		}
	}
}

func TestReadSteps(t *testing.T) {
	versions, ok, problem := ReadPackages(Output{Stdout: "fleet:root=1\nfleet:manager=apt\nnoise\nfleet:package=nginx 1.2-3\nfleet:package=curl \n"})
	if !ok || problem != "" || versions["nginx"] != "1.2-3" || versions["curl"] != "" || len(versions) != 2 {
		t.Errorf("%v %v %q", versions, ok, problem)
	}
	for out, want := range map[string]string{
		"fleet:root=0\nfleet:error=root\n":              NeedsRoot,
		"fleet:manager=\n":                              noManager,
		"fleet:manager=dnf\nNo match for argument: x\n": "There is no package of this name",
		"fleet:manager=apt\nE: Could not get lock /x\n": "Something is being installed there right now",
		"fleet:manager=apt\nboom\n":                     "The package manager reported an error",
	} {
		if _, _, problem := ReadPackages(Output{Stdout: out, ExitCode: 1}); problem != want {
			t.Errorf("%q: %q", out, problem)
		}
	}
	s, problem := ReadService(Output{Stdout: "fleet:LoadState=loaded\nfleet:ActiveState=active\nfleet:SubState=running\nfleet:UnitFileState=enabled\nfleet:CanReload=yes\nfleet:Type=forking\n"})
	if problem != "" || s != (ServiceStatus{Exists: true, Running: true, AtBoot: true, CanReload: true}) {
		t.Errorf("%+v %q", s, problem)
	}
	s, problem = ReadService(Output{Stdout: "fleet:LoadState=loaded\nfleet:ActiveState=activating\nfleet:SubState=auto-restart\nfleet:UnitFileState=static\n"})
	if problem != "" || s != (ServiceStatus{Exists: true, Failed: true, BootFixed: true}) {
		t.Errorf("one that fails again and again: %+v %q", s, problem)
	}
	if _, problem = ReadService(Output{Stdout: "fleet:error=services\n", ExitCode: 1}); !strings.Contains(problem, "systemd") {
		t.Errorf("%q", problem)
	}
	if _, problem = ReadService(Output{Stdout: "gibberish"}); problem == "" {
		t.Error("no answer was taken for one")
	}
	if status, problem := ReadStatus(Output{Stdout: "fleet:status=503\n"}); status != 503 || problem != "" {
		t.Errorf("%d %q", status, problem)
	}
	if needed, ok := ReadNeedsRestart(Output{Stdout: "fleet:restart=1\n"}); !needed || !ok {
		t.Errorf("%v %v", needed, ok)
	}
	if _, ok := ReadNeedsRestart(Output{}); ok {
		t.Error("silence was taken for an answer")
	}
}
