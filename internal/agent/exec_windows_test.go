// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// FND-0164: os/exec copies output with io.Copy, which prefers a ReadFrom
// method; the capped buffer must have none, so its cap applies.
func TestWindowsCappedBufferCapsCopiedOutput(t *testing.T) {
	var buf windowsCappedBuffer
	if _, ok := any(&buf).(io.ReaderFrom); ok {
		t.Fatal("windowsCappedBuffer implements io.ReaderFrom, so io.Copy bypasses its cap")
	}
	if _, err := io.Copy(&buf, io.LimitReader(zeroReader{}, maxExecOutputBytesWindows+4096)); err != nil {
		t.Fatal(err)
	}
	if len(buf.buf) != maxExecOutputBytesWindows || !buf.truncated {
		t.Fatalf("kept %d bytes (truncated=%v), want %d and truncated", len(buf.buf), buf.truncated, maxExecOutputBytesWindows)
	}
	if !strings.HasSuffix(buf.String(), truncationMarker) {
		t.Fatal("truncated output has no truncation marker")
	}
}

// FND-0165: the command reaches cmd.exe exactly as typed, quotes included.
func TestWindowsShellCommandPassesQuotesVerbatim(t *testing.T) {
	if got, want := windowsShellCommand(`echo "a b"`).SysProcAttr.CmdLine, `cmd.exe /S /C "echo "a b""`; got != want {
		t.Fatalf("command line %q, want %q", got, want)
	}
	res, err := runShellExec(context.Background(), proto.ExecPayload{Command: `echo "a b"`})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(res.Stdout); got != `"a b"` {
		t.Fatalf("stdout %q, want the quotes unchanged", res.Stdout)
	}
}

// FND-0166: once Wait has released the process the watchdog's fallback must
// not act on its PID, and the job object ends a running tree.
func TestWindowsExecKillNeverUsesAReleasedProcess(t *testing.T) {
	cmd := windowsShellCommand("exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.WithHandle(func(uintptr) {
		t.Fatal("a waited-for process still hands out its handle")
	}); err == nil {
		t.Fatal("WithHandle succeeded after Wait")
	}
	killExecTree(cmd, nil) // must do nothing

	long := windowsShellCommand("ping -n 60 127.0.0.1 >NUL")
	if err := long.Start(); err != nil {
		t.Fatal(err)
	}
	job, err := newExecJob(long)
	if err != nil {
		_ = long.Process.Kill()
		t.Fatalf("newExecJob: %v", err)
	}
	defer job.close()
	done := make(chan error, 1)
	go func() { done <- long.Wait() }()
	killExecTree(long, job)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the job's processes were not ended")
	}
}
