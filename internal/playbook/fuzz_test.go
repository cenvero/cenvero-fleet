// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"errors"
	"testing"
)

// A playbook can come from anybody. Reading one never panics, and what is wrong with
// it is always said as a Problem.
func FuzzParse(f *testing.F) {
	f.Add([]byte("name: Book\nsteps:\n- {name: a, package: {name: nginx}}\n- {name: b, check: 'true', apply: x, retry: {times: 3}}\n"))
	f.Add([]byte("name: x\ninputs: {v: {label: V, default: 1}}\nhosts: role=web\nrollout: {first: 1, at_once: 25%}\nsteps:\n- {name: w, wait: {url: 'http://localhost', status: 200, for: 2m}}\n- {name: q, ask: ok?}\n"))
	f.Add([]byte("a: &a [x, x]\nb: &b [*a, *a]\nname: *b\n"))
	f.Add([]byte("name: x\n---\nname: y\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, err := Parse(data)
		var problem *Problem
		if err != nil && !errors.As(err, &problem) {
			t.Fatalf("%T: %v", err, err)
		}
	})
}
