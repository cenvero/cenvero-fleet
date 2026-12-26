// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// newAppTestDir returns a config directory that does not exist yet, with a
// path short enough for a socket.
func newAppTestDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "c")
}

func runAppCommand[T any](t *testing.T, dir string, args ...string) (T, error) {
	t.Helper()
	r := runExecFleet(t, dir, append([]string{"app"}, args...)...)
	var out T
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("fleet app %s: %v (%v)\n%s", strings.Join(args, " "), err, r.err, r.combined)
	}
	return out, r.err
}

func TestAppSetupAndWhatConnectSaysWithoutIt(t *testing.T) {
	t.Setenv("FLEET_TOKEN", "")
	dir := newAppTestDir(t)
	for _, name := range []string{"connect", "status"} {
		c, err := runAppCommand[appConnection](t, dir, name, "--json")
		if err != nil || c.Status != appNotInitialized || c.Message == "" || c.Version != version.Version || c.Socket != "" {
			t.Fatalf("%s before setup: %+v, %v", name, c, err)
		}
	}
	bad, err := runAppCommand[appSetupResult](t, dir, "setup", "--json", "--mode", "sideways")
	if err == nil || bad.Status != appFailed || bad.Message == "" || core.IsInitialized(dir) {
		t.Fatalf("a mode that does not exist: %+v, %v", bad, err)
	}
	done, err := runAppCommand[appSetupResult](t, dir, "setup", "--json")
	if err != nil || done.Status != appInitialized || done.ConfigDir != dir || done.Mode != "direct" || !core.IsInitialized(dir) {
		t.Fatalf("setup: %+v, %v", done, err)
	}
	before, err := os.ReadFile(core.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	again, err := runAppCommand[appSetupResult](t, dir, "setup", "--json", "--mode", "reverse")
	if err != nil || again.Status != appAlreadyInitialized || again.Mode != "direct" {
		t.Fatalf("setup a second time: %+v, %v", again, err)
	}
	if after, _ := os.ReadFile(core.ConfigPath(dir)); string(after) != string(before) {
		t.Error("a second setup changed the configuration")
	}

	// status starts nothing.
	c, err := runAppCommand[appConnection](t, dir, "status", "--json")
	if err == nil || c.Status != appFailed || !strings.Contains(c.Message, "not running") {
		t.Fatalf("status without a daemon: %+v, %v", c, err)
	}
	if r := runExecFleet(t, dir, "config", "set", "app.enabled", "off"); r.err != nil {
		t.Fatal(r.err)
	}
	if c, err = runAppCommand[appConnection](t, dir, "connect", "--json"); err != nil || c.Status != appDisabled {
		t.Fatalf("turned off: %+v, %v", c, err)
	}
	if _, err := os.Stat(core.DaemonPIDPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a daemon was started: %v", err)
	}
}

func TestOlderDaemon(t *testing.T) {
	ours := version.Version
	version.Version = "v3.1.0"
	defer func() { version.Version = ours }()
	for _, c := range []struct {
		state core.DaemonState
		want  bool
	}{
		{core.DaemonState{}, false},
		{core.DaemonState{Running: true, PID: 1, Version: "v3.1.0"}, false},
		{core.DaemonState{Running: true, PID: 1, Version: "v3.0.9"}, true},
		{core.DaemonState{Running: true, PID: 1, Version: "v3.2.0"}, false}, // newer
		{core.DaemonState{Running: true, PID: 1, Version: "dev"}, true},
		{core.DaemonState{Running: true, PID: 1}, true},             // up to v2.7
		{core.DaemonState{Running: true, Version: "v3.0.0"}, false}, // whose is it?
	} {
		if got := olderDaemon(c.state); got != c.want {
			t.Errorf("olderDaemon(%+v) = %v", c.state, got)
		}
	}
}

// appTestFleet is a controller with one server, "web", whose agent runs in this
// process, and another, "down", that never connected.
func appTestFleet(t *testing.T) (dir string) {
	t.Helper()
	dir = newAppTestDir(t)
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := agent.Server{
		Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(dir, "keys", "id_ed25519.pub"),
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ctx, listener) }()
	t.Cleanup(func() { stop(); _ = listener.Close(); <-done })
	addExecRetryServer(t, dir, listener.Addr().(*net.TCPAddr).Port, true)

	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(core.ServerRecord{Name: "down", Address: "192.0.2.1", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// startAppDaemons makes the daemon run in this test binary, and stops the one
// of dir when the test ends.
func startAppDaemons(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("FLEET_TOKEN", "")
	t.Setenv("FLEET_TEST_CLI_MAIN", "1")
	t.Cleanup(func() {
		cfg, err := core.LoadConfig(core.ConfigPath(dir))
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := core.StopDaemon(dir, cfg.Runtime.ControlAddress, core.DaemonStopTimeout); err != nil {
			t.Errorf("stop the daemon: %v", err)
		}
	})
}

// connectOnFreePorts runs `fleet app connect` with free ports in the config,
// with new ones when another process took a port first.
func connectOnFreePorts(t *testing.T, dir string) appConnection {
	t.Helper()
	for attempt := 1; ; attempt++ {
		listen, control := freeAddresses(t)
		setRuntimeAddresses(t, dir, listen, control)
		c, err := runAppCommand[appConnection](t, dir, "connect", "--json")
		if err == nil {
			return c
		}
		if attempt == 5 || !strings.Contains(c.Message, "address already in use") {
			t.Fatalf("connect: %+v, %v", c, err)
		}
	}
}

func appRequest(t *testing.T, socket, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://fleet"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := appsock.Client(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

type execAnswer struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Groups []struct {
		Servers  []string `json:"servers"`
		Status   string   `json:"status"`
		ExitCode int      `json:"exit_code"`
		Stdout   string   `json:"stdout"`
		Error    string   `json:"error"`
	} `json:"groups"`
}

func startAppExec(t *testing.T, socket string, request map[string]any) string {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	code, data := appRequest(t, socket, "POST", "/api/app/exec", string(body))
	var started execAnswer
	if err := json.Unmarshal([]byte(data), &started); err != nil || code != http.StatusOK || started.ID == "" {
		t.Fatalf("exec: %d %s", code, data)
	}
	return started.ID
}

// awaitAppExec follows a command to its end.
func awaitAppExec(t *testing.T, socket, id string) execAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://fleet/api/app/exec/stream?id="+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := appsock.Client(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for lines := bufio.NewScanner(resp.Body); lines.Text() != "event: done"; {
		if !lines.Scan() {
			t.Fatalf("the stream ended: %v", lines.Err())
		}
	}
	_, data := appRequest(t, socket, "GET", "/api/app/exec?id="+id, "")
	var out execAnswer
	if err := json.Unmarshal([]byte(data), &out); err != nil {
		t.Fatalf("%v in %s", err, data)
	}
	return out
}

// TestAppConnectAndRunACommand goes the way of the apps with real processes: it
// starts the daemon, runs a command on a real agent through it, and looks at
// what is recorded.
func TestAppConnectAndRunACommand(t *testing.T) {
	dir := appTestFleet(t)
	startAppDaemons(t, dir)
	first := connectOnFreePorts(t, dir)
	if first.Status != appReady || first.API != 1 || first.Socket == "" || first.DaemonVersion != version.Version || first.RestartPending || first.Message != "" {
		t.Fatalf("connect: %+v", first)
	}
	pid, err := core.ReadDaemonPID(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"connect", "status"} {
		if c, err := runAppCommand[appConnection](t, dir, name, "--json"); err != nil || c != first {
			t.Errorf("%s again: %+v, %v", name, c, err)
		}
	}
	if now, _ := core.ReadDaemonPID(dir); now != pid {
		t.Errorf("the daemon was restarted: pid %d, then %d", pid, now)
	}

	if r := runExecFleet(t, dir, "cmd-policy", "set", "deny", "mkfs"); r.err != nil {
		t.Fatalf("cmd-policy: %v\n%s", r.err, r.combined)
	}
	if code, body := appRequest(t, first.Socket, "POST", "/api/app/exec", `{"all":true,"command":"mkfs /dev/null"}`); code != http.StatusForbidden || !strings.Contains(body, `"blocked"`) {
		t.Errorf("a command the policy blocks: %d %s", code, body)
	}
	result := awaitAppExec(t, first.Socket, startAppExec(t, first.Socket, map[string]any{"all": true, "command": "echo hello", "timeout_s": 60}))
	if result.State != "done" || len(result.Groups) != 2 {
		t.Fatalf("result: %+v", result)
	}
	for _, g := range result.Groups {
		switch g.Status {
		case "ok":
			if !slices.Equal(g.Servers, []string{"web"}) || strings.TrimSpace(g.Stdout) != "hello" {
				t.Errorf("the server that runs: %+v", g)
			}
		case "error":
			if !slices.Equal(g.Servers, []string{"down"}) || g.Error == "" {
				t.Errorf("the server that is down: %+v", g)
			}
		default:
			t.Errorf("group %+v", g)
		}
	}

	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	recorded := false
	for _, e := range entries {
		if e.Action == "exec.run" && e.Target == "web" {
			recorded = strings.HasSuffix(e.Operator, " (app)") && strings.Contains(e.Details, "echo hello")
		}
	}
	if !recorded {
		t.Errorf("the audit log does not say that the app ran it: %+v", entries)
	}

	if r := runExecFleet(t, dir, "stop"); r.err != nil {
		t.Fatalf("stop: %v\n%s", r.err, r.combined)
	}
	for _, path := range []string{first.Socket, appsock.InfoPath(dir)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left after stop: %v", path, err)
		}
	}
}

func TestAppConnectReplacesAnOlderDaemonOnceItIsIdle(t *testing.T) {
	dir := appTestFleet(t)
	startAppDaemons(t, dir)
	first := connectOnFreePorts(t, dir)
	pid, err := core.ReadDaemonPID(dir)
	if err != nil {
		t.Fatal(err)
	}
	// It says it is an older release.
	if err := os.WriteFile(filepath.Join(dir, "data", "daemon.version"), fmt.Appendf(nil, "%d v0.0.1\n", pid), 0o600); err != nil {
		t.Fatal(err)
	}
	command := testutil.NewShellRun(t, 60)
	id := startAppExec(t, first.Socket, map[string]any{"servers": []string{"web"}, "command": command.Command})
	command.WaitRunning(t)
	busy, err := runAppCommand[appConnection](t, dir, "connect", "--json")
	if err != nil || busy.Status != appReady || !busy.RestartPending || busy.Message == "" || busy.Socket != first.Socket {
		t.Fatalf("connect while a command runs: %+v, %v", busy, err)
	}
	if now, _ := core.ReadDaemonPID(dir); now != pid {
		t.Fatalf("the busy daemon was restarted: pid %d, then %d", pid, now)
	}

	if code, body := appRequest(t, first.Socket, "POST", "/api/app/exec/cancel?id="+id, ""); code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if result := awaitAppExec(t, first.Socket, id); result.State != "cancelled" {
		t.Errorf("after cancelling: %+v", result)
	}
	var idle appConnection
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		// The call to the agent ends a moment after the command does.
		if idle, err = runAppCommand[appConnection](t, dir, "connect", "--json"); err != nil {
			t.Fatalf("connect once it is idle: %+v, %v", idle, err)
		}
		if !idle.RestartPending || time.Now().After(deadline) {
			break
		}
	}
	now, err := core.ReadDaemonPID(dir)
	if err != nil || idle.RestartPending || now == pid || idle.DaemonVersion != version.Version {
		t.Fatalf("the older daemon still runs: pid %d, then %d; %+v, %v", pid, now, idle, err)
	}
	if code, _ := appRequest(t, idle.Socket, "GET", "/api/app/hello", ""); code != http.StatusOK {
		t.Errorf("hello from the new daemon: %d", code)
	}
}
