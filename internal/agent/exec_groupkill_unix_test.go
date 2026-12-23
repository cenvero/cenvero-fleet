// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// waitForFile waits until path has content and returns it, or "" if it never
// gets any.
func waitForFile(path string) string {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(data), "\n") {
			return strings.TrimSpace(string(data))
		}
	}
	return ""
}

// FND-0672: ending a command ends the processes its children started, not only
// the shell. Nothing here kills the grandchild except the exec itself.
func TestRunShellExecCancelKillsGrandchildren(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pids := make(chan int, 1)
	go func() {
		pid, _ := strconv.Atoi(waitForFile(pidFile))
		pids <- pid
		cancel()
	}()
	// The outer shell starts a second one, which starts the sleep.
	command := "sh -c 'sleep 300 & echo $! > \"$1\"; wait' sh " + shellQuote(pidFile) + " & wait"
	if _, err := runShellExec(ctx, proto.ExecPayload{Command: command}); err != nil {
		t.Fatal(err)
	}
	pid := <-pids
	if pid <= 1 {
		t.Fatal("the grandchild did not report its PID")
	}
	t.Cleanup(func() {
		if t.Failed() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	waitProcessGone(t, pid)
}

// FND-0162: once the shell has been reaped its number may name another process
// group, which must not be signalled.
func TestSignalExecGroupSparesAReusedNumber(t *testing.T) {
	t.Parallel()
	// Stands in for an unrelated process group that got the number.
	other := exec.Command("sleep", "300")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	signalExecGroup(other.Process.Pid, true, syscall.SIGKILL)
	// Had it been sent SIGKILL, that is what it would have died of.
	_ = other.Process.Signal(syscall.SIGTERM)
	_ = other.Wait()
	if status, ok := other.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGTERM {
		t.Fatalf("the unrelated process ended with %v, want only the test's own SIGTERM", other.ProcessState)
	}
}

// A process the reaped shell left behind is still ended.
func TestSignalExecGroupReachesLeftoversOfAReapedShell(t *testing.T) {
	t.Parallel()
	shell := exec.Command("/bin/sh", "-c", "sleep 300 >/dev/null 2>&1 & echo $!")
	shell.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := shell.Output()
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(strings.NewReader(string(out))).ReadString('\n')
	leftover, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("leftover PID: %v (output %q)", err, out)
	}
	signalExecGroup(shell.Process.Pid, true, syscall.SIGKILL)
	waitProcessGone(t, leftover)
}

// FND-0160: a finished command keeps its slot until its reply has been sent, so
// a controller that does not read its replies cannot make the agent hold the
// output of more than maxConcurrentExecs commands. Not parallel: the slots are
// shared by the whole process.
func TestExecSlotIsHeldUntilTheReplyIsSent(t *testing.T) {
	var started, finished atomic.Int32
	controller, agentSide := newPipeRPCChannelPair()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Server{shellExec: func(context.Context, proto.ExecPayload) (proto.ExecResult, error) {
			started.Add(1)
			defer finished.Add(1)
			return proto.ExecResult{Stdout: "out"}, nil
		}}.serveRPC(agentSide)
	}()
	defer func() {
		_ = controller.Close()
		<-done
	}()
	waitCount := func(n *atomic.Int32, want int32, what string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); n.Load() < want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d, want %d", what, n.Load(), want)
			}
		}
	}

	for i := range maxConcurrentExecs + 1 {
		if err := proto.Encode(controller, proto.Envelope{
			Type: proto.EnvelopeTypeRequest, RequestID: fmt.Sprintf("exec-%d", i), Action: "shell.exec", Payload: proto.ExecPayload{Command: "x"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitCount(&finished, maxConcurrentExecs, "finished commands")
	time.Sleep(200 * time.Millisecond) // the chance for one too many to start
	if n := started.Load(); n != maxConcurrentExecs {
		t.Fatalf("%d commands started with no reply read, want %d", n, maxConcurrentExecs)
	}
	for range maxConcurrentExecs + 1 {
		if reply, err := proto.Decode(controller); err != nil || reply.Error != nil {
			t.Fatalf("reply = %+v, %v", reply, err)
		}
	}
	waitCount(&started, maxConcurrentExecs+1, "started commands")
}
