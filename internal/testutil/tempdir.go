// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package testutil

import (
	"errors"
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

// CanonicalTempDir returns a new t.TempDir() with every symlink in its path
// resolved. The agent reports the canonical form of the paths it is handed, so
// a test that compares those with paths it built itself must build them from a
// canonical root: on macOS t.TempDir() lies under /var, a symlink to
// /private/var, and on Windows it can contain 8.3 short names.
func CanonicalTempDir(t testing.TB) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	return dir
}

// Set in the environment of an isolated test binary, and so inherited by the
// test binaries it re-executes as helpers.
const (
	isolatedHomeEnv  = "FLEET_TEST_ISOLATED_HOME"
	testParentPIDEnv = "FLEET_TEST_PARENT_PID"
)

// ambientFleetEnvVars select a controller, authenticate to one or change what
// fleet does. An operator may have any of them exported in the shell that runs
// `go test`.
var ambientFleetEnvVars = []string{"FLEET_TOKEN", "FLEET_CONFIG_DIR", "FLEET_AGENT_AUTOSYNC", "FLEET_NO_DAEMON_RELAY"}

// savedHomeEnv holds the developer's own values of the home variables, as
// KEY=VALUE, once IsolateUserEnvironment has replaced them.
var (
	isolated     bool
	savedHomeEnv []string
)

// homeEnv returns the variables the standard library and fleet read to find
// the user's home, config, data and cache directories, on every platform, all
// pointing inside home.
func homeEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_BIN_HOME=" + filepath.Join(home, ".local", "bin"),
	}
}

// IsolateUserEnvironment keeps a test binary off the developer's machine. Call
// it from TestMain before m.Run, and call the returned function after it, which
// removes home, the isolated home directory.
//
// It points HOME, USERPROFILE, LOCALAPPDATA, APPDATA and the XDG directories at
// a new temporary directory, so nothing the tests run, in process or in a
// child that inherits the environment, can read or write the developer's real
// controller, its .active-config locator or the agent's metrics queue. It also
// unsets the variables an operator may have exported to select or
// authenticate to a controller: an ambient FLEET_TOKEN makes an in-process
// command call os.Exit and end the whole test binary.
//
// A test binary that the tests re-execute as a helper inherits the isolated
// environment and must see it exactly as its parent set it up (some tests check
// what reaches the child), so there it changes nothing. It only makes the
// helper exit once the test binary that started it is gone, so a detached
// helper cannot outlive an interrupted or timed-out run. home is empty there.
func IsolateUserEnvironment() (home string, cleanup func(), err error) {
	if os.Getenv(isolatedHomeEnv) != "" {
		WatchTestParent()
		return "", func() {}, nil
	}
	home, err = os.MkdirTemp("", "fleet-test-home-")
	if err != nil {
		return "", nil, err
	}
	for _, kv := range homeEnv(home) {
		key, value, _ := strings.Cut(kv, "=")
		if old, ok := os.LookupEnv(key); ok {
			savedHomeEnv = append(savedHomeEnv, key+"="+old)
		}
		if err := os.Setenv(key, value); err != nil {
			return "", nil, err
		}
	}
	for _, key := range ambientFleetEnvVars {
		if err := os.Unsetenv(key); err != nil {
			return "", nil, err
		}
	}
	if err := os.Setenv(isolatedHomeEnv, home); err != nil {
		return "", nil, err
	}
	if err := os.Setenv(testParentPIDEnv, strconv.Itoa(os.Getpid())); err != nil {
		return "", nil, err
	}
	isolated = true
	return home, func() { _ = os.RemoveAll(home) }, nil
}

// EnvWithHome returns the current environment with every home variable
// pointing inside home, for a child process that must not share the test
// binary's isolated home with other tests.
func EnvWithHome(home string) []string {
	return append(withoutKeys(os.Environ(), homeEnv("")), homeEnv(home)...)
}

// GoCommandEnv is the environment to run the go command with from a test: the
// current one with the developer's own home variables put back, so the
// toolchain uses its build and module caches and its settings instead of
// starting cold, and downloading modules, in the isolated home. Only the go
// toolchain runs with it, never the code under test.
func GoCommandEnv() []string {
	if !isolated {
		return os.Environ()
	}
	return append(withoutKeys(os.Environ(), homeEnv("")), savedHomeEnv...)
}

// withoutKeys returns env without the variables named in kvs (KEY=... form).
func withoutKeys(env, kvs []string) []string {
	drop := map[string]bool{}
	for _, kv := range kvs {
		key, _, _ := strings.Cut(kv, "=")
		drop[strings.ToUpper(key)] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if !drop[strings.ToUpper(key)] {
			out = append(out, kv)
		}
	}
	return out
}

// WatchTestParent makes a helper process that a test binary started exit as
// soon as that test binary is gone. A helper started detached (in its own
// session, as the daemon and the background console are) is not stopped by
// Ctrl-C or a `go test -timeout`, and the cleanups that would stop it do not
// run then. It does nothing in a process no isolated test binary started.
func WatchTestParent() {
	pid, err := strconv.Atoi(os.Getenv(testParentPIDEnv))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return
	}
	go exitWhenGone(pid)
}

func exitWhenGone(pid int) {
	gone := func() {
		fmt.Fprintf(os.Stderr, "test helper: the test binary that started it (pid %d) is gone; exiting\n", pid)
		os.Exit(3)
	}
	parent, err := os.FindProcess(pid)
	if err != nil {
		gone()
	}
	if runtime.GOOS == "windows" {
		// Windows can wait on any process it holds a handle to.
		_, _ = parent.Wait()
		gone()
	}
	for {
		if err := parent.Signal(syscall.Signal(0)); errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			gone()
		}
		time.Sleep(250 * time.Millisecond)
	}
}
