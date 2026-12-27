// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestACarefulUpdateStopsAtTheFirstFailure(t *testing.T) {
	setControllerVersion(t, "v2.5.1")
	ta := newAgentSyncTestApp(t, map[string]string{"a": "v2.5.0", "away": "v2.5.0", "b": "v2.5.0", "c": "v2.5.0", "d": "v2.5.0", "done": "v2.5.1", "newer": "v2.6.0", "win": "v2.5.0"}, "win")
	stub := ta.ReverseRPCContext
	ta.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		if server == "away" {
			return proto.Envelope{}, transport.NotSent(errors.New("not connected"))
		}
		return stub(ctx, server, env)
	}
	ta.stuck["b"] = true // its new agent never comes back
	var told []string
	progress := func(done, total int, next []string) { told = append(told, strings.Join(next, "+")) }
	u, err := ta.UpdateAgentsCarefully(t.Context(), nil, 0, progress)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.Updated, []string{"a"}) || !slices.Equal(u.Unreached, []string{"away"}) || !slices.Equal(u.Failed, []string{"b"}) || u.Err == nil ||
		!slices.Equal(u.Left, []string{"c", "d", "win"}) || !slices.Equal(u.Current, []string{"done", "newer"}) {
		t.Errorf("%+v", u)
	}
	if !slices.Equal(told, []string{"a", "away", "b", ""}) {
		t.Errorf("not one after the other: %q", told)
	}
	if s := ReadAgentSyncState(ta.ConfigDir); s.LastFailed != 2 || s.LastSkipped != 3 || s.LastUpToDate != 2 || s.LastFinishedAt.IsZero() {
		t.Errorf("remembered as %+v", s)
	}

	// Once that one is well, two at a time.
	ta.stuck["b"], told = false, nil
	u, err = ta.UpdateAgentsCarefully(t.Context(), []string{"b", "c", "d", "win"}, 2, progress)
	if err != nil || u.Err != nil || !slices.Equal(u.Updated, []string{"b", "c", "d"}) || !slices.Equal(u.Waiting, []string{"win"}) {
		t.Errorf("%+v, %v", u, err)
	}
	if !slices.Equal(told, []string{"b+c", "d+win", ""}) {
		t.Errorf("told %q", told)
	}

	// Not beside another round.
	release, err := ta.LockAgentRollout(t.Context(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := ta.UpdateAgentsCarefully(t.Context(), nil, 1, progress); !errors.Is(err, ErrAgentSyncBusy) {
		t.Errorf("beside another round: %v", err)
	}
}
