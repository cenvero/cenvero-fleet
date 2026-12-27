// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
)

const (
	askAtOnce = 8                // servers
	askLimit  = 10 * time.Second // for one server
	// askAgain is the age from which an answer is refreshed when somebody looks
	// at it.
	askAgain = 15 * time.Minute
	// unlessAsked asks a server whatever its last answer is, unless it is being asked.
	unlessAsked time.Duration = -1
	// tellEvery is the shortest time between two notifications while many
	// servers answer.
	tellEvery = time.Second
	// firstLook is how long somebody who asks about one server waits for its
	// very first answer.
	firstLook = 2 * time.Second
)

// asked keeps what servers answered to one question. Servers are asked in the
// background, so nobody waits for a slow one.
type asked[T any] struct {
	ctx context.Context
	ask func(ctx context.Context, server core.ServerRecord) (T, error)
	// explain puts an error into words.
	explain func(error) string
	changed func()
	path    string // where the answers are kept; "" for nowhere
	// keep, when set, stores the answers in the place of path. It is called
	// without the lock, once several servers have answered.
	keep  func(rows map[string]answer[T])
	limit time.Duration
	slots chan struct{}

	mu   sync.Mutex
	rows map[string]*answer[T]
	busy int // servers being asked, or about to be
	told time.Time
	wg   sync.WaitGroup
}

// answer is what is known about one server.
type answer[T any] struct {
	// Value is the last answer, and AsOf when it came. Zero: there was none.
	Value T         `json:"value"`
	AsOf  time.Time `json:"as_of,omitzero"`
	// Error is why the server did not answer when it was asked last, which was
	// at Tried.
	Error string    `json:"error,omitempty"`
	Tried time.Time `json:"tried,omitzero"`

	asking bool
	begun  bool          // it was its turn, so the answer may be from before now
	turn   int           // counts what was learned; an answer from before is not used
	stale  bool          // somebody wants to know how it is since then, so it is asked again
	ended  chan struct{} // closed when the server is not being asked any more
}

func newAsked[T any](ctx context.Context, path string, ask func(context.Context, core.ServerRecord) (T, error), explain func(error) string, changed func()) *asked[T] {
	a := &asked[T]{ctx: ctx, ask: ask, explain: explain, changed: changed, path: path, limit: askLimit, slots: make(chan struct{}, askAtOnce), rows: map[string]*answer[T]{}}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &a.rows) != nil { // #nosec G304 -- fixed file beneath the controller data directory
			a.rows = map[string]*answer[T]{} // it is asked for again
		}
		for name, row := range a.rows {
			if row == nil {
				delete(a.rows, name)
			}
		}
	}
	return a
}

func (a *asked[T]) row(server string) *answer[T] {
	row := a.rows[server]
	if row == nil {
		row = &answer[T]{}
		a.rows[server] = row
	}
	return row
}

// refresh asks the servers whose last answer is older than age, in the
// background. With age 0 it is about how they are from now on, because of a change
// or because somebody wants to know: an answer on its way may be from before that,
// so such a server is asked once more.
func (a *asked[T]) refresh(servers []core.ServerRecord, age time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil {
		return
	}
	for _, server := range servers {
		row := a.row(server.Name)
		// A time in the future is from before the clock was set back.
		if old := time.Since(row.Tried); row.asking || old >= 0 && old < age {
			row.stale = row.stale || age == 0 && row.asking && row.begun
			continue
		}
		row.asking, row.begun, row.ended = true, false, make(chan struct{})
		a.busy++
		turn := row.turn
		a.wg.Go(func() { a.askOne(server, row, turn) })
	}
}

func (a *asked[T]) askOne(server core.ServerRecord, row *answer[T], turn int) {
	for {
		var value T
		var err error
		select {
		case a.slots <- struct{}{}:
			a.mu.Lock()
			row.begun = true
			a.mu.Unlock()
			ctx, cancel := context.WithTimeout(a.ctx, a.limit)
			value, err = a.askInTime(ctx, server)
			cancel()
			<-a.slots
		case <-a.ctx.Done():
		}
		a.mu.Lock()
		if row.stale && a.ctx.Err() == nil {
			row.stale, row.begun, turn = false, false, row.turn
			a.mu.Unlock()
			continue
		}
		a.answered(row, turn, value, err)
		return
	}
}

// lastWord is how long an answer that was cut short may take to say why.
const lastWord = 500 * time.Millisecond

// askInTime asks a server within the time of ctx, which goes for looking through
// its answer, too: a server decides what that is.
func (a *asked[T]) askInTime(ctx context.Context, server core.ServerRecord) (T, error) {
	type result struct {
		value T
		err   error
	}
	got := make(chan result, 1)
	a.wg.Go(func() {
		value, err := a.ask(ctx, server)
		got <- result{value, err}
	})
	select {
	case r := <-got:
		return r.value, r.err
	case <-ctx.Done():
	}
	select {
	case r := <-got:
		return r.value, r.err
	case <-time.After(lastWord):
		var none T
		return none, ctx.Err()
	}
}

// answered records an answer and releases mu, which the caller holds.
func (a *asked[T]) answered(row *answer[T], turn int, value T, err error) {
	row.asking = false
	close(row.ended)
	a.busy--
	if a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	if row.turn == turn {
		row.Tried = time.Now().UTC()
		if row.Error = ""; err != nil {
			row.Error = a.explain(err)
		} else {
			row.Value, row.AsOf = value, row.Tried
		}
	}
	last := a.busy == 0
	tell := last || time.Since(a.told) >= tellEvery
	if tell {
		a.told = time.Now()
	}
	if last {
		a.save()
	}
	keep := last && a.keep != nil
	a.mu.Unlock()
	if keep {
		a.keep(a.all())
	}
	if tell {
		a.changed()
	}
}

// again asks a server after a change to it.
func (a *asked[T]) again(server core.ServerRecord) { a.refresh([]core.ServerRecord{server}, 0) }

// learn records what is known without asking, such as after a change.
func (a *asked[T]) learn(server string, value T) {
	a.mu.Lock()
	row := a.row(server)
	row.turn++
	row.Value, row.Error, row.Tried = value, "", time.Now().UTC()
	row.AsOf = row.Tried
	a.save()
	a.mu.Unlock()
	a.changed()
}

// offer records what somebody else found out at that time, unless something newer
// is known.
func (a *asked[T]) offer(server string, value T, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if row := a.row(server); at.After(row.AsOf) && !row.asking {
		row.Value, row.AsOf = value, at
		if at.After(row.Tried) {
			row.Error, row.Tried = "", at
		}
	}
}

// asking says whether any of these servers is being asked. It has to be called
// before what is known is read: an answer that comes in between would otherwise
// be missing from what looks complete.
func (a *asked[T]) asking(servers []core.ServerRecord) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(servers, func(s core.ServerRecord) bool { return a.rows[s.Name] != nil && a.rows[s.Name].asking })
}

// save keeps the answers. It is only for the next start, so a failure is not
// worth a word. The caller holds mu.
func (a *asked[T]) save() {
	if a.path == "" {
		return
	}
	if data, err := json.Marshal(a.rows); err == nil {
		_ = fsx.WritePrivate(a.path, data)
	}
}

// look returns what is known about a server, and whether it is being asked.
func (a *asked[T]) look(server string) (answer[T], bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if row := a.rows[server]; row != nil {
		return *row, row.asking
	}
	return answer[T]{}, false
}

// all returns what is known, by the name of the server, which may be gone.
func (a *asked[T]) all() map[string]answer[T] {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]answer[T], len(a.rows))
	for name, row := range a.rows {
		out[name] = *row
	}
	return out
}

// firstAnswer waits a moment for a server that never answered before.
func (a *asked[T]) firstAnswer(ctx context.Context, server string, patience time.Duration) {
	a.mu.Lock()
	row := a.rows[server]
	if row == nil || !row.asking || !row.Tried.IsZero() {
		a.mu.Unlock()
		return
	}
	ended := row.ended
	a.mu.Unlock()
	select {
	case <-ended:
	case <-ctx.Done():
	case <-time.After(patience):
	}
}

// nextAnswer waits until a server that is being asked has answered.
func (a *asked[T]) nextAnswer(ctx context.Context, server string, patience time.Duration) {
	a.mu.Lock()
	row := a.rows[server]
	if row == nil || !row.asking {
		a.mu.Unlock()
		return
	}
	ended := row.ended
	a.mu.Unlock()
	select {
	case <-ended:
	case <-ctx.Done():
	case <-time.After(patience):
	}
}

// wait returns once no server is asked any more. The context has ended.
func (a *asked[T]) wait() { a.wg.Wait() }
