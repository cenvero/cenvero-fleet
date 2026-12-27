// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package guards

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// States of a change as the apps see it.
const (
	StateWaiting = "waiting" // it goes back unless a person keeps it
	StateKept    = "kept"
	StateUndone  = "undone"
	StateUnknown = "unknown" // the time is over and the server has not said what happened
)

// Item is a change as the apps see it.
type Item struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Server  string `json:"server"`
	State   string `json:"state"`
	Command string `json:"command"`
	Undo    string `json:"undo"`
	// Until is when it goes back, by this machine's clock, and Created when it
	// was made.
	Until   time.Time `json:"until"`
	Created time.Time `json:"created"`
	// Error is what went wrong with it, though it may be in place.
	Error string `json:"error,omitempty"`
}

var (
	// ErrGone: there is no such change.
	ErrGone = errors.New("there is no such change any more")
	// ErrUndone: it went back already.
	ErrUndone = errors.New("too late: the change was taken back already")
	// ErrKept: a person kept it already.
	ErrKept = errors.New("this change was kept, so it is not taken back")
	// ErrWindows: there is no timer for such a server.
	ErrWindows = errors.New("a change on a Windows server cannot go back by itself")
)

// NotMadeError says that nothing was changed, as the server could not promise to
// take it back.
type NotMadeError struct{ Reason, Details string }

func (e *NotMadeError) Error() string { return "the change was not made: " + e.Reason }

// UnreachableError keeps nobody from locking themselves out: a change that cuts
// off new connections is not kept.
type UnreachableError struct {
	Server string
	Err    error
}

func (e *UnreachableError) Error() string {
	return "fleet cannot open a new connection to " + e.Server + " since the change, so it is not kept"
}
func (e *UnreachableError) Unwrap() error { return e.Err }

// UndoFailedError: the undo was run and did not succeed. It is not run again.
type UndoFailedError struct{ Server, Details string }

func (e *UndoFailedError) Error() string {
	return "the undo on " + e.Server + " failed, and it is not tried again; look at the server"
}

// Times are the waiting times, shorter in tests.
type Times struct {
	// Answer is how long a server has to answer.
	Answer time.Duration
	// Settle is how long Start waits to see how the change went.
	Settle time.Duration
	// FirstPause is the time between two attempts to ask a server, at first; it
	// doubles up to MaxPause.
	FirstPause, MaxPause time.Duration
	// Late is how long after its time a change that has not gone back is waited
	// for.
	Late time.Duration
	// GiveUp is how long after its time a server is asked at all.
	GiveUp time.Duration
}

var defaultTimes = Times{Answer: 10 * time.Second, Settle: 10 * time.Second, FirstPause: time.Second, MaxPause: time.Minute,
	Late: 2 * time.Minute, GiveUp: 24 * time.Hour}

// maxListed bounds the changes that are shown.
const maxListed = 100

// Keeper makes changes for the apps and finds out how all of them ended, also
// those of the command line.
type Keeper struct {
	ctx     context.Context
	app     *core.App
	store   *core.GuardStore
	changed func()
	times   Times
	asking  chan struct{} // room for the servers asked at once

	mu      sync.Mutex
	watched map[string]*watch
	wg      sync.WaitGroup
}

// watch is what is known about a change that waits. The keeper's mu guards it.
type watch struct {
	until time.Time // as the server has it, once it was asked
	lost  bool      // it will never say what happened
	wake  chan struct{}
}

// New returns a keeper that works until ctx ends. changed is called when a
// change is made or decided; it must not block.
func New(ctx context.Context, app *core.App, changed func()) *Keeper {
	return newKeeper(ctx, app, changed, defaultTimes)
}

func newKeeper(ctx context.Context, app *core.App, changed func(), times Times) *Keeper {
	return &Keeper{ctx: ctx, app: app, store: core.NewGuardStore(app.ConfigDir), changed: changed, times: times,
		asking: make(chan struct{}, 8), watched: map[string]*watch{}}
}

// Wait returns once nothing goes on any more. The keeper's context has ended.
func (k *Keeper) Wait() { k.wg.Wait() }

// List returns the changes, the newest first, and begins to follow those that
// wait. It asks no server itself.
func (k *Keeper) List() ([]Item, error) {
	records, err := k.store.List()
	if err != nil {
		return nil, err
	}
	// One whose timer never ran changed nothing.
	records = slices.DeleteFunc(records, func(r core.GuardRecord) bool { return r.Status == core.GuardFailed })
	slices.SortStableFunc(records, func(a, b core.GuardRecord) int { return b.CreatedAt.Compare(a.CreatedAt) })
	items := make([]Item, 0, min(len(records), maxListed))
	for i, rec := range records {
		if rec.Status == core.GuardPending {
			k.follow(rec)
		}
		if i < maxListed {
			items = append(items, k.item(rec))
		}
	}
	return items, nil
}

func (k *Keeper) item(rec core.GuardRecord) Item {
	redact := func(text string) string { return core.RedactForAudit(k.app.ConfigDir, text) }
	item := Item{ID: rec.ID, Title: rec.Title, Server: rec.Server, Command: redact(rec.RiskyCmd), Undo: redact(rec.RevertCmd),
		Created: rec.CreatedAt, Until: rec.CreatedAt.Add(rec.After()), Error: rec.Problem}
	k.mu.Lock()
	w, lost := k.watched[rec.ID], false
	if w != nil {
		lost = w.lost
		if !w.until.IsZero() {
			item.Until = w.until
		}
	}
	k.mu.Unlock()
	switch {
	case rec.Status == core.GuardConfirmed:
		item.State = StateKept
	case rec.Status == core.GuardReverted:
		item.State = StateUndone
	case lost || time.Now().After(item.Until):
		item.State = StateUnknown
	default:
		item.State = StateWaiting
	}
	return item
}

// follow finds out how a change ends, unless that is under way.
func (k *Keeper) follow(rec core.GuardRecord) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.watched[rec.ID] != nil || k.ctx.Err() != nil {
		return
	}
	w := &watch{wake: make(chan struct{}, 1)}
	k.watched[rec.ID] = w
	k.wg.Go(func() { k.watch(rec, w) })
}

// decided says that a change was kept or taken back here.
func (k *Keeper) decided(id string) {
	k.mu.Lock()
	if w := k.watched[id]; w != nil {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	k.mu.Unlock()
	k.changed()
}

func (k *Keeper) watch(rec core.GuardRecord, w *watch) {
	until := rec.CreatedAt.Add(rec.After())
	pause := k.times.FirstPause
	for {
		now, ok, err := k.store.Look(rec.ID)
		if err == nil && (!ok || now.Status != core.GuardPending) {
			return
		}
		var state core.GuardHostState
		var age time.Duration
		var aged bool
		if err == nil {
			state, age, aged, err = k.look(rec)
		}
		if k.ctx.Err() != nil {
			return
		}
		if status := afterLook(state); err == nil && status != "" {
			err = k.store.Update(rec.ID, func(r *core.GuardRecord) {
				if r.Status == core.GuardPending { // nobody decided meanwhile
					r.Status = status
				}
			})
			if err == nil {
				k.changed()
				return
			}
		}
		wait := pause
		if err != nil {
			pause = min(pause*2, k.times.MaxPause)
			if time.Since(until) > k.times.GiveUp {
				k.lose(w)
				return
			}
		} else {
			pause = k.times.FirstPause
			if aged {
				until = time.Now().Add(rec.After() - age)
				k.mu.Lock()
				w.until = until
				k.mu.Unlock()
				k.changed()
			}
			// Without a timer (lost in a reboot, or of an older fleet) or a
			// trace on the server nobody will ever know.
			if time.Since(until) > k.times.Late {
				k.lose(w)
				return
			}
		}
		// Shortly after its time the server knows more; before that, asking
		// again helps only when it did not answer.
		if left := time.Until(until); err == nil && left > 0 {
			wait = left + k.times.FirstPause
		}
		select {
		case <-k.ctx.Done():
			return
		case <-w.wake:
		case <-time.After(wait):
		}
	}
}

func (k *Keeper) lose(w *watch) {
	k.mu.Lock()
	w.lost = true
	k.mu.Unlock()
	k.changed()
}

// afterLook is the status of a change whose claim on the server is state.
func afterLook(state core.GuardHostState) core.GuardStatus {
	switch state {
	case core.GuardHostConfirmed:
		return core.GuardConfirmed
	case core.GuardHostFired, core.GuardHostReverted:
		return core.GuardReverted
	case core.GuardHostAborted:
		return core.GuardFailed
	}
	return ""
}

// look asks a server about a change without deciding anything. aged says that
// the server told for how long the timer has been running.
func (k *Keeper) look(rec core.GuardRecord) (state core.GuardHostState, age time.Duration, aged bool, err error) {
	select {
	case k.asking <- struct{}{}:
		defer func() { <-k.asking }()
	case <-k.ctx.Done():
		return "", 0, false, k.ctx.Err()
	}
	command, err := core.BuildGuardStateCommand(rec.ID)
	if err != nil {
		return "", 0, false, err
	}
	ctx, cancel := context.WithTimeout(k.ctx, k.times.Answer)
	defer cancel()
	result, err := k.app.ExecCommandContext(ctx, rec.Server, command)
	if err != nil {
		return "", 0, false, err
	}
	if state = core.ParseGuardHostState(result.Stdout); state == "" {
		return "", 0, false, errors.New("the server did not say what became of the change")
	}
	age, aged = core.ParseGuardAge(result.Stdout)
	return state, age, aged, nil
}

func (k *Keeper) supported(name string) error {
	server, err := k.app.GetServer(name)
	if err != nil {
		return err
	}
	if strings.EqualFold(server.Observed.OS, "windows") {
		return ErrWindows
	}
	return nil
}

// Start makes a change that goes back by itself. It waits a moment to see how
// the change went; one that takes longer goes on, and the list says how it
// ended.
func (k *Keeper) Start(ctx context.Context, req Request) (Item, error) {
	if err := k.supported(req.Server); err != nil {
		return Item{}, err
	}
	rec, err := Prepare(k.app, req)
	if err != nil {
		return Item{}, err
	}
	k.changed()
	made := make(chan error, 1)
	k.wg.Go(func() {
		result, err := Arm(k.ctx, k.app, rec, req.Command)
		made <- k.armed(rec, result, err)
		k.changed()
	})
	select {
	case err := <-made:
		if err != nil {
			return Item{}, err
		}
	case <-time.After(k.times.Settle):
	case <-ctx.Done():
	}
	k.follow(rec)
	if now, ok := k.store.Get(rec.ID); ok {
		rec = now
	}
	return k.item(rec), nil
}

// armed records what the server said to the beginning of a change. The error
// says that nothing was changed.
func (k *Keeper) armed(rec core.GuardRecord, result proto.ExecResult, err error) error {
	fail := func(reason, details string) error {
		_ = k.store.SetStatus(rec.ID, core.GuardFailed)
		return &NotMadeError{Reason: reason, Details: details}
	}
	problem := ""
	method, reported := core.ParseGuardArm(result.Stdout)
	shown := Shown(k.app.ConfigDir, result)
	switch {
	case err != nil && transport.RequestNotSent(err):
		return fail(serverwork.WhyNoAnswer(err.Error()), err.Error())
	case err != nil:
		problem = "The connection was lost while it was made"
	case reported && method == "":
		return fail("the server has nothing that could take it back in time", Message(shown))
	case !reported:
		problem = "The server did not say whether it was made"
	case !succeeded(result):
		first, _, _ := strings.Cut(Message(shown), "\n")
		problem = "It did not end well (" + first + ")"
	}
	if problem != "" {
		_ = k.store.Update(rec.ID, func(r *core.GuardRecord) { r.Problem = problem })
	}
	return nil
}

// Around makes a change that is more than a command: change calls before, right
// before it changes something, with the command that takes that back, and goes
// on only if that returns nil. When the change fails it is taken back at once.
// There is no item when nothing had to be changed.
func (k *Keeper) Around(ctx context.Context, req Request, change func(before func(undo string) error) error) (*Item, error) {
	if err := k.supported(req.Server); err != nil {
		return nil, err
	}
	var rec *core.GuardRecord
	err := change(func(undo string) error {
		req.Undo = undo
		prepared, err := Prepare(k.app, req)
		if err != nil {
			return err
		}
		k.changed()
		result, err := Arm(ctx, k.app, prepared, "true")
		if err := k.armed(prepared, result, err); err != nil {
			return err
		}
		if now, ok := k.store.Get(prepared.ID); ok && now.Problem != "" {
			// The timer may run or not. Its undo changes nothing that is as
			// it was.
			_ = k.store.Update(prepared.ID, func(r *core.GuardRecord) { r.Problem = "The change was not made" })
			k.follow(prepared)
			return &NotMadeError{Reason: "the server did not confirm that it can be taken back", Details: now.Problem}
		}
		rec = &prepared
		return nil
	})
	defer k.changed()
	if rec == nil {
		return nil, err
	}
	k.follow(*rec)
	if err != nil {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), k.times.Answer)
		defer cancel()
		if _, undoErr := k.Undo(undo, rec.ID); undoErr != nil {
			_ = k.store.Update(rec.ID, func(r *core.GuardRecord) { r.Problem = "It did not end well" })
		}
		return nil, err
	}
	item := k.item(*rec)
	return &item, nil
}

// waiting returns the record of a change that can still be decided. over says
// what it came to otherwise.
func (k *Keeper) waiting(id string) (rec core.GuardRecord, over core.GuardStatus, err error) {
	rec, ok := k.store.Get(id)
	if !ok || rec.Status == core.GuardFailed {
		return rec, "", ErrGone
	}
	if rec.Status != core.GuardPending {
		return rec, rec.Status, nil
	}
	return rec, "", nil
}

// settle records what a server answered and returns the item.
func (k *Keeper) settle(rec core.GuardRecord, status core.GuardStatus) (Item, error) {
	if err := k.store.SetStatus(rec.ID, status); err != nil {
		return Item{}, err
	}
	rec.Status = status
	k.decided(rec.ID)
	return k.item(rec), nil
}

// Keep keeps a change. Before that it makes sure that fleet still gets to the
// server: the connection it has may be older than the change.
func (k *Keeper) Keep(ctx context.Context, id string) (Item, error) {
	rec, over, err := k.waiting(id)
	switch {
	case err != nil:
		return Item{}, err
	case over == core.GuardConfirmed:
		return k.item(rec), nil
	case over != "":
		return Item{}, ErrUndone
	}
	if server, err := k.app.GetServer(rec.Server); err == nil && server.Mode == transport.ModeDirect {
		probe, cancel := context.WithTimeout(ctx, k.times.Answer)
		_, err := k.app.ProbeAgent(probe, rec.Server)
		cancel()
		if err != nil {
			return Item{}, &UnreachableError{Server: rec.Server, Err: err}
		}
	}
	result, err := Confirm(ctx, k.app, rec)
	if err != nil {
		return Item{}, err
	}
	status := AfterConfirm(result)
	if status == "" {
		return Item{}, errors.New("the server did not keep the change: " + Message(Shown(k.app.ConfigDir, result)))
	}
	item, err := k.settle(rec, status)
	switch {
	case err != nil:
		return Item{}, err
	case status == core.GuardReverted:
		return Item{}, ErrUndone
	case status == core.GuardFailed:
		return Item{}, ErrGone
	}
	return item, nil
}

// Undo takes a change back now.
func (k *Keeper) Undo(ctx context.Context, id string) (Item, error) {
	rec, over, err := k.waiting(id)
	switch {
	case err != nil:
		return Item{}, err
	case over == core.GuardReverted:
		return k.item(rec), nil
	case over != "":
		return Item{}, ErrKept
	}
	result, err := Revert(ctx, k.app, rec)
	if err != nil {
		return Item{}, err
	}
	shown := Message(Shown(k.app.ConfigDir, result))
	status := AfterRevert(result)
	if status == "" {
		return Item{}, errors.New("the server did not take the change back: " + shown)
	}
	failed := status == core.GuardReverted && core.ParseGuardHostState(result.Stdout) == core.GuardHostReverting && !succeeded(result)
	if failed {
		_ = k.store.Update(rec.ID, func(r *core.GuardRecord) { r.Problem = "Its undo failed" })
	}
	item, err := k.settle(rec, status)
	switch {
	case err != nil:
		return Item{}, err
	case failed:
		return Item{}, &UndoFailedError{Server: rec.Server, Details: shown}
	case status == core.GuardConfirmed:
		return Item{}, ErrKept
	case status == core.GuardFailed:
		return Item{}, ErrGone
	}
	return item, nil
}
