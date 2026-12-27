// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package guards

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// host plays the servers: who holds the claim of a change there, and how long
// its timer has been running.
type host struct {
	t   *testing.T
	app *core.App

	mu      sync.Mutex
	down    bool
	claims  map[string]core.GuardHostState
	age     time.Duration
	noTimer bool
	arming  proto.ExecResult // what the risky command says
	undoing int              // the exit code of the undo
	did     []string
}

func newHost(t *testing.T) *host {
	t.Helper()
	home := testutil.CanonicalTempDir(t)
	testutil.SetHome(t, home)
	dir := filepath.Join(home, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	for _, s := range []core.ServerRecord{{Name: "web-01", Mode: transport.ModeReverse}, {Name: "win-01", Mode: transport.ModeReverse, Observed: core.ServerObservation{OS: "windows"}}} {
		if err := app.SaveServer(s); err != nil {
			t.Fatal(err)
		}
	}
	h := &host{t: t, app: app, claims: map[string]core.GuardHostState{}}
	app.ReverseRPCContext = func(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
		p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		result, err := h.exec(p.Command)
		return proto.Envelope{Payload: result}, err
	}
	return h
}

func (h *host) exec(command string) (proto.ExecResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return proto.ExecResult{}, transport.NotSent(errors.New("connection refused"))
	}
	_, rest, _ := strings.Cut(command, "/guards/")
	id, _, _ := strings.Cut(rest, "'")
	if strings.Contains(command, "fg_refuse") { // the arm names the folder of all first
		_, rest, _ = strings.Cut(command, "mkdir '")
		folder, _, _ := strings.Cut(rest, "'")
		id = filepath.Base(folder)
	}
	id, _, _ = strings.Cut(id, "/")
	claim := h.claims[id]
	state := func(s core.GuardHostState, code int) (proto.ExecResult, error) {
		return proto.ExecResult{Stdout: "fleet-guard:state:" + string(s) + "\n", ExitCode: code}, nil
	}
	switch {
	case strings.Contains(command, "fg_refuse"):
		if h.noTimer {
			return proto.ExecResult{Stdout: "fleet-guard:not-armed\n", Stderr: "no timer", ExitCode: 1}, nil
		}
		h.did = append(h.did, "arm "+id)
		h.claims[id] = core.GuardHostArmed
		result := h.arming
		result.Stdout = "fleet-guard:armed:systemd-timer\n" + result.Stdout
		return result, nil
	case strings.Contains(command, "ln -s confirmed"):
		h.did = append(h.did, "confirm "+id)
		if claim == core.GuardHostArmed {
			h.claims[id] = core.GuardHostConfirmed
			return state(core.GuardHostConfirmed, 0)
		}
		if claim == core.GuardHostConfirmed {
			return state(claim, 0)
		}
		return state(claim, 3)
	case strings.Contains(command, "ln -s reverted"):
		h.did = append(h.did, "revert "+id)
		if claim == core.GuardHostArmed {
			h.claims[id] = core.GuardHostReverted
			return state(core.GuardHostReverting, h.undoing)
		}
		return state(claim, 3)
	}
	if claim == "" {
		return state(core.GuardHostUnknown, 0)
	}
	return proto.ExecResult{Stdout: fmt.Sprintf("fleet-guard:state:%s\nfleet-guard:age:%d\n", claim, int(h.age/time.Second))}, nil
}

func (h *host) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

func (h *host) keeper() *Keeper {
	h.t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	k := newKeeper(ctx, h.app, func() {}, Times{Answer: 10 * time.Second, Settle: 20 * time.Second, FirstPause: time.Millisecond, MaxPause: 5 * time.Millisecond, Late: 2 * time.Minute, GiveUp: time.Hour})
	h.t.Cleanup(func() { stop(); k.Wait() })
	return k
}

// record is a change of the command line, made some time ago.
func (h *host) record(id string, ago, after time.Duration, claim core.GuardHostState) {
	h.t.Helper()
	if err := core.NewGuardStore(h.app.ConfigDir).Put(core.GuardRecord{ID: id, Server: "web-01", Status: core.GuardPending, RiskyCmd: "ufw enable", RevertCmd: "ufw disable",
		RevertAfter: after.String(), CreatedAt: time.Now().Add(-ago).UTC()}); err != nil {
		h.t.Fatal(err)
	}
	h.set(func() { h.claims[id] = claim })
}

func (h *host) until(k *Keeper, id string, right func(Item) bool) Item {
	h.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		list, err := k.List()
		if err != nil {
			h.t.Fatal(err)
		}
		for _, g := range list {
			if g.ID == id && right(g) {
				return g
			}
		}
		if time.Now().After(end) {
			h.t.Fatalf("%s: %+v", id, list)
		}
	}
}

func state(want string) func(Item) bool { return func(g Item) bool { return g.State == want } }

var change = Request{Server: "web-01", Command: "ufw enable", Undo: "ufw disable", After: 3 * time.Minute, Title: "New firewall rules"}

func TestAChangeThatIsKept(t *testing.T) {
	h := newHost(t)
	h.age = 70 * time.Second // its clock says that the timer has been running for longer than it seems here
	k := h.keeper()
	g, err := k.Start(t.Context(), change)
	if err != nil || g.State != StateWaiting || g.Title != change.Title || g.Undo != "ufw disable" || g.Server != "web-01" || g.Error != "" {
		t.Fatalf("%+v, %v", g, err)
	}
	left := func(g Item) time.Duration { return time.Until(g.Until).Round(10 * time.Second) }
	h.until(k, g.ID, func(g Item) bool { return left(g) == 110*time.Second })
	if kept, err := k.Keep(t.Context(), g.ID); err != nil || kept.State != StateKept {
		t.Fatalf("keep: %+v, %v", kept, err)
	}
	if again, err := k.Keep(t.Context(), g.ID); err != nil || again.State != StateKept {
		t.Errorf("a second press: %+v, %v", again, err)
	}
	if _, err := k.Undo(t.Context(), g.ID); !errors.Is(err, ErrKept) {
		t.Errorf("undo what was kept: %v", err)
	}
	if want := []string{"arm " + g.ID, "confirm " + g.ID}; !slices.Equal(h.did, want) {
		t.Errorf("the server did %q, want %q", h.did, want)
	}
	if _, err := k.Keep(t.Context(), "web-01-99"); !errors.Is(err, ErrGone) {
		t.Errorf("one that never was: %v", err)
	}
}

func TestAChangeThatIsTakenBack(t *testing.T) {
	h := newHost(t)
	k := h.keeper()
	g, err := k.Start(t.Context(), change)
	if err != nil {
		t.Fatal(err)
	}
	// Two people decide at once: the server lets one of them.
	var wg sync.WaitGroup
	var keepErr, undoErr error
	wg.Go(func() { _, keepErr = k.Keep(t.Context(), g.ID) })
	wg.Go(func() { _, undoErr = k.Undo(t.Context(), g.ID) })
	wg.Wait()
	final := h.until(k, g.ID, func(g Item) bool { return g.State != StateWaiting })
	if (keepErr == nil) == (undoErr == nil) || (final.State == StateKept) != (keepErr == nil) {
		t.Errorf("keep: %v, undo: %v, then %s", keepErr, undoErr, final.State)
	}

	h.set(func() { h.undoing = 1 })
	if g, err = k.Start(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	var failed *UndoFailedError
	if _, err := k.Undo(t.Context(), g.ID); !errors.As(err, &failed) {
		t.Errorf("an undo that fails: %v", err)
	}
	if now := h.until(k, g.ID, state(StateUndone)); now.Error != "Its undo failed" {
		t.Errorf("%+v", now)
	}
}

// Nobody decided, or somebody did elsewhere: the server knows.
func TestWhatBecameOfAChange(t *testing.T) {
	h := newHost(t)
	h.record("fired-1", time.Hour, time.Minute, core.GuardHostFired)
	h.record("elsewhere-1", time.Second, time.Hour, core.GuardHostConfirmed)
	h.record("reboot-1", time.Hour, time.Minute, core.GuardHostArmed) // its timer is gone
	h.record("reinstalled-1", time.Hour, time.Minute, "")
	h.record("later-1", time.Second, time.Hour, core.GuardHostArmed)
	h.age = 50 * time.Minute
	k := h.keeper()
	h.until(k, "fired-1", state(StateUndone))
	h.until(k, "elsewhere-1", state(StateKept))
	h.until(k, "later-1", func(g Item) bool { return g.State == StateWaiting && time.Until(g.Until) < 11*time.Minute })
	for _, id := range []string{"reboot-1", "reinstalled-1"} {
		if g := h.until(k, id, state(StateUnknown)); !g.Until.Before(time.Now()) {
			t.Errorf("%+v", g)
		}
	}
	if _, err := k.Keep(t.Context(), "fired-1"); !errors.Is(err, ErrUndone) {
		t.Errorf("too late: %v", err)
	}
	// It is on record, so that the next daemon does not ask again.
	if rec, _ := core.NewGuardStore(h.app.ConfigDir).Get("fired-1"); rec.Status != core.GuardReverted {
		t.Errorf("%+v", rec)
	}
	if len(h.did) != 0 {
		t.Errorf("looking did something: %q", h.did)
	}
}

// The list never waits for a server, and a server that comes back is asked.
func TestAServerThatIsAway(t *testing.T) {
	h := newHost(t)
	h.down = true
	h.record("web-01-1", time.Hour, time.Minute, core.GuardHostFired)
	k := h.keeper()
	list, err := k.List()
	if err != nil || len(list) != 1 || list[0].State != StateUnknown {
		t.Fatalf("%+v, %v", list, err)
	}
	if _, err := k.Keep(t.Context(), "web-01-1"); err == nil {
		t.Error("kept without the server")
	}
	var notMade *NotMadeError
	if _, err := k.Start(t.Context(), change); !errors.As(err, &notMade) || notMade.Reason != "No answer" {
		t.Errorf("a change on it: %v", err)
	}
	h.set(func() { h.down = false })
	h.until(k, "web-01-1", state(StateUndone))
	if list, _ := k.List(); len(list) != 1 {
		t.Errorf("a change that was not made is on the list: %+v", list)
	}
}

// While something else saves the records they cannot be read on Windows. That
// must not end the wait for the server.
func TestRecordsThatCannotBeReadForAMoment(t *testing.T) {
	h := newHost(t)
	h.down = true
	h.record("web-01-1", time.Hour, time.Minute, core.GuardHostFired)
	k := h.keeper()
	if _, err := k.List(); err != nil {
		t.Fatal(err)
	}
	records := core.GuardsPath(h.app.ConfigDir)
	good, err := os.ReadFile(records)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range [][]byte{[]byte("{"), good} {
		if err := os.WriteFile(records+".new", content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsx.Replace(records+".new", records); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond) // many looks
	}
	h.set(func() { h.down = false })
	h.until(k, "web-01-1", state(StateUndone))
}

func TestAChangeThatCannotGoBackIsNotMade(t *testing.T) {
	h := newHost(t)
	h.noTimer = true
	k := h.keeper()
	var notMade *NotMadeError
	if _, err := k.Start(t.Context(), change); !errors.As(err, &notMade) {
		t.Errorf("no timer: %v", err)
	}
	went := false
	if item, err := k.Around(t.Context(), change, func(before func(string) error) error {
		if err := before("undo it"); err != nil {
			return err
		}
		went = true
		return nil
	}); !errors.As(err, &notMade) || item != nil || went {
		t.Errorf("it was made all the same: %+v, %v, %t", item, err, went)
	}
	if _, err := k.Start(t.Context(), Request{Server: "win-01", Command: "x", Undo: "y", After: time.Minute}); !errors.Is(err, ErrWindows) {
		t.Errorf("Windows: %v", err)
	}
	if list, _ := k.List(); len(list) != 0 {
		t.Errorf("%+v", list)
	}
}

func TestAChangeAroundSomething(t *testing.T) {
	h := newHost(t)
	k := h.keeper()
	item, err := k.Around(t.Context(), change, func(func(string) error) error { return nil })
	if item != nil || err != nil || len(h.did) != 0 {
		t.Errorf("nothing to change: %+v, %v, %q", item, err, h.did)
	}
	item, err = k.Around(t.Context(), change, func(before func(string) error) error { return before("ufw delete allow 443/tcp") })
	if err != nil || item == nil || item.State != StateWaiting || item.Undo != "ufw delete allow 443/tcp" {
		t.Fatalf("%+v, %v", item, err)
	}
	broken := errors.New("the firewall did not accept it")
	if item, err = k.Around(t.Context(), change, func(before func(string) error) error { return errors.Join(before("undo"), broken) }); item != nil || !errors.Is(err, broken) {
		t.Errorf("a change that fails: %+v, %v", item, err)
	}
	if last := h.did[len(h.did)-1]; last != "revert web-01-2" {
		t.Errorf("it was not taken back at once: %q", h.did)
	}
}

func TestACommandThatFailsIsStillTakenBack(t *testing.T) {
	h := newHost(t)
	h.arming = proto.ExecResult{Stderr: "ERROR: bad rule\nmore\n", ExitCode: 2}
	k := h.keeper()
	g, err := k.Start(t.Context(), change)
	if err != nil || g.State != StateWaiting || g.Error != "It did not end well (exit 2: ERROR: bad rule)" {
		t.Errorf("%+v, %v", g, err)
	}
}

// A connection from before a change says nothing about new ones.
func TestAChangeThatCutsFleetOffIsNotKept(t *testing.T) {
	h := newHost(t)
	if err := h.app.SaveServer(core.ServerRecord{Name: "db-01", Address: "127.0.0.1", Port: 1, User: "cenvero-agent", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	if err := core.NewGuardStore(h.app.ConfigDir).Put(core.GuardRecord{ID: "db-01-1", Server: "db-01", Status: core.GuardPending, RevertAfter: "1h"}); err != nil {
		t.Fatal(err)
	}
	k := h.keeper()
	var cut *UnreachableError
	if _, err := k.Keep(t.Context(), "db-01-1"); !errors.As(err, &cut) {
		t.Errorf("kept: %v", err)
	}
	if rec, _ := core.NewGuardStore(h.app.ConfigDir).Get("db-01-1"); rec.Status != core.GuardPending {
		t.Errorf("%+v", rec)
	}
}
