// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Default retention/grace values used when the config field is empty.
const (
	DefaultJobLogRetention       = "7d"
	DefaultSessionReconnectGrace = "10m"
)

// maxFlexDuration and MaxSessionReconnectGrace bound the settings: a longer
// value is a typing mistake, and far larger ones overflow time.Duration. The
// agent applies the same limit to the grace.
const (
	maxFlexDuration          = 10 * 365 * 24 * time.Hour
	MaxSessionReconnectGrace = 30 * 24 * time.Hour
)

// ParseFlexDuration parses a retention or grace duration. In addition to Go's
// units (h, m, s) it accepts a 'd' (days) or 'w' (weeks) suffix. A number
// without a unit is refused, except 0: it once meant days, also where the
// examples were in minutes. The value must not be negative and not longer than
// ten years. Examples: "7d", "30d", "2w", "12h", "90m", "1.5d".
//
// It exists because operators think in days for log retention, but Go's
// time.ParseDuration tops out at hours and rejects "d".
func ParseFlexDuration(s string) (time.Duration, error) {
	d, err := parseFlexDuration(s)
	if err == nil && d > maxFlexDuration {
		return 0, fmt.Errorf("duration %q is longer than the maximum of 10 years", strings.TrimSpace(s))
	}
	return d, err
}

// parseFlexDuration is ParseFlexDuration without the upper bound: a value that
// does not fit a time.Duration comes back as the longest one.
func parseFlexDuration(value string) (time.Duration, error) {
	s := strings.ToLower(strings.TrimSpace(value))
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n == 0 {
			return 0, nil
		}
		return 0, fmt.Errorf("%q has no unit; give one, e.g. %sd for days, %sh for hours or %sm for minutes", s, s, s, s)
	}
	number, unit := strings.TrimSuffix(s, "d"), 24*time.Hour
	if number == s {
		number, unit = strings.TrimSuffix(s, "w"), 7*24*time.Hour
	}
	if number == s {
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q (use forms like 7d, 12h, 10m)", s)
		}
		if d < 0 {
			return 0, fmt.Errorf("duration must be non-negative: %q", s)
		}
		return d, nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	if err != nil || !(n >= 0) || math.IsInf(n, 0) { // !(n >= 0) is true for NaN too
		return 0, fmt.Errorf("invalid duration %q (use forms like 7d, 12h, 10m)", s)
	}
	// Converting a float that does not fit is undefined; compare first.
	if n *= float64(unit); n >= math.MaxInt64 {
		return math.MaxInt64, nil
	}
	return time.Duration(n), nil
}

// parseStoredDuration reads a value from a config.toml that an earlier fleet
// may have accepted: a number without a unit is days, as it was then, and a
// value over maximum counts as maximum. New values go through
// ParseFlexDuration, which refuses both.
func parseStoredDuration(value string, maximum time.Duration) (time.Duration, error) {
	s := strings.TrimSpace(value)
	if _, err := strconv.Atoi(s); err == nil {
		s += "d"
	}
	d, err := parseFlexDuration(s)
	return min(d, maximum), err
}

// ValidateSessionGrace reports whether v can be set as the session reconnect
// grace: a duration of at most MaxSessionReconnectGrace, or 0 for none.
func ValidateSessionGrace(v string) error {
	d, err := ParseFlexDuration(v)
	if err == nil && d > MaxSessionReconnectGrace {
		return fmt.Errorf("%q is longer than the maximum of %d days", strings.TrimSpace(v), int(MaxSessionReconnectGrace.Hours()/24))
	}
	return err
}

// ValidateRetention reports whether v is a valid job-log-retention value: a
// disabled sentinel ("0"/"off"/"never"/"disabled") or any flexible duration
// ParseFlexDuration accepts.
func ValidateRetention(v string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "off", "never", "disabled":
		return nil
	}
	_, err := ParseFlexDuration(v)
	return err
}

// JobLogRetentionDuration returns the configured job-log retention as a duration,
// falling back to the default when unset and to 0 (pruning disabled) when the
// value is an explicit "0"/"off"/"never" or unparseable.
func (c Config) JobLogRetentionDuration() time.Duration {
	raw := strings.TrimSpace(c.Runtime.JobLogRetention)
	if raw == "" {
		raw = DefaultJobLogRetention
	}
	switch strings.ToLower(raw) {
	case "0", "off", "never", "disabled":
		return 0
	}
	d, err := parseStoredDuration(raw, maxFlexDuration)
	if err != nil {
		return 0
	}
	return d
}

// SessionReconnectGraceDuration returns the configured reconnect grace as a
// duration, falling back to the 10-minute default when unset or unparseable.
func (c Config) SessionReconnectGraceDuration() time.Duration {
	raw := strings.TrimSpace(c.Runtime.SessionReconnectGrace)
	if raw == "" {
		raw = DefaultSessionReconnectGrace
	}
	d, err := parseStoredDuration(raw, MaxSessionReconnectGrace)
	if err != nil {
		d, _ = ParseFlexDuration(DefaultSessionReconnectGrace)
	}
	return d
}
