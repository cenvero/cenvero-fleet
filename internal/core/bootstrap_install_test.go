// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"debug/elf"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// bootstrapSandbox runs a generated bootstrap script against a temp directory:
// every system path in it (/opt, /etc, /var/lib) is moved under root, and
// sudo, systemctl and sleep are fakes. systemctl records its arguments in
// systemctl.log and answers is-active with $IS_ACTIVE_EXIT.
type bootstrapSandbox struct {
	root    string
	fakeBin string
	log     string
	cfg     resolvedBootstrapConfig
}

func newBootstrapSandbox(t *testing.T, agent string) *bootstrapSandbox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the bootstrap script is POSIX shell")
	}
	root := t.TempDir()
	s := &bootstrapSandbox{root: root, fakeBin: filepath.Join(root, "fakebin"), log: filepath.Join(root, "systemctl.log")}
	stage := filepath.Join(root, "stage")
	for _, dir := range []string{s.fakeBin, stage, filepath.Join(root, "etc", "systemd", "system"), filepath.Join(root, "opt", "cenvero-fleet")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable(t, filepath.Join(s.fakeBin, "sudo"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SUDO_LOG\"\nexec \"$@\"\n")
	writeExecutable(t, filepath.Join(s.fakeBin, "sleep"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(s.fakeBin, "systemctl"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\n"+
		"case \"$1\" in is-active) exit \"${IS_ACTIVE_EXIT:-0}\" ;; status) echo 'fake status output' ;; esac\nexit 0\n")
	// The agent already installed and running from an earlier bootstrap.
	if err := os.WriteFile(filepath.Join(root, "opt", "cenvero-fleet", "fleet-agent"), []byte("old agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(stage, "agent.bin"), agent)
	if err := os.WriteFile(filepath.Join(stage, "agent.service"), []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "agent.keys"), []byte("ssh-ed25519 AAAA test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.cfg = resolvedBootstrapConfig{
		serviceName:            defaultServiceName,
		useSudo:                true,
		tempBinaryPath:         filepath.Join(stage, "agent.bin"),
		tempUnitPath:           filepath.Join(stage, "agent.service"),
		tempScriptPath:         filepath.Join(stage, "install.sh"),
		tempAuthorizedKeysPath: filepath.Join(stage, "agent.keys"),
		tempEnrollTokenPath:    filepath.Join(stage, "agent.enroll"),
		enrollTokenPath:        TargetPathPOSIX.Join(defaultStateDir, "enroll.token"),
	}
	return s
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil { // #nosec G306 -- test fake
		t.Fatal(err)
	}
}

func (s *bootstrapSandbox) run(t *testing.T, env ...string) (string, error) {
	t.Helper()
	script := buildBootstrapScript(ServerRecord{Name: "web-01", Mode: transport.ModeDirect}, s.cfg, true)
	script = strings.NewReplacer("/opt/", s.root+"/opt/", "/etc/", s.root+"/etc/", "/var/lib/", s.root+"/var/lib/").Replace(script)
	for _, system := range []string{"/opt/", "/etc/", "/var/lib/"} {
		if strings.Count(script, system) != strings.Count(script, s.root+system) {
			t.Fatalf("the sandboxed script still names a real %s path:\n%s", system, script)
		}
	}
	if err := os.WriteFile(s.cfg.tempScriptPath, []byte(script), 0o700); err != nil { // #nosec G306 -- test script
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", s.cfg.tempScriptPath)
	cmd.Env = append([]string{"PATH=" + s.fakeBin + ":/usr/bin:/bin", "HOME=" + s.root, "SYSTEMCTL_LOG=" + s.log, "SUDO_LOG=" + filepath.Join(s.root, "sudo.log")}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *bootstrapSandbox) systemctlCalls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(s.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (s *bootstrapSandbox) installedAgent(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.root, "opt", "cenvero-fleet", "fleet-agent"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// FND-0265: re-running bootstrap on a host whose agent is already running
// restarts it, so the new binary and unit are what runs.
func TestBootstrapScriptRestartsARunningAgent(t *testing.T) {
	const agent = "#!/bin/sh\necho 'Cenvero Fleet agent v9'\n"
	s := newBootstrapSandbox(t, agent)
	out, err := s.run(t)
	if err != nil {
		t.Fatalf("bootstrap script failed: %v\n%s", err, out)
	}
	unit := defaultServiceName + ".service"
	want := []string{"daemon-reload", "enable " + unit, "restart " + unit, "is-active --quiet " + unit}
	got := s.systemctlCalls(t)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("systemctl calls = %q, want %q", got, want)
	}
	if s.installedAgent(t) != agent {
		t.Fatal("the new agent binary was not installed")
	}
	if _, err := os.Stat(filepath.Join(s.root, "opt", "cenvero-fleet", "fleet-agent.new")); !os.IsNotExist(err) {
		t.Fatalf("the trial copy of the agent was left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.root, "etc", "systemd", "system", unit)); err != nil {
		t.Fatalf("unit not installed: %v", err)
	}
	// The trial run goes through sudo like the service will: the agent
	// directory need not be open to the login user.
	sudoLog, err := os.ReadFile(filepath.Join(s.root, "sudo.log"))
	if err != nil || !strings.Contains(string(sudoLog), s.root+"/opt/cenvero-fleet/fleet-agent.new --version\n") {
		t.Fatalf("the new agent was not tried through sudo: %v\n%s", err, sudoLog)
	}
}

// FND-0265: an agent that does not stay up after the restart fails the
// bootstrap, so the controller does not record the new settings as live.
func TestBootstrapScriptFailsWhenTheAgentDoesNotStayRunning(t *testing.T) {
	s := newBootstrapSandbox(t, "#!/bin/sh\nexit 0\n")
	out, err := s.run(t, "IS_ACTIVE_EXIT=3")
	if err == nil {
		t.Fatalf("bootstrap script succeeded although the service is not active:\n%s", out)
	}
	if !strings.Contains(out, "did not stay running") || !strings.Contains(out, "fake status output") {
		t.Fatalf("failure does not say why:\n%s", out)
	}
}

// FND-0266: a binary that cannot run on the target (another architecture,
// another OS, not a program) never replaces the installed agent.
func TestBootstrapScriptKeepsTheInstalledAgentWhenTheNewOneDoesNotRun(t *testing.T) {
	s := newBootstrapSandbox(t, "#!/bin/sh\nexit 126\n")
	out, err := s.run(t)
	if err == nil {
		t.Fatalf("bootstrap script accepted a binary that does not run:\n%s", out)
	}
	if !strings.Contains(out, "does not run on this host") {
		t.Fatalf("failure does not say why:\n%s", out)
	}
	if s.installedAgent(t) != "old agent" {
		t.Fatal("a binary that does not run replaced the installed agent")
	}
	if _, err := os.Stat(filepath.Join(s.root, "opt", "cenvero-fleet", "fleet-agent.new")); !os.IsNotExist(err) {
		t.Fatalf("the trial copy of the agent was left behind: %v", err)
	}
	if calls := s.systemctlCalls(t); len(calls) != 0 {
		t.Fatalf("systemctl ran for a binary that does not run: %q", calls)
	}
}

// FND-0266: when the binary's ELF header names its machine, a host of another
// architecture is refused before anything is changed.
func TestBootstrapScriptRefusesAHostOfAnotherArchitecture(t *testing.T) {
	s := newBootstrapSandbox(t, "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(s.fakeBin, "uname"), "#!/bin/sh\necho mips64\n")
	s.cfg.agentArchs = []string{"aarch64", "arm64"}
	out, err := s.run(t)
	if err == nil {
		t.Fatalf("bootstrap script installed an arm64 agent on a mips64 host:\n%s", out)
	}
	if !strings.Contains(out, "built for aarch64, but this host is mips64") {
		t.Fatalf("failure does not say why:\n%s", out)
	}
	if s.installedAgent(t) != "old agent" || len(s.systemctlCalls(t)) != 0 {
		t.Fatal("the host was changed before the architecture check")
	}

	// The same binary on a matching host goes ahead.
	writeExecutable(t, filepath.Join(s.fakeBin, "uname"), "#!/bin/sh\necho aarch64\n")
	if out, err := s.run(t); err != nil {
		t.Fatalf("bootstrap on a matching host failed: %v\n%s", err, out)
	}
}

// The unit keeps detached work (setsid guard reverts and jobs) alive across an
// agent restart: systemd signals only the agent process.
func TestAgentServiceUnitDoesNotKillDetachedWorkOnRestart(t *testing.T) {
	for _, mode := range []transport.Mode{transport.ModeDirect, transport.ModeReverse} {
		unit, err := buildAgentServiceUnit(ServerRecord{Name: "web-01", Mode: mode}, resolvedBootstrapConfig{
			agentListenAddr: "0.0.0.0:2222", controllerAddress: "203.0.113.7:9443", controllerFingerprint: "SHA256:x",
			enrollTokenPath: TargetPathPOSIX.Join(defaultStateDir, "enroll.token"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(unit, "KillMode=") != 1 || !strings.Contains(unit, "\nKillMode=process\n") {
			t.Fatalf("%s unit does not set KillMode=process:\n%s", mode, unit)
		}
		service := unit[strings.Index(unit, "[Service]"):strings.Index(unit, "[Install]")]
		if !strings.Contains(service, "KillMode=process") {
			t.Fatalf("%s unit sets KillMode outside [Service]:\n%s", mode, unit)
		}
	}
}

func elfHeaderForTest(class elf.Class, data elf.Data, abi elf.OSABI, kind elf.Type, machine elf.Machine) []byte {
	var order binary.ByteOrder = binary.LittleEndian
	if data == elf.ELFDATA2MSB {
		order = binary.BigEndian
	}
	h := make([]byte, 64)
	copy(h, elf.ELFMAG)
	h[elf.EI_CLASS] = byte(class)
	h[elf.EI_DATA] = byte(data)
	h[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	h[elf.EI_OSABI] = byte(abi)
	order.PutUint16(h[16:], uint16(kind))
	order.PutUint16(h[18:], uint16(machine))
	return h
}

func TestAgentBinaryArchitectures(t *testing.T) {
	le, none := elf.ELFDATA2LSB, elf.ELFOSABI_NONE
	good := []struct {
		data []byte
		want string
	}{
		{elfHeaderForTest(elf.ELFCLASS64, le, none, elf.ET_EXEC, elf.EM_X86_64), "x86_64|amd64"},
		{elfHeaderForTest(elf.ELFCLASS64, le, elf.ELFOSABI_LINUX, elf.ET_DYN, elf.EM_AARCH64), "aarch64|arm64"},
		{elfHeaderForTest(elf.ELFCLASS32, le, none, elf.ET_EXEC, elf.EM_ARM), "armv7l|armv7"},
		// No known format: the target decides (the binary must run there).
		{[]byte("binary"), ""},
		{nil, ""},
	}
	for _, tc := range good {
		archs, err := agentBinaryArchitectures(tc.data)
		if err != nil || strings.Join(archs, "|") != tc.want {
			t.Errorf("agentBinaryArchitectures(%q) = %v, %v; want %s", tc.data[:min(len(tc.data), 8)], archs, err, tc.want)
		}
	}
	bad := map[string][]byte{
		"macOS":            {0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1},
		"macOS universal":  {0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 2},
		"Windows":          []byte("MZ\x90\x00"),
		"FreeBSD":          elfHeaderForTest(elf.ELFCLASS64, le, elf.ELFOSABI_FREEBSD, elf.ET_EXEC, elf.EM_X86_64),
		"object file":      elfHeaderForTest(elf.ELFCLASS64, le, none, elf.ET_REL, elf.EM_X86_64),
		"unsupported arch": elfHeaderForTest(elf.ELFCLASS64, elf.ELFDATA2MSB, none, elf.ET_EXEC, elf.EM_S390),
		"truncated":        []byte("\x7fELF\x02\x01"),
	}
	for name, data := range bad {
		if archs, err := agentBinaryArchitectures(data); err == nil {
			t.Errorf("%s binary accepted as a Linux agent (%v)", name, archs)
		}
	}
}

// FND-0266: a dist/fleet-agent in whatever directory the operator runs fleet
// from is never picked up implicitly, and a named --agent-binary that is
// missing is an error, not a cue to take another file.
func TestResolveAgentBinaryPathIgnoresTheWorkingDirectory(t *testing.T) {
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "dist"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(work, "dist", "fleet-agent"), "planted")
	t.Chdir(work)
	t.Setenv("PATH", t.TempDir())
	if got, err := resolveAgentBinaryPath(""); err == nil {
		t.Fatalf("resolveAgentBinaryPath picked %s without --agent-binary", got)
	}
	// Named explicitly, a dist/ build is fine.
	if got, err := resolveAgentBinaryPath(filepath.Join("dist", "fleet-agent")); err != nil || got != filepath.Join("dist", "fleet-agent") {
		t.Fatalf("explicit dist/fleet-agent = %q, %v", got, err)
	}

	pathDir := t.TempDir()
	writeExecutable(t, filepath.Join(pathDir, "fleet-agent"), "on PATH")
	t.Setenv("PATH", pathDir)
	if _, err := resolveAgentBinaryPath(filepath.Join(work, "missing-agent")); err == nil {
		t.Fatal("a missing --agent-binary fell back to another binary")
	}
	if runtime.GOOS == "windows" {
		return // PATH lookup there wants fleet-agent.exe; the agent is a Linux binary anyway
	}
	if got, err := resolveAgentBinaryPath(""); err != nil || got != filepath.Join(pathDir, "fleet-agent") {
		t.Fatalf("dev-build PATH lookup = %q, %v", got, err)
	}
}

func newBootstrapTestApp(t *testing.T) *App {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if err := app.AddServer(ServerRecord{Name: "web-01", Address: "192.0.2.10", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	return app
}

// FND-0266: a release build without --agent-binary has the target download the
// signed release (verified by the controller) instead of uploading whatever
// fleet-agent it finds locally. Not parallel: it sets version.Version.
func TestBootstrapReleaseBuildInstallsTheVerifiedRelease(t *testing.T) {
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "dist"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(work, "dist", "fleet-agent"), "planted")
	pathDir := t.TempDir()
	writeExecutable(t, filepath.Join(pathDir, "fleet-agent"), "on PATH")
	t.Chdir(work)
	t.Setenv("PATH", pathDir)
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	version.Version = "v1.2.3"

	app := newBootstrapTestApp(t)
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	result, err := app.BootstrapServer("web-01", BootstrapOptions{LoginUser: "root"})
	if err != nil {
		t.Fatalf("BootstrapServer() error = %v", err)
	}
	if len(executor.requests) != 1 {
		t.Fatalf("bootstrap requests = %d", len(executor.requests))
	}
	req := executor.requests[0]
	if req.AgentRelease == nil || req.AgentRelease.Version != "v1.2.3" || req.AgentRelease.DestinationPath != req.StagingDir+"/agent.bin" {
		t.Fatalf("release build did not request the verified release: %+v", req.AgentRelease)
	}
	for _, upload := range req.Uploads {
		if string(upload.Content) == "planted" || string(upload.Content) == "on PATH" || strings.HasSuffix(upload.Path, "/agent.bin") {
			t.Fatalf("release build uploaded a local agent binary as %s", upload.Path)
		}
	}
	if result.AgentBinaryPath != "" {
		t.Fatalf("result names a local agent binary %q", result.AgentBinaryPath)
	}
	if !strings.Contains(string(req.Uploads[len(req.Uploads)-1].Content), `install -m 0755 "$TEMP_BIN" "$NEW_BIN"`) {
		t.Fatal("the install script does not install the staged release")
	}

	// --print-script needs no local binary either.
	if _, err := app.BootstrapServer("web-01", BootstrapOptions{PrintScript: true}); err != nil {
		t.Fatalf("print-script in a release build: %v", err)
	}

	// An explicit --agent-binary is still uploaded, and a macOS build refused.
	explicit := filepath.Join(t.TempDir(), "fleet-agent")
	writeExecutable(t, explicit, "explicit agent")
	if _, err := app.BootstrapServer("web-01", BootstrapOptions{LoginUser: "root", AgentBinaryPath: explicit}); err != nil {
		t.Fatal(err)
	}
	if got := executor.requests[len(executor.requests)-1]; got.AgentRelease != nil || string(got.Uploads[0].Content) != "explicit agent" {
		t.Fatalf("explicit --agent-binary not uploaded: %+v", got.AgentRelease)
	}
	macBinary := filepath.Join(t.TempDir(), "fleet-agent-darwin")
	if err := os.WriteFile(macBinary, []byte{0xcf, 0xfa, 0xed, 0xfe, 0x0c, 0, 0, 1}, 0o700); err != nil {
		t.Fatal(err)
	}
	before := len(executor.requests)
	if _, err := app.BootstrapServer("web-01", BootstrapOptions{LoginUser: "root", AgentBinaryPath: macBinary}); err == nil || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("macOS agent binary accepted: %v", err)
	}
	if len(executor.requests) != before {
		t.Fatal("a refused agent binary still reached the target")
	}
}

// FND-0266: a development build without --agent-binary does not fall back to
// the working directory's dist/fleet-agent. Not parallel: it sets
// version.Version.
func TestBootstrapDevBuildIgnoresDistInTheWorkingDirectory(t *testing.T) {
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "dist"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(work, "dist", "fleet-agent"), "planted")
	t.Chdir(work)
	t.Setenv("PATH", t.TempDir())
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	version.Version = "dev"

	app := newBootstrapTestApp(t)
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	if _, err := app.BootstrapServer("web-01", BootstrapOptions{LoginUser: "root"}); err == nil {
		t.Fatal("dev bootstrap picked up dist/fleet-agent from the working directory")
	}
	if len(executor.requests) != 0 {
		t.Fatal("bootstrap reached the target")
	}
}
