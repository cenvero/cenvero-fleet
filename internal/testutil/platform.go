// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// UnixPermissions says whether files here have Unix permission bits. Windows
// has only a read-only attribute: Go reports 0666 or 0444 for a file and 0777
// for a directory there, whatever mode was asked for.
const UnixPermissions = runtime.GOOS != "windows"

// PermIs reports whether info has exactly the permission bits want. It is
// always true where files have none (see UnixPermissions).
func PermIs(info os.FileInfo, want os.FileMode) bool {
	return !UnixPermissions || info.Mode().Perm() == want
}

// NeedPOSIXShell skips a test that runs something written for /bin/sh.
func NeedPOSIXShell(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("runs a POSIX shell script; a Windows machine has no /bin/sh")
	}
}

// ShellRun is a command for the shell an agent on this machine runs commands
// with (/bin/sh, or cmd.exe on Windows). It runs for some seconds and then
// writes a marker file, so a test can tell whether it was stopped before that.
type ShellRun struct {
	Command string
	running string // exists once the shell runs the command
	marker  string // exists once the command got to its end
}

// NewShellRun returns a command that takes the given number of seconds.
func NewShellRun(t testing.TB, seconds int) ShellRun {
	t.Helper()
	dir := t.TempDir()
	r := ShellRun{running: filepath.Join(dir, "running"), marker: filepath.Join(dir, "finished")}
	if runtime.GOOS == "windows" {
		// cmd.exe has the file "running" open for as long as the parentheses
		// last. ping waits a second between two packets.
		r.Command = fmt.Sprintf(`(ping -n %d 127.0.0.1 >nul 2>&1 & type nul >"%s") >"%s"`, seconds+1, r.marker, r.running)
		return r
	}
	r.Command = fmt.Sprintf("echo $$ > '%s.new'; mv '%s.new' '%s'; sleep %d; touch '%s'", r.running, r.running, r.running, seconds, r.marker)
	return r
}

// WaitRunning waits until the shell has started the command.
func (r ShellRun) WaitRunning(t testing.TB) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(r.running); err == nil {
			return
		}
	}
	t.Fatal("the command did not start")
}

// RequireStopped waits until the shell is gone and fails if the command got to
// its end. A command that was stopped before the shell began it is fine.
func (r ShellRun) RequireStopped(t testing.TB) {
	t.Helper()
	neverStarted := time.Now().Add(2 * time.Second)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(r.running); os.IsNotExist(err) {
			if time.Now().After(neverStarted) {
				break
			}
			continue
		}
		if r.shellGone() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the shell of a stopped command is still running")
		}
	}
	if _, err := os.Stat(r.marker); !os.IsNotExist(err) {
		t.Fatalf("a stopped command ran to its end: %v", err)
	}
}

// shellGone reports whether the shell that wrote r.running has ended.
func (r ShellRun) shellGone() bool {
	if runtime.GOOS == "windows" {
		// Windows removes no file that cmd.exe has open.
		return os.Remove(r.running) == nil
	}
	data, err := os.ReadFile(r.running)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return false
	}
	process, err := os.FindProcess(pid)
	return err != nil || process.Signal(syscall.Signal(0)) != nil
}
