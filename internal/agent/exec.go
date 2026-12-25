// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// defaultExecTimeout bounds how long a single shell.exec may run. An
// authenticated controller could otherwise launch a command that never exits
// (e.g. `sleep infinity`, a fork bomb, or a hung network read) and pin agent
// resources indefinitely. ExecPayload has no timeout field today, so this is the
// effective limit; if a Timeout is ever added to the payload, honor it (capped)
// before falling back to this default.
const defaultExecTimeout = 600 * time.Second

// execWaitDelay bounds how long Wait keeps collecting a command's output after
// the shell has exited, whether on its own or killed at the deadline. A process
// the command started can keep stdout or stderr open: a plain `server &`, or a
// child that left the process group with setsid, which the deadline kill of
// that group cannot reach. Wait used to block until that process exited,
// holding the reply (well past the deadline) and one of the exec slots. After
// the delay the pipes are closed and the command is reported as it stands.
//
// The delay must stay well inside the 5 seconds a controller waits for the
// reply after it cancels a request, or the controller gives up the channel.
const execWaitDelay = 2 * time.Second

// maxExecOutputBytes caps how much stdout (and, separately, stderr) is buffered
// in memory for one command. A command that streams gigabytes to stdout must not
// be able to exhaust the agent's memory; output past the cap is dropped and
// truncationMarker is appended so the caller knows truncation happened. The
// reply carrying both streams has the same 16 MiB limit, so execResponse may
// trim them further.
const maxExecOutputBytes = 16 << 20 // 16 MiB

// cappedBuffer is an io.Writer that retains at most max bytes. Once full it
// discards further writes (but keeps counting via truncated) so a runaway
// command cannot grow the agent's heap without bound. Output that exactly fills
// it is complete, not truncated. It is written to only from the single goroutine
// exec.Cmd uses per stream, so it needs no locking.
type cappedBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if remaining := c.max - len(c.buf); remaining > 0 {
		c.buf = append(c.buf, p[:min(remaining, len(p))]...)
		c.truncated = len(p) > remaining
	} else if len(p) > 0 {
		c.truncated = true
	}
	// Always report the full length written: returning short would make exec.Cmd
	// treat it as a write error (io.ErrShortWrite) and tear the command down.
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	if c.truncated {
		return string(c.buf) + truncationMarker
	}
	return string(c.buf)
}

func runShellExec(ctx context.Context, payload proto.ExecPayload) (proto.ExecResult, error) {
	// A request that is already cancelled or past its deadline must not run even
	// a part of its command.
	if err := ctx.Err(); err != nil {
		return proto.ExecResult{}, fmt.Errorf("the command was not started: %w", err)
	}

	// Derive a timeout-bounded context so a runaway command is killed. We manage
	// the kill ourselves (process group) rather than relying on
	// CommandContext's single-process kill, which would leave the child's own
	// children (e.g. a backgrounded `sleep`) orphaned and still holding resources.
	runCtx, cancel := context.WithTimeout(ctx, defaultExecTimeout)
	defer cancel()

	env, err := execEnvironment(payload.Env)
	if err != nil {
		return proto.ExecResult{}, err
	}
	cmd, removeScript, err := prepareExec(payload)
	if err != nil {
		return proto.ExecResult{}, err
	}
	defer removeScript()
	cmd.Env = env
	if len(payload.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(payload.Stdin)
	}
	// Setpgid puts the shell and everything it spawns in a new process group so we
	// can signal the whole tree at once on timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = execWaitDelay

	stdout := &cappedBuffer{max: maxExecOutputBytes}
	stderr := &cappedBuffer{max: maxExecOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return proto.ExecResult{}, err
	}

	// Watchdog: on timeout (or caller cancellation) kill the whole process group.
	// SIGKILL to -pgid reaches every descendant, defeating attempts to survive by
	// double-forking. waitDone stops the watchdog once the command exits normally.
	//
	// mu orders the kill against Wait returning, so the result knows whether the
	// kill happened while Wait was still pending.
	waitDone := make(chan struct{})
	var (
		mu          sync.Mutex
		finished    bool // Wait has returned
		killed      bool // the watchdog killed the group while Wait was pending
		shellExited bool // ...and the shell itself had already exited by then
	)
	go func() {
		select {
		case <-runCtx.Done():
			mu.Lock()
			defer mu.Unlock()
			if finished || cmd.Process == nil {
				return
			}
			// A shell that has exited and been reaped reports ErrProcessDone;
			// one still running, or exiting right now, does not.
			shellExited = errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone)
			killed = true
			signalExecGroup(cmd.Process.Pid, shellExited, syscall.SIGKILL)
		case <-waitDone:
		}
	}()

	err = cmd.Wait()
	mu.Lock()
	finished = true
	wasKilled, shellHadExited := killed, shellExited
	mu.Unlock()
	close(waitDone)

	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(err, &exitErr):
			exitCode = exitErr.ExitCode()
		case errors.Is(err, exec.ErrWaitDelay):
			// The shell exited 0, but something it started still held stdout or
			// stderr open after execWaitDelay, so the pipes were closed. The
			// shell's own result stands.
		default:
			return proto.ExecResult{}, err
		}
	}
	result := proto.ExecResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: exitCode,
		TimedOut: execKilledByDeadline(runCtx, wasKilled, shellHadExited, exitCode),
	}
	// Killed by something other than this function: the kernel for lack of
	// memory, an administrator, a pkill that matched its own shell.
	if exitCode == -1 && !wasKilled {
		if code, name, ok := signalExit(cmd.ProcessState); ok {
			result.ExitCode, result.Signal = code, name
		}
	}
	return result, nil
}

// signalExecGroup signals the process group of a command whose shell had the
// given PID. Once the shell has been reaped its PID can be given out again,
// but not while the group still has members: a process with that PID then means
// the group is gone, and the number may now name somebody else's group.
func signalExecGroup(pid int, reaped bool, sig syscall.Signal) {
	if reaped && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return
	}
	// Negative pid => signal the entire process group.
	_ = syscall.Kill(-pid, sig)
}

// execKilledByDeadline reports whether the command was ended by its deadline
// (the request's, or defaultExecTimeout), as opposed to a caller cancellation
// or a command that finished on its own. The watchdog must have killed the
// process group while Wait was still pending, on an expired deadline, and
// either the shell died of that kill (exit -1) or it had already exited and the
// reply was still waiting on output a leftover process held open. A shell that
// exits on its own as the timer fires keeps its own exit status and is not a
// timeout.
func execKilledByDeadline(runCtx context.Context, killed, shellHadExited bool, exitCode int) bool {
	if !killed || !errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return false
	}
	return exitCode == -1 || shellHadExited
}
