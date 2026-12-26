// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
)

type nowAnswer struct {
	Items []NowItem `json:"items"`
}

func withFeature(register func(*Registrar) error) func(*Options) {
	return func(o *Options) { o.Extensions = append(o.Extensions, Extension{Feature: "demo", Register: register}) }
}

// What goes on is in one list, the newest first, whichever part of fleet does it.
func TestNowListsWhatGoesOn(t *testing.T) {
	t.Parallel()
	started := time.Now().UTC().Truncate(time.Second)
	h := newHarness(t, withFeature(func(r *Registrar) error {
		r.ShowNow(func() []NowItem {
			return []NowItem{{ID: "7", Kind: "job", Title: "Import", State: NowRunning, Started: started.Add(-time.Hour)}, {ID: "t1", Kind: "tunnel", State: NowOpen, Started: started.Add(time.Hour)}}
		})
		return nil
	}))
	if got := want[map[string]json.RawMessage](t, newHarness(t), "GET", "/api/app/now", nil); string(got["items"]) != "[]" {
		t.Errorf("nothing goes on: %s", got["items"])
	}
	h.addServer(t, core.ServerRecord{Name: "web"})
	approval, err := core.NewApprovalStore(h.app.ConfigDir).Stage("web", "reboot", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// A run of another process that asks somebody.
	store := runs.Store{Dir: filepath.Join(h.app.ConfigDir, "data", "playbooks", "runs")}
	id, err := runs.NewID(started)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(store.Create(id), store.Write(runs.Run{ID: id, State: runs.StateAsking, Title: "Release the shop", Servers: []string{"web", "db"}, CreatedAt: started.Add(-time.Minute), Question: &runs.Question{ID: 1, Text: "Is it fine?"}})); err != nil {
		t.Fatal(err)
	}
	release, err := store.Own(id)
	if err != nil {
		t.Fatal(err)
	}
	items := want[nowAnswer](t, h, "GET", "/api/app/now", nil).Items
	kinds := make([]string, len(items))
	for i, n := range items {
		kinds[i] = n.Kind + " " + n.State
	}
	if !slices.Equal(kinds, []string{"tunnel open", "approval waiting", "question waiting", "job running"}) {
		t.Fatalf("%+v", items)
	}
	if a := items[1]; a.ID != approval || a.Title != "reboot" || a.Server != "web" || a.Until.IsZero() {
		t.Errorf("%+v", a)
	}
	if q := items[2]; q.ID != id || q.Title != "Release the shop" || q.Detail != "Is it fine?" || !slices.Equal(q.Servers, []string{"web", "db"}) {
		t.Errorf("%+v", q)
	}
	// A run whose process is gone does not go on.
	release()
	if items := want[nowAnswer](t, h, "GET", "/api/app/now", nil).Items; len(items) != 3 {
		t.Errorf("%+v", items)
	}
}

func TestGlanceSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withFeature(func(r *Registrar) error {
		r.ShowGlance(func() any { return nil })
		return nil
	}))
	dir := h.app.ConfigDir
	if err := errors.Join(core.NewSecretStore(dir).Set("db", "x"), core.NewTagStore(dir).SetTags("web", map[string]string{"env": "prod"}), core.NewTagStore(dir).SetTags("db", map[string]string{"env": "prod"})); err != nil {
		t.Fatal(err)
	}
	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(policy.SetDenyPatterns([]string{"mkfs", "rm -rf /"}), policy.SetConfirmPatterns([]string{"reboot"})); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Secrets struct {
			Total  int
			Oldest time.Time
		}
		Rules  struct{ Never, Ask, Hide int }
		Keys   map[string]any
		Tags   map[string]map[string]int
		Files  map[string]int
		Tokens *total
		Demo   any
	}
	code, data := h.do(t, "GET", "/api/app/glance", nil)
	if err := json.Unmarshal(data, &got); code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", code, data)
	}
	if got.Secrets.Total != 1 || got.Secrets.Oldest.IsZero() || got.Rules.Never != 2 || got.Rules.Ask != 1 || got.Tags["env"]["prod"] != 2 || got.Tokens == nil || got.Tokens.Total != 0 ||
		got.Keys["algorithm"] != "ed25519" || got.Keys["post_quantum"] != false || got.Keys["since"] == nil || got.Files["syncs"] != 0 || got.Demo != nil {
		t.Errorf("%s", data)
	}
	// One broken file takes only its own part away.
	if err := os.WriteFile(core.TokensPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := want[map[string]any](t, h, "GET", "/api/app/glance", nil)
	if broken["tokens"] != nil || broken["secrets"] == nil {
		t.Errorf("%v", broken)
	}
}

func TestGlanceIsToldAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	stream, _, ok := h.events.join()
	if !ok {
		t.Fatal("could not join")
	}
	h.events.notify("tunnels")
	if topics, _ := h.events.take(stream); !slices.Equal(topics, []string{topicGlance, topicNow, "tunnels"}) {
		t.Fatalf("a tunnel changed: %v", topics)
	}
	<-stream.wake
	began := time.Now()
	h.events.notify("jobs")
	if topics, _ := h.events.take(stream); slices.Contains(topics, topicGlance) || !slices.Contains(topics, "jobs") {
		t.Fatalf("at once again: %v", topics)
	}
	<-stream.wake
	// Nothing is lost: it wakes the stream by itself.
	select {
	case <-stream.wake:
	case <-time.After(20 * time.Second):
		t.Fatal("the change was never told")
	}
	topics, _ := h.events.take(stream)
	if !slices.Equal(topics, []string{topicGlance}) || time.Since(began) < glanceInterval/2 {
		t.Errorf("after %s: %v", time.Since(began), topics)
	}
}

// A question shows all that it is about, and a yes lifts no refusal.
func TestCommandsOfAnExtensionAreHeldToThePolicy(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withFeature(func(r *Registrar) error {
		r.Handle(http.MethodPost, "/run", func(w http.ResponseWriter, req *http.Request) {
			if !r.Refused(w, req.URL.Query().Get("confirmed") == "1", "true", "reboot now", "reboot later") {
				WriteJSON(w, "ran")
			}
		})
		return nil
	}))
	set := func(policy func(string) error) { h.mu.Lock(); h.policy = policy; h.mu.Unlock() }
	set(func(command string) error {
		if command == "true" {
			return nil
		}
		return &PolicyError{Pattern: "reboot", Confirm: true}
	})
	code, data := h.do(t, "POST", "/api/app/demo/run", nil)
	var answer struct {
		Error struct {
			Code       string
			Conditions []condition
		}
	}
	if err := json.Unmarshal(data, &answer); err != nil || code != 409 || answer.Error.Code != "confirm-required" || len(answer.Error.Conditions) != 4 || answer.Error.Conditions[3].Value != "reboot later" {
		t.Errorf("%d %s", code, data)
	}
	if got := want[string](t, h, "POST", "/api/app/demo/run?confirmed=1", nil); got != "ran" {
		t.Errorf("%q", got)
	}
	set(func(string) error { return errors.New("the policy cannot be read") })
	h.refused(t, "POST", "/api/app/demo/run?confirmed=1", nil, 403, "blocked")
}

// Something that goes on without an app does not wait for one.
func TestTheAPIIsMadeAtOnceWhenItIsWanted(t *testing.T) {
	t.Parallel()
	for _, wanted := range []bool{true, false} {
		daemon := newController(t)
		built := make(chan struct{}, 1)
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		looked := make(chan struct{})
		go func() {
			defer close(ended)
			Endpoint{Wanted: func(dir string) bool { defer close(looked); return wanted && dir == daemon.ConfigDir }, Build: func(context.Context, *core.App) (*API, func(), error) {
				built <- struct{}{}
				return nil, nil, errors.New("not in this test")
			}}.Run(ctx, daemon)
		}()
		<-looked
		if wanted {
			select {
			case <-built:
			case <-time.After(20 * time.Second):
				t.Error("nothing was made")
			}
		}
		stop()
		<-ended
		if len(built) != 0 {
			t.Errorf("wanted %t: it was made", wanted)
		}
	}
}
