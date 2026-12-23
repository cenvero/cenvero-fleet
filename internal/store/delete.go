// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"
)

// DeleteState removes the given keys. A key that is not stored is not an
// error.
func (s *Store) DeleteState(keys ...string) error {
	var model any
	switch s.workload {
	case WorkloadState:
		model = &stateRow{}
	case WorkloadMetrics:
		model = &metricsRow{}
	default:
		return fmt.Errorf("delete state is unsupported for workload %q", s.workload)
	}
	if len(keys) == 0 {
		return nil
	}
	db, err := s.conn()
	if err != nil {
		return err
	}
	values := make([]any, len(keys))
	for i, key := range keys {
		values[i] = key
	}
	return db.Where(clause.IN{Column: clause.Column{Name: "key"}, Values: values}).Delete(model).Error
}

// DeleteServerMetrics removes everything stored for one server's metrics: its
// latest snapshot and its history, the history in bounded batches like
// PruneMetricSnapshots. It returns how many history rows were removed.
func (s *Store) DeleteServerMetrics(ctx context.Context, server string) (int64, error) {
	if s.workload != WorkloadMetrics {
		return 0, fmt.Errorf("delete server metrics is unsupported for workload %q", s.workload)
	}
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	if err := s.DeleteState("latest." + server); err != nil {
		return 0, err
	}
	var statement string
	args := []any{server, metricPruneBatch}
	switch s.backend {
	case BackendMySQL, BackendMariaDB:
		// The default collations ignore case, and Web and web are two servers.
		statement = "DELETE FROM `metric_snapshots` WHERE `server` = ? AND BINARY `server` = ? LIMIT ?"
		args = []any{server, server, metricPruneBatch}
	default:
		statement = `DELETE FROM "metric_snapshots" WHERE "id" IN (SELECT "id" FROM "metric_snapshots" WHERE "server" = ? LIMIT ?)`
	}
	var total int64
	for {
		res := db.WithContext(ctx).Exec(statement, args...)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < metricPruneBatch {
			return total, nil
		}
		// Yield between batches so pollers and CLI writers get the lock.
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
