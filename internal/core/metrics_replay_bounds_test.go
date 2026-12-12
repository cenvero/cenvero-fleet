// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// TestReplayedAndPolledMetricsAreNeverFutureDated: snapshots were stored under
// the agent's own timestamp, so ones dated in the future were never pruned by
// retention (FND-0487).
func TestReplayedAndPolledMetricsAreNeverFutureDated(t *testing.T) {
	app := replayTestApp(t, "skewed")
	future := time.Now().UTC().Add(365 * 24 * time.Hour)
	batch := []proto.MetricsSnapshot{
		{Timestamp: future, ProcessCount: 1},
		{Timestamp: future.Add(time.Minute), ProcessCount: 2},
		{Timestamp: time.Now().UTC().Add(-time.Hour), ProcessCount: 3},
	}
	if err := app.persistReplayedMetrics("skewed", batch); err != nil {
		t.Fatal(err)
	}
	if err := app.persistMetricsSnapshot("skewed", proto.MetricsSnapshot{Timestamp: future, ProcessCount: 4}); err != nil {
		t.Fatal(err)
	}
	rows, err := app.MetricsDB.ListMetricSnapshots("skewed", 0)
	if err != nil || len(rows) != 4 {
		t.Fatalf("stored %d rows, %v", len(rows), err)
	}
	limit := time.Now().UTC().Add(time.Second)
	for _, row := range rows {
		if row.Timestamp.After(limit) {
			t.Fatalf("snapshot stored under future time %s", row.Timestamp)
		}
	}
	// Retention reaches them.
	if _, err := app.MetricsDB.PruneMetricSnapshots(t.Context(), limit); err != nil {
		t.Fatal(err)
	}
	if rows, _ := app.MetricsDB.ListMetricSnapshots("skewed", 0); len(rows) != 0 {
		t.Fatalf("%d rows escaped retention", len(rows))
	}
}

// TestReplayBudgetSpansConnections: the replay cap applied per connection and
// reset on every reconnect, so a hostile reverse agent could add a full cap of
// history on each one (FND-0487). Each server now has a budget per window,
// kept across connections; past it a page is neither stored nor acknowledged.
func TestReplayBudgetSpansConnections(t *testing.T) {
	oldSnapshots, oldBytes := metricsReplayBudgetSnapshots, metricsReplayBudgetBytes
	metricsReplayBudgetSnapshots, metricsReplayBudgetBytes = 2*metricsReplayPageSize, 1<<30
	t.Cleanup(func() { metricsReplayBudgetSnapshots, metricsReplayBudgetBytes = oldSnapshots, oldBytes })

	app := replayTestApp(t, "greedy")
	base := time.Now().UTC().Add(-24 * time.Hour)
	acks := 0
	for conn := 0; conn < 3; conn++ {
		// Each connection (a new hub, as after a reconnect) is handed one
		// page of distinct snapshots.
		hub := NewReverseHub(app, "test-token")
		t.Cleanup(func() { hub.Close() })
		page := make([]proto.MetricsSnapshot, metricsReplayPageSize)
		for i := range page {
			page[i] = proto.MetricsSnapshot{Timestamp: base.Add(time.Duration(conn*len(page)+i) * time.Second), ProcessCount: uint64(i)}
		}
		call := func(_ context.Context, env proto.Envelope) (proto.Envelope, error) {
			if env.Action == proto.ActionMetricsAckQueue {
				acks++
				return proto.Envelope{}, nil
			}
			return proto.Envelope{Payload: proto.MetricsReplayResult{BatchID: fmt.Sprintf("b%d", conn), Snapshots: page}}, nil
		}
		n, _, _, _, err := hub.replayMetricsPage("greedy", call, "")
		if conn < 2 && (err != nil || n != len(page)) {
			t.Fatalf("connection %d: replayed %d, %v", conn, n, err)
		}
		if conn == 2 && !errors.Is(err, errMetricsReplayBudget) {
			t.Fatalf("connection %d past the budget: replayed %d, err %v", conn, n, err)
		}
	}
	if got := countSnapshots(t, app, "greedy"); got != metricsReplayBudgetSnapshots {
		t.Fatalf("stored %d snapshots, budget %d", got, metricsReplayBudgetSnapshots)
	}
	if acks != 2 {
		t.Fatalf("acknowledged %d pages, want 2 (the refused page stays queued on the agent)", acks)
	}
	// Another server has its own budget.
	if err := app.takeReplayBudget("other", make([]proto.MetricsSnapshot, 1)); err != nil {
		t.Fatal(err)
	}
}
