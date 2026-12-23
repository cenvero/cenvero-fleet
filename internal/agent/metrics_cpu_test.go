// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// fakeCPU is a host whose CPU counters the test sets.
type fakeCPU struct {
	now   time.Time
	times cpu.TimesStat
}

func (f *fakeCPU) advance(d time.Duration, busy float64) {
	f.now = f.now.Add(d)
	f.times.User += d.Seconds() * busy
	f.times.Idle += d.Seconds() * (1 - busy)
}

func (f *fakeCPU) collector() *systemMetricsCollector {
	return &systemMetricsCollector{
		cpuTimes:      func(context.Context, bool) ([]cpu.TimesStat, error) { return []cpu.TimesStat{f.times}, nil },
		virtualMemory: mem.VirtualMemoryWithContext,
		now:           func() time.Time { return f.now },
	}
}

// FND-0191: each caller gets the CPU use since its own last reading, whoever
// else polls, and never one measured over a moment.
func TestCPUPercentIsMeasuredPerCaller(t *testing.T) {
	sharedCPUReadings = cpuReadings{}
	t.Cleanup(func() { sharedCPUReadings = cpuReadings{} })
	host := &fakeCPU{now: time.Now()}
	host.advance(1000*time.Second, 0.2)
	a, b := host.collector(), host.collector()
	want := func(who string, c *systemMetricsCollector, percent float64) {
		t.Helper()
		got, err := c.cpuPercent(context.Background())
		if err != nil || got < percent-0.01 || got > percent+0.01 {
			t.Fatalf("%s: %.2f%%, %v; want %.2f%%", who, got, err, percent)
		}
	}

	want("a, the first reading of all, since the host started", a, 20)
	host.advance(30*time.Second, 1)
	want("b, new, since the last reading of anyone", b, 100)
	host.advance(30*time.Second, 0)
	want("b, over its own 30s", b, 0)
	want("a, over its own 60s", a, 50)
	host.advance(10*time.Millisecond, 0)
	want("a again at once, not over 10ms", a, 50)
	want("a new caller at once, since the last reading of anyone that is not too recent", host.collector(), 0)
}

// FND-0192: a reading that fails is marked as unavailable instead of passing for
// a real 0, and a collection that was cut short is no snapshot at all.
func TestCollectMarksFailedReadings(t *testing.T) {
	c := defaultMetricsCollector().(*systemMetricsCollector)
	c.cpuTimes = func(context.Context, bool) ([]cpu.TimesStat, error) { return nil, errors.New("no CPU counters") }
	c.virtualMemory = func(context.Context) (*mem.VirtualMemoryStat, error) { return nil, errors.New("no memory counters") }
	snapshot, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.CPUUnavailable || !snapshot.MemoryUnavailable || snapshot.DiskUnavailable {
		t.Fatalf("snapshot = %+v, want CPU and memory marked as unavailable and not the disk", snapshot)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := defaultMetricsCollector().Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled collection returned %v", err)
	}
}
