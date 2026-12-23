// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

type MetricsCollector interface {
	Collect(context.Context) (proto.MetricsSnapshot, error)
}

// systemMetricsCollector reads the host's metrics. CPU use is measured between
// two readings, so each caller (a connection, the offline queue) has a collector
// of its own and gets the average since its own last reading.
type systemMetricsCollector struct {
	cpu cpuReadings
	// Replaced in tests.
	cpuTimes      func(context.Context, bool) ([]cpu.TimesStat, error)
	virtualMemory func(context.Context) (*mem.VirtualMemoryStat, error)
	now           func() time.Time
}

func defaultMetricsCollector() MetricsCollector {
	return &systemMetricsCollector{cpuTimes: cpu.TimesWithContext, virtualMemory: mem.VirtualMemoryWithContext, now: time.Now}
}

func (c *systemMetricsCollector) Collect(ctx context.Context) (proto.MetricsSnapshot, error) {
	hostname, _ := os.Hostname()
	snapshot := proto.MetricsSnapshot{
		Timestamp: time.Now().UTC(),
		Hostname:  hostname,
	}
	// A reading that fails is marked in the snapshot, so that its zero is not
	// taken for a real one, and is logged.
	failed := func(name string, unavailable *bool, err error) {
		*unavailable = true
		if _, logged := unavailableMetricsLogged.LoadOrStore(name, true); !logged && ctx.Err() == nil {
			agentEvents.event("cannot read the %s metrics of this host: %v", name, err)
		}
	}

	if percent, err := c.cpuPercent(ctx); err == nil {
		snapshot.CPUPercent = percent
	} else {
		failed("cpu", &snapshot.CPUUnavailable, err)
	}
	if vm, err := c.virtualMemory(ctx); err == nil {
		snapshot.MemoryPercent = vm.UsedPercent
		snapshot.MemoryUsedBytes = vm.Used
		snapshot.MemoryTotalBytes = vm.Total
	} else {
		failed("memory", &snapshot.MemoryUnavailable, err)
	}
	// Swap lets `fleet top` show swap without a separate `free` exec per
	// server per frame.
	if swap, err := mem.SwapMemoryWithContext(ctx); err == nil && swap != nil {
		snapshot.SwapUsedBytes = swap.Used
		snapshot.SwapTotalBytes = swap.Total
		snapshot.SwapReported = true
	}
	if usage, path, err := diskUsageWithPath(ctx); err == nil {
		snapshot.DiskPath = path
		snapshot.DiskPercent = usage.UsedPercent
		snapshot.DiskUsedBytes = usage.Used
		snapshot.DiskTotalBytes = usage.Total
	} else {
		failed("disk", &snapshot.DiskUnavailable, err)
	}
	if avg, err := load.AvgWithContext(ctx); err == nil {
		snapshot.Load1 = avg.Load1
		snapshot.Load5 = avg.Load5
		snapshot.Load15 = avg.Load15
	} else {
		failed("load", &snapshot.LoadUnavailable, err)
	}
	if uptime, err := host.UptimeWithContext(ctx); err == nil {
		snapshot.UptimeSeconds = uptime
	} else {
		failed("uptime", &snapshot.UptimeUnavailable, err)
	}
	if processCount, err := process.PidsWithContext(ctx); err == nil {
		snapshot.ProcessCount = uint64(len(processCount))
	} else {
		failed("processes", &snapshot.ProcessesUnavailable, err)
	}
	// Cut short: what is missing says nothing about the host.
	if err := ctx.Err(); err != nil {
		return proto.MetricsSnapshot{}, err
	}
	return snapshot, nil
}

// unavailableMetricsLogged holds the names of the readings whose failure has
// been logged: once each, as they fail again on every poll.
var unavailableMetricsLogged sync.Map

// minCPUWindow is the shortest time CPU use is measured over. Over a few
// milliseconds it is noise, often 0, which would clear the controller's alerts.
const minCPUWindow = time.Second

type cpuReading struct {
	at    time.Time
	times cpu.TimesStat
}

// cpuReadings keeps the readings the next one can be compared with.
type cpuReadings struct {
	mu sync.Mutex
	// older was taken at least minCPUWindow before recent. The zero reading
	// stands for the moment the host started, when every counter was 0.
	recent, older cpuReading
}

// add records a reading and returns the newest one that is at least
// minCPUWindow older.
func (r *cpuReadings) add(now cpuReading) cpuReading {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.at.Sub(r.recent.at) < minCPUWindow {
		return r.older
	}
	base := r.recent
	r.older, r.recent = r.recent, now
	return base
}

// sharedCPUReadings holds the readings of all collectors, for the first one of
// a new collector.
var sharedCPUReadings cpuReadings

// cpuPercent returns the CPU use since this collector's last reading.
func (c *systemMetricsCollector) cpuPercent(ctx context.Context) (float64, error) {
	times, err := c.cpuTimes(ctx, false)
	if err != nil {
		return 0, err
	}
	if len(times) == 0 {
		return 0, errors.New("no CPU times reported")
	}
	now := cpuReading{at: c.now(), times: times[0]}
	base, shared := c.cpu.add(now), sharedCPUReadings.add(now)
	if base.at.IsZero() {
		base = shared
	}
	return cpuBusyPercent(base.times, now.times), nil
}

// cpuBusyPercent is the share of the time between two readings that the CPUs
// were not idle.
func cpuBusyPercent(from, to cpu.TimesStat) float64 {
	split := func(t cpu.TimesStat) (total, busy float64) {
		total = t.User + t.System + t.Idle + t.Nice + t.Iowait + t.Irq + t.Softirq + t.Steal
		if runtime.GOOS != "linux" { // Linux already counts guests in user and nice
			total += t.Guest + t.GuestNice
		}
		return total, total - t.Idle - t.Iowait
	}
	fromTotal, fromBusy := split(from)
	toTotal, toBusy := split(to)
	if toTotal <= fromTotal {
		return 0
	}
	return min(100, max(0, (toBusy-fromBusy)/(toTotal-fromTotal)*100))
}

func diskUsageWithPath(ctx context.Context) (*disk.UsageStat, string, error) {
	path := "/"
	if runtime.GOOS == "windows" {
		path = os.Getenv("SystemDrive")
		if path == "" {
			path = "C:"
		}
		if len(path) == 2 {
			path += "\\"
		}
	}
	usage, err := disk.UsageWithContext(ctx, path)
	return usage, path, err
}
