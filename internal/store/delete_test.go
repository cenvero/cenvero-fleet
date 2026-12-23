// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import (
	"context"
	"testing"
	"time"
)

func TestDeleteServerMetricsAndState(t *testing.T) {
	t.Parallel()
	st, err := Open(DefaultDatabaseConfig(t.TempDir()), WorkloadMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	var rows []MetricSnapshotEntry
	for i := 0; i < metricPruneBatch+10; i++ { // more than one batch
		rows = append(rows, MetricSnapshotEntry{Server: "web", Timestamp: now, Payload: "{}"})
	}
	if err := st.InsertMetricSnapshots(rows); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "Web", "web-2"} {
		if err := st.RecordMetricSnapshot("latest."+name, name, now, "{}"); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.DeleteServerMetrics(context.Background(), "web")
	if err != nil || n != int64(metricPruneBatch+11) {
		t.Fatalf("removed %d rows (%v), want %d", n, err, metricPruneBatch+11)
	}
	left, err := st.ListMetricSnapshots("", 0)
	if err != nil || len(left) != 2 {
		t.Fatalf("history left = %d (%v), want the 2 other servers'", len(left), err)
	}
	if _, err := st.GetState("latest.web"); err == nil {
		t.Fatal("the latest snapshot survived")
	}
	if err := st.DeleteState("latest.Web", "never-stored"); err != nil {
		t.Fatal(err)
	}
	if entries, err := st.ListStateEntries(); err != nil || len(entries) != 1 || entries[0].Key != "latest.web-2" {
		t.Fatalf("state left = %+v, %v", entries, err)
	}
	if err := st.DeleteState(); err != nil {
		t.Fatal(err)
	}
}
