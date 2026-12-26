// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// Reads of one server's metric history by time. Both use the (server,
// timestamp) index and touch only the rows they return.

func (s *Store) metricRange(ctx context.Context, server string, from, to time.Time) (*gorm.DB, error) {
	if s.workload != WorkloadMetrics {
		return nil, fmt.Errorf("metric history is unsupported for workload %q", s.workload)
	}
	if server == "" {
		return nil, errors.New("metric history requires a server name")
	}
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	return db.WithContext(ctx).Model(&metricsSnapshotRow{}).Select("timestamp", "payload").
		Where("server = ? AND timestamp >= ? AND timestamp < ?", server, from.UTC(), to.UTC()).
		Order("timestamp"), nil
}

// ForEachMetricSnapshotBetween calls fn with every sample of server from from
// up to but not including to, oldest first, without holding them all in memory.
func (s *Store) ForEachMetricSnapshotBetween(ctx context.Context, server string, from, to time.Time, fn func(at time.Time, payload []byte)) error {
	query, err := s.metricRange(ctx, server, from, to)
	if err != nil {
		return err
	}
	rows, err := query.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at time.Time
		var payload sql.RawBytes
		if err := rows.Scan(&at, &payload); err != nil {
			return err
		}
		fn(at, payload)
	}
	return rows.Err()
}

// FirstMetricSnapshotBetween returns the oldest sample of server from from up
// to but not including to. found is false when there is none.
func (s *Store) FirstMetricSnapshotBetween(ctx context.Context, server string, from, to time.Time) (at time.Time, payload []byte, found bool, err error) {
	query, err := s.metricRange(ctx, server, from, to)
	if err != nil {
		return time.Time{}, nil, false, err
	}
	err = query.Limit(1).Row().Scan(&at, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil, false, nil
	}
	return at, payload, err == nil, err
}
