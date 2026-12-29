// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"golang.org/x/sys/unix"
)

// detachedProcAttr starts the daemon in its own session, so it has no
// controlling terminal and survives the shell that ran `fleet start`.
func detachedProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

// stopFleetProcess sends SIGTERM to the fleet process that recorded its pid at
// recorded (its pid or state file's modification time) and runs the command
// words name. Only such a process is signalled: a file left behind by one that
// died can name an unrelated process by now, and the lock being held does not
// say by which process. A process that is already gone is not an error.
func stopFleetProcess(pid int, recorded time.Time, words ...string) error {
	// Taken before the checks: on Linux it stands for the process, not the
	// pid, so what is signalled is what was checked.
	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find pid %d: %w", pid, err)
	}
	defer func() { _ = process.Release() }()
	if ok, why := processLooksLikeFleet(pid, words...); !ok {
		return &notFleetProcessError{pid: pid, why: why}
	}
	if why := refuseLaterStart(processStarted(pid), recorded); why != "" {
		return &notFleetProcessError{pid: pid, why: why}
	}
	if err := process.Signal(unix.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("signal pid %d: %w", pid, err)
	}
	return nil
}

// processStarted is when pid started, or zero if fleet cannot tell. On Linux it
// does not ask: the command line and the executable identify the process, and
// what /proc says about its start is relative to a clock that may have been
// set since.
func processStarted(pid int) time.Time {
	if runtime.GOOS == "linux" {
		return time.Time{}
	}
	before := time.Now()
	out, err := exec.Command("ps", "-o", "etime=", "-p", strconv.Itoa(pid)).Output() // #nosec G204 -- fixed program, integer pid
	if err != nil {
		return time.Time{}
	}
	elapsed, ok := parsePSElapsed(string(out))
	if !ok {
		return time.Time{}
	}
	return before.Add(-elapsed)
}

// parsePSElapsed reads ps's elapsed time, [[days-]hours:]minutes:seconds.
func parsePSElapsed(text string) (time.Duration, bool) {
	text = strings.TrimSpace(text)
	var days int
	if d, rest, found := strings.Cut(text, "-"); found {
		n, err := strconv.Atoi(d)
		if err != nil || n < 0 {
			return 0, false
		}
		days, text = n, rest
	}
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var seconds int
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	return time.Duration(days)*24*time.Hour + time.Duration(seconds)*time.Second, true
}

// processLooksLikeFleet reports whether pid is a fleet binary whose arguments
// include every one of words (`daemon`, or `console serve`), so stopping one
// kind of fleet process can never signal another. It asks /proc/<pid> on
// Linux and ps elsewhere (macOS, the BSDs). Where neither answers, the lock
// the process holds has to do.
func processLooksLikeFleet(pid int, words ...string) (bool, string) {
	if runtime.GOOS != "linux" {
		line, gone := psField(pid, "args")
		if gone {
			return false, "the process no longer exists"
		}
		if line == "" {
			return true, "" // no ps
		}
		args := strings.Fields(line)
		for _, w := range words {
			if !slices.Contains(args[1:], w) {
				return false, fmt.Sprintf("its command line (%q) is not a fleet %s", line, strings.Join(words, " "))
			}
		}
		// The program on its own, because its path may contain spaces.
		if program, _ := psField(pid, "comm"); program != "" && !isFleetProgram(program) {
			return false, fmt.Sprintf("it runs %s, not fleet", program)
		}
		return true, ""
	}
	raw, err := fsx.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline") // procfs path built from an integer pid
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "the process no longer exists"
		}
		return true, "" // procfs hidden from us: the lock is the guard
	}
	args := strings.Split(string(bytes.TrimRight(raw, "\x00")), "\x00")
	for _, w := range words {
		if !slices.Contains(args[1:], w) {
			return false, fmt.Sprintf("its command line (%q) is not a fleet %s", strings.Join(args, " "), strings.Join(words, " "))
		}
	}
	if isFleetProgram(args[0]) {
		return true, ""
	}
	// A renamed binary, started under another name than its file's.
	if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil && isFleetProgram(strings.TrimSuffix(exe, " (deleted)")) {
		return true, ""
	}
	return false, fmt.Sprintf("its command line (%q) does not run the fleet binary", strings.Join(args, " "))
}

// psField returns one field ps shows for pid. gone means that ps ran and does
// not know the process; an empty value without it, that there is no ps to ask.
func psField(pid int, field string) (value string, gone bool) {
	out, err := exec.Command("ps", "-o", field+"=", "-p", strconv.Itoa(pid)).Output() // #nosec G204 -- fixed program and fields, integer pid
	var exitErr *exec.ExitError
	return strings.TrimSpace(string(out)), errors.As(err, &exitErr)
}

// isFleetProgram reports whether program (a path, or a bare name) is a fleet
// binary: by its name, or because it is this very executable.
func isFleetProgram(program string) bool {
	if strings.Contains(strings.ToLower(filepath.Base(program)), "fleet") {
		return true
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil && resolved == program {
		return true
	}
	return self == program
}
