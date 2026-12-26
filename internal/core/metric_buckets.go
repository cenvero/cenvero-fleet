// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"time"
)

// MetricReading is the average of some of a server's readings, in percent.
// NaN means that there is none.
type MetricReading struct {
	CPU, Memory, Disk float32
}

var noReading = MetricReading{CPU: float32(math.NaN()), Memory: float32(math.NaN()), Disk: float32(math.NaN())}

// Empty reports whether no value is known.
func (r MetricReading) Empty() bool {
	return isNaN32(r.CPU) && isNaN32(r.Memory) && isNaN32(r.Disk)
}

func isNaN32(v float32) bool { return v != v }

// MetricBucketQuery asks for the readings of servers averaged over Count
// periods of Width each. The first starts at Start.
type MetricBucketQuery struct {
	Servers []string
	Start   time.Time
	Width   time.Duration
	Count   int
	// Samples limits how many readings of a period are read, spread evenly
	// over it; 0 reads them all.
	Samples int
}

const (
	// metricBucketParallelism is how many servers are read at once.
	metricBucketParallelism = 4
	// maxCachedMetricBuckets bounds the cache (about 100 bytes each).
	maxCachedMetricBuckets = 150_000
	// An agent that was offline sends the readings it kept once it is back,
	// so an empty period is looked at again after a while, and the newest
	// ones are not kept at all.
	metricBucketSettled  = 5 * time.Minute
	metricBucketEmptyTTL = 10 * time.Minute
)

type metricBucketKey struct {
	server  string
	start   int64 // Unix seconds
	width   time.Duration
	samples int
}

type metricBucketEntry struct {
	reading MetricReading
	expires int64 // Unix seconds; 0 = never
}

// MetricBuckets reads metric history for charts. Periods that are over do not
// change, so they are kept, and a chart that is drawn again reads only the
// newest one. Start and Width should therefore be round (see
// AlignedStart).
type MetricBuckets struct {
	app *App
	mu  sync.Mutex
	// kept holds the periods that are over.
	kept map[metricBucketKey]metricBucketEntry
}

// NewMetricBuckets returns a reader with an empty cache.
func NewMetricBuckets(app *App) *MetricBuckets {
	return &MetricBuckets{app: app, kept: map[metricBucketKey]metricBucketEntry{}}
}

// AlignedStart is the start of the first of count periods of width that end
// with the one that now is in, at a multiple of width.
func AlignedStart(now time.Time, width time.Duration, count int) time.Time {
	seconds := int64(width / time.Second)
	current := now.Unix() - now.Unix()%seconds
	return time.Unix(current-int64(count-1)*seconds, 0).UTC()
}

// Read returns Count readings for every server, oldest first.
func (m *MetricBuckets) Read(ctx context.Context, q MetricBucketQuery) (map[string][]MetricReading, error) {
	series := make([][]MetricReading, len(q.Servers))
	errs := make([]error, len(q.Servers))
	ForEachLimit(len(q.Servers), metricBucketParallelism, func(i int) {
		if errs[i] = ctx.Err(); errs[i] == nil {
			series[i], errs[i] = m.readServer(ctx, q.Servers[i], q)
		}
	})
	out := make(map[string][]MetricReading, len(q.Servers))
	for i, name := range q.Servers {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out[name] = series[i]
	}
	return out, nil
}

func (m *MetricBuckets) readServer(ctx context.Context, server string, q MetricBucketQuery) ([]MetricReading, error) {
	out := make([]MetricReading, q.Count)
	now := time.Now()
	key := func(i int) metricBucketKey {
		return metricBucketKey{server: server, start: q.Start.Add(time.Duration(i) * q.Width).Unix(), width: q.Width, samples: q.Samples}
	}
	var missing []int
	m.mu.Lock()
	for i := range out {
		entry, ok := m.kept[key(i)]
		if ok && (entry.expires == 0 || now.Unix() < entry.expires) {
			out[i] = entry.reading
			continue
		}
		out[i] = noReading
		if q.Start.Add(time.Duration(i) * q.Width).Before(now) {
			missing = append(missing, i)
		}
	}
	m.mu.Unlock()
	if len(missing) == 0 || m.app.MetricsDB == nil {
		return out, nil
	}

	sums := make([]readingSum, q.Count)
	var err error
	if q.Samples > 0 {
		err = m.sample(ctx, server, q, missing, sums)
	} else {
		first, last := missing[0], missing[len(missing)-1]
		start := q.Start.Add(time.Duration(first) * q.Width)
		err = m.app.MetricsDB.ForEachMetricSnapshotBetween(ctx, server, start, q.Start.Add(time.Duration(last+1)*q.Width), func(at time.Time, payload []byte) {
			if i := int(at.Sub(q.Start) / q.Width); i >= 0 && i < q.Count {
				sums[i].add(payload)
			}
		})
	}
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.kept)+len(missing) > maxCachedMetricBuckets {
		clear(m.kept)
	}
	for _, i := range missing {
		out[i] = sums[i].average()
		if q.Start.Add(time.Duration(i+1) * q.Width).After(now.Add(-metricBucketSettled)) {
			continue // still filling
		}
		entry := metricBucketEntry{reading: out[i]}
		if out[i].Empty() {
			entry.expires = now.Add(metricBucketEmptyTTL).Unix()
		}
		m.kept[key(i)] = entry
	}
	return out, nil
}

// sample reads q.Samples readings of every missing period: the first in each
// of as many equal parts of it.
func (m *MetricBuckets) sample(ctx context.Context, server string, q MetricBucketQuery, missing []int, sums []readingSum) error {
	part := q.Width / time.Duration(q.Samples)
	for _, i := range missing {
		start := q.Start.Add(time.Duration(i) * q.Width)
		end := start.Add(q.Width)
		for at := start; at.Before(end); {
			found, payload, ok, err := m.app.MetricsDB.FirstMetricSnapshotBetween(ctx, server, at, end)
			if err != nil {
				return err
			}
			if !ok {
				break // nothing more in this period
			}
			sums[i].add(payload)
			// Go on with the part after the one this reading is in.
			at = start.Add((found.Sub(start)/part + 1) * part)
		}
	}
	return nil
}

// readingSum adds up readings. A reading the agent could not take counts for
// nothing.
type readingSum struct {
	cpu, memory, disk    float64
	cpuN, memoryN, diskN int
}

func (s *readingSum) add(payload []byte) {
	var r struct {
		CPU               float64 `json:"cpu_percent"`
		Memory            float64 `json:"memory_percent"`
		Disk              float64 `json:"disk_percent"`
		CPUUnavailable    bool    `json:"cpu_unavailable"`
		MemoryUnavailable bool    `json:"memory_unavailable"`
		DiskUnavailable   bool    `json:"disk_unavailable"`
	}
	if json.Unmarshal(payload, &r) != nil {
		return
	}
	if !r.CPUUnavailable {
		s.cpu, s.cpuN = s.cpu+r.CPU, s.cpuN+1
	}
	if !r.MemoryUnavailable {
		s.memory, s.memoryN = s.memory+r.Memory, s.memoryN+1
	}
	// Agents that predate DiskUnavailable report a failed disk reading as 0.
	if !r.DiskUnavailable && r.Disk > 0 {
		s.disk, s.diskN = s.disk+r.Disk, s.diskN+1
	}
}

func (s readingSum) average() MetricReading {
	mean := func(sum float64, n int) float32 {
		if n == 0 {
			return noReading.CPU
		}
		return float32(sum / float64(n))
	}
	return MetricReading{CPU: mean(s.cpu, s.cpuN), Memory: mean(s.memory, s.memoryN), Disk: mean(s.disk, s.diskN)}
}
