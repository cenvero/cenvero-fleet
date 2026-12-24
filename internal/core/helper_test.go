// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// These tests run the helper in-process; none of them starts a real helper
// process. They shorten package timing variables, so they are not parallel.

func newHelperTestConfig(t *testing.T) string {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	return configDir
}

func fastHelper(t *testing.T) {
	t.Helper()
	oldTick, oldClaim, oldBeat := helperTick, helperClaimWait, helperHeartbeat
	helperTick, helperClaimWait, helperHeartbeat = 10*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { helperTick, helperClaimWait, helperHeartbeat = oldTick, oldClaim, oldBeat })
}

// fakeExecutable is a file standing in for the fleet binary.
func fakeExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runHelperInBackground starts RunHelper and returns a func that stops it
// and returns its result.
func runHelperInBackground(t *testing.T, configDir string, opts HelperOptions) (stop func() error, done <-chan error) {
	t.Helper()
	if opts.Executable == "" {
		opts.Executable = fakeExecutable(t)
	}
	if opts.Log == nil {
		opts.Log = testWriter{t}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	finished := make(chan struct{})
	var result error
	go func() {
		result = RunHelper(ctx, configDir, opts)
		ch <- result
		close(finished)
	}()
	waitFor(t, "the helper to take its lock", func() bool { return HelperRunning(configDir) })
	stop = func() error {
		cancel()
		select {
		case <-finished:
			return result
		case <-time.After(10 * time.Second):
			return errors.New("the helper did not stop")
		}
	}
	t.Cleanup(func() { _ = stop() })
	return stop, ch
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClaimHelperSingleInstanceUnderConcurrentStarts(t *testing.T) {
	fastHelper(t)
	configDir := t.TempDir()
	const starters = 16
	var wg sync.WaitGroup
	var won atomic.Int32
	instances := make(chan *HelperInstance, starters)
	start := make(chan struct{})
	for range starters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			inst, err := ClaimHelper(configDir)
			switch {
			case err == nil:
				won.Add(1)
				instances <- inst
			case !errors.Is(err, ErrHelperRunning):
				t.Errorf("ClaimHelper: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(instances)
	if got := won.Load(); got != 1 {
		t.Fatalf("%d helpers claimed the config dir at once, want exactly 1", got)
	}
	inst := <-instances
	if !HelperRunning(configDir) {
		t.Fatal("HelperRunning = false while a helper holds the lock")
	}
	if pid, err := ReadHelperPID(configDir); err != nil || pid != os.Getpid() {
		t.Fatalf("pid file = %d, %v", pid, err)
	}
	inst.Release()
	if HelperRunning(configDir) {
		t.Fatal("HelperRunning = true after Release")
	}
	if _, err := os.Stat(HelperPIDPath(configDir)); !os.IsNotExist(err) {
		t.Fatalf("pid file left behind: %v", err)
	}
	// And the next helper can claim it.
	again, err := ClaimHelper(configDir)
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	again.Release()

	// Two whole helpers started together: one runs, the other exits at once.
	configDir = newHelperTestConfig(t)
	stop, _ := runHelperInBackground(t, configDir, HelperOptions{Tasks: []HelperTask{}})
	if err := RunHelper(context.Background(), configDir, HelperOptions{Tasks: []HelperTask{}, Executable: fakeExecutable(t)}); !errors.Is(err, ErrHelperRunning) {
		t.Fatalf("second RunHelper = %v, want ErrHelperRunning", err)
	}
	if err := stop(); err != nil {
		t.Fatalf("RunHelper after stop = %v", err)
	}
}

func TestEnsureHelperLaunchesOnceAndRecordsFailures(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	var launches atomic.Int32
	launch := func(string) error { launches.Add(1); return nil }

	// Many commands at once find no helper: only one launches it.
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := EnsureHelper(configDir, launch); err != nil {
				t.Errorf("EnsureHelper: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := launches.Load(); got != 1 {
		t.Fatalf("launched %d helpers, want 1", got)
	}

	// With a helper running, a command launches nothing (and writes nothing).
	inst, err := ClaimHelper(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(HelperStatusPath(configDir)); err != nil {
		t.Fatal(err)
	}
	if started, err := EnsureHelper(configDir, launch); started || err != nil || launches.Load() != 1 {
		t.Fatalf("EnsureHelper with a helper running: started=%v err=%v launches=%d", started, err, launches.Load())
	}
	if _, err := os.Stat(HelperStatusPath(configDir)); !os.IsNotExist(err) {
		t.Fatal("EnsureHelper wrote the status file although the helper was running")
	}
	inst.Release()

	// A failure to start is recorded for `fleet helper status` / `fleet errors`.
	failing := func(string) error { return errors.New("exec format error") }
	if _, err := launchHelper(configDir, failing, true); err == nil {
		t.Fatal("launch failure not returned")
	}
	status, err := ReadHelperStatus(configDir)
	if err != nil || status.LastLaunchError != "exec format error" || status.LastLaunchErrorAt.IsZero() {
		t.Fatalf("launch failure not recorded: %+v, %v", status, err)
	}
}

func TestHelperRunsRegisteredTasksAndRecoversPanics(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	var okRuns, panicRuns, idleChecks atomic.Int32
	tasks := []HelperTask{
		{Name: "steady", Interval: 10 * time.Millisecond, Run: func(ctx context.Context, app *App) error {
			if app == nil || app.ConfigDir != configDir {
				return errors.New("task got the wrong App")
			}
			okRuns.Add(1)
			helperSay(ctx, "all good")
			return nil
		}},
		{Name: "broken", Interval: 10 * time.Millisecond, Run: func(context.Context, *App) error {
			return errors.New("server exploded")
		}},
		{Name: "panicky", Interval: 10 * time.Millisecond, Run: func(context.Context, *App) error {
			panicRuns.Add(1)
			panic("boom")
		}},
		{Name: "idle", Interval: 10 * time.Millisecond,
			Pending: func(string, time.Time) bool { idleChecks.Add(1); return false },
			Run: func(context.Context, *App) error {
				t.Error("ran a task with nothing pending")
				return nil
			}},
		{Name: "later", Interval: time.Hour, StartDelay: time.Hour, Run: func(context.Context, *App) error {
			t.Error("ran a task before its start delay")
			return nil
		}},
	}
	stop, _ := runHelperInBackground(t, configDir, HelperOptions{Tasks: tasks})
	waitFor(t, "tasks to keep running after a panic", func() bool {
		return okRuns.Load() >= 3 && panicRuns.Load() >= 3 && idleChecks.Load() >= 3
	})
	waitFor(t, "the status file to record every task", func() bool {
		st, _ := ReadHelperStatus(configDir)
		return st.Tasks["steady"].LastResult == HelperResultOK && st.Tasks["broken"].LastResult == HelperResultError &&
			st.Tasks["panicky"].LastResult == HelperResultError
	})
	if err := stop(); err != nil {
		t.Fatalf("RunHelper = %v, want nil after a stop", err)
	}

	st, err := ReadHelperStatus(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Tasks["steady"]; got.LastMessage != "all good" || got.LastError != "" || got.LastRunAt.IsZero() || got.Interval != "10ms" {
		t.Errorf("steady = %+v", got)
	}
	if got := st.Tasks["broken"]; got.LastError != "server exploded" || got.LastErrorAt.IsZero() {
		t.Errorf("broken = %+v", got)
	}
	if got := st.Tasks["panicky"]; !strings.Contains(got.LastError, "panic: boom") {
		t.Errorf("panicky = %+v", got)
	}
	if got := st.Tasks["idle"]; !got.LastRunAt.IsZero() || got.LastResult != "" {
		t.Errorf("idle task recorded a run: %+v", got)
	}
	if got := st.Tasks["later"]; !got.LastRunAt.IsZero() || got.NextRunAt.Before(time.Now().Add(50*time.Minute)) {
		t.Errorf("later = %+v", got)
	}
	if st.StopReason != "stopped" || st.StoppedAt.IsZero() {
		t.Errorf("stop not recorded: %q at %v", st.StopReason, st.StoppedAt)
	}
	if HelperRunning(configDir) {
		t.Error("lock still held after the helper returned")
	}
}

func TestHelperStatusFileFormat(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	if _, err := launchHelper(configDir, func(string) error { return nil }, true); err != nil {
		t.Fatal(err)
	}
	ran := make(chan struct{})
	var once sync.Once
	stop, _ := runHelperInBackground(t, configDir, HelperOptions{Tasks: []HelperTask{{
		Name: "jobs", Interval: time.Hour, Run: func(ctx context.Context, _ *App) error {
			helperSay(ctx, "watching 0 jobs")
			once.Do(func() { close(ran) })
			return nil
		},
	}}})
	<-ran
	waitFor(t, "the run to be recorded", func() bool {
		st, _ := ReadHelperStatus(configDir)
		return st.Tasks["jobs"].LastResult == HelperResultOK
	})

	info, err := os.Stat(HelperStatusPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("status file mode %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(HelperStatusPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("status file is not JSON: %v\n%s", err, raw)
	}
	for _, key := range []string{"format", "pid", "started_at", "version", "updated_at", "last_launch_at", "tasks"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("status file has no %q:\n%s", key, raw)
		}
	}
	if doc["format"] != float64(1) || doc["pid"] != float64(os.Getpid()) {
		t.Errorf("format/pid = %v/%v", doc["format"], doc["pid"])
	}
	if _, ok := doc["stopped_at"]; ok {
		t.Errorf("a running helper's status has stopped_at:\n%s", raw)
	}
	task, _ := doc["tasks"].(map[string]any)["jobs"].(map[string]any)
	for _, key := range []string{"interval", "last_run_at", "next_run_at", "last_result", "last_message"} {
		if _, ok := task[key]; !ok {
			t.Errorf("task entry has no %q:\n%s", key, raw)
		}
	}
	for _, key := range []string{"last_error", "last_error_at"} {
		if _, ok := task[key]; ok {
			t.Errorf("a task that never failed has %q:\n%s", key, raw)
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// The next helper keeps the task's history and its schedule.
	before, _ := ReadHelperStatus(configDir)
	stop, _ = runHelperInBackground(t, configDir, HelperOptions{Tasks: []HelperTask{{
		Name: "jobs", Interval: time.Hour, Run: func(context.Context, *App) error {
			t.Error("a restarted helper ran an hourly task again at once")
			return nil
		},
	}}})
	waitFor(t, "the new helper's status", func() bool {
		st, _ := ReadHelperStatus(configDir)
		return st.StoppedAt.IsZero() && st.StartedAt.After(before.StartedAt)
	})
	after, _ := ReadHelperStatus(configDir)
	if got := after.Tasks["jobs"]; got.LastMessage != "watching 0 jobs" || !got.LastRunAt.Equal(before.Tasks["jobs"].LastRunAt) {
		t.Errorf("history lost across a restart: %+v", got)
	}
	if after.LastLaunchAt.IsZero() {
		t.Error("the helper dropped last_launch_at, which launching commands own")
	}
	_ = stop()
}

func TestHelperExitsWhenItsExecutableChanges(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	exe := fakeExecutable(t)
	// The helper takes its lock before it records which executable it runs
	// from; replacing the file in between would not be a change it can see.
	// Its "started" log line comes after that, so wait for it.
	started := &startedWriter{t: t, started: make(chan struct{})}
	_, done := runHelperInBackground(t, configDir, HelperOptions{Tasks: []HelperTask{}, Executable: exe, Log: started})
	select {
	case <-started.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the helper never logged that it started")
	}

	// An upgrade writes a new binary over (or renames one onto) the old path.
	replacement := exe + ".new"
	if err := os.WriteFile(replacement, []byte("v2, a different build"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, exe); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrHelperBinaryChanged) {
			t.Fatalf("RunHelper = %v, want ErrHelperBinaryChanged", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper kept running after its executable changed")
	}
	if HelperRunning(configDir) {
		t.Fatal("lock still held")
	}
	if st, _ := ReadHelperStatus(configDir); !strings.Contains(st.StopReason, "executable changed") {
		t.Fatalf("stop reason = %q", st.StopReason)
	}
}

func TestHelperExitsWhenTheConfigDirGoes(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	_, done := runHelperInBackground(t, configDir, HelperOptions{Tasks: []HelperTask{}})
	if runtime.GOOS == "windows" {
		// The open lock file keeps the directory; losing config.toml is enough.
		if err := os.Remove(ConfigPath(configDir)); err != nil {
			t.Fatal(err)
		}
	} else {
		// Like self-uninstall. The helper may be writing its status into
		// data/ at that moment, so RemoveAll can find a directory refilled
		// under it: retry until the helper notices and stops writing.
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := os.RemoveAll(configDir)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrHelperConfigGone) {
			t.Fatalf("RunHelper = %v, want ErrHelperConfigGone", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper kept running without a config")
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(configDir); !os.IsNotExist(err) {
			t.Fatalf("the exiting helper recreated the removed config dir: %v", err)
		}
	}
}

func TestStopHelper(t *testing.T) {
	fastHelper(t)
	configDir := t.TempDir()

	// Nothing running: not an error, and a stale pid file goes.
	if err := os.MkdirAll(filepath.Join(configDir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HelperPIDPath(configDir), []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped, err := StopHelper(configDir, time.Second); stopped || err != nil {
		t.Fatalf("StopHelper with no helper = %v, %v", stopped, err)
	}
	if _, err := os.Stat(HelperPIDPath(configDir)); !os.IsNotExist(err) {
		t.Fatal("stale pid file kept")
	}

	// The lock is held, but by a process that is not running __helper (this
	// test): it must never be signalled. Windows does not show a process's
	// arguments, and takes one that runs this very executable for a helper, so
	// there StopHelper would terminate this test binary: skip before calling it.
	if runtime.GOOS == "windows" {
		t.Skip("Windows would end this very process")
	}
	inst, err := ClaimHelper(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Release()
	stopped, err := StopHelper(configDir, time.Second)
	if stopped || err == nil || !strings.Contains(err.Error(), "refusing to signal") {
		t.Fatalf("StopHelper on a non-helper process = %v, %v", stopped, err)
	}
}

// FND-0468: a task error (which can quote what an agent sent) is one escaped,
// bounded helper.log line, and helper.log is rotated by size while the helper
// runs, not only when it is launched.
func TestHelperLogLinesAreEscapedBoundedAndRotated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "helper.log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := &helperRunner{log: f}
	r.useLogFile(path, 4096)
	forged := "refused\n2026-01-01T00:00:00Z helper: task jobs ok\x1b[2J" + strings.Repeat("x", 200000)
	r.logf("task %s failed: %v", "jobs", errors.New(forged))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("one task error became %d log lines", len(lines))
	}
	if strings.Contains(string(data), "\x1b") {
		t.Fatal("an escape sequence reached helper.log")
	}
	if len(data) > helperLogLineLimit+64 {
		t.Fatalf("log line is %d bytes", len(data))
	}
	for i := 0; i < 200; i++ {
		r.logf("task jobs failed: attempt %d %s", i, strings.Repeat("y", 100))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 4096+helperLogLineLimit+64 {
		t.Fatalf("helper.log grew to %d bytes; it was never rotated", info.Size())
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("no rotated helper.log.1: %v", err)
	}
}

// U205 follow-up: the hourly agent sync checks updates.policy before it
// claims the shared hourly slot, so a report-only policy never records a run.
func TestHelperAgentSyncChecksThePolicyBeforeClaimingTheRun(t *testing.T) {
	setControllerVersion(t, "v2.7.0")
	t.Setenv("FLEET_AGENT_AUTOSYNC", "")
	configDir := newHelperTestConfig(t) // updates.policy = notify-only
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := helperAgentSync(context.Background(), app); err != nil {
		t.Fatalf("helperAgentSync() = %v", err)
	}
	if state := ReadAgentSyncState(configDir); !state.LastStartedAt.IsZero() {
		t.Fatalf("a report-only policy claimed the hourly run at %v", state.LastStartedAt)
	}
}

// startedWriter logs the helper's lines to the test and closes started at
// its "started" line.
type startedWriter struct {
	t       *testing.T
	once    sync.Once
	started chan struct{}
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	if strings.Contains(string(p), "helper: started") {
		w.once.Do(func() { close(w.started) })
	}
	return len(p), nil
}

// FND-0471: a lock that cannot be read is not a free one. No helper is started
// or reported stopped, and the pid file of one that may be running stays.
func TestHelperLockThatCannotBeRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a link to itself as the unreadable lock")
	}
	configDir := newHelperTestConfig(t)
	_ = os.Remove(HelperLockPath(configDir))
	if err := os.Symlink("helper.lock", HelperLockPath(configDir)); err != nil { // opening it fails, for root too
		t.Fatal(err)
	}
	if err := os.WriteFile(HelperPIDPath(configDir), []byte("4242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if started, err := EnsureHelper(configDir, func(string) error { t.Error("launched a helper"); return nil }); started || err == nil {
		t.Errorf("EnsureHelper = %v, %v; want an error", started, err)
	}
	if stopped, err := StopHelper(configDir, time.Second); stopped || err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("StopHelper = %v, %v; want an error", stopped, err)
	}
	if _, err := os.Stat(HelperPIDPath(configDir)); err != nil {
		t.Errorf("pid file: %v", err)
	}
	if state, err := ReadHelperState(configDir); err != nil || state.Running || state.Unknown == "" {
		t.Errorf("state = %+v, %v", state, err)
	}
	if _, err := KeepHelperStopped(configDir); err == nil {
		t.Error("KeepHelperStopped claimed a lock it cannot open")
	}
}

// FND-0469: a helper that starts and ends at once did not start, and the
// reason is in the status file.
func TestAwaitHelperUp(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	log := HelperLogPath(configDir)
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	const earlier = "Error: from an earlier helper\n"
	if err := os.WriteFile(log, []byte(earlier+"warning: something\nError: stat /gone/fleet: no such file\nUsage:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ended := func(err error) <-chan error { ch := make(chan error, 1); ch <- err; return ch }

	launch := func(dir string) error {
		return awaitHelperUp(dir, ended(errors.New("exit status 1")), int64(len(earlier)))
	}
	if started, err := launchHelper(configDir, launch, true); started || err == nil {
		t.Fatalf("launch of a helper that ended = %v, %v", started, err)
	}
	status, err := ReadHelperStatus(configDir)
	if err != nil || status.LastLaunchError != "the background helper started and ended at once: stat /gone/fleet: no such file" {
		t.Fatalf("recorded %q, %v", status.LastLaunchError, err)
	}
	if notices := helperNotices(configDir); len(notices) != 1 || notices[0].ID != "helper-not-running" {
		t.Fatalf("notices = %+v", notices)
	}
	if err := awaitHelperUp(configDir, ended(errors.New("exit status 2")), 1<<20); err == nil || !strings.Contains(err.Error(), "exit status 2") {
		t.Fatalf("without a log line: %v", err)
	}

	// Another command's helper got there first: this one had to end.
	inst, err := ClaimHelper(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitHelperUp(configDir, ended(nil), 0); err != nil {
		t.Fatalf("with another helper running: %v", err)
	}
	inst.Release()

	// One that takes long is not a failure (yet).
	if err := awaitHelperUp(configDir, make(chan error), 0); err != nil {
		t.Fatalf("a slow helper: %v", err)
	}
}

// The same holds for a helper whose launcher has stopped waiting.
func TestRunHelperRecordsWhyItCouldNotStart(t *testing.T) {
	fastHelper(t)
	configDir := newHelperTestConfig(t)
	missing := filepath.Join(t.TempDir(), "gone", "fleet")
	if err := RunHelper(context.Background(), configDir, HelperOptions{Tasks: []HelperTask{}, Executable: missing}); err == nil {
		t.Fatal("RunHelper ran without its executable")
	}
	if status, _ := ReadHelperStatus(configDir); !strings.Contains(status.LastLaunchError, missing) {
		t.Fatalf("recorded %q, want the missing file named", status.LastLaunchError)
	}
	if HelperRunning(configDir) {
		t.Fatal("lock still held")
	}
}

// FND-0472: a helper of an older release is asked to exit; one of this release
// or a newer one is left alone.
func TestEnsureHelperRetiresAnOlderHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows would end this very process")
	}
	fastHelper(t)
	setControllerVersion(t, "v2.8.0")
	configDir := newHelperTestConfig(t)
	inst, err := ClaimHelper(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Release()
	for running, asked := range map[string]bool{"v2.7.0": true, "v2.8.0-rc.1": true, "v2.8.0": false, "v2.9.0": false, "": false, "dev": false} {
		if err := updateHelperStatus(configDir, func(st *HelperStatus) bool { st.PID, st.Version = os.Getpid(), running; return true }); err != nil {
			t.Fatal(err)
		}
		started, err := EnsureHelper(configDir, func(string) error { t.Error("launched a second helper"); return nil })
		// The "helper" is this test binary, which is never signalled: the
		// refusal shows that it would have been.
		var refused *notFleetProcessError
		if started || errors.As(err, &refused) != asked {
			t.Errorf("with %q running: started=%v, %v; want it asked to exit=%v", running, started, err, asked)
		}
	}
	// A status file that another helper left says nothing about this one.
	if err := updateHelperStatus(configDir, func(st *HelperStatus) bool { st.PID, st.Version = os.Getpid()+1, "v2.7.0"; return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureHelper(configDir, func(string) error { return nil }); err != nil {
		t.Errorf("with another helper's status file: %v", err)
	}
}

// FND-0466: completion looks in the directory a command would use.
func TestServerCompletionsUseTheResolvedConfigDir(t *testing.T) {
	configDir := newHelperTestConfig(t)
	if err := os.MkdirAll(filepath.Join(configDir, "servers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "servers", "web.toml"), []byte("name = \"web\"\naddress = \"192.0.2.1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_CONFIG_DIR", configDir)
	if got := ServerCompletions(""); len(got) != 1 || got[0].Name != "web" {
		t.Fatalf("completions = %+v, want web", got)
	}
}
