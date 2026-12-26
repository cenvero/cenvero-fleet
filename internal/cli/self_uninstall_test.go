// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
)

// uninstallSeams replaces everything self-uninstall would stop or remove
// outside the test's own directories, so no test touches the test binary,
// sudo, or a real daemon. It returns the fake binary path and how often it
// was removed.
func uninstallSeams(t *testing.T) (string, *int) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fleet")
	if err := os.WriteFile(bin, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	removed := 0
	origExe, origRemove, origSudo := uninstallExecutable, uninstallRemove, uninstallSudoRemove
	origDaemon, origConsole, origManager := uninstallStopDaemon, uninstallStopConsole, runtimeInstallManager
	origHelper := stopHelperProcess
	t.Cleanup(func() {
		uninstallExecutable, uninstallRemove, uninstallSudoRemove = origExe, origRemove, origSudo
		uninstallStopDaemon, uninstallStopConsole, runtimeInstallManager = origDaemon, origConsole, origManager
		stopHelperProcess = origHelper
	})
	uninstallExecutable = func() (string, error) { return bin, nil }
	uninstallRemove = func(p string) error {
		if p != bin {
			t.Errorf("self-uninstall tried to remove %s", p)
			return errors.New("unexpected path")
		}
		removed++
		return os.Remove(p)
	}
	uninstallSudoRemove = func(string) error { t.Error("sudo used"); return errors.New("no sudo") }
	uninstallStopDaemon = func(string, string) error { return nil }
	uninstallStopConsole = func(string) error { return nil }
	runtimeInstallManager = func() core.InstallManager { return core.InstallManagerSelfManaged }
	stopHelperProcess = func(string, time.Duration) (bool, error) { return false, nil }
	if runtime.GOOS == "windows" {
		t.Skip("the binary is removed after exit on Windows")
	}
	return bin, &removed
}

func runUninstall(t *testing.T, configDir string, args ...string) (string, error) {
	t.Helper()
	testutil.SetHome(t, t.TempDir())
	return runFleetIn(t, configDir, append([]string{"self-uninstall"}, args...)...)
}

// FND-0512: the confirmation text named no path, and --yes deleted whatever
// directory --config-dir named.
func TestSelfUninstallNamesThePathAndRefusesForeignDirectories(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	out, err := runUninstall(t, configDir)
	if err != nil || !strings.Contains(out, configDir) {
		t.Fatalf("preview: %v\n%s\nwant it to name %s", err, out, configDir)
	}

	_, removed := uninstallSeams(t)
	foreign := t.TempDir()
	keep := filepath.Join(foreign, "important.txt")
	if err := os.WriteFile(keep, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runUninstall(t, foreign, "--yes")
	if err == nil || !strings.Contains(err.Error(), "does not look like a Fleet config directory") {
		t.Fatalf("foreign dir: err %v\n%s", err, out)
	}
	if _, serr := os.Stat(keep); serr != nil {
		t.Fatalf("foreign directory was deleted: %v", serr)
	}
	if *removed != 0 {
		t.Fatal("the binary was removed after a refusal")
	}
	// config.toml alone is a common file name: not enough.
	if err := os.WriteFile(filepath.Join(foreign, "config.toml"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = runUninstall(t, foreign, "--yes"); err == nil {
		t.Fatal("a directory with only a config.toml was accepted")
	}
	if _, serr := os.Stat(keep); serr != nil {
		t.Fatalf("foreign directory was deleted: %v", serr)
	}
}

// FND-0513: the daemon and console kept running; a stop failure must leave
// everything in place.
func TestSelfUninstallStopsDaemonAndConsoleFirst(t *testing.T) {
	_, removed := uninstallSeams(t)
	configDir := newServerCommandTestConfig(t)
	var stopped []string
	uninstallStopDaemon = func(dir, _ string) error { stopped = append(stopped, "daemon:"+dir); return nil }
	uninstallStopConsole = func(dir string) error { stopped = append(stopped, "console:"+dir); return nil }
	if out, err := runUninstall(t, configDir, "--yes"); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	real, _ := filepath.Abs(configDir)
	if strings.Join(stopped, ",") != "daemon:"+real+",console:"+real {
		t.Fatalf("stopped %v", stopped)
	}
	if _, err := os.Stat(configDir); !os.IsNotExist(err) {
		t.Fatalf("config dir still there: %v", err)
	}
	if *removed != 1 {
		t.Fatalf("binary removed %d times", *removed)
	}

	configDir = newServerCommandTestConfig(t)
	uninstallStopDaemon = func(string, string) error { return errors.New("daemon (pid 42) did not exit") }
	if _, err := runUninstall(t, configDir, "--yes"); err == nil || !strings.Contains(err.Error(), "could not stop the fleet daemon") {
		t.Fatalf("daemon stop failure: %v", err)
	}
	if !core.IsInitialized(configDir) {
		t.Fatal("config dir removed although the daemon could not be stopped")
	}
}

// FND-0561 (rest): a helper that could not be stopped only printed a warning.
func TestSelfUninstallFailsWhenTheHelperCannotBeStopped(t *testing.T) {
	_, removed := uninstallSeams(t)
	configDir := newServerCommandTestConfig(t)
	stopHelperProcess = func(string, time.Duration) (bool, error) {
		return true, errors.New("the background helper (pid 4242) did not exit within 5s")
	}
	if _, err := runUninstall(t, configDir, "--yes"); err == nil || !strings.Contains(err.Error(), "could not stop the background helper") {
		t.Fatalf("err = %v", err)
	}
	if !core.IsInitialized(configDir) || *removed != 0 {
		t.Fatal("self-uninstall went ahead with the helper running")
	}
	for _, args := range [][]string{{"recover", "--from-dir", configDir}, {"update", "rollback"}, {"update", "apply"}} {
		if _, err := runFleetIn(t, configDir, args...); err == nil || !strings.Contains(err.Error(), "could not stop the background helper") {
			t.Fatalf("%v with a helper that cannot be stopped: %v", args, err)
		}
	}
}

// FND-0514: a config dir that could not be removed still printed "Fleet
// uninstalled." and exited 0; config.toml goes last so a retry still works.
func TestSelfUninstallFailsWhenTheConfigDirStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a read-only directory")
	}
	_, removed := uninstallSeams(t)
	configDir := newServerCommandTestConfig(t)
	locked := filepath.Join(configDir, "zz-locked")
	if err := os.MkdirAll(filepath.Join(locked, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "sub", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	out, err := runUninstall(t, configDir, "--yes")
	if err == nil || !strings.Contains(err.Error(), "could not remove the config directory") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "Fleet uninstalled.") || *removed != 0 {
		t.Fatalf("reported success / removed the binary:\n%s", out)
	}
	if !core.IsInitialized(configDir) {
		t.Fatal("config.toml was removed before the rest: a retry would be refused")
	}
}

// The binary that cannot be removed is a failure too.
func TestSelfUninstallFailsWhenTheBinaryStays(t *testing.T) {
	uninstallSeams(t)
	configDir := newServerCommandTestConfig(t)
	uninstallRemove = func(string) error { return errors.New("read-only file system") }
	out, err := runUninstall(t, configDir, "--yes")
	if err == nil || !strings.Contains(err.Error(), "remove it manually") || strings.Contains(out, "Fleet uninstalled.") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

// A symlinked config dir: removing only the link left the keys behind. The
// .pre-restore-* copies (old keys and secrets) go too.
func TestSelfUninstallRemovesSymlinkTargetAndPreRestoreCopies(t *testing.T) {
	uninstallSeams(t)
	realDir := newServerCommandTestConfig(t)
	link := filepath.Join(t.TempDir(), "fleet-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	previous := realDir + ".pre-restore-20260101T000000Z"
	if err := os.MkdirAll(previous, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(previous) })
	if err := os.WriteFile(core.ConfigPath(previous), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(previous, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	o, err := runUninstall(t, link, "--yes")
	out.WriteString(o)
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out.String())
	}
	for _, p := range []string{realDir, link, previous} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists (%v)\n%s", p, err, out.String())
		}
	}
}
