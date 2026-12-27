// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

type changedEvent struct {
	Topics []string `json:"topics"`
	Rev    uint64   `json:"rev"`
}

func readChanged(t *testing.T, next func() (sseEvent, bool)) changedEvent {
	t.Helper()
	e, ok := next()
	var out changedEvent
	if err := json.Unmarshal([]byte(e.data), &out); !ok || e.name != "changed" || err != nil {
		t.Fatalf("event %+v, %v", e, err)
	}
	return out
}

func TestChangesAreCollected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	next := h.stream(t, "/api/app/events")
	if e, ok := next(); !ok || e.name != "ready" {
		t.Fatalf("first event %+v", e)
	}
	h.events.notify("one")
	if got := readChanged(t, next); !slices.Equal(got.Topics, []string{"one"}) {
		t.Fatalf("topics %v", got.Topics)
	}
	// What happens until the next event may be sent comes as one.
	for range 100 {
		h.events.notify("two", "one")
	}
	for n := 1; ; n++ {
		got := readChanged(t, next)
		if !slices.Equal(got.Topics, []string{"one", "two"}) || n > 10 {
			t.Fatalf("event %d: %+v", n, got)
		}
		if got.Rev == 101 {
			break
		}
	}
}

func TestChangesByOtherProcessesAreSeen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, core.ServerRecord{Name: "web"})
	extra := filepath.Join(t.TempDir(), "extension.json")
	h.events.watch("extension", extra)
	names := t.TempDir()
	h.events.watchNames("names", names)
	stream, _, ok := h.events.join()
	if !ok {
		t.Fatal("could not join")
	}
	look := func() []string {
		t.Helper()
		if !h.events.look() {
			t.Fatal("it stopped looking")
		}
		topics, _ := h.events.take(stream)
		// It may come later than the change it stands for.
		return slices.DeleteFunc(topics, func(topic string) bool { return topic == topicGlance })
	}
	look() // whatever happened so far
	if got := look(); len(got) != 0 {
		t.Fatalf("without a change: %v", got)
	}
	if err := core.NewTagStore(h.app.ConfigDir).SetTags("web", map[string]string{"role": "web"}); err != nil {
		t.Fatal(err)
	}
	if got := look(); !slices.Contains(got, topicOverview) {
		t.Errorf("a new tag: %v", got)
	}
	if _, err := core.NewApprovalStore(h.app.ConfigDir).Stage("web", "reboot", 0); err != nil {
		t.Fatal(err)
	}
	if got := look(); !slices.Contains(got, topicApprovals) || slices.Contains(got, topicConfig) {
		t.Errorf("a staged command: %v", got)
	}
	if err := h.app.RemoveServerWithOptions("web", core.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if got := look(); !slices.Contains(got, topicOverview) || !slices.Contains(got, topicHistory) {
		t.Errorf("a removed server: %v", got)
	}
	if err := os.WriteFile(extra, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := look(); !slices.Equal(got, []string{"extension"}) {
		t.Errorf("an extension's file: %v", got)
	}
	one := filepath.Join(names, "one")
	for i, want := range [][]string{{"names"}, nil, {"names"}} { // it comes, is written again, and goes
		var err error
		if i < 2 {
			err = os.WriteFile(one, []byte(strings.Repeat("x", i+1)), 0o600)
		} else {
			err = os.Remove(one)
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := look(); !slices.Equal(got, want) {
			t.Errorf("names, step %d: %v", i, got)
		}
	}
	h.events.leave(stream)
	if h.events.look() {
		t.Error("it goes on looking although nobody listens")
	}
}

func TestExtensionsAddRoutesAndFeatures(t *testing.T) {
	t.Parallel()
	var kept *Registrar
	h := newHarness(t, func(o *Options) {
		o.Extensions = []Extension{
			{Feature: "demo", Busy: func() int { return 2 }, Register: func(r *Registrar) error {
				kept = r
				r.Handle(http.MethodGet, "/things", func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, r.App().ConfigDir) })
				r.Handle(http.MethodPost, "/things", func(w http.ResponseWriter, _ *http.Request) {
					WriteError(w, http.StatusConflict, "demo-conflict", "no", "try again")
				})
				return nil
			}},
			{Feature: "broken", Register: func(r *Registrar) error {
				r.Handle(http.MethodGet, "/things", func(http.ResponseWriter, *http.Request) {})
				return os.ErrPermission
			}},
		}
	})
	if got := want[string](t, h, "GET", "/api/app/demo/things", nil); got != h.app.ConfigDir {
		t.Errorf("answer %q", got)
	}
	h.refused(t, "POST", "/api/app/demo/things", nil, 409, "demo-conflict")
	h.refused(t, "GET", "/api/app/demo/none", nil, 404, "not-found")
	h.refused(t, "GET", "/api/app/broken/things", nil, 404, "not-found")
	hello := want[helloAnswer](t, h, "GET", "/api/app/hello", nil)
	if !slices.Contains(hello.Features, "demo") || slices.Contains(hello.Features, "broken") || !slices.IsSorted(hello.Features) {
		t.Errorf("features %v", hello.Features)
	}
	if hello.Busy.Extensions != 2 || !hello.Busy.Any() {
		t.Errorf("busy %+v", hello.Busy)
	}
	next := h.stream(t, "/api/app/events")
	if e, _ := next(); e.name != "ready" {
		t.Fatalf("first event %+v", e)
	}
	kept.Notify("demo.things")
	if got := readChanged(t, next); !slices.Equal(got.Topics, []string{"demo.things"}) {
		t.Errorf("topics %v", got.Topics)
	}
}

func TestHello(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hello := want[helloAnswer](t, h, "GET", "/api/app/hello", nil)
	if hello.API != Version || hello.PID != os.Getpid() || hello.ConfigDir != h.app.ConfigDir || hello.StartedAt.IsZero() ||
		hello.Controller.Alias != "fleet" || hello.Controller.MetricsPollSeconds != 60 || hello.Busy.Any() || hello.Update.Available {
		t.Errorf("hello = %+v", hello)
	}
}
