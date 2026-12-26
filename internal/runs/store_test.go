// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"testing"
	"time"
)

func TestEventLogIsBounded(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	id, _ := NewID(time.Now())
	if err := s.Create(id); err != nil {
		t.Fatal(err)
	}
	log, err := s.OpenLog(Run{ID: id}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	log.size = MaxRunBytes + 1
	log.Add(Event{Type: EventResult, Result: &Result{Status: StatusOK, Stdout: "long"}})
	log.Add(Event{Type: EventOutput, Output: &Output{Text: "x"}})
	log.size = 2*MaxRunBytes + 1
	log.Add(Event{Type: EventResult, Result: &Result{Status: StatusOK}})
	log.Update(true, func(r *Run) { r.State = StateSucceeded })
	events, err := s.Events(id, 0)
	if err != nil || len(events) != 2 || events[0].Result.Stdout != "" || !events[1].Run.Truncated {
		t.Fatalf("%+v, %v", events, err)
	}
}
