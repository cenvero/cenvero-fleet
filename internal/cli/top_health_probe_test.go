// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// Ctrl-C must not wait for the timeout of a server that does not answer.
func TestTopStopsWaitingWhenInterrupted(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web-1": {}}, nil)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release // a server that hangs, whatever its caller's context says
			return proto.Envelope{}, context.Canceled
		}
	}
	app, err := openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		_, complete := collectTopRows(ctx, app, []string{"web-1"})
		done <- complete
	}()
	<-started
	cancel()
	select {
	case complete := <-done:
		if complete {
			t.Error("a frame cut short is reported as complete")
		}
	case <-time.After(10 * time.Second):
		t.Error("top still waits for the server after the interrupt")
	}
	close(release)
}

// A reading the agent could not take is shown as unknown, not as 0.
func TestTopShowsUnavailableReadingsAsUnknown(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web-1": {}}, nil)
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
			if env.Action == "metrics.collect" {
				return proto.Envelope{Payload: proto.MetricsSnapshot{
					Timestamp: time.Now().UTC(), MemoryPercent: 34, SwapReported: true,
					CPUUnavailable: true, DiskUnavailable: true, LoadUnavailable: true,
				}}, nil
			}
			return proto.Envelope{Payload: proto.ExecResult{ExitCode: 1}}, nil
		}
	}
	r := runExecFleet(t, dir, "top", "--once")
	if r.err != nil {
		t.Fatal(r.err)
	}
	for _, line := range strings.Split(r.stdout, "\n") {
		if strings.HasPrefix(line, "web-1") {
			if strings.Contains(line, "0.0") || !strings.Contains(line, "34.0") || strings.Count(line, " -") < 4 {
				t.Fatalf("row = %q", line)
			}
			return
		}
	}
	t.Fatalf("no row for web-1:\n%s", r.stdout)
}

func TestHealthRejectsThresholdsThatAreNotNumbers(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web-1": {}}, nil)
	for _, args := range [][]string{{"--disk", "NaN"}, {"--load", "Inf"}} {
		r := runExecFleet(t, dir, append([]string{"health", "--json"}, args...)...)
		if r.err == nil || !strings.Contains(r.err.Error(), args[0]+" must be a finite number") {
			t.Errorf("%v: err=%v out=%q", args, r.err, r.stdout)
		}
	}
}

// A server whose probe printed nothing usable must not read as healthy.
func TestHealthShowsReadingsItCouldNotTake(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web-1": {stdout: "EPOCH=\nSWAPKB=\nDISK=\nREBOOT=0\nLOAD1=\nNPROC=\n"}}, nil)
	r := runExecFleet(t, dir, "health")
	if r.err != nil || !strings.Contains(r.stdout, "0 healthy, 1 with problems") || !strings.Contains(r.stdout, "unknown(swap+disk+load+clock)") {
		t.Fatalf("err=%v out=%q", r.err, r.stdout)
	}
	r = runExecFleet(t, dir, "health", "--json")
	var report core.HealthReport
	if err := json.Unmarshal([]byte(r.stdout), &report); err != nil || report.Results[0].Healthy || len(report.Results[0].Unknown) != 4 {
		t.Fatalf("err=%v out=%q", err, r.stdout)
	}
}
