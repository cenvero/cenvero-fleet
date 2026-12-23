// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

// Before fleet signals a pid from a pid or state file, it checks that the
// process runs the right fleet command, so a stale file naming a reused pid
// never gets an unrelated process stopped (on Linux through /proc, elsewhere
// through ps).
func TestProcessLooksLikeFleetRefusesAnUnrelatedProcess(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep binary:", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for _, words := range [][]string{{"console", "serve"}, {"daemon"}, {HelperCommand}} {
		if ok, why := processLooksLikeFleet(cmd.Process.Pid, words...); ok {
			t.Fatalf("`sleep 30` passed as a fleet %v", words)
		} else if why == "" {
			t.Fatalf("refused without saying why (%v)", words)
		}
	}
}

// The same goes for the call that signals: the process is left running.
func TestStopFleetProcessLeavesAnUnrelatedProcessAlone(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep binary:", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	err := stopFleetProcess(cmd.Process.Pid, time.Now(), "daemon")
	var refused *notFleetProcessError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "refusing to signal pid") {
		t.Fatalf("stopFleetProcess = %v, want a refusal", err)
	}
	select {
	case <-exited:
		t.Fatal("the unrelated process was stopped")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestParsePSElapsed(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"   00:07\n":   7 * time.Second,
		"12:34":        12*time.Minute + 34*time.Second,
		"01:02:03":     time.Hour + 2*time.Minute + 3*time.Second,
		"10-23:59:59 ": 11*24*time.Hour - time.Second,
	} {
		if got, ok := parsePSElapsed(text); !ok || got != want {
			t.Errorf("%q = %v, %v; want %v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "7", "a:b", "-1:00", "1:2:3:4", "x-00:01"} {
		if got, ok := parsePSElapsed(text); ok {
			t.Errorf("%q read as %v", text, got)
		}
	}
}

// FND-0428: a console that misses its start deadline is stopped. The caller
// tells the user that none was started, and one that came up later would serve
// the socket and the session it was handed.
func TestStartConsoleStopsOneThatMissesTheDeadline(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := filepath.Join(dir, "slow-fleet")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho $$ > "+shellQuote(pidFile)+"\nexec sleep 60\n"), 0o700); err != nil { // #nosec G306 -- test script must be executable
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(consolePath(dir, consoleKeyFile), []byte("left behind"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := StartConsole(ConsoleStartOptions{ConfigDir: dir, Executable: script, Timeout: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "did not start within 2s and was stopped") {
		t.Fatalf("StartConsole = %v", err)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Skipf("the script never got to run: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the late console to end", func() bool { return !processAlive(pid) })
	if _, err := os.Stat(consolePath(dir, consoleKeyFile)); !os.IsNotExist(err) {
		t.Fatalf("its files were left: %v", err)
	}
}

// FND-0438: a caller waiting while another connects to the same server gives
// up when its own time is over.
func TestPooledDialWaitHonoursTheCallersContext(t *testing.T) {
	app := &App{sessions: newSessionPool()}
	dialing := app.sessions.dialLock("web")
	if err := dialing.lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := app.dialPooledContext(ctx, ServerRecord{Name: "web"})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) || !transport.RequestNotSent(err) {
			t.Fatalf("waiting dial = %v, want its deadline, with nothing sent", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting dial outlived its deadline")
	}
	dialing.unlock()
	if err := app.sessions.dialLock("web").lock(context.Background()); err != nil {
		t.Fatalf("the lock was not given back: %v", err)
	}
}
