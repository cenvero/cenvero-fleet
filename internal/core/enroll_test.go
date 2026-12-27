// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

const newAgent = "#!/bin/sh\necho 'Cenvero Fleet agent v9'\n"

// agentArchive is a release of the agent.
func agentArchive(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: "release/fleet-agent", Mode: 0o755, Size: int64(len(newAgent))}); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(newAgent))
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// release makes archive the agent there is to download.
func release(t *testing.T, archive []byte) {
	t.Helper()
	sum := sha256.Sum256(archive)
	before := agentReleases
	t.Cleanup(func() { agentReleases = before })
	agentReleases = func(context.Context, *App) ([]selectedAgentRelease, error) {
		one := selectedAgentRelease{target: agentLinuxTargets[0]}
		one.info.URL, one.info.SHA256 = "https://releases.example/agent.tar.gz", hex.EncodeToString(sum[:])
		return []selectedAgentRelease{one}, nil
	}
}

func enrollApp(t *testing.T) *App {
	t.Helper()
	app := newBootstrapTestApp(t)
	app.Config.Runtime.ListenAddress = "0.0.0.0:9443"
	return app
}

func TestANewServerGetsItsAgentFromAScript(t *testing.T) {
	archive := agentArchive(t)
	release(t, archive)
	app := enrollApp(t)
	e, err := app.StartEnroll(t.Context(), "web-09", "fleet.example", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if e.Controller != "fleet.example:9443" || e.NoScript != "" || time.Until(e.Until) > time.Hour || time.Until(e.Until) < 50*time.Minute {
		t.Errorf("%+v", e)
	}
	random, _, _ := strings.Cut(e.Code, ".")
	if len(random) != 48 || strings.Contains(e.Script, random) {
		t.Fatal("the code is in the script")
	}
	if !strings.Contains(e.Script, e.Fingerprint) {
		t.Error("the agent would trust any controller")
	}

	// It is run in a folder that stands for the whole system.
	run := func(t *testing.T, served []byte, code, enrolled string) (*bootstrapSandbox, string, error) {
		t.Helper()
		s := newBootstrapSandbox(t, "unused")
		if err := os.Remove(filepath.Join(s.root, "opt", "cenvero-fleet", "fleet-agent")); err != nil {
			t.Fatal(err)
		}
		download := filepath.Join(s.root, "download")
		if err := os.WriteFile(download, served, 0o600); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(s.fakeBin, "id"), "#!/bin/sh\necho 0\n")
		writeExecutable(t, filepath.Join(s.fakeBin, "uname"), "#!/bin/sh\necho x86_64\n")
		writeExecutable(t, filepath.Join(s.fakeBin, "curl"), "#!/bin/sh\necho \"$*\" >> \"$HOME/curl.log\"\nwhile [ \"$1\" != -o ]; do shift; done\ncp \"$HOME/download\" \"$2\"\n")
		if runtime.GOOS == "darwin" { // the script is for Linux, where it is always there
			writeExecutable(t, filepath.Join(s.fakeBin, "sha256sum"), "#!/bin/sh\nexec /usr/bin/shasum -a 256 \"$@\"\n")
		}
		// The agent has shown the code, or not.
		writeExecutable(t, filepath.Join(s.fakeBin, "sleep"), "#!/bin/sh\n"+enrolled+"\nexit 0\n")
		script := e.Script
		stage := script[strings.Index(script, "STAGE=")+len("STAGE="):]
		stage = strings.Trim(stage[:strings.Index(stage, "\n")], "'")
		script = strings.ReplaceAll(script, stage, filepath.Join(s.root, "staging"))
		script = strings.NewReplacer("/opt/", s.root+"/opt/", "/etc/", s.root+"/etc/", "/var/lib/", s.root+"/var/lib/", "/run/", s.root+"/run/").Replace(script)
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Stdin = strings.NewReader(code + "\n")
		cmd.Env = []string{"PATH=" + s.fakeBin + ":/usr/bin:/bin", "HOME=" + s.root, "SYSTEMCTL_LOG=" + s.log, "SUDO_LOG=" + filepath.Join(s.root, "sudo.log")}
		out, err := cmd.CombinedOutput()
		if strings.Contains(string(out), random) {
			t.Error("the code is shown")
		}
		if _, err := os.Stat(filepath.Join(s.root, "staging")); err == nil {
			t.Error("the code and the agent are left behind")
		}
		return s, string(out), err
	}

	s, out, err := run(t, archive, e.Code, `rm -f "$HOME/var/lib/cenvero-fleet-agent/enroll.token"`)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s.installedAgent(t) != newAgent || !strings.Contains(out, "This server is connected to Fleet") {
		t.Errorf("not installed:\n%s", out)
	}
	unit, err := os.ReadFile(s.unitPath())
	if err != nil || !strings.Contains(string(unit), "fleet.example:9443") || !strings.Contains(string(unit), "web-09") || strings.Contains(string(unit), random) {
		t.Errorf("the unit: %v\n%s", err, unit)
	}
	if log, _ := os.ReadFile(filepath.Join(s.root, "curl.log")); !strings.Contains(string(log), "https://releases.example/agent.tar.gz") || strings.Contains(string(log), random) {
		t.Errorf("downloaded with %s", log)
	}

	s, out, err = run(t, archive, e.Code, "")
	if err != nil || !strings.Contains(out, "has not got through") {
		t.Errorf("%v\n%s", err, out)
	}
	stored, err := os.ReadFile(filepath.Join(s.root, "var", "lib", "cenvero-fleet-agent", "enroll.token"))
	if err != nil || strings.TrimSpace(string(stored)) != e.Code {
		t.Errorf("the agent did not get the code: %v", err)
	}

	// Another file than the signed list names is not even unpacked.
	for name, bad := range map[string]struct {
		served []byte
		code   string
		says   string
	}{"download": {append([]byte("x"), archive...), e.Code, "is not the agent of this release"}, "code": {archive, "$(reboot)", "not a code"}} {
		s, out, err = run(t, bad.served, bad.code, "")
		if err == nil || !strings.Contains(out, bad.says) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		if _, err := os.Stat(filepath.Join(s.root, "opt", "cenvero-fleet", "fleet-agent")); err == nil {
			t.Errorf("%s: installed all the same", name)
		}
	}
}

func TestWhoIsWaitedFor(t *testing.T) {
	release(t, agentArchive(t))
	app := enrollApp(t)
	if err := app.AddServer(ServerRecord{Name: "db-01", Address: "192.0.2.4", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.StartEnroll(t.Context(), "db-01", "fleet.example", time.Hour); !errors.Is(err, ErrNotReverse) {
		t.Errorf("a server that Fleet connects to: %v", err)
	}
	for _, bad := range [][2]string{{"../x", "fleet.example"}, {"web-09", "$(reboot)"}, {"web-09", "fleet.example:0"}} {
		if _, err := app.StartEnroll(t.Context(), bad[0], bad[1], time.Hour); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	first, err := app.StartEnroll(t.Context(), "web-09", "[2001:db8::1]:9000", time.Hour)
	if err != nil || first.Controller != "[2001:db8::1]:9000" {
		t.Fatalf("%+v, %v", first, err)
	}
	second, err := app.StartEnroll(t.Context(), "web-09", "192.0.2.1", time.Hour)
	if err != nil || second.Code == first.Code {
		t.Fatalf("no new code: %v", err)
	}
	if s, _ := app.GetServer("web-09"); s.EnrollSecret != second.Code {
		t.Error("the first code is still good")
	}
	states, err := app.EnrollStates(time.Now().Add(-time.Hour))
	if err != nil || len(states) != 1 || states[0].Server != "web-09" || !states[0].Until.Equal(second.Until) {
		t.Errorf("%+v, %v", states, err)
	}
	if err := app.CancelEnroll("web-09"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.GetServer("web-09"); err == nil {
		t.Error("a server that never came is still on the list")
	}
	if err := app.CancelEnroll("web-09"); !errors.Is(err, ErrNoEnrollment) {
		t.Errorf("cancelled twice: %v", err)
	}

	// One that has been here before stays, only without the code.
	if _, err := app.StartEnroll(t.Context(), "app-01", "192.0.2.1", time.Hour); err != nil {
		t.Fatal(err)
	}
	key := app.agentKeyPath("app-01")
	if err := errors.Join(os.MkdirAll(filepath.Dir(key), 0o700), os.WriteFile(key, []byte("ssh-ed25519 AAAA\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := app.CancelEnroll("app-01"); err != nil {
		t.Fatal(err)
	}
	if s, err := app.GetServer("app-01"); err != nil || s.EnrollSecret != "" {
		t.Errorf("%+v, %v", s, err)
	}
	if states, _ := app.EnrollStates(time.Now().Add(-time.Hour)); len(states) != 1 || states[0].Arrived.IsZero() {
		t.Errorf("%+v", states)
	}

	for _, local := range []string{"127.0.0.1:9443", "localhost:9443", "[::1]:9443"} {
		app.Config.Runtime.ListenAddress = local
		if _, err := app.StartEnroll(t.Context(), "web-10", "fleet.example", time.Hour); !errors.Is(err, ErrNotListening) {
			t.Errorf("%s: %v", local, err)
		}
	}
	if _, err := app.GetServer("web-10"); err == nil {
		t.Error("a server that cannot come is on the list")
	}
}
