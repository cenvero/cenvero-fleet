// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/cenvero/fleet/pkg/proto"
)

const (
	defaultExecTimeoutWindows = 10 * time.Minute
	maxExecOutputBytesWindows = 16 << 20
	// execWaitDelay bounds how long Wait keeps collecting output after the
	// command shell has exited (see exec.go): a process it started, or one
	// taskkill's tree walk missed, can hold stdout open indefinitely.
	execWaitDelay = 2 * time.Second
)

// windowsCappedBuffer keeps at most maxExecOutputBytesWindows bytes of a
// stream. It has only Write: os/exec copies a stream with io.Copy, which
// would use a ReadFrom method instead (embedding bytes.Buffer brought one in)
// and so read to EOF with no cap.
type windowsCappedBuffer struct {
	buf       []byte
	truncated bool
}

func (b *windowsCappedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := maxExecOutputBytesWindows - len(b.buf)
	if remaining <= 0 {
		if original > 0 {
			b.truncated = true
		}
		return original, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return original, nil
}

func (b *windowsCappedBuffer) String() string {
	out := string(b.buf)
	if b.truncated {
		out += truncationMarker
	}
	return out
}

// windowsShellCommand runs command through cmd.exe exactly as typed. The
// command line is given verbatim: Go's own argument quoting follows the C
// runtime rules, which cmd.exe does not use, and would put a backslash before
// every quote in the command. With /S, cmd.exe removes only the outer pair of
// quotes added here and runs the rest unchanged.
func windowsShellCommand(command string) *exec.Cmd {
	cmd := exec.Command("cmd.exe") // #nosec G204 -- authenticated shell.exec RPC intentionally executes the operator command
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}
	return cmd
}

// execJob is a Windows job object holding a command and every process it
// starts, so the whole tree can be ended without naming any process by PID
// (a PID can be reused once the process has been waited for).
type execJob struct {
	handle windows.Handle
}

// newExecJob puts the started cmd in a new job object. Processes the command
// starts later join the job too. A process it starts before this returns would
// stay outside the job, but cmd.exe takes far longer than that to start one.
func newExecJob(cmd *exec.Cmd) (*execJob, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var assignErr error
	if err := cmd.Process.WithHandle(func(h uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(h))
	}); err != nil {
		assignErr = err
	}
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return nil, assignErr
	}
	return &execJob{handle: job}, nil
}

// terminate ends every process in the job.
func (j *execJob) terminate() error {
	return windows.TerminateJobObject(j.handle, 1)
}

// close releases the job handle. Processes still in the job keep running.
func (j *execJob) close() {
	_ = windows.CloseHandle(j.handle)
}

// killExecTree ends the command and everything it started, on a deadline or
// a cancel. The job object ends the tree even when cmd.exe itself has already
// exited. Without a job, taskkill walks the tree from cmd.exe's PID, but only
// while that PID is still cmd.exe's: WithHandle fails once Wait has released
// the process, and the handle held during the call keeps the PID from being
// reused. That walk misses a process whose parent has already exited, so it is
// recorded in the agent's log.
func killExecTree(cmd *exec.Cmd, job *execJob) {
	if job != nil && job.terminate() == nil {
		return
	}
	_ = cmd.Process.WithHandle(func(uintptr) {
		err := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F").Run() // #nosec G204 -- a fixed program and our own child's PID
		_ = cmd.Process.Kill()
		agentEvents.event("ended a timed-out or cancelled command without a job object (taskkill: %v); processes it left behind may still be running", err)
	})
}

// baseExecEnvironment is the environment commands run in: the agent's own.
func baseExecEnvironment() []string { return os.Environ() }

func runShellExec(ctx context.Context, payload proto.ExecPayload) (proto.ExecResult, error) {
	// A request that is already cancelled or past its deadline must not run even
	// a part of its command.
	if err := ctx.Err(); err != nil {
		return proto.ExecResult{}, fmt.Errorf("the command was not started: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, defaultExecTimeoutWindows)
	defer cancel()

	if payload.Shell != "" || payload.Login || len(payload.Script) > 0 {
		return proto.ExecResult{}, &RPCError{Code: "unsupported", Message: "a Windows server runs commands through cmd.exe only: --shell, --login and --script are not supported there"}
	}
	cmd := windowsShellCommand(payload.Command)
	if len(payload.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(payload.Stdin)
	}
	if len(payload.Env) > 0 {
		env, err := execEnvironment(payload.Env)
		if err != nil {
			return proto.ExecResult{}, err
		}
		cmd.Env = env
	}
	var stdout, stderr windowsCappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = execWaitDelay
	if err := cmd.Start(); err != nil {
		return proto.ExecResult{}, err
	}
	job, _ := newExecJob(cmd) // nil when unavailable: killExecTree falls back to taskkill
	if job != nil {
		defer job.close()
	}

	// Watchdog: on the deadline or a cancel, end the command's whole tree.
	// mu and finished stop it once Wait has returned. Until then it may still
	// fire after cmd.exe has exited (Wait then waits up to execWaitDelay for a
	// leftover process holding the output), which killExecTree handles without
	// using a PID that may have been reused.
	waitDone := make(chan struct{})
	var (
		mu       sync.Mutex
		finished bool // Wait has returned
		killed   bool // the watchdog ended the tree while Wait was pending
	)
	go func() {
		select {
		case <-runCtx.Done():
			mu.Lock()
			defer mu.Unlock()
			if finished || cmd.Process == nil {
				return
			}
			killed = true
			killExecTree(cmd, job)
		case <-waitDone:
		}
	}()

	err := cmd.Wait()
	mu.Lock()
	finished = true
	wasKilled := killed
	mu.Unlock()
	close(waitDone)
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(err, &exitErr):
			exitCode = exitErr.ExitCode()
		case errors.Is(err, exec.ErrWaitDelay):
			// Exited 0 with its output still held open by a leftover process;
			// the pipes were closed after execWaitDelay. The result stands.
		default:
			return proto.ExecResult{}, err
		}
	}
	// The kill leaves exit code 1, so a deadline kill is recognised from the
	// watchdog having fired on an expired deadline while Wait was pending
	// rather than from the code.
	timedOut := wasKilled && errors.Is(runCtx.Err(), context.DeadlineExceeded)
	return proto.ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitCode, TimedOut: timedOut}, nil
}
