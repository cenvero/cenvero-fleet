// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/jobs"
	"github.com/cenvero/fleet/pkg/proto"
)

// `job logs --follow` counted the bytes it had printed within a 4 MiB tail
// window of the log. Once the log was past 4 MiB the window slid with every
// write, so new output was never printed until the job ended. It now reads
// the log from where it stopped.
func TestJobLogsFollowShowsOutputPastFourMiB(t *testing.T) {
	fastJobPoll(t)
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	var once sync.Once
	firstCall := make(chan struct{})
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(ctx context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
			defer once.Do(func() { close(firstCall) })
			payload, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
			if err != nil {
				return proto.Envelope{}, err
			}
			res := proto.ExecResult{}
			out, err := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command).Output() // #nosec G204 -- test runs the commands the CLI builds
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				res.ExitCode = exitErr.ExitCode()
			} else if err != nil {
				return proto.Envelope{}, err
			}
			res.Stdout = string(out)
			return proto.Envelope{Payload: res}, nil
		}
	}

	const nonce = "0123456789abcdef0123456789abcdef"
	// The job's wrapper: a process whose command line carries the marker.
	wrapper := exec.Command("/bin/sh", "-c", "sleep 60; true", "FLEETEXIT:"+nonce+":")
	if err := wrapper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wrapper.Process.Kill(); _ = wrapper.Wait() })
	logfile := filepath.Join(t.TempDir(), "job.log")
	line := strings.Repeat("x", 99) + "\n"
	first := strings.Repeat(line, (4<<20+1000)/len(line))
	if err := os.WriteFile(logfile, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-time.Hour).UTC()
	doc, _ := json.Marshal(map[string]any{"counter": 1, "jobs": []core.JobRecord{{
		ID: 1, Server: "srv", Command: "build", Logfile: logfile, Nonce: nonce, Status: core.JobRunning,
		Started: started, Launched: started, PID: wrapper.Process.Pid,
	}}})
	if err := os.WriteFile(core.JobsPath(dir), doc, 0o600); err != nil {
		t.Fatal(err)
	}

	// Once the follower has read the log, the job writes more and ends.
	go func() {
		<-firstCall
		time.Sleep(200 * time.Millisecond)
		f, err := os.OpenFile(logfile, os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- test temp file
		if err != nil {
			return
		}
		_, _ = f.WriteString("late output\n\nFLEETEXIT:" + nonce + ":0\n")
		_ = f.Close()
		_ = wrapper.Process.Kill()
	}()
	r := runExecFleet(t, dir, "job", "logs", "1", "--follow", "--poll", "20ms")
	if r.err != nil {
		t.Fatalf("job logs --follow: %v", r.err)
	}
	want := first[len(first)-4<<20:] + "late output\n" + "-- job 1 done (exit 0) --\n"
	if r.stdout != want {
		tail := r.stdout[max(0, len(r.stdout)-60):]
		t.Fatalf("followed output: %d bytes ending %q; want %d bytes ending %q", len(r.stdout), tail, len(want), want[len(want)-60:])
	}
	if !strings.Contains(r.stderr, "earlier output is left out") {
		t.Fatalf("no note that the start of the log was left out: %q", r.stderr)
	}
}

// FND-0601: Ctrl-C was noticed only between polls, not while a call hung.
func TestJobLogsFollowStopsDuringARemoteCall(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {delay: time.Hour}}, nil)
	writeTestJob(t, dir, filepath.Join(t.TempDir(), "job.log"))
	wantStopsDuringCall(t, dir, fake, "job", "logs", "1", "--follow")
}

func writeTestJob(t *testing.T, dir, logfile string) {
	t.Helper()
	started := time.Now().UTC()
	doc, _ := json.Marshal(map[string]any{"counter": 1, "jobs": []core.JobRecord{{
		ID: 1, Server: "srv", Command: "build", Logfile: logfile, Nonce: strings.Repeat("ab", 16),
		Status: core.JobRunning, Started: started, Launched: started, PID: 1,
	}}})
	if err := os.WriteFile(core.JobsPath(dir), doc, 0o600); err != nil {
		t.Fatal(err)
	}
}

// FND-0686: `job logs` printed what `exec` would have redacted.
func TestJobLogsAreRedacted(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"srv": {}}, nil)
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(ctx context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
			payload, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
			if err != nil {
				return proto.Envelope{}, err
			}
			out, err := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command).Output() // #nosec G204 -- test runs the commands the CLI builds
			return proto.Envelope{Payload: proto.ExecResult{Stdout: string(out)}}, err
		}
	}
	logfile := filepath.Join(t.TempDir(), "job.log")
	if err := os.WriteFile(logfile, []byte("start\nkey=AKIAABCDEFGH done\nlast AKIAZZZZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestJob(t, dir, logfile)
	if out, err := runFleetIn(t, dir, "policy", "set", "redact-pattern", "AKIA[A-Z]+"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	r := runExecFleet(t, dir, "job", "logs", "1")
	want := "start\nkey=" + core.RedactPlaceholder + " done\nlast " + core.RedactPlaceholder + "\n"
	if r.err != nil || r.stdout != want {
		t.Fatalf("job logs = %q, %v; want %q", r.stdout, r.err, want)
	}

	// A policy that cannot be read stops the command, as it does for exec.
	if err := os.WriteFile(core.PolicyPath(dir), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runExecFleet(t, dir, "job", "logs", "1"); r.err == nil || strings.Contains(r.combined, "AKIA") {
		t.Fatalf("with a corrupt policy: %v, %q", r.err, r.combined)
	}
}

// A secret cut in two by a read is still redacted, and without patterns
// output is shown as it comes.
func TestRedactedLogHoldsAnUnfinishedLine(t *testing.T) {
	dir := t.TempDir()
	store, err := core.NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	l := &redactedLog{out: &out, mask: jobs.NewMask(store, nil)}
	l.write("50%")
	if out.String() != "50%" {
		t.Fatalf("without patterns = %q", out.String())
	}
	l.end()

	if err := store.SetPatterns([]string{"secret[0-9]+"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	l.write("a\nsecr")
	l.write("et12")
	if out.String() != "a\n" {
		t.Fatalf("an unfinished line was shown: %q", out.String())
	}
	l.write("34\nb")
	l.end()
	l.end()
	if want := "a\n" + core.RedactPlaceholder + "\nb\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	l.write(strings.Repeat("x", jobs.MaxHeldLine+1))
	if out.Len() != jobs.MaxHeldLine+1 {
		t.Fatal("an endless line is held back without limit")
	}
}
