// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package webui

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// FND-0005: a cancel that lands after the child has exited, but before the
// run's goroutine has recorded it, must not turn a successful run into a
// cancelled one with exit -1.
func TestConsoleCancelAfterExitKeepsTheResult(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	dir := t.TempDir()
	pidFile, gateFile := filepath.Join(dir, "pid"), filepath.Join(dir, "gate")
	status, out := postRun(t, s, base, runRequest{Path: []string{"gate"}, Args: []string{pidFile, gateFile}})
	if status != http.StatusOK {
		t.Fatalf("start: %d %v", status, out)
	}
	id := runID(t, out)
	pid := 0
	for deadline := time.Now().Add(15 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the helper never wrote its pid")
		}
		if b, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	run, ok := s.console.runs.get(id)
	if !ok {
		t.Fatal("run not found")
	}

	// Hold the hub so the run's goroutine cannot record the exit, let the
	// child exit, and wait until it has been reaped (cmd.Wait returned).
	hub := s.console.runs
	hub.mu.Lock()
	locked := true
	defer func() {
		if locked {
			hub.mu.Unlock()
		}
	}()
	if err := os.WriteFile(gateFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper was not reaped")
		}
	}
	if run.state != "running" {
		t.Fatalf("the run was recorded while the hub was held: %q", run.state)
	}
	// The cancel the browser sent in that window, exactly as handleRunCancel
	// does it.
	if !hub.cancelLocked(run) {
		t.Fatal("cancelLocked: the run was not running")
	}
	hub.mu.Unlock()
	locked = false

	_, _, final := streamRun(t, s, base, id)
	if final.State != "ok" || final.ExitCode != 0 {
		t.Fatalf("a run that exited 0 before the cancel was recorded as %q exit %d", final.State, final.ExitCode)
	}
}
