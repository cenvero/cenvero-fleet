// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package jobs

import (
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// The output of a job arrives in pieces that are looked through one by one. A
// secret with several lines, such as a private key, is hidden all the same.
func TestASecretOfSeveralLinesInPieces(t *testing.T) {
	store, err := core.NewRedactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secret := "first line of the key\nsecond line of the key\r\nthird line of the key\n"
	for cut := range len(secret) {
		m := NewMask(store, []string{secret})
		shown := m.Add("before\n"+secret[:cut]) + m.Add(secret[cut:]+"after\n") + m.Rest()
		if strings.Contains(shown, "line of the key") || !strings.HasPrefix(shown, "before\n") || !strings.HasSuffix(shown, "after\n") {
			t.Fatalf("cut after %d: %q", cut, shown)
		}
	}
	// A part of it alone, as `head -n 1` would print.
	m := NewMask(store, []string{secret})
	if shown := m.Add("second line of the key\n"); strings.Contains(shown, "key") {
		t.Errorf("%q", shown)
	}
}
