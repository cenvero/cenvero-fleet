// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The token the UI was started with counts on every request. Once it is over, so is
// the UI, also without a request; as long as nobody can tell, only the request is
// refused.
func TestTheUIEndsWithItsToken(t *testing.T) {
	before := tokenCheckInterval
	t.Cleanup(func() { tokenCheckInterval = before })
	over := errors.New("the token is over")
	for name, c := range map[string]struct {
		interval time.Duration
		ask      bool
	}{"on a request": {time.Hour, true}, "without one": {10 * time.Millisecond, false}} {
		tokenCheckInterval = c.interval
		s, _ := newTestServer(t)
		var state atomic.Int32 // 0 it counts, 1 nobody can tell, 2 it is over
		s.SetTokenCheck(func() (bool, error) {
			switch state.Load() {
			case 1:
				return false, errors.New("unreadable")
			case 2:
				return true, over
			}
			return false, nil
		})
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- s.Serve(context.Background(), listener, nil) }()
		session := s.Token()
		get := func() int {
			req, err := http.NewRequest(http.MethodGet, BaseURL(listener)+"api/formats", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Fleet-Token", session)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		if got := get(); got != http.StatusOK {
			t.Fatalf("%s: HTTP %d while the token counts", name, got)
		}
		state.Store(1)
		if got := get(); got != http.StatusForbidden {
			t.Errorf("%s: HTTP %d while nobody can tell", name, got)
		}
		state.Store(0)
		if got := get(); got != http.StatusOK {
			t.Errorf("%s: HTTP %d when it can be read again", name, got)
		}
		state.Store(2)
		if c.ask {
			if got := get(); got != http.StatusForbidden {
				t.Errorf("%s: HTTP %d after it was over", name, got)
			}
		}
		select {
		case err := <-served:
			if !errors.Is(err, over) {
				t.Errorf("%s: ended with %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: it goes on", name)
		}
		if s.Token() == session {
			t.Errorf("%s: the session token is still the same", name)
		}
	}
}

// Whoever stops the UI gets no error for it.
func TestTheUIStopsWithoutAnError(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	s.SetTokenCheck(func() (bool, error) { return false, nil })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancelCause(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, listener, nil) }()
	stop(errors.New("interrupt signal received"))
	if err := <-served; err != nil {
		t.Error(err)
	}
}
