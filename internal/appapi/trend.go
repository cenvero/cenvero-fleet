// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// The forecast of when a disk will be full. It is a Theil-Sen fit (the median
// of the slopes between all pairs of points) over the hourly averages of the
// last week: a clean-up or a single wild reading does not move it, as it would
// a least-squares line. Nothing is said unless the course is clear.

const (
	trendWindow = 7 * 24 * time.Hour
	trendBucket = time.Hour
	// trendSamples is how many readings of each hour are read. A disk fills
	// slowly.
	trendSamples = 2
	// trendTTL is how long a computed trend is used.
	trendTTL = 10 * time.Minute

	// A trend needs this many hours with readings, over this long a time.
	minTrendPoints = 24
	minTrendSpan   = 36 * time.Hour
	// It must have grown by this many percentage points in all, and by this
	// many times more than the readings scatter around the line.
	minTrendRise     = 1.0
	minTrendToSpread = 4.0
	// The newest third must go on growing at least at this share of the pace.
	minRecentShare = 0.4
	// maxForecast is how far ahead a date is worth something.
	maxForecast = 45 * 24 * time.Hour
)

type trendPoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// diskTrend is a clear growth of a server's disk usage.
type diskTrend struct {
	points []trendPoint
	// now is the usage the newest readings show, perDay the growth in
	// percentage points a day, spread the median distance of the points from
	// the line.
	now, perDay, spread float64
	fullAt              time.Time
}

// fitDiskTrend returns the trend of points (oldest first), or false when
// there is no clear one.
func fitDiskTrend(points []trendPoint) (diskTrend, bool) {
	if len(points) < minTrendPoints {
		return diskTrend{}, false
	}
	first, last := points[0], points[len(points)-1]
	if last.At.Sub(first.At) < minTrendSpan {
		return diskTrend{}, false
	}
	slope := medianSlope(points)
	if slope <= 0 {
		return diskTrend{}, false
	}
	days := func(p trendPoint) float64 { return p.At.Sub(first.At).Hours() / 24 }
	offsets := make([]float64, len(points))
	for i, p := range points {
		offsets[i] = p.Value - slope*days(p)
	}
	base := median(offsets)
	distances := make([]float64, len(points))
	for i, p := range points {
		distances[i] = math.Abs(p.Value - base - slope*days(p))
	}
	t := diskTrend{points: points, perDay: slope, spread: median(distances)}

	// The last few readings say where the disk is now.
	tail := points[max(len(points)-3, 0):]
	values := make([]float64, len(tail))
	for i, p := range tail {
		values[i] = p.Value
	}
	t.now = median(values)

	rise := slope * days(last)
	switch {
	case rise < minTrendRise, rise < minTrendToSpread*t.spread:
		return diskTrend{}, false // too little, or lost in the noise
	case math.Abs(t.now-base-slope*days(last)) > max(1, 0.35*rise):
		return diskTrend{}, false // it was cleaned up, or jumped, just now
	case medianSlope(points[len(points)*2/3:]) < minRecentShare*slope:
		return diskTrend{}, false // it has stopped growing
	case t.now >= 100:
		return diskTrend{}, false // full already: that is an alert, not a forecast
	}
	ahead := time.Duration((100 - t.now) / slope * 24 * float64(time.Hour))
	if ahead > maxForecast || ahead < 0 {
		return diskTrend{}, false
	}
	t.fullAt = last.At.Add(ahead)
	return t, true
}

// medianSlope is the median of the slopes, per day, between all pairs of
// points.
func medianSlope(points []trendPoint) float64 {
	slopes := make([]float64, 0, len(points)*(len(points)-1)/2)
	for i := range points {
		for j := i + 1; j < len(points); j++ {
			if days := points[j].At.Sub(points[i].At).Hours() / 24; days > 0 {
				slopes = append(slopes, (points[j].Value-points[i].Value)/days)
			}
		}
	}
	return median(slopes)
}

// median sorts values and returns the middle one; 0 for none.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	middle := len(values) / 2
	if len(values)%2 == 1 {
		return values[middle]
	}
	return (values[middle-1] + values[middle]) / 2
}

// trendCache keeps the trends of all servers for a while.
type trendCache struct {
	mu     sync.Mutex
	at     time.Time
	names  []string
	trends map[string]diskTrend
}

// diskTrends returns the servers whose disk clearly fills up.
func (a *API) diskTrends(ctx context.Context, servers []string) (map[string]diskTrend, error) {
	c := &a.trends
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.trends != nil && time.Since(c.at) < trendTTL && slices.Equal(c.names, servers) {
		return c.trends, nil
	}
	count := int(trendWindow / trendBucket)
	q := core.MetricBucketQuery{Servers: servers, Width: trendBucket, Count: count, Samples: trendSamples, Start: core.AlignedStart(time.Now(), trendBucket, count)}
	readings, err := a.buckets.Read(ctx, q)
	if err != nil {
		return nil, err
	}
	trends := map[string]diskTrend{}
	for name, series := range readings {
		points := make([]trendPoint, 0, count)
		for i, reading := range series {
			if v := reading.Disk; v == v {
				points = append(points, trendPoint{At: q.Start.Add(time.Duration(i)*trendBucket + trendBucket/2), Value: float64(v)})
			}
		}
		if trend, ok := fitDiskTrend(points); ok {
			trends[name] = trend
		}
	}
	c.at, c.names, c.trends = time.Now(), slices.Clone(servers), trends
	return trends, nil
}

// chartPoints thins points out to at most n for a small chart, keeping the
// first and the last.
func chartPoints(points []trendPoint, n int) []trendPoint {
	out := make([]trendPoint, 0, min(len(points), n))
	for i := range min(len(points), n) {
		p := points[i*(len(points)-1)/max(min(len(points), n)-1, 1)]
		p.Value = round1(p.Value)
		out = append(out, p)
	}
	return out
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
