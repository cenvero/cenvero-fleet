// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

func TestStreamExecWindows(t *testing.T) {
	f := newRelayFleet(t)
	f.cli.DisconnectPooledSessions()
	got := streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "echo out& echo err 1>&2& exit 7"}, nil)
	if got.err != nil || got.code != 7 || strings.TrimSpace(got.out) != "out" || strings.TrimSpace(got.errOut) != "err" {
		t.Fatalf("exit code and streams: %+v", got)
	}
	line := strings.Repeat("0123456789", 10) + "\r\n"
	input := strings.Repeat(line, 20_000)
	got = streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: `findstr "^"`}, strings.NewReader(input))
	if got.err != nil || got.code != 0 || got.out != input {
		t.Fatalf("input of %d bytes: code %d, err %v, %d bytes back", len(input), got.code, got.err, len(got.out))
	}
	if got = streamExec(t, f.cli, "web", transport.ExecStreamSpec{Command: "echo hi", User: "somebody-else"}, nil); !isExecRefusal(got.err) {
		t.Fatalf("another user: %+v", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := f.cli.StreamExec(ctx, "web", transport.ExecStreamSpec{Command: "ping -n 60 127.0.0.1"}, 0, transport.ExecStdio{Stdout: io.Discard, Stderr: io.Discard})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 20*time.Second {
		t.Fatalf("cancelled command: %v after %s", err, time.Since(start))
	}
}
