// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

// setupAgentRollout registers reverse servers observed at the given agent
// versions, behind agents that install the controller's version and come
// back on it. Agents named in fail refuse the update. Not parallel-safe: it
// sets version.Version.
func setupAgentRollout(t *testing.T, agents map[string]string, fail ...string) (string, *[]string) {
	t.Helper()
	origWait, origPoll, origVersion := canaryWaitTimeout, canaryPollInterval, version.Version
	canaryWaitTimeout, canaryPollInterval, version.Version = 400*time.Millisecond, 20*time.Millisecond, "v1.2.3"
	t.Cleanup(func() { canaryWaitTimeout, canaryPollInterval, version.Version = origWait, origPoll, origVersion })

	behave := map[string]fakeExecBehavior{}
	for name := range agents {
		behave[name] = fakeExecBehavior{}
	}
	dir, _ := setupExecFanout(t, behave, nil)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, ver := range agents {
		rec, _ := app.GetServer(name)
		rec.Observed.AgentVersion = ver
		if err := app.SaveServer(rec); err != nil {
			t.Fatal(err)
		}
	}
	_ = app.Close()

	failing := map[string]bool{}
	for _, name := range fail {
		failing[name] = true
	}
	var mu sync.Mutex
	live := map[string]string{}
	for name, ver := range agents {
		live[name] = ver
	}
	var updates []string
	openAppHook = func(a *core.App) {
		a.ReverseStatusLookup = func(name string) (core.ReverseSessionInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			return core.ReverseSessionInfo{Server: name, Connected: true, Hello: proto.HelloPayload{AgentVersion: live[name]}}, nil
		}
		a.ReverseRPCContext = func(_ context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
			if env.Action == "update.apply" {
				mu.Lock()
				defer mu.Unlock()
				updates = append(updates, server)
				if failing[server] {
					return proto.Envelope{Error: &proto.Error{Code: "download_failed", Message: "network timeout"}}, nil
				}
				live[server] = version.Version
				return proto.Envelope{Payload: proto.UpdateApplyResult{Version: version.Version, Applied: true, RestartScheduled: true}}, nil
			}
			p, _ := proto.DecodePayload[proto.ExecPayload](env.Payload)
			if p.Command == "true" {
				return proto.Envelope{Payload: proto.ExecResult{}}, nil
			}
			out := fmt.Sprintf("EPOCH=%d\nSWAPKB=1024\nDISK=10\nREBOOT=0\nLOAD1=0.1\nNPROC=4\n", time.Now().Unix())
			return proto.Envelope{Payload: proto.ExecResult{Stdout: out}}, nil
		}
	}
	return dir, &updates
}

// The canary is a server that needs the update: the alphabetically first one
// used to be the canary even when it was already current, so the gate passed
// without any server running the new agent.
func TestAgentUpdateCanaryIsAServerThatNeedsTheUpdate(t *testing.T) {
	dir, updates := setupAgentRollout(t, map[string]string{"a-current": "v1.2.3", "b-old": "v1.2.2", "c-old": "v1.2.2"})

	r := runExecFleet(t, dir, "agent", "update", "--canary", "1")
	if r.err != nil || r.exitCode != -1 {
		t.Fatalf("agent update: %v (exit %d)\n%s", r.err, r.exitCode, r.combined)
	}
	if !strings.HasPrefix(r.stdout, "canary: updating 1/3 server(s): b-old\n") || strings.Count(r.stdout, "canary: updating") != 1 {
		t.Fatalf("the canary was not the first server that needs the update:\n%s", r.stdout)
	}
	if got := strings.Join(*updates, ","); got != "b-old,c-old" {
		t.Fatalf("update.apply sent to %s, want b-old then c-old", got)
	}
	if !strings.Contains(r.stdout, "rollout complete: 3 server(s) updated or up to date (2 updated, 1 already current)") {
		t.Fatalf("unexpected summary:\n%s", r.stdout)
	}
}

// When servers fail after the canary passed, the rollout exits 3 (partial
// failure); it used to exit 1, like a rollout in which nothing worked.
func TestAgentUpdatePartialFailureExitsThree(t *testing.T) {
	dir, _ := setupAgentRollout(t, map[string]string{"a-old": "v1.2.2", "b-old": "v1.2.2", "c-bad": "v1.2.2"}, "c-bad")

	r := runExecFleet(t, dir, "agent", "update", "--canary", "1")
	if r.err != nil || r.exitCode != 3 {
		t.Fatalf("agent update: err %v, exit %d, want exit 3\n%s", r.err, r.exitCode, r.combined)
	}
	if !strings.Contains(r.stderr, "agent update: 1 of 3 server(s) failed: c-bad") {
		t.Fatalf("stderr does not name the failed server:\n%s", r.stderr)
	}

	// Nothing succeeded: exit 1 (an error).
	dir, _ = setupAgentRollout(t, map[string]string{"c-bad": "v1.2.2"}, "c-bad")
	r = runExecFleet(t, dir, "agent", "update", "--canary", "0")
	if r.err == nil || r.exitCode != -1 {
		t.Fatalf("all failed: err %v, exit %d, want an error\n%s", r.err, r.exitCode, r.combined)
	}
}

// `fleet agent update` holds the agent sync run lock for its whole rollout:
// it waits for a sync already running instead of updating agents beside it
// (and so an automatic sync cannot overtake its canary gate).
func TestAgentUpdateWaitsForARunningSync(t *testing.T) {
	dir, updates := setupAgentRollout(t, map[string]string{"a-old": "v1.2.2"})
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	unlock, err := app.LockAgentRollout(context.Background(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var stdout, stderr bytes.Buffer
	root := NewRootCommand()
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--config-dir", dir, "agent", "update", "--canary", "1"})
	err = root.ExecuteContext(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(stderr.String(), "already running; waiting") {
		t.Fatalf("err = %v, stderr %q; want a wait for the running sync", err, stderr.String())
	}
	if len(*updates) != 0 {
		t.Fatalf("updated %v while another sync held the run lock", *updates)
	}
}

// A server record that cannot be read is reported as a failed server (and
// the rollout exits 3) instead of being left out without a word.
func TestAgentUpdateReportsUnreadableRecords(t *testing.T) {
	dir, _ := setupAgentRollout(t, map[string]string{"a-old": "v1.2.2"})
	if err := os.WriteFile(filepath.Join(dir, "servers", "broken.toml"), []byte("name = = \"x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "agent", "update", "--canary", "0")
	if r.err != nil || r.exitCode != 3 {
		t.Fatalf("agent update: err %v, exit %d, want exit 3\n%s", r.err, r.exitCode, r.combined)
	}
	if !strings.Contains(r.stdout, "broken") || !strings.Contains(r.stderr, "1 of 2 server(s) failed: broken") {
		t.Fatalf("the unreadable record is not reported:\n%s", r.combined)
	}
}
