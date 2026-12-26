// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestOnThisSystem does the tasks for real on the machine it runs on: with
// FLEET_REAL_TASKS=read those that change nothing, with install the updates,
// too. That is for machines that are thrown away afterwards; see
// .github/workflows/tasks.yml.
func TestOnThisSystem(t *testing.T) {
	mode := os.Getenv("FLEET_REAL_TASKS")
	if mode == "" {
		t.Skip("only on machines that are thrown away")
	}
	do := func(task string, params map[string]string) Result {
		t.Helper()
		command, err := Command(task, runtime.GOOS, params)
		if err != nil {
			t.Fatalf("%s: %v", task, err)
		}
		if name, ok := Identify(command); !ok || name != task {
			t.Errorf("%s: its command is taken for %q", task, name)
		}
		started := time.Now()
		r := Read(task, runtime.GOOS, params, run(t, command))
		t.Logf("%s %v: %s, %q, %s, %+v", task, params, r.State, r.Summary, time.Since(started).Round(100*time.Millisecond), r.Value)
		return r
	}
	good := func(task string, params map[string]string) Result {
		t.Helper()
		r := do(task, params)
		if r.State != Done {
			t.Fatalf("%s %v: %s, %q\n%s", task, params, r.State, r.Summary, r.Details)
		}
		return r
	}

	for _, what := range []string{"system", "kernel", "timezone"} {
		if text := good(Compare, map[string]string{"what": what}).Value.(Text).Text; text == "" || strings.ContainsAny(text, "\r\n") {
			t.Errorf("%s: %q", what, text)
		}
	}
	if program := installedProgram(); program != "" {
		if text := good(Compare, map[string]string{"what": "package", "name": program}).Value.(Text).Text; !strings.ContainsAny(text, "0123456789") {
			t.Errorf("the version of %s: %q", program, text)
		}
		if r := good(Compare, map[string]string{"what": "package", "name": "surely-not-there"}); !strings.Contains(r.Summary, "ot installed") {
			t.Errorf("a program that is not there: %q", r.Summary)
		}
	}

	dir := filepath.Join(t.TempDir(), "it's a $HOME (100%) dir")
	for name, size := range map[string]int{filepath.Join("large", "a.bin"): 3 << 20, filepath.Join("small", "b.bin"): 1 << 20} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sizes := good(DiskSpace, map[string]string{"path": dir}).Value.(Sizes)
	if len(sizes.Items) != 2 || filepath.Base(sizes.Items[0].Path) != "large" || !sizes.Items[0].Folder || sizes.Items[0].Bytes < 3<<20 || sizes.Items[1].Bytes < 1<<20 {
		t.Errorf("the folder's sizes: %+v", sizes)
	}
	if whole := good(DiskSpace, map[string]string{}).Value.(Sizes); len(whole.Items) == 0 || whole.Total == 0 {
		t.Errorf("the disk's sizes: %+v", whole)
	}
	if first, second := ReadBootID(run(t, BootID(runtime.GOOS)).Stdout), ReadBootID(run(t, BootID(runtime.GOOS)).Stdout); first == "" || !SameBoot(first, second) {
		t.Errorf("the start of the system: %q, then %q", first, second)
	}

	conffile := func() {}
	if mode == "install" && runtime.GOOS == "linux" {
		if _, err := exec.LookPath("dpkg-deb"); err == nil {
			conffile = changedConffile(t)
		}
	}
	if mode != "install" && os.Geteuid() > 0 {
		// Some package managers cannot look for updates without an
		// administrator. Then that is what it has to say.
		if r := do(CheckUpdates, nil); r.State != Done && (r.Value != nil || r.Summary == "" || strings.Contains(r.Summary, "p to date")) {
			t.Errorf("without an administrator: %s, %q\n%s", r.State, r.Summary, r.Details)
		} else if r.State == Failed {
			t.Logf("why:\n%s", r.Details)
		}
		return
	}
	before := good(CheckUpdates, nil).Value.(Updates)
	if mode != "install" {
		return
	}
	if runtime.GOOS == "windows" {
		installOnWindows(t, do)
		return
	}
	after := good(InstallUpdates, nil).Value.(Updates)
	if before.Count > 0 && after.Count == 0 {
		t.Errorf("%d updates were ready, and none was installed", before.Count)
	}
	conffile()
	if left := good(CheckUpdates, nil).Value.(Updates); left.Count != 0 {
		t.Errorf("still ready after the installation: %+v", left)
	}
}

func run(t *testing.T, command string) Output {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := realCommand(command)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	o := Output{}
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		o.ExitCode = exit.ExitCode()
	}
	o.Stdout, o.Stderr = out.String(), errOut.String()
	return o
}

// installedProgram is one that is there on every such system.
func installedProgram() string {
	if runtime.GOOS == "windows" {
		return "Git"
	}
	for program, name := range map[string]string{"dpkg-query": "dpkg", "rpm": "bash", "pacman": "pacman", "apk": "musl"} {
		if _, err := exec.LookPath(program); err == nil {
			return name
		}
	}
	return ""
}

// changedConffile installs a package whose configuration the administrator then
// changes, and makes an update ready that brings another one. The function it
// returns checks what became of it.
func changedConffile(t *testing.T) func() {
	t.Helper()
	const config = "/etc/fleet-test.conf"
	must := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := os.MkdirTemp("/var/tmp", "fleet-repo-") // apt's own user has to read it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repo) })
	if err := os.Chmod(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	control := func(version string) string {
		return "Package: fleet-test\nVersion: " + version + "\nArchitecture: all\nMaintainer: Test <test@example.com>\nDescription: a test\n"
	}
	build := func(version string) string {
		dir := filepath.Join(t.TempDir(), "fleet-test")
		write(filepath.Join(dir, "DEBIAN", "control"), control(version))
		write(filepath.Join(dir, "DEBIAN", "conffiles"), config+"\n")
		write(filepath.Join(dir, config), "from version "+version+"\n")
		deb := filepath.Join(repo, "fleet-test_"+version+"_all.deb")
		must("dpkg-deb", "--build", dir, deb)
		return deb
	}
	must("dpkg", "-i", build("1"))
	write(config, "mine\n")
	deb := build("2")
	content, err := os.ReadFile(deb)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(repo, "Packages"), control("2")+fmt.Sprintf("Filename: ./%s\nSize: %d\nSHA256: %x\n", filepath.Base(deb), len(content), sha256.Sum256(content)))
	write("/etc/apt/sources.list.d/fleet-test.list", "deb [trusted=yes] file:"+repo+" ./\n")
	return func() {
		t.Helper()
		version, _ := exec.Command("dpkg-query", "-W", "-f", "${Version}", "fleet-test").Output()
		kept, _ := os.ReadFile(config)
		if string(version) != "2" || string(kept) != "mine\n" {
			t.Errorf("version %q with the configuration %q", version, kept)
		}
		t.Logf("the update of fleet-test left %s as the administrator had it", config)
	}
}

// installOnWindows starts the installation and follows it for a while. Windows
// takes too long to wait for the end.
func installOnWindows(t *testing.T, do func(string, map[string]string) Result) {
	t.Helper()
	// A job of the same name that only waits stands for a long installation.
	job := func(script string) {
		t.Helper()
		if out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; $n='"+WindowsUpdateJob+"'; "+script).CombinedOutput(); err != nil { // #nosec G204 -- fixed scripts
			t.Fatalf("%v\n%s", err, out)
		}
	}
	job(`[void](Register-ScheduledTask -Force -TaskName $n -User 'SYSTEM' -Action (New-ScheduledTaskAction -Execute 'powershell.exe' -Argument '-NoProfile -Command Start-Sleep 120')); Start-ScheduledTask -TaskName $n; while((Get-ScheduledTask -TaskName $n).State -ne 'Running'){Start-Sleep -Milliseconds 200}`)
	if o := run(t, WindowsUpdateState()); !strings.Contains(o.Stdout, "fleet:running=1") {
		t.Errorf("a running installation is not seen:\n%s%s", o.Stdout, o.Stderr)
	}
	if r := do(InstallUpdates, nil); r.State != Refused {
		t.Errorf("a second installation beside the first: %s, %q", r.State, r.Summary)
	}
	job(`Stop-ScheduledTask -TaskName $n; while((Get-ScheduledTask -TaskName $n).State -eq 'Running'){Start-Sleep -Milliseconds 200}`)

	if r := do(InstallUpdates, nil); r.State != Done || r.Summary != "Started" {
		t.Fatalf("starting: %s, %q\n%s", r.State, r.Summary, r.Details)
	}
	output := ""
	for end := time.Now().Add(6 * time.Minute); time.Now().Before(end); time.Sleep(10 * time.Second) {
		o := run(t, WindowsUpdateState())
		output = o.Stdout + o.Stderr
		if strings.Contains(output, "fleet:installed=") {
			break
		}
	}
	t.Logf("what it says:\n%s", output)
	if !strings.Contains(output, "fleet:manager=windows") || !strings.Contains(output, "fleet:listed=0") {
		t.Error("the installation did not get as far as its list")
	}
	if strings.Contains(output, "fleet:installed=") {
		r := Read(InstallUpdates, "windows", nil, Output{Stdout: output})
		t.Logf("the end: %s, %q", r.State, r.Summary)
		if r.State != Done {
			t.Errorf("the installation did not succeed:\n%s", r.Details)
		}
	}
}
