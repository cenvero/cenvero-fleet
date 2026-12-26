// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package alerts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
)

type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

type Alert struct {
	ID              string     `json:"id"`
	Code            string     `json:"code,omitempty"`
	Server          string     `json:"server,omitempty"`
	Severity        Severity   `json:"severity"`
	Message         string     `json:"message"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	AcknowledgedAt  *time.Time `json:"acknowledged_at,omitempty"`
	SuppressedUntil *time.Time `json:"suppressed_until,omitempty"`
	LastNotifiedAt  *time.Time `json:"last_notified_at,omitempty"`
	Occurrences     int        `json:"occurrences,omitempty"`
	NotifyCount     int        `json:"notify_count,omitempty"`
}

type Store struct {
	dir string
	// mu serializes this Store's writers; the lock file next to dir does the
	// same for other Stores and processes (the daemon raising an alert while
	// `fleet alerts ack` runs), so no update can undo another. See locked.
	mu sync.Mutex
}

func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// validateAlertID returns an error if id is unsafe to embed in a file path.
func validateAlertID(id string) error {
	if id == "" {
		return errors.New("alert id is empty")
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_') {
			return fmt.Errorf("alert id %q contains disallowed character %q (use letters, digits, hyphens, underscores)", id, c)
		}
	}
	if len(id) > 128 {
		return fmt.Errorf("alert id %q exceeds 128 characters", id)
	}
	return nil
}

func (s *Store) Get(id string) (Alert, error) {
	if err := validateAlertID(id); err != nil {
		return Alert{}, fmt.Errorf("read alert: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json")) // #nosec G304 -- alert ID is strict-charset validated before joining under the alert store
	if err != nil {
		return Alert{}, fmt.Errorf("read alert: %w", err)
	}
	var alert Alert
	if err := json.Unmarshal(data, &alert); err != nil {
		return Alert{}, fmt.Errorf("decode alert: %w", err)
	}
	return alert, nil
}

// locked runs fn, a read-modify-write of the store, with every other writer
// kept out. The lock file sits beside the alerts directory, not in it.
func (s *Store) locked(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Clean(s.dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create alerts directory: %w", err)
	}
	return logs.WithFileLock(dir+".lock", fn)
}

// Save stores alert. Fields left at their zero value (the timestamps other
// than AcknowledgedAt and SuppressedUntil, and the counters) are taken from
// the stored alert. A caller that changes an alert it has read must use
// Update instead, or it may write back what another writer has changed since.
func (s *Store) Save(alert Alert) error {
	if err := validateAlertID(alert.ID); err != nil {
		return fmt.Errorf("save alert: %w", err)
	}
	return s.locked(func() error { return s.saveLocked(alert) })
}

// Update changes one alert in a single locked step: fn gets the alert as it is
// stored now (found is false, and existing empty, when there is none) and
// returns what to store, or write=false to leave the store alone. Update
// returns the stored alert, or fn's answer when nothing was written.
func (s *Store) Update(id string, fn func(existing Alert, found bool) (next Alert, write bool)) (Alert, error) {
	if err := validateAlertID(id); err != nil {
		return Alert{}, fmt.Errorf("update alert: %w", err)
	}
	var next Alert
	err := s.locked(func() error {
		existing, err := s.Get(id)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var write bool
		next, write = fn(existing, err == nil)
		if !write {
			return nil
		}
		next.ID = id
		return s.writeLocked(next)
	})
	return next, err
}

// saveLocked is Save's body; the caller holds the lock (see locked).
func (s *Store) saveLocked(alert Alert) error {
	existing, err := s.Get(alert.ID)
	switch {
	case err == nil:
		if alert.CreatedAt.IsZero() {
			alert.CreatedAt = existing.CreatedAt
		}
		if alert.UpdatedAt.IsZero() {
			alert.UpdatedAt = existing.UpdatedAt
		}
		if alert.LastNotifiedAt == nil {
			alert.LastNotifiedAt = existing.LastNotifiedAt
		}
		if alert.Occurrences == 0 {
			alert.Occurrences = existing.Occurrences
		}
		if alert.NotifyCount == 0 {
			alert.NotifyCount = existing.NotifyCount
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	return s.writeLocked(alert)
}

// writeLocked writes alert as given, filling in only what every stored alert
// has. The caller holds the lock.
func (s *Store) writeLocked(alert Alert) error {
	if alert.CreatedAt.IsZero() {
		alert.CreatedAt = time.Now().UTC()
	}
	if alert.UpdatedAt.IsZero() {
		alert.UpdatedAt = time.Now().UTC()
	}
	if alert.Occurrences == 0 {
		alert.Occurrences = 1
	}
	path := filepath.Join(s.dir, alert.ID+".json")
	data, err := json.MarshalIndent(alert, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal alert: %w", err)
	}
	return writeFileAtomic(path, append(data, '\n'), 0o600)
}

// writeFileAtomic writes data to a temp file in the same directory and renames
// it into place, so a reader never sees a partially written alert and a crash
// mid-write leaves the previous file intact. The rename is atomic on POSIX when
// source and destination share a filesystem (they always do here).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".alert-*.tmp")
	if err != nil {
		return fmt.Errorf("write alert: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write alert: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write alert: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write alert: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("write alert: %w", err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("write alert: %w", err)
	}
	return nil
}

func (s *Store) List(severity string) ([]Alert, error) {
	return s.ListFiltered("", severity)
}

func (s *Store) ListFiltered(server, severity string) ([]Alert, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read alerts directory: %w", err)
	}

	var alerts []Alert
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read alert: %w", err)
		}
		var alert Alert
		if err := json.Unmarshal(data, &alert); err != nil {
			return nil, fmt.Errorf("decode alert: %w", err)
		}
		if server != "" && alert.Server != server {
			continue
		}
		if severity != "" && string(alert.Severity) != severity {
			continue
		}
		alerts = append(alerts, alert)
	}

	sort.Slice(alerts, func(i, j int) bool {
		left := alerts[i].UpdatedAt
		if left.IsZero() {
			left = alerts[i].CreatedAt
		}
		right := alerts[j].UpdatedAt
		if right.IsZero() {
			right = alerts[j].CreatedAt
		}
		return left.After(right)
	})
	return alerts, nil
}

func (s *Store) Ack(id string) error {
	return s.change(id, func(alert *Alert, now time.Time) { alert.AcknowledgedAt = &now })
}

func (s *Store) Suppress(id string, until time.Time) error {
	until = until.UTC()
	return s.change(id, func(alert *Alert, _ time.Time) { alert.SuppressedUntil = &until })
}

func (s *Store) Unsuppress(id string) error {
	return s.change(id, func(alert *Alert, _ time.Time) { alert.SuppressedUntil = nil })
}

// change applies one operator action to an existing alert.
func (s *Store) change(id string, apply func(alert *Alert, now time.Time)) error {
	missing := false
	_, err := s.Update(id, func(alert Alert, found bool) (Alert, bool) {
		if !found {
			missing = true
			return alert, false
		}
		now := time.Now().UTC()
		apply(&alert, now)
		alert.UpdatedAt = now
		return alert, true
	})
	if err == nil && missing {
		_, err = s.Get(id) // the usual "read alert: ... no such file" error
	}
	return err
}

func (s *Store) Delete(id string) error {
	if err := validateAlertID(id); err != nil {
		return fmt.Errorf("delete alert: %w", err)
	}
	path := filepath.Join(s.dir, id+".json")
	// Every successful poll clears alerts that mostly do not exist: that costs
	// one lookup, not a lock.
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	return s.locked(func() error {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("delete alert: %w", err)
		}
		return nil
	})
}
