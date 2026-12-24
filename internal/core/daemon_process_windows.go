// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// detachedProcAttr starts the daemon without a console and in its own process
// group, so closing the terminal or pressing Ctrl-C there does not stop it.
func detachedProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}

const stillActive = 259 // STILL_ACTIVE exit code of a running process

func processAlive(pid int) bool {
	h, err := openProcess(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION)
	if err != nil {
		// Access denied still means the process exists.
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	return handleAlive(h)
}

func openProcess(pid int, access uint32) (windows.Handle, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return 0, windows.ERROR_INVALID_PARAMETER // what Windows says of a pid nobody has
	}
	return windows.OpenProcess(access, false, uint32(pid))
}

func handleAlive(h windows.Handle) bool {
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}

// stopFleetProcess ends the fleet process that recorded its pid at recorded
// (its pid or state file's modification time). Windows has no SIGTERM for a
// detached process, so this is TerminateProcess; the caller removes the
// process's files. Only a process that runs a fleet executable (fleet.exe, or
// the helper's fleet-helper-*.exe copy) and that did not start after the pid
// was recorded is ended: a file left behind by one that died can name an
// unrelated process by now, and the lock being held does not say by which
// process. Windows does not show other processes' arguments cheaply, so the
// command is not checked. One handle serves for the checks and the end, so
// what is ended is what was checked. A process that is already gone is not an
// error.
func stopFleetProcess(pid int, recorded time.Time, _ ...string) error {
	h, err := openProcess(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil // no such process
	}
	if err != nil {
		return fmt.Errorf("open pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	if !handleAlive(h) {
		return nil
	}
	if ok, why := handleRunsFleet(h); !ok {
		return &notFleetProcessError{pid: pid, why: why}
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return &notFleetProcessError{pid: pid, why: "Windows does not say when it started: " + err.Error()}
	}
	if why := refuseLaterStart(time.Unix(0, created.Nanoseconds()), recorded); why != "" {
		return &notFleetProcessError{pid: pid, why: why}
	}
	if err := windows.TerminateProcess(h, 1); err != nil && handleAlive(h) {
		return fmt.Errorf("terminate pid %d: %w", pid, err)
	}
	return nil
}

func handleRunsFleet(h windows.Handle) (bool, string) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(windows.MAX_LONG_PATH)
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return false, "Windows does not say which program it runs: " + err.Error()
	}
	image := windows.UTF16ToString(buf[:n])
	if strings.Contains(strings.ToLower(filepath.Base(image)), "fleet") {
		return true, ""
	}
	// A renamed binary: accept it when it is this very executable.
	if self, err := os.Executable(); err == nil && strings.EqualFold(filepath.Clean(self), filepath.Clean(image)) {
		return true, ""
	}
	return false, fmt.Sprintf("it runs %s, not fleet", image)
}
