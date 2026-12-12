// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The guard's arm, confirm and revert commands run here in a real /bin/sh with
// PATH set to a temp bin dir that holds only a few real coreutils and fakes of
// systemctl, systemd-run, setsid and sleep. Nothing is ever run against the
// real systemd, /run or /etc: every path comes from a temp guardLayout.

// fleetGuardTestSetsid makes this test binary act as setsid(1) for the fake
// setsid: it starts a new session and execs its arguments, so a job it starts
// really does survive a SIGKILL of the arming shell's process group.
const fleetGuardTestSetsid = "FLEET_GUARD_TEST_SETSID"

func init() {
	if os.Getenv(fleetGuardTestSetsid) != "1" || len(os.Args) < 2 {
		return
	}
	_, _ = syscall.Setsid()
	path, err := exec.LookPath(os.Args[1])
	if err != nil {
		os.Exit(127)
	}
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, fleetGuardTestSetsid+"=") {
			env = append(env, kv)
		}
	}
	_ = syscall.Exec(path, os.Args[1:], env) // #nosec G204 -- test helper: runs the guard's own setsid job
	os.Exit(126)
}

const guardTestSecs = 4242 // distinctive, so the fake sleep knows the revert's sleep

type guardShellHost struct {
	t       *testing.T
	root    string
	bin     string
	ctl     string // control files that make a fake fail
	timers  string // one file per timer the fakes consider active
	gate    string // releases the fake sleep of the setsid job
	log     string // every fake call and the risky command, in order
	reverts string // one line per run of the revert command
	layout  guardLayout
}

type guardFakes struct {
	systemctl, systemdRun, setsid, sha256sum bool
}

func newGuardShellHost(t *testing.T, fakes guardFakes) *guardShellHost {
	t.Helper()
	root := t.TempDir()
	h := &guardShellHost{
		t:       t,
		root:    root,
		bin:     filepath.Join(root, "bin"),
		ctl:     filepath.Join(root, "ctl"),
		timers:  filepath.Join(root, "timers"),
		gate:    filepath.Join(root, "gate"),
		log:     filepath.Join(root, "log"),
		reverts: filepath.Join(root, "reverts"),
		layout: guardLayout{
			stateDir:  filepath.Join(root, "state", "guards"),
			unitDir:   filepath.Join(root, "units"),
			legacyDir: filepath.Join(root, "legacy"),
		},
	}
	for _, dir := range []string{h.bin, h.ctl, h.timers, h.layout.unitDir, h.layout.legacyDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tools := []string{"sh", "cat", "chmod", "mv", "rm", "mkdir", "ln", "readlink", "wc", "touch"}
	if fakes.sha256sum {
		tools = append(tools, "sha256sum")
	}
	for _, tool := range tools {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not available: %v", tool, err)
		}
		if err := os.Symlink(real, filepath.Join(h.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	realSleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("sleep not available: %v", err)
	}
	q := shellQuote
	logLine := "echo \"$(basename_ \"$0\") $*\" >> " + q(h.log) + "\n"
	header := "#!/bin/sh\nbasename_() { echo \"${1##*/}\"; }\n" + logLine
	h.fake("sleep", "#!/bin/sh\n"+
		"if [ \"$1\" = "+q(strconv.Itoa(guardTestSecs))+" ]; then\n"+
		"  echo \"sleep $1\" >> "+q(h.log)+"\n"+
		"  while [ ! -e "+q(h.gate)+" ]; do "+q(realSleep)+" 0.02; done\n"+
		"  exit 0\n"+
		"fi\n"+
		"exec "+q(realSleep)+" \"$@\"\n")
	if fakes.systemctl {
		h.fake("systemctl", header+
			"case \"$1\" in\n"+
			"  daemon-reload) [ -e "+q(filepath.Join(h.ctl, "fail-daemon-reload"))+" ] && exit 1; exit 0 ;;\n"+
			"  enable) [ -e "+q(filepath.Join(h.ctl, "fail-enable"))+" ] && exit 1; : > "+q(h.timers)+"/\"$3\"; exit 0 ;;\n"+
			"  is-active) [ -e "+q(h.timers)+"/\"$3\" ]; exit $? ;;\n"+
			"  disable) [ \"$2\" = --now ] && rm -f "+q(h.timers)+"/\"$3\"; exit 0 ;;\n"+
			"  stop) rm -f "+q(h.timers)+"/\"$2\"; exit 0 ;;\n"+
			"esac\n"+
			"exit 0\n")
	}
	if fakes.systemdRun {
		h.fake("systemd-run", header+
			"[ -e "+q(filepath.Join(h.ctl, "fail-systemd-run"))+" ] && exit 1\n"+
			"[ -e "+q(filepath.Join(h.ctl, "systemd-run-no-timer"))+" ] && exit 0\n"+
			"for a in \"$@\"; do case $a in --unit=*) : > "+q(h.timers)+"/\"${a#--unit=}.timer\" ;; esac; done\n"+
			"exit 0\n")
	}
	if fakes.setsid {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		h.fake("setsid", header+
			"[ -e "+q(filepath.Join(h.ctl, "setsid-dead"))+" ] && exit 1\n"+
			fleetGuardTestSetsid+"=1 exec "+q(self)+" \"$@\"\n")
	}
	// Release any setsid job still sleeping and wait for it to finish before
	// the temp dir is removed.
	t.Cleanup(func() {
		_ = os.WriteFile(h.gate, nil, 0o600)
		matches, _ := filepath.Glob(filepath.Join(h.layout.stateDir, "*", "pid"))
		for _, pidFile := range matches {
			b, _ := os.ReadFile(pidFile) // #nosec G304 -- test temp path
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil || pid <= 1 {
				continue
			}
			for i := 0; i < 250 && syscall.Kill(pid, 0) == nil; i++ {
				time.Sleep(20 * time.Millisecond)
			}
		}
	})
	return h
}

func (h *guardShellHost) fake(name, script string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.bin, name), []byte(script), 0o700); err != nil { // #nosec G306 -- test fake must be executable
		h.t.Fatal(err)
	}
}

func (h *guardShellHost) control(name string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.ctl, name), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// command starts script in /bin/sh in its own process group, the way the agent
// runs shell.exec.
func (h *guardShellHost) command(script string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	c := exec.Command("/bin/sh", "-c", script) // #nosec G204 -- the command under test, run against fakes
	c.Env = []string{"PATH=" + h.bin}
	c.Dir = h.root
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	return c, &stdout, &stderr
}

func (h *guardShellHost) run(script string) (string, string, int) {
	h.t.Helper()
	c, stdout, stderr := h.command(script)
	err := c.Run()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return stdout.String(), stderr.String(), code
}

func (h *guardShellHost) arm(id, risky string) (string, string, int) {
	h.t.Helper()
	cmd, err := h.layout.armCommand(id, risky, "echo reverted >> "+shellQuote(h.reverts), guardTestSecs)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.run(cmd)
}

func (h *guardShellHost) confirm(id string) (string, string, int) {
	h.t.Helper()
	cmd, err := h.layout.confirmCommand(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.run(cmd)
}

func (h *guardShellHost) revert(id, fallback string) (string, string, int) {
	h.t.Helper()
	cmd, err := h.layout.revertCommand(id, fallback)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.run(cmd)
}

// fire runs the revert script the way a timer does.
func (h *guardShellHost) fire(id string) {
	h.t.Helper()
	if _, stderr, code := h.run("sh " + shellQuote(h.layout.script(id))); code != 0 {
		h.t.Fatalf("revert script exit %d: %s", code, stderr)
	}
}

// waitJobDone waits for a guard's setsid job to exit.
func (h *guardShellHost) waitJobDone(id string) {
	h.t.Helper()
	b, err := os.ReadFile(h.layout.pid(id))
	if err != nil {
		h.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		h.t.Fatalf("bad pid file %q", b)
	}
	h.waitFor("the setsid job to exit", func() bool { return syscall.Kill(pid, 0) != nil })
}

func (h *guardShellHost) logLines() []string {
	b, _ := os.ReadFile(h.log)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// logIndex returns the index of the first log line starting with prefix, or -1.
func (h *guardShellHost) logIndex(prefix string) int {
	for i, line := range h.logLines() {
		if strings.HasPrefix(line, prefix) {
			return i
		}
	}
	return -1
}

func (h *guardShellHost) revertRuns() int {
	b, err := os.ReadFile(h.reverts)
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "reverted\n")
}

func (h *guardShellHost) claim(id string) string {
	target, err := os.Readlink(h.layout.claim(id))
	if err != nil {
		return ""
	}
	return target
}

func (h *guardShellHost) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s; log=%q", what, h.logLines())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const riskyLogged = "echo risky >> log"

// FND-0448: the revert is armed, and seen to be live, before the risky command
// starts, on every arming path; the arm reports the path it used.
func TestGuardArmArmsTheRevertBeforeTheRiskyCommand(t *testing.T) {
	cases := []struct {
		name    string
		fakes   guardFakes
		control []string
		method  string
		armedBy string // the log line that shows the revert is live
		warn    string
	}{
		{"persistent systemd timer", guardFakes{systemctl: true, systemdRun: true, setsid: true, sha256sum: true}, nil,
			GuardMethodSystemdTimer, "systemctl is-active --quiet fleet-guard-web-01-1.timer", ""},
		{"transient systemd-run", guardFakes{systemctl: true, systemdRun: true, setsid: true, sha256sum: true}, []string{"fail-daemon-reload"},
			GuardMethodSystemdRun, "systemctl is-active --quiet fleet-guard-web-01-1.timer", "lost if the host reboots"},
		{"setsid", guardFakes{setsid: true, sha256sum: true}, nil,
			GuardMethodSetsid, "sleep 4242", "lost if the host reboots or the agent restarts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGuardShellHost(t, tc.fakes)
			for _, c := range tc.control {
				h.control(c)
			}
			stdout, stderr, code := h.arm("web-01-1", riskyLogged)
			if code != 0 {
				t.Fatalf("arm exit %d; stdout=%q stderr=%q", code, stdout, stderr)
			}
			if method, reported := ParseGuardArm(stdout); !reported || method != tc.method {
				t.Fatalf("arm reported %q (reported=%t), want %q; stdout=%q", method, reported, tc.method, stdout)
			}
			if tc.method == GuardMethodSetsid {
				h.waitFor("the setsid job to sleep", func() bool { return h.logIndex("sleep 4242") >= 0 })
			}
			armed, risky := h.logIndex(tc.armedBy), h.logIndex("risky")
			if armed < 0 || risky < 0 || armed > risky {
				t.Fatalf("revert must be live (%q) before the risky command runs; log=%q", tc.armedBy, h.logLines())
			}
			if tc.warn == "" && stderr != "" {
				t.Errorf("unexpected warning: %q", stderr)
			}
			if tc.warn != "" && !strings.Contains(stderr, tc.warn) {
				t.Errorf("stderr %q should warn %q", stderr, tc.warn)
			}
			if h.revertRuns() != 0 {
				t.Fatalf("the revert must not have run yet")
			}
		})
	}
}

// FND-0450: the preferred path is an enabled (so re-armed at boot) timer with
// the script and claim in the persistent state dir.
func TestGuardArmWritesAPersistentTimer(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, systemdRun: true, setsid: true, sha256sum: true})
	if _, stderr, code := h.arm("web-01-1", riskyLogged); code != 0 {
		t.Fatalf("arm exit %d: %s", code, stderr)
	}
	timer, err := os.ReadFile(filepath.Join(h.layout.unitDir, "fleet-guard-web-01-1.timer"))
	if err != nil {
		t.Fatal(err)
	}
	service, err := os.ReadFile(filepath.Join(h.layout.unitDir, "fleet-guard-web-01-1.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OnActiveSec=4242\n", "WantedBy=timers.target\n"} {
		if !strings.Contains(string(timer), want) {
			t.Errorf("timer unit missing %q:\n%s", want, timer)
		}
	}
	if !strings.Contains(string(service), "ExecStart=/bin/sh "+h.layout.script("web-01-1")+"\n") {
		t.Errorf("service unit does not run the revert script:\n%s", service)
	}
	if h.logIndex("systemctl enable --now fleet-guard-web-01-1.timer") < 0 {
		t.Errorf("the timer must be enabled so it is armed again after a reboot; log=%q", h.logLines())
	}
	if h.logIndex("systemd-run") >= 0 || h.logIndex("setsid") >= 0 {
		t.Errorf("only one revert may be armed; log=%q", h.logLines())
	}

	// Confirming removes the units, so nothing fires at the next boot.
	if stdout, stderr, code := h.confirm("web-01-1"); code != 0 || ParseGuardHostState(stdout) != GuardHostConfirmed {
		t.Fatalf("confirm exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, unit := range []string{"fleet-guard-web-01-1.timer", "fleet-guard-web-01-1.service"} {
		if _, err := os.Stat(filepath.Join(h.layout.unitDir, unit)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed on confirm (err=%v)", unit, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.timers, "fleet-guard-web-01-1.timer")); !os.IsNotExist(err) {
		t.Errorf("the timer should be stopped on confirm")
	}
}

// FND-0448: the agent SIGKILLs the exec's process group when the session is
// cancelled or times out. A kill during the risky command must leave the
// revert armed, and it must still fire.
func TestGuardRevertSurvivesTheArmingShellBeingKilled(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{setsid: true, sha256sum: true})
	cmd, err := h.layout.armCommand("web-01-1", "echo risky >> log; exec cat", "echo reverted >> "+shellQuote(h.reverts), guardTestSecs)
	if err != nil {
		t.Fatal(err)
	}
	c, stdout, _ := h.command(cmd)
	stdin, err := c.StdinPipe() // held open: the risky `cat` blocks until the kill
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	h.waitFor("the risky command to start", func() bool { return h.logIndex("risky") >= 0 })
	if err := syscall.Kill(-c.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if method, _ := ParseGuardArm(stdout.String()); method != GuardMethodSetsid {
		t.Fatalf("arm should have reported the setsid revert before the risky command; stdout=%q", stdout.String())
	}
	if h.revertRuns() != 0 {
		t.Fatal("the revert ran before its deadline")
	}
	if err := os.WriteFile(h.gate, nil, 0o600); err != nil { // the deadline passes
		t.Fatal(err)
	}
	h.waitFor("the revert to fire after the arming shell was killed", func() bool { return h.revertRuns() == 1 })
	if got := h.claim("web-01-1"); got != string(GuardHostFired) {
		t.Errorf("claim = %q, want fired", got)
	}
}

// FND-0448/FND-0452: when no revert can be armed the risky command never runs,
// and the failure is reported as "not armed", distinct from a failed risky
// command. A half-armed revert is neutralized by the "aborted" claim.
func TestGuardArmFailsClosedWhenNoRevertIsLive(t *testing.T) {
	cases := []struct {
		name    string
		fakes   guardFakes
		control []string
	}{
		{"no timer tool at all", guardFakes{sha256sum: true}, nil},
		{"systemd-run succeeds but no timer is active", guardFakes{systemctl: true, systemdRun: true, sha256sum: true},
			[]string{"fail-enable", "systemd-run-no-timer"}},
		{"setsid job never starts", guardFakes{setsid: true, sha256sum: true}, []string{"setsid-dead"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGuardShellHost(t, tc.fakes)
			for _, c := range tc.control {
				h.control(c)
			}
			stdout, stderr, code := h.arm("web-01-1", riskyLogged)
			if code == 0 {
				t.Fatalf("arm must fail; stdout=%q", stdout)
			}
			if method, reported := ParseGuardArm(stdout); !reported || method != "" {
				t.Fatalf("arm must report not-armed; stdout=%q", stdout)
			}
			if h.logIndex("risky") >= 0 {
				t.Fatalf("the risky command ran without a live revert; log=%q", h.logLines())
			}
			if !strings.Contains(stderr, "the risky command was NOT run") {
				t.Errorf("stderr should say the risky command did not run: %q", stderr)
			}
			if got := h.claim("web-01-1"); got != string(GuardHostAborted) {
				t.Errorf("claim = %q, want aborted", got)
			}
			h.fire("web-01-1") // a half-armed timer firing later does nothing
			if h.revertRuns() != 0 {
				t.Error("an aborted guard's revert ran")
			}
		})
	}
}

// FND-0452: a failed risky command still leaves the revert armed; the arm
// reports armed and exits with the risky command's status.
func TestGuardArmFailedRiskyCommandKeepsTheRevertArmed(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: true})
	stdout, _, code := h.arm("web-01-1", "exit 1")
	if code != 1 {
		t.Fatalf("exit = %d, want the risky command's 1", code)
	}
	if method, _ := ParseGuardArm(stdout); method != GuardMethodSystemdTimer {
		t.Fatalf("a failed risky command must still report the armed revert; stdout=%q", stdout)
	}
	if _, err := os.Stat(filepath.Join(h.timers, "fleet-guard-web-01-1.timer")); err != nil {
		t.Fatalf("the timer should stay armed: %v", err)
	}
}

// FND-0451/FND-0453: an id this host has seen before is refused before
// anything is written or run, so a stale or concurrent guard with the same id
// keeps its own script, timer and claim.
func TestGuardArmRefusesAnIDTheHostAlreadyUsed(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: true})
	if _, stderr, code := h.arm("web-01-1", riskyLogged); code != 0 {
		t.Fatalf("first arm exit %d: %s", code, stderr)
	}
	before, err := os.ReadFile(h.layout.script("web-01-1"))
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := h.layout.armCommand("web-01-1", "echo second >> log", "echo second-undo", guardTestSecs)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := h.run(cmd)
	if code == 0 || !strings.Contains(stderr, "already used on this host") {
		t.Fatalf("a reused id must be refused; exit %d stderr=%q", code, stderr)
	}
	if method, reported := ParseGuardArm(stdout); !reported || method != "" {
		t.Errorf("a refused arm must report not-armed; stdout=%q", stdout)
	}
	if h.logIndex("second") >= 0 {
		t.Error("the second risky command ran")
	}
	after, _ := os.ReadFile(h.layout.script("web-01-1"))
	if !bytes.Equal(before, after) {
		t.Error("the first guard's revert script was overwritten")
	}
	if got := h.claim("web-01-1"); got != "" {
		t.Errorf("the first guard's claim was touched: %q", got)
	}
}

// FND-0453: a revert script that was not written in full is caught, whether
// or not the write reported an error, with and without sha256sum.
func TestGuardArmChecksTheWrittenRevertScript(t *testing.T) {
	for _, withHash := range []bool{true, false} {
		for _, catExit := range []int{0, 1} {
			name := "sha256sum=" + strconv.FormatBool(withHash) + "/cat-exit=" + strconv.Itoa(catExit)
			t.Run(name, func(t *testing.T) {
				h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: withHash})
				// A cat that writes only the first line, like a write cut off by
				// a full disk.
				_ = os.Remove(filepath.Join(h.bin, "cat"))
				h.fake("cat", "#!/bin/sh\nIFS= read -r line; printf '%s\\n' \"$line\"\nexit "+strconv.Itoa(catExit)+"\n")
				stdout, stderr, code := h.arm("web-01-1", riskyLogged)
				if code == 0 {
					t.Fatalf("arm must fail on a short write; stdout=%q", stdout)
				}
				if h.logIndex("risky") >= 0 {
					t.Fatal("the risky command ran with a truncated revert script")
				}
				if !strings.Contains(stderr, "revert script") {
					t.Errorf("stderr should name the revert script: %q", stderr)
				}
				if _, err := os.Stat(h.layout.script("web-01-1")); !os.IsNotExist(err) {
					t.Errorf("a bad script must not be installed (err=%v)", err)
				}
			})
		}
	}
	// And the full write passes the size check when there is no sha256sum.
	h := newGuardShellHost(t, guardFakes{systemctl: true})
	if _, stderr, code := h.arm("web-01-1", riskyLogged); code != 0 {
		t.Fatalf("arm without sha256sum exit %d: %s", code, stderr)
	}
}

// FND-0449: once the revert has fired, confirm reports it and fails instead of
// claiming the change was kept; revert does not run the undo a second time;
// and the timer firing again (after a reboot) is a no-op.
func TestGuardConfirmAfterTheRevertFiredFails(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: true})
	if _, stderr, code := h.arm("web-01-1", riskyLogged); code != 0 {
		t.Fatalf("arm exit %d: %s", code, stderr)
	}
	logged := len(h.logLines())
	h.fire("web-01-1")
	if h.revertRuns() != 1 {
		t.Fatalf("revert runs = %d, want 1", h.revertRuns())
	}
	// Fired by its timer, the script only disables the timer for the next
	// boot: it stops nothing and does not reload systemd from inside the
	// service the timer started.
	if got := h.logLines()[logged:]; len(got) != 1 || got[0] != "systemctl disable fleet-guard-web-01-1.timer" {
		t.Errorf("the fired script ran %q, want only the disable", got)
	}
	stdout, stderr, code := h.confirm("web-01-1")
	if code == 0 {
		t.Fatalf("confirm after the revert fired must fail; stdout=%q", stdout)
	}
	if got := ParseGuardHostState(stdout); got != GuardHostFired {
		t.Fatalf("confirm reported %q, want fired; stderr=%q", got, stderr)
	}
	if !strings.Contains(stderr, "too late") {
		t.Errorf("stderr should say it is too late: %q", stderr)
	}
	stdout, _, code = h.revert("web-01-1", "echo reverted >> "+shellQuote(h.reverts))
	if code == 0 || ParseGuardHostState(stdout) != GuardHostFired {
		t.Fatalf("revert after the fire must report fired; exit %d stdout=%q", code, stdout)
	}
	h.fire("web-01-1")
	if h.revertRuns() != 1 {
		t.Fatalf("the undo ran %d times, want once", h.revertRuns())
	}
}

// A confirm in time wins the claim: the timer firing afterwards, or a later
// revert, does nothing, and a repeated confirm still succeeds.
func TestGuardConfirmInTimeStopsTheRevert(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{setsid: true, sha256sum: true})
	if _, stderr, code := h.arm("web-01-1", riskyLogged); code != 0 {
		t.Fatalf("arm exit %d: %s", code, stderr)
	}
	for i := 0; i < 2; i++ {
		if stdout, stderr, code := h.confirm("web-01-1"); code != 0 || ParseGuardHostState(stdout) != GuardHostConfirmed {
			t.Fatalf("confirm #%d exit %d stdout=%q stderr=%q", i+1, code, stdout, stderr)
		}
	}
	if err := os.WriteFile(h.gate, nil, 0o600); err != nil { // the setsid job's deadline passes
		t.Fatal(err)
	}
	h.waitJobDone("web-01-1")
	h.fire("web-01-1")
	stdout, _, code := h.revert("web-01-1", "echo reverted >> "+shellQuote(h.reverts))
	if code == 0 || ParseGuardHostState(stdout) != GuardHostConfirmed {
		t.Fatalf("revert after confirm must be refused; exit %d stdout=%q", code, stdout)
	}
	if h.revertRuns() != 0 {
		t.Fatalf("a confirmed guard was reverted %d times", h.revertRuns())
	}
}

// `fleet revert` runs the undo once, exits with its status, and a timer that
// fires afterwards does nothing.
func TestGuardRevertNowRunsTheUndoOnce(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: true})
	cmd, err := h.layout.armCommand("web-01-1", riskyLogged, "echo reverted >> "+shellQuote(h.reverts)+"; exit 7", guardTestSecs)
	if err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := h.run(cmd); code != 0 {
		t.Fatalf("arm exit %d: %s", code, stderr)
	}
	stdout, _, code := h.revert("web-01-1", "")
	if code != 7 || ParseGuardHostState(stdout) != GuardHostReverting {
		t.Fatalf("revert exit %d (want the undo's 7) stdout=%q", code, stdout)
	}
	if _, err := os.Stat(filepath.Join(h.timers, "fleet-guard-web-01-1.timer")); !os.IsNotExist(err) {
		t.Error("revert should stop the timer")
	}
	_, _, _ = h.run("sh " + shellQuote(h.layout.script("web-01-1"))) // the timer fires late
	stdout, _, code = h.revert("web-01-1", "")
	if code == 0 || ParseGuardHostState(stdout) != GuardHostReverted {
		t.Fatalf("a second revert must report reverted; exit %d stdout=%q", code, stdout)
	}
	if h.revertRuns() != 1 {
		t.Fatalf("the undo ran %d times, want once", h.revertRuns())
	}
}

// Guards armed by an older fleet (script and .ok sentinel in /run) are still
// confirmed and reverted the old way; with no state at all, confirm fails and
// revert runs the stored command.
func TestGuardConfirmAndRevertLegacyAndUnknownGuards(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{systemctl: true, sha256sum: true})
	legacy := h.layout.legacyScript("old-1")
	if err := os.WriteFile(legacy, []byte("#!/bin/sh\n[ -f "+shellQuote(h.layout.legacyOK("old-1"))+" ] && exit 0\necho reverted >> "+shellQuote(h.reverts)+"\n"), 0o700); err != nil { // #nosec G306 -- test script
		t.Fatal(err)
	}
	if stdout, _, code := h.confirm("old-1"); code != 0 || ParseGuardHostState(stdout) != GuardHostLegacy {
		t.Fatalf("legacy confirm exit %d stdout=%q", code, stdout)
	}
	if _, err := os.Stat(h.layout.legacyOK("old-1")); err != nil {
		t.Errorf("legacy confirm should touch the .ok sentinel: %v", err)
	}
	if stdout, _, code := h.revert("old-1", ""); code != 0 || ParseGuardHostState(stdout) != GuardHostLegacy || h.revertRuns() != 1 {
		t.Fatalf("legacy revert exit %d stdout=%q runs=%d", code, stdout, h.revertRuns())
	}

	if stdout, _, code := h.confirm("never-1"); code == 0 || ParseGuardHostState(stdout) != GuardHostUnknown {
		t.Fatalf("confirm with no state must fail as unknown; exit %d stdout=%q", code, stdout)
	}
	if stdout, _, code := h.revert("never-1", "echo reverted >> "+shellQuote(h.reverts)); code != 0 || ParseGuardHostState(stdout) != GuardHostUnknown || h.revertRuns() != 2 {
		t.Fatalf("revert with no state should run the stored command; exit %d stdout=%q runs=%d", code, stdout, h.revertRuns())
	}
	if _, stderr, code := h.revert("never-2", ""); code == 0 || !strings.Contains(stderr, "no stored revert command") {
		t.Fatalf("revert with no state and no stored command must fail; exit %d stderr=%q", code, stderr)
	}
}

// The guard's files are private (umask 077), but the operator's risky command,
// and the revert when the setsid job runs it, keep the caller's umask.
func TestGuardArmKeepsTheCallersUmaskForTheOperatorsCommands(t *testing.T) {
	h := newGuardShellHost(t, guardFakes{setsid: true, sha256sum: true})
	baseline, _, _ := h.run("umask")
	baseline = strings.TrimSpace(baseline)
	if baseline == "0077" || baseline == "077" {
		t.Skip("the test's own umask is 077; nothing to tell apart")
	}
	umasks := filepath.Join(h.root, "umasks")
	cmd, err := h.layout.armCommand("web-01-1", "umask >> "+shellQuote(umasks), "umask >> "+shellQuote(umasks), guardTestSecs)
	if err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := h.run(cmd); code != 0 {
		t.Fatalf("arm exit %d: %s", code, stderr)
	}
	if err := os.WriteFile(h.gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.waitJobDone("web-01-1")
	b, _ := os.ReadFile(umasks) // #nosec G304 -- test temp path
	got := strings.Fields(string(b))
	if len(got) != 2 || got[0] != baseline || got[1] != baseline {
		t.Fatalf("risky and revert ran with umask %q, want %q for both", got, baseline)
	}
	info, err := os.Stat(h.layout.script("web-01-1"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("revert script mode = %v, want 0700", info.Mode().Perm())
	}
}
