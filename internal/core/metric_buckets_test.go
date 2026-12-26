// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/pkg/proto"
)

func storeReadings(t testing.TB, app *App, server string, readings []proto.MetricsSnapshot) {
	t.Helper()
	entries := make([]store.MetricSnapshotEntry, len(readings))
	for i, r := range readings {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		entries[i] = store.MetricSnapshotEntry{Server: server, Timestamp: r.Timestamp, Payload: string(data)}
	}
	if err := app.MetricsDB.InsertMetricSnapshots(entries); err != nil {
		t.Fatal(err)
	}
}

func near(a float32, b float64) bool { return math.Abs(float64(a)-b) < 0.01 }

func TestMetricBucketsAverageAndLeaveGaps(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	const width, count = 10 * time.Minute, 6
	// Well in the past, so that every period is over.
	start := AlignedStart(time.Now().Add(-24*time.Hour), width, count)
	at := func(bucket, minute int) time.Time {
		return start.Add(time.Duration(bucket)*width + time.Duration(minute)*time.Minute)
	}
	storeReadings(t, app, "a", []proto.MetricsSnapshot{
		{Timestamp: start.Add(-time.Second), CPUPercent: 99, MemoryPercent: 99, DiskPercent: 99}, // before the first
		{Timestamp: at(0, 0), CPUPercent: 10, MemoryPercent: 20, DiskPercent: 30},
		{Timestamp: at(0, 9), CPUPercent: 20, MemoryPercent: 30, DiskPercent: 30},
		{Timestamp: at(2, 1), CPUPercent: 50, MemoryUnavailable: true, DiskPercent: 0},
		{Timestamp: at(5, 9), CPUPercent: 1, MemoryPercent: 1, DiskPercent: 1},
		{Timestamp: at(6, 0), CPUPercent: 99, MemoryPercent: 99, DiskPercent: 99}, // after the last
	})
	storeReadings(t, app, "b", []proto.MetricsSnapshot{{Timestamp: at(1, 0), CPUPercent: 77}})

	buckets := NewMetricBuckets(app)
	query := MetricBucketQuery{Servers: []string{"a", "b", "none"}, Start: start, Width: width, Count: count}
	for _, samples := range []int{0, 5} {
		query.Samples = samples
		for _, when := range []string{"first", "again"} { // the second time from the cache
			got, err := buckets.Read(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			a := got["a"]
			if len(a) != count || !near(a[0].CPU, 15) || !near(a[0].Memory, 25) || !near(a[0].Disk, 30) {
				t.Errorf("samples %d, %s: first period %+v", samples, when, a[0])
			}
			if !near(a[2].CPU, 50) || !isNaN32(a[2].Memory) || !isNaN32(a[2].Disk) {
				t.Errorf("samples %d, %s: readings the agent could not take: %+v", samples, when, a[2])
			}
			if !a[1].Empty() || !a[3].Empty() || !a[4].Empty() || !near(a[5].CPU, 1) {
				t.Errorf("samples %d, %s: %+v", samples, when, a)
			}
			if !near(got["b"][1].CPU, 77) || !got["none"][0].Empty() {
				t.Errorf("samples %d, %s: other servers %+v", samples, when, got)
			}
		}
	}
}

func TestMetricBucketsReadTheNewestPeriodAgain(t *testing.T) {
	t.Parallel()
	app := newFanoutTestApp(t, 0)
	const width, count = time.Hour, 3
	now := time.Now()
	query := MetricBucketQuery{Servers: []string{"a"}, Start: AlignedStart(now, width, count), Width: width, Count: count}
	if last := query.Start.Add(count * width); !last.After(now) || last.Sub(now) > width {
		t.Fatalf("the last period ends at %s, and it is %s", last, now)
	}
	buckets := NewMetricBuckets(app)
	storeReadings(t, app, "a", []proto.MetricsSnapshot{{Timestamp: now, CPUPercent: 10}})
	if got, err := buckets.Read(t.Context(), query); err != nil || !near(got["a"][count-1].CPU, 10) {
		t.Fatalf("%+v, %v", got, err)
	}
	storeReadings(t, app, "a", []proto.MetricsSnapshot{{Timestamp: now, CPUPercent: 30}})
	if got, err := buckets.Read(t.Context(), query); err != nil || !near(got["a"][count-1].CPU, 20) {
		t.Fatalf("a new reading was not seen: %+v, %v", got, err)
	}
}

// TestMetricBucketsAtScale measures a month of a hundred servers, which takes a
// while to write. Run it with FLEET_RUN_HISTORY_SCALE=1.
func TestMetricBucketsAtScale(t *testing.T) {
	if os.Getenv("FLEET_RUN_HISTORY_SCALE") == "" {
		t.Skip("set FLEET_RUN_HISTORY_SCALE=1 to run it")
	}
	app := newFanoutTestApp(t, 0)
	const servers, days = 100, 30
	now := time.Now().UTC()
	names := make([]string, servers)
	for i := range names {
		names[i] = fmt.Sprintf("server-%03d", i)
	}
	began := time.Now()
	for day := days; day > 0; day-- {
		var entries []store.MetricSnapshotEntry
		for minute := range 24 * 60 {
			at := now.Add(-time.Duration(day)*24*time.Hour + time.Duration(minute)*time.Minute)
			data, _ := json.Marshal(proto.MetricsSnapshot{Timestamp: at, Hostname: "server", CPUPercent: 12.5, MemoryPercent: 61.25, MemoryUsedBytes: 5100273664, MemoryTotalBytes: 8361160704,
				DiskPath: "/", DiskPercent: 40, DiskUsedBytes: 32212254720, DiskTotalBytes: 80530636800, Load1: 0.4, Load5: 0.5, Load15: 0.5, UptimeSeconds: 864000, ProcessCount: 143})
			for _, name := range names {
				entries = append(entries, store.MetricSnapshotEntry{Server: name, Timestamp: at, Payload: string(data)})
			}
		}
		if err := app.MetricsDB.InsertMetricSnapshots(entries); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("wrote %d readings in %s", servers*days*24*60, time.Since(began))
	buckets := NewMetricBuckets(app)
	for _, c := range []struct{ hours, count, samples int }{{1, 60, 0}, {24, 48, 5}, {24 * 30, 48, 5}, {24 * 30, 720, 1}, {24 * 7, 168, 2}} {
		width := time.Duration(c.hours) * time.Hour / time.Duration(c.count)
		query := MetricBucketQuery{Servers: names, Start: AlignedStart(now, width, c.count), Width: width, Count: c.count, Samples: c.samples}
		for _, when := range []string{"first", "again"} {
			began := time.Now()
			if _, err := buckets.Read(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			t.Logf("%4d hours in %3d periods, %d samples, %s: %s", c.hours, c.count, c.samples, when, time.Since(began))
		}
	}
}
