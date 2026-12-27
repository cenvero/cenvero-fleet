// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package testutil

import (
	"testing"
	"time"
)

// Within runs do, which must be done after limit. It is for work whose time could
// grow with the square of what it is given: the limit is far above what it takes
// and far below what it would.
func Within(t testing.TB, limit time.Duration, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		do()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("not done after %s", limit)
	}
}
