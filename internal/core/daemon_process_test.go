// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// TestDaemonHelperProcess is not a real test: StartDaemon tests launch this
// test binary with FLEET_TEST_DAEMON_HELPER set, and it then behaves like a
// minimal `fleet daemon` (claim, serve the control address, exit on SIGTERM) —
// or, in "fail" mode, like one that cannot start.
func TestDaemonHelperProcess(t *testing.T) {
	mode := os.Getenv("FLEET_TEST_DAEMON_HELPER")
	if mode == "" {
		t.Skip("helper process for StartDaemon tests")
	}
	fmt.Printf("helper token=%q\n", os.Getenv("FLEET_TOKEN"))
	if mode == "fail" {
		fmt.Println("boom: cannot bind the reverse listener")
		os.Exit(3)
	}
	instance, err := ClaimDaemon(os.Getenv("FLEET_TEST_DAEMON_DIR"))
	if err != nil {
		fmt.Println(err)
		os.Exit(4)
	}
	listener, err := net.Listen("tcp", os.Getenv("FLEET_TEST_DAEMON_CONTROL"))
	if err != nil {
		fmt.Println(err)
		instance.Release()
		os.Exit(5)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	app := &App{ConfigDir: os.Getenv("FLEET_TEST_DAEMON_DIR")}
	token, err := app.generateControlToken()
	if err != nil {
		fmt.Println(err)
		os.Exit(6)
	}
	_ = NewReverseHub(app, token).ServeControl(ctx, listener)
	stop()
	instance.Release()
	os.Exit(0)
}

func helperDaemonOptions(t *testing.T, configDir, mode string) DaemonStartOptions {
	t.Helper()
	control := freeLoopbackAddress(t)
	t.Setenv("FLEET_TEST_DAEMON_HELPER", mode)
	t.Setenv("FLEET_TEST_DAEMON_DIR", configDir)
	t.Setenv("FLEET_TEST_DAEMON_CONTROL", control)
	return DaemonStartOptions{
		ConfigDir:      configDir,
		ControlAddress: control,
		Executable:     os.Args[0],
		// "daemon" keeps the Linux /proc/<pid>/cmdline check satisfied.
		Args: []string{"-test.run=^TestDaemonHelperProcess$", "--", "daemon"},
	}
}

func TestClaimDaemonIsExclusiveAndReleases(t *testing.T) {
	old := daemonClaimWait
	daemonClaimWait = 100 * time.Millisecond
	t.Cleanup(func() { daemonClaimWait = old })
	dir := t.TempDir()

	first, err := ClaimDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	if pid, err := ReadDaemonPID(dir); err != nil || pid != os.Getpid() {
		t.Fatalf("pid file = %d, %v; want %d", pid, err, os.Getpid())
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(DaemonPIDPath(dir)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("pid file mode = %v, %v; want 0600", info.Mode().Perm(), err)
		}
	}
	_, err = ClaimDaemon(dir)
	if !errors.Is(err, ErrDaemonRunning) || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("second claim = %v; want ErrDaemonRunning naming pid %d", err, os.Getpid())
	}
	if state := DaemonStatus(dir, ""); !state.Running || state.PID != os.Getpid() {
		t.Fatalf("status while claimed = %+v", state)
	}
	first.Release()
	if _, err := os.Stat(DaemonPIDPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("pid file left behind after Release: %v", err)
	}
	second, err := ClaimDaemon(dir)
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	second.Release()
}

// TestStopDaemonNeverSignalsStalePID: a pid file naming a live process that
// does not hold the daemon lock (here: this test process) is stale, so stop
// removes it and signals nothing.
func TestStopDaemonNeverSignalsStalePID(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeDaemonPIDFile(dir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	state := DaemonStatus(dir, "")
	if state.Running || state.PID != 0 || !state.StalePIDFile {
		t.Fatalf("status with a stale pid file = %+v", state)
	}
	res, err := StopDaemon(dir, "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.WasRunning || !res.RemovedStalePIDFile {
		t.Fatalf("stop result = %+v; want not running with the stale pid file removed", res)
	}
	if _, err := os.Stat(DaemonPIDPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("stale pid file kept: %v", err)
	}
	// Nothing to stop is not an error either.
	if res, err := StopDaemon(dir, "", time.Second); err != nil || res.WasRunning {
		t.Fatalf("second stop = %+v, %v", res, err)
	}
}

func TestStopDaemonRefusesUnmanagedControlListener(t *testing.T) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	check := func(when string) {
		t.Helper()
		state := DaemonStatus(dir, address)
		if state.Running || state.PID != 0 || !state.ControlReachable || !strings.Contains(state.Describe(), "not running; something else answers") {
			t.Fatalf("%s: status = %+v (%s); want not running, with something else on the control address", when, state, state.Describe())
		}
		if _, err := StopDaemon(dir, address, time.Second); err == nil || !strings.Contains(err.Error(), "something else answers on its control address") {
			t.Fatalf("%s: stop = %v", when, err)
		}
		// `fleet start` must not report it as the running daemon (FND-0426).
		res, err := StartDaemon(DaemonStartOptions{ConfigDir: dir, ControlAddress: address, Executable: filepath.Join(dir, "must-not-run")})
		if err == nil || res.AlreadyRunning || !strings.Contains(err.Error(), "cannot start: something else answers") {
			t.Fatalf("%s: start = %+v, %v", when, res, err)
		}
	}
	check("no token")
	if _, err := (&App{ConfigDir: dir}).generateControlToken(); err != nil {
		t.Fatal(err)
	}
	check("a token a daemon left behind")
}

// A daemon that proves it holds this directory's token is running, whatever
// has become of its lock and pid file.
func TestDaemonStatusBelievesADaemonThatProvesItself(t *testing.T) {
	app, _ := controlBenchFleet(t, nil)
	address := app.Config.Runtime.ControlAddress
	state := DaemonStatus(app.ConfigDir, address)
	if !state.Running || !state.ControlReachable || state.PID != 0 || state.Unknown != "" {
		t.Fatalf("status = %+v; want running", state)
	}
	if _, err := StopDaemon(app.ConfigDir, address, time.Second); err == nil || !strings.Contains(err.Error(), "stop it manually") {
		t.Fatalf("stop of a daemon without a pid = %v", err)
	}
}

// FND-0425: any number of commands can ask at once whether the daemon runs
// without one taking another for it.
func TestLockProbesDoNotSeeEachOther(t *testing.T) {
	dir := t.TempDir()
	first, err := ClaimDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	first.Release() // the lock file exists, and nobody holds it
	var wg sync.WaitGroup
	var held atomic.Int32
	for range 8 {
		wg.Go(func() {
			for range 300 {
				if daemonLockHeld(dir) {
					held.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := held.Load(); n != 0 {
		t.Fatalf("%d of 2400 probes saw a daemon that does not run", n)
	}
	// A probe in progress does not keep a daemon, or a clean-up, out either.
	probe, err := os.Open(daemonLockPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if free, err := fsx.TryLockShared(probe); !free || err != nil {
		t.Fatalf("shared lock = %v, %v", free, err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = probe.Close() })
	second, err := ClaimDaemon(dir)
	if err != nil {
		t.Fatalf("claim during a probe: %v", err)
	}
	second.Release()
}

// FND-0425: when fleet cannot tell whether the daemon or the console runs, it
// says so, and neither starts nor stops nor deletes anything.
func TestAnUnreadableLockIsNotAFreeLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a link to itself as the unreadable lock")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"daemon.lock", consoleLockFile} {
		if err := os.Symlink(name, filepath.Join(dir, "data", name)); err != nil { // opening it fails, for root too
			t.Fatal(err)
		}
	}
	if err := writeDaemonPIDFile(dir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{consoleStateFile, consoleKeyFile} {
		if err := os.WriteFile(consolePath(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if state := DaemonStatus(dir, ""); state.Running || state.Unknown == "" || state.StalePIDFile || !strings.Contains(state.Describe(), "cannot tell") {
		t.Fatalf("daemon status = %+v (%s)", state, state.Describe())
	}
	if state := ReadConsole(dir); state.Running || state.Unknown == "" {
		t.Fatalf("console state = %+v", state)
	}
	if _, err := StartDaemon(DaemonStartOptions{ConfigDir: dir, ControlAddress: "127.0.0.1:1", Executable: filepath.Join(dir, "must-not-run")}); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("start = %v", err)
	}
	if _, err := StartConsole(ConsoleStartOptions{ConfigDir: dir, Executable: filepath.Join(dir, "must-not-run")}); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("console start = %v", err)
	}
	if _, err := StopDaemon(dir, "", time.Second); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("stop = %v", err)
	}
	if _, err := StopConsole(dir, time.Second); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("console stop = %v", err)
	}
	for _, path := range []string{DaemonPIDPath(dir), consolePath(dir, consoleStateFile), consolePath(dir, consoleKeyFile)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was deleted: %v", filepath.Base(path), err)
		}
	}
}

// FND-0420: the daemon says which release it runs, and one that is not this
// binary's is pointed out.
func TestDaemonRecordsItsVersion(t *testing.T) {
	setControllerVersion(t, "v2.7.0")
	dir := t.TempDir()
	instance, err := ClaimDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	if state := DaemonStatus(dir, ""); state.Version != "v2.7.0" || state.OtherVersion() != "" {
		t.Fatalf("status = %+v", state)
	}
	setControllerVersion(t, "v2.8.0") // the binary was updated; the daemon was not restarted
	state := DaemonStatus(dir, "")
	if state.OtherVersion() != "v2.7.0" || !strings.Contains(state.Describe(), "as v2.7.0 while this is v2.8.0: restart it") {
		t.Fatalf("status after the update = %+v (%s)", state, state.Describe())
	}
	if notices := olderProcessNotices(dir); len(notices) != 1 || notices[0].ID != "daemon-version" || !strings.Contains(notices[0].Title, "v2.7.0, not v2.8.0") {
		t.Fatalf("notices after the update = %+v", notices)
	}
	// Left behind by another daemon, it says nothing about this one.
	if err := os.WriteFile(daemonVersionPath(dir), []byte("1 v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if notices := olderProcessNotices(dir); len(notices) != 0 {
		t.Fatalf("notices for a leftover version file = %+v", notices)
	}
	if state := DaemonStatus(dir, ""); state.Version != "" {
		t.Fatalf("status with another daemon's version file = %+v", state)
	}
	instance.Release()
	if _, err := os.Stat(daemonVersionPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("version file left behind: %v", err)
	}
}

func TestRefuseLaterStart(t *testing.T) {
	recorded := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		started, recorded time.Time
		refused           bool
	}{
		"before it wrote its pid":        {recorded.Add(-time.Second), recorded, false},
		"within a second, by ps's count": {recorded.Add(time.Second), recorded, false},
		"another process, a day later":   {recorded.Add(24 * time.Hour), recorded, true},
		"start unknown":                  {time.Time{}, recorded, false},
		"no pid file":                    {recorded, time.Time{}, false},
	} {
		if why := refuseLaterStart(tc.started, tc.recorded); (why != "") != tc.refused {
			t.Errorf("%s: %q, want refused=%v", name, why, tc.refused)
		}
	}
}

func TestStartAndStopDaemonProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses SIGTERM semantics")
	}
	dir := t.TempDir()
	opts := helperDaemonOptions(t, dir, "run")
	// The operator's token must not reach the daemon (argv or environment).
	t.Setenv("FLEET_TOKEN", "operator-secret-token")

	res, err := StartDaemon(opts)
	// Registered before the error check: a start that times out still leaves
	// the detached helper running. A stop that fails leaves it running until
	// the test binary exits (testutil.WatchTestParent), so it fails the test.
	t.Cleanup(func() {
		if _, err := StopDaemon(dir, opts.ControlAddress, 5*time.Second); err != nil {
			t.Errorf("stop the helper daemon: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.AlreadyRunning || res.PID <= 0 || res.LogPath != DaemonLogPath(dir) {
		t.Fatalf("start result = %+v", res)
	}
	if pid, err := ReadDaemonPID(dir); err != nil || pid != res.PID {
		t.Fatalf("pid file = %d, %v; want %d", pid, err, res.PID)
	}
	logData, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logData), "operator-secret-token") || !strings.Contains(string(logData), `helper token=""`) {
		t.Fatalf("daemon saw the operator token:\n%s", logData)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(res.LogPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("log mode = %v, %v; want 0600", info.Mode().Perm(), err)
		}
	}
	if slices.Contains(DefaultDaemonArgs(dir), "operator-secret-token") {
		t.Fatal("default daemon argv carries the token")
	}
	if state := DaemonStatus(dir, opts.ControlAddress); !state.Running || state.PID != res.PID || !state.ControlReachable {
		t.Fatalf("status after start = %+v", state)
	}

	again, err := StartDaemon(opts)
	if err != nil || !again.AlreadyRunning || again.PID != res.PID {
		t.Fatalf("second start = %+v, %v; want already running as pid %d", again, err, res.PID)
	}

	stopped, err := StopDaemon(dir, opts.ControlAddress, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !stopped.WasRunning || stopped.PID != res.PID {
		t.Fatalf("stop result = %+v", stopped)
	}
	if state := DaemonStatus(dir, opts.ControlAddress); state.Running {
		t.Fatalf("status after stop = %+v", state)
	}
	if _, err := os.Stat(DaemonPIDPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("pid file left after stop: %v", err)
	}
}

func TestStartDaemonReportsEarlyExitWithLogTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("helper process relies on POSIX exit semantics")
	}
	dir := t.TempDir()
	opts := helperDaemonOptions(t, dir, "fail")
	_, err := StartDaemon(opts)
	if err == nil {
		t.Fatal("start of a failing daemon succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, "failed to start") || !strings.Contains(msg, "boom: cannot bind the reverse listener") {
		t.Fatalf("error does not carry the daemon's log tail:\n%s", msg)
	}
}

// TestRunDaemonAnnouncesReadyAfterBinding: the ready hook runs only once the
// listeners accept connections, and never for a daemon that cannot bind.
func TestRunDaemonAnnouncesReadyAfterBinding(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	app.Config.Runtime.ListenAddress = busy.Addr().String()
	app.Config.Runtime.ControlAddress = freeLoopbackAddress(t)
	called := false
	err = app.RunDaemon(WithDaemonReady(context.Background(), func() { called = true }))
	if err == nil || called {
		t.Fatalf("daemon on a busy port: err=%v ready called=%v", err, called)
	}

	app.Config.Runtime.ListenAddress = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan error, 1)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDaemon(WithDaemonReady(ctx, func() {
			conn, err := net.DialTimeout("tcp", app.Config.Runtime.ControlAddress, time.Second)
			if err == nil {
				_ = conn.Close()
			}
			ready <- err
		}))
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatalf("ready announced before the control listener accepted connections: %v", err)
		}
	case err := <-done:
		t.Fatalf("daemon exited before becoming ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("ready hook never ran")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
