// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/version"
)

// A `fleet daemon` claims its config directory for as long as it runs: it holds
// an advisory lock on data/daemon.lock (released by the kernel even if the
// process is killed) and records its pid in data/daemon.pid. `fleet start`,
// `fleet stop` and `fleet status` use the two together, so a second daemon for
// the same directory is refused, and `fleet stop` signals a process only while
// the lock is held and after checking that the pid file means that process, not
// one the system has since given the pid to (see stopFleetProcess).
//
// data/daemon.version says which release the daemon runs, so that a daemon
// still running an older one after an update is noticed.

const (
	// DaemonStartTimeout bounds how long `fleet start` waits for the daemon it
	// launched to bind its listeners.
	DaemonStartTimeout = 10 * time.Second
	// DaemonStopTimeout bounds how long `fleet stop` waits for the daemon to
	// exit after asking it to.
	DaemonStopTimeout = 15 * time.Second

	// daemonLogRotateBytes rotates daemon.log to daemon.log.1 when `fleet
	// start` finds it larger than this.
	daemonLogRotateBytes = 10 << 20
	// daemonLogTailLines is how much of the log a failed start prints.
	daemonLogTailLines = 20
)

// daemonClaimWait covers a concurrent `fleet status`/`stop` probe holding the
// lock for an instant while it checks whether a daemon is running.
var daemonClaimWait = 2 * time.Second

// ErrDaemonRunning reports that a daemon already holds the config directory.
var ErrDaemonRunning = errors.New("a fleet daemon is already running")

// DaemonPIDPath is the file a running daemon records its process id in.
func DaemonPIDPath(configDir string) string {
	return filepath.Join(configDir, "data", "daemon.pid")
}

// DaemonLogPath is where `fleet start` appends a detached daemon's output.
func DaemonLogPath(configDir string) string {
	return filepath.Join(configDir, "logs", "daemon.log")
}

func daemonLockPath(configDir string) string {
	return filepath.Join(configDir, "data", "daemon.lock")
}

func daemonVersionPath(configDir string) string {
	return filepath.Join(configDir, "data", "daemon.version")
}

// DaemonInstance is a running daemon's claim on its config directory.
type DaemonInstance struct {
	configDir string
	pid       int
	lock      *os.File
}

// ClaimDaemon makes the calling process the config directory's daemon: it takes
// the daemon lock and writes the pid file. It fails with ErrDaemonRunning when
// another daemon holds the directory. Call Release when the daemon stops.
func ClaimDaemon(configDir string) (*DaemonInstance, error) {
	if err := os.MkdirAll(filepath.Join(configDir, "data"), 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	lockPath := daemonLockPath(configDir)
	lock, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return nil, fmt.Errorf("open daemon lock %s: %w", lockPath, err)
	}
	deadline := time.Now().Add(daemonClaimWait)
	for {
		acquired, err := fsx.TryLock(lock)
		if err != nil {
			_ = lock.Close()
			return nil, fmt.Errorf("acquire daemon lock %s: %w", lockPath, err)
		}
		if acquired {
			break
		}
		if !time.Now().Before(deadline) {
			_ = lock.Close()
			if pid, err := ReadDaemonPID(configDir); err == nil {
				return nil, fmt.Errorf("%w for %s (pid %d)", ErrDaemonRunning, configDir, pid)
			}
			return nil, fmt.Errorf("%w for %s", ErrDaemonRunning, configDir)
		}
		time.Sleep(50 * time.Millisecond)
	}
	d := &DaemonInstance{configDir: configDir, pid: os.Getpid(), lock: lock}
	if err := writeDaemonPIDFile(configDir, d.pid); err != nil {
		_ = fsx.Unlock(lock)
		return nil, err
	}
	// Informational, so a failure does not keep the daemon from running. The
	// pid ties it to this daemon: one of a release that does not write the
	// file leaves an older one's in place.
	_ = writeFileAtomic(daemonVersionPath(configDir), ".daemon-version-*", fmt.Appendf(nil, "%d %s\n", d.pid, version.Version))
	return d, nil
}

// readDaemonVersion returns the release the daemon with that pid runs, or ""
// if it did not say.
func readDaemonVersion(configDir string, pid int) string {
	data, err := fsx.ReadFile(daemonVersionPath(configDir)) // fixed file inside the controller's own config dir
	if err != nil {
		return ""
	}
	recorded, release, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	if recorded != strconv.Itoa(pid) {
		return ""
	}
	return safetext.Bound(safetext.Terminal(release, false), 100)
}

// Release removes the pid file (when it still names this process) and drops
// the lock.
func (d *DaemonInstance) Release() {
	if d == nil || d.lock == nil {
		return
	}
	if pid, err := ReadDaemonPID(d.configDir); err == nil && pid == d.pid {
		_ = os.Remove(DaemonPIDPath(d.configDir))
		_ = os.Remove(daemonVersionPath(d.configDir))
	}
	_ = fsx.Unlock(d.lock)
	d.lock = nil
}

// ReadDaemonPID returns the pid recorded in the config directory's pid file.
func ReadDaemonPID(configDir string) (int, error) {
	data, err := fsx.ReadFile(DaemonPIDPath(configDir)) // fixed file inside the controller's own config dir
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("invalid daemon pid file %s", DaemonPIDPath(configDir))
	}
	return pid, nil
}

// writeDaemonPIDFile atomically replaces the pid file with an owner-only copy.
func writeDaemonPIDFile(configDir string, pid int) error {
	path := DaemonPIDPath(configDir)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".daemon-pid-*")
	if err != nil {
		return fmt.Errorf("write daemon pid file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write daemon pid file: %w", err)
	}
	if _, err := tmp.WriteString(strconv.Itoa(pid) + "\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write daemon pid file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write daemon pid file: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("write daemon pid file: %w", err)
	}
	return nil
}

// daemonLockHeld reports whether a daemon holds the config directory's lock.
// It is for callers that leave something to the daemon if there is one; those
// that act on there being none use advisoryLockHeld, which can say that fleet
// cannot tell.
func daemonLockHeld(configDir string) bool {
	held, err := advisoryLockHeld(daemonLockPath(configDir))
	return held && err == nil
}

// probeControlAddress reports whether something accepts TCP connections on
// address, and whether that is this config directory's daemon: it proves it
// holds the control token, as it does to every caller (see
// reverse_control.go), and gets nothing but a nonce to do so. Any local
// account can listen on the address while the daemon does not, so an answer
// alone says nothing about the daemon.
func probeControlAddress(configDir, address string) (answers, daemon bool) {
	if strings.TrimSpace(address) == "" {
		return false, false
	}
	conn, err := net.DialTimeout("tcp", address, 500*time.Millisecond)
	if err != nil {
		return false, false
	}
	defer conn.Close()
	token, err := readControlTokenFile(controlTokenPath(configDir))
	if err != nil || !tokenRequiresMutualAuth(token) {
		return true, false
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, err = controlHandshake(conn, token)
	return true, err == nil
}

// DaemonState is what another process can observe about a config directory's
// daemon.
type DaemonState struct {
	// Running: a process holds the daemon lock, or the daemon has proved
	// itself on the control address.
	Running bool `json:"running"`
	// PID is the daemon's process id, when it holds the lock and its pid file
	// names a live process.
	PID     int    `json:"pid,omitempty"`
	PIDFile string `json:"pid_file"`
	// Version is the release the daemon runs. A daemon of a release that does
	// not record it leaves this empty.
	Version        string `json:"version,omitempty"`
	ControlAddress string `json:"control_address,omitempty"`
	// ControlReachable means that something answers on the control address.
	// With Running false that is not this config directory's daemon.
	ControlReachable bool `json:"control_reachable"`
	// StalePIDFile is a pid file left by a daemon that no longer runs.
	StalePIDFile bool `json:"stale_pid_file,omitempty"`
	// Unknown is why fleet cannot tell whether the daemon runs. Running is
	// false then.
	Unknown string `json:"unknown,omitempty"`

	locked        bool // the daemon lock is held
	authenticated bool // the daemon proved itself on the control address
}

// DaemonStatus inspects the daemon for configDir without changing anything.
func DaemonStatus(configDir, controlAddress string) DaemonState {
	state := DaemonState{PIDFile: DaemonPIDPath(configDir), ControlAddress: controlAddress}
	held, lockErr := advisoryLockHeld(daemonLockPath(configDir))
	state.locked = held
	if held {
		if pid, err := ReadDaemonPID(configDir); err == nil && processAlive(pid) {
			state.PID = pid
			state.Version = readDaemonVersion(configDir, pid)
		}
	} else if lockErr == nil {
		if _, err := os.Stat(state.PIDFile); err == nil {
			state.StalePIDFile = true
		}
	}
	state.ControlReachable, state.authenticated = probeControlAddress(configDir, controlAddress)
	state.Running = held || state.authenticated
	if lockErr != nil && !state.Running {
		state.Unknown = lockErr.Error()
	}
	return state
}

// OtherVersion is the release the running daemon has, if it is not this one.
func (s DaemonState) OtherVersion() string {
	if !s.Running || s.Version == "" || version.Canonical(s.Version) == version.Canonical(version.Version) {
		return ""
	}
	return s.Version
}

// Describe renders the state as one line for humans.
func (s DaemonState) Describe() string {
	switch {
	case s.Running && s.PID > 0:
		if other := s.OtherVersion(); other != "" {
			return fmt.Sprintf("fleet daemon is running (pid %d), but as %s while this is %s: restart it with `fleet stop` and `fleet start`, or through its service", s.PID, other, version.Version)
		}
		return fmt.Sprintf("fleet daemon is running (pid %d)", s.PID)
	case s.Running:
		return "fleet daemon is running"
	case s.Unknown != "":
		return "cannot tell whether the fleet daemon is running: " + s.Unknown
	case s.ControlReachable:
		return "fleet daemon is not running; " + controlAddressTaken(s.ControlAddress)
	default:
		return "fleet daemon is not running"
	}
}

// controlAddressTaken describes something else answering on the control
// address.
func controlAddressTaken(address string) string {
	return fmt.Sprintf("something else answers on its control address %s: another program, or a fleet daemon of another config directory or of a release before v2.5.0", address)
}

// DaemonStartOptions controls StartDaemon. Only ConfigDir is required.
type DaemonStartOptions struct {
	ConfigDir      string
	ControlAddress string
	// Executable and Args default to this binary and
	// `--config-dir <ConfigDir> daemon`.
	Executable string
	Args       []string
	// Env defaults to this process's environment without FLEET_TOKEN: the
	// invoking operator's token is never handed to the long-running daemon.
	Env     []string
	Timeout time.Duration
}

// DaemonStartResult describes the daemon StartDaemon found or launched.
type DaemonStartResult struct {
	PID            int
	LogPath        string
	AlreadyRunning bool
	State          DaemonState
}

// DefaultDaemonArgs is the command line `fleet start` runs the daemon with.
// It carries no credentials.
func DefaultDaemonArgs(configDir string) []string {
	return []string{"--config-dir", configDir, "daemon"}
}

// WebConsoleRunEnv marks a command that somebody started in the web console.
const WebConsoleRunEnv = "FLEET_WEB_CONSOLE_RUN"

// daemonEnv returns env without FLEET_TOKEN, and without the marks of the front
// end that started this process: they say nothing about the new one.
func daemonEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "FLEET_TOKEN=") || strings.HasPrefix(kv, AuditSourceEnv+"=") || strings.HasPrefix(kv, WebConsoleRunEnv+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// StartDaemon launches the config directory's daemon detached from the
// terminal, with its output appended to DaemonLogPath, and waits until it
// answers on its control address. It returns AlreadyRunning
// (without launching anything) when a daemon is already up.
func StartDaemon(opts DaemonStartOptions) (DaemonStartResult, error) {
	configDir := opts.ConfigDir
	logPath := DaemonLogPath(configDir)
	result := DaemonStartResult{LogPath: logPath}
	if strings.TrimSpace(opts.ControlAddress) == "" {
		return result, fmt.Errorf("runtime.control_address is not set; the daemon cannot start without it")
	}
	// A stale pid file is left to the daemon, which replaces it once it holds
	// the lock.
	switch state := DaemonStatus(configDir, opts.ControlAddress); {
	case state.Running:
		result.AlreadyRunning, result.PID, result.State = true, state.PID, state
		return result, nil
	case state.Unknown != "":
		return result, fmt.Errorf("not started, because fleet cannot tell whether the daemon is already running: %s", state.Unknown)
	case state.ControlReachable:
		return result, fmt.Errorf("the fleet daemon cannot start: %s; stop that, or set another runtime.control_address", controlAddressTaken(opts.ControlAddress))
	}

	exe := opts.Executable
	if exe == "" {
		self, err := os.Executable()
		if err != nil {
			return result, fmt.Errorf("locate the fleet binary: %w", err)
		}
		exe = self
	}
	args := opts.Args
	if args == nil {
		args = DefaultDaemonArgs(configDir)
	}
	env := opts.Env
	if env == nil {
		env = daemonEnv(os.Environ())
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DaemonStartTimeout
	}

	logFile, offset, err := openDaemonLog(logPath)
	if err != nil {
		return result, err
	}
	fmt.Fprintf(logFile, "=== fleet start: launching daemon at %s ===\n", time.Now().UTC().Format(time.RFC3339))
	cmd := exec.Command(exe, args...) // #nosec G204 -- this binary (or a test helper) with fixed, credential-free arguments
	cmd.Dir = configDir
	cmd.Env = env
	cmd.Stdin = nil // /dev/null
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachedProcAttr()
	err = cmd.Start()
	_ = logFile.Close() // the daemon holds its own descriptor
	if err != nil {
		return result, fmt.Errorf("launch fleet daemon: %w", err)
	}
	result.PID = cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-exited:
			status := "exited"
			if err != nil {
				status = err.Error()
			}
			return result, fmt.Errorf("fleet daemon failed to start (%s)%s", status, daemonLogExcerpt(logPath, offset))
		case <-deadline.C:
			return result, fmt.Errorf("fleet daemon (pid %d) did not start listening on %s within %s; it may still be starting — check `fleet status`%s",
				result.PID, opts.ControlAddress, timeout, daemonLogExcerpt(logPath, offset))
		case <-tick.C:
			if pid, err := ReadDaemonPID(configDir); err != nil || pid != result.PID {
				continue
			}
			if state := DaemonStatus(configDir, opts.ControlAddress); state.locked && state.authenticated && state.PID == result.PID {
				result.State = state
				return result, nil
			}
		}
	}
}

// openDaemonLog opens the daemon log for appending (owner-only), rotating it
// first when it has grown large, and returns the offset new output starts at.
func openDaemonLog(path string) (*os.File, int64, error) {
	return openRotatingLog(path, daemonLogRotateBytes)
}

// daemonLogExcerpt returns the last lines the daemon wrote after offset,
// formatted to follow an error message, or "" when there are none.
func daemonLogExcerpt(path string, offset int64) string {
	lines := tailLogLines(path, offset, daemonLogTailLines)
	if len(lines) == 0 {
		return fmt.Sprintf("; logs: %s", path)
	}
	return fmt.Sprintf("; last lines of %s:\n  %s", path, strings.Join(lines, "\n  "))
}

// tailLogLines returns up to n trailing lines of path written after offset.
func tailLogLines(path string, offset int64, n int) []string {
	f, err := os.Open(path) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return nil
	}
	defer f.Close()
	const maxRead = 64 << 10
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	start := max(offset, info.Size()-maxRead, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil {
		return nil
	}
	var lines []string
	for _, line := range bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n")) {
		text := strings.TrimRight(string(line), "\r")
		if strings.HasPrefix(text, "=== fleet start:") || strings.TrimSpace(text) == "" {
			continue
		}
		lines = append(lines, text)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// DaemonStopResult describes what StopDaemon did.
type DaemonStopResult struct {
	PID                 int
	WasRunning          bool
	RemovedStalePIDFile bool
}

// StopDaemon asks the config directory's daemon to exit (SIGTERM; on Windows
// the process is terminated) and waits up to timeout for it. It only signals
// while the daemon lock is held, and only the process the pid file means (see
// stopFleetProcess), so a pid the system has given to another program is not
// touched. A daemon that is not running is not an error; a stale pid file is
// removed.
func StopDaemon(configDir, controlAddress string, timeout time.Duration) (DaemonStopResult, error) {
	var result DaemonStopResult
	if timeout <= 0 {
		timeout = DaemonStopTimeout
	}
	lockPath := daemonLockPath(configDir)
	held, err := advisoryLockHeld(lockPath)
	if err != nil {
		return result, fmt.Errorf("nothing was stopped, because fleet cannot tell whether the daemon is running: %w", err)
	}
	if !held {
		if _, err := os.Stat(DaemonPIDPath(configDir)); err == nil {
			// Under the lock: a daemon starting now must not lose the file it
			// has just written.
			free, err := withFreeAdvisoryLock(lockPath, func() {
				result.RemovedStalePIDFile = os.Remove(DaemonPIDPath(configDir)) == nil
				_ = os.Remove(daemonVersionPath(configDir))
			})
			if err == nil && !free {
				return result, errors.New("a fleet daemon has just started; run this again to stop it")
			}
		}
		switch answers, daemon := probeControlAddress(configDir, controlAddress); {
		case daemon:
			return result, fmt.Errorf("the fleet daemon answers on %s but does not hold %s, so fleet cannot tell which process it is; stop it manually", controlAddress, lockPath)
		case answers:
			return result, fmt.Errorf("the fleet daemon is not running, but %s; if that is the daemon you mean, stop its process", controlAddressTaken(controlAddress))
		}
		return result, nil
	}
	// The daemon writes its pid just after it takes the lock.
	pid, pidErr := ReadDaemonPID(configDir)
	for deadline := time.Now().Add(time.Second); (pidErr != nil || !processAlive(pid)) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		pid, pidErr = ReadDaemonPID(configDir)
	}
	switch {
	case pidErr != nil:
		return result, fmt.Errorf("a fleet daemon holds %s but its pid file is unreadable (%v); stop that process manually", configDir, pidErr)
	case !processAlive(pid):
		return result, fmt.Errorf("a fleet daemon holds %s but its pid file names pid %d, which is not running; stop the daemon manually", configDir, pid)
	}
	if err := stopFleetProcess(pid, fileModTime(DaemonPIDPath(configDir)), "daemon"); err != nil {
		return result, fmt.Errorf("stop fleet daemon: %w", err)
	}
	result.PID = pid
	result.WasRunning = true
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	// Wait for the lock, not just the process: on Windows a terminated
	// process lets go of its handles a moment after it is gone, and a
	// `fleet start` right after must not find the lock still held.
	for {
		if held, err := advisoryLockHeld(lockPath); err == nil && !held {
			break
		}
		select {
		case <-ctx.Done():
			return result, fmt.Errorf("fleet daemon (pid %d) did not exit within %s; it is still running", pid, timeout)
		case <-tick.C:
		}
	}
	// Windows ends it without a chance to clean up.
	_, _ = withFreeAdvisoryLock(lockPath, func() {
		if recorded, err := ReadDaemonPID(configDir); err != nil || recorded == pid {
			_ = os.Remove(DaemonPIDPath(configDir))
			_ = os.Remove(daemonVersionPath(configDir))
			appsock.Cleanup(configDir)
		}
	})
	return result, nil
}

// notFleetProcessError is stopFleetProcess refusing to stop a process.
type notFleetProcessError struct {
	pid int
	why string
}

func (e *notFleetProcessError) Error() string {
	return fmt.Sprintf("refusing to signal pid %d: %s", e.pid, e.why)
}

// processStartSlack is how much later than its pid file a process may seem to
// have started and still be the one that wrote it: ps counts whole seconds,
// and file systems round.
const processStartSlack = 2 * time.Second

// refuseLaterStart reports why a process started at started is not the one
// that wrote its pid at recorded, or "". A zero time is unknown.
func refuseLaterStart(started, recorded time.Time) string {
	if started.IsZero() || recorded.IsZero() || !started.After(recorded.Add(processStartSlack)) {
		return ""
	}
	return fmt.Sprintf("it started at %s, after the pid was recorded (%s), so it is another process",
		started.UTC().Format(time.RFC3339), recorded.UTC().Format(time.RFC3339))
}

// fileModTime is when path was last written, or zero if that is not known.
func fileModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

type daemonReadyKey struct{}

// WithDaemonReady returns a context that makes RunDaemon call ready once its
// listeners are bound and serving.
func WithDaemonReady(ctx context.Context, ready func()) context.Context {
	return context.WithValue(ctx, daemonReadyKey{}, ready)
}

func notifyDaemonReady(ctx context.Context) {
	if ready, ok := ctx.Value(daemonReadyKey{}).(func()); ok && ready != nil {
		ready()
	}
}
