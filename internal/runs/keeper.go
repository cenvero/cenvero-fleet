// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// MaxActive bounds the runs one Keeper has going on at a time.
const MaxActive = 8

// ErrBusy: too many runs at once.
var ErrBusy = fmt.Errorf("%d runs are going on already; wait for one to end", MaxActive)

// ErrClosed: the process that would supervise the run is stopping.
var ErrClosed = errors.New("fleet is stopping; run it again when it is back")

// ErrNotStoppable: the run has ended already.
var ErrNotStoppable = errors.New("the run has already ended")

// ConfirmError: the command policy wants the run to be confirmed.
type ConfirmError struct{ Reason string }

func (e *ConfirmError) Error() string { return e.Reason }

// DeniedError: the command policy forbids the run.
type DeniedError struct{ Reason string }

func (e *DeniedError) Error() string { return e.Reason }

// Keeper is what the engines of both kinds of playbooks have in common: the
// runs on disk with their approvals, the ones this process is working on, and
// the folders with playbooks.
type Keeper struct {
	App     *core.App
	Source  string
	Dir     string // <config dir>/data/<kind>
	Runs    Store
	Library Library
	// Stamp, when set, changes whenever a playbook of the library does.
	Stamp func() string
	// audit begins the names of what is written to the audit log.
	audit string

	mu     sync.Mutex
	active map[string]*ActiveRun
	closed bool
}

// NewKeeper returns the keeper of one kind of runs. kind is its folder in
// <config dir>/data, audit the beginning of its audit actions; latest: see Fold.
func NewKeeper(app *core.App, source, kind, audit string, latest bool) *Keeper {
	dir := filepath.Join(app.ConfigDir, "data", kind)
	return &Keeper{App: app, Source: source, Dir: dir, audit: audit, Runs: Store{Dir: filepath.Join(dir, "runs"), Latest: latest},
		Library: Library{Path: filepath.Join(dir, "library.json")}, active: map[string]*ActiveRun{}}
}

// ActiveRun is a run this process supervises.
type ActiveRun struct {
	ID     string
	Log    *EventLog
	keeper *Keeper
	done   chan struct{}
	stop   context.CancelFunc
}

// Cancel stops the run; Wait returns once that is done.
func (a *ActiveRun) Cancel() { a.stop() }

// Wait waits for the run's end.
func (a *ActiveRun) Wait() Run {
	<-a.done
	return a.Log.Current()
}

// Run returns the run as it is now.
func (a *ActiveRun) Run() Run { return a.Log.Current() }

// End says that nothing of the run goes on any more.
func (a *ActiveRun) End() {
	a.stop()
	a.keeper.mu.Lock()
	delete(a.keeper.active, a.ID)
	a.keeper.mu.Unlock()
	close(a.done)
}

// Begin makes room for a run, whose Log the caller sets. It must call End, also
// when starting the run fails. The context ends when the run is to stop, not
// when ctx does.
func (k *Keeper) Begin(ctx context.Context, id string) (*ActiveRun, context.Context, error) {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case k.closed:
		stop()
		return nil, nil, ErrClosed
	case len(k.active) >= MaxActive:
		stop()
		return nil, nil, ErrBusy
	}
	a := &ActiveRun{ID: id, keeper: k, done: make(chan struct{}), stop: stop}
	k.active[id] = a
	return a, ctx, nil
}

// Active counts the runs of this process that are going on.
func (k *Keeper) Active() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.active)
}

// Closing reports whether Close was called.
func (k *Keeper) Closing() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closed
}

// Close stops every run of this process and waits for them. No more can be
// started then.
func (k *Keeper) Close() {
	k.mu.Lock()
	k.closed = true
	active := slices.Collect(maps.Values(k.active))
	k.mu.Unlock()
	for _, run := range active {
		run.stop()
	}
	for _, run := range active {
		<-run.done
	}
}

// Get returns a run, and Detail everything about it.
func (k *Keeper) Get(id string) (Run, error) {
	run, err := k.Runs.Get(id)
	if err != nil {
		return Run{}, err
	}
	if run.State == StateInterrupted {
		k.Forget(id) // its process could not do so any more
	}
	return k.withApproval(run), nil
}

// Detail returns a run with its plays, tasks and results.
func (k *Keeper) Detail(id string) (Detail, error) {
	run, err := k.Get(id)
	if err != nil {
		return Detail{}, err
	}
	events, err := k.Runs.Events(id, 0)
	if err != nil {
		return Detail{}, err
	}
	return Fold(run, events, k.Runs.Latest), nil
}

// List returns up to limit runs, newest first, older than the run before (when
// set) and of one playbook (when set). more: there are others.
func (k *Keeper) List(limit int, before, playbook string) (list []Run, more bool, err error) {
	ids, err := k.Runs.IDs()
	if err != nil {
		return nil, false, err
	}
	list = []Run{}
	for _, id := range ids {
		if before != "" && id >= before {
			continue
		}
		run, err := k.Get(id)
		if err != nil || playbook != "" && run.Playbook != playbook {
			continue // one that is just being made or removed
		}
		if len(list) == limit {
			return list, true, nil
		}
		list = append(list, run)
	}
	return list, false, nil
}

// Follow calls each with the run's events after seq until it has ended.
func (k *Keeper) Follow(ctx context.Context, id string, after int, each func(Event) error, idle func() error) error {
	run, err := k.Get(id)
	if err != nil {
		return err
	}
	if run.State == StateRejected || run.State == StateExpired {
		return each(Event{Seq: after + 1, At: time.Now().UTC(), Type: EventRun, Run: &run})
	}
	return k.Runs.Follow(ctx, id, after, each, idle)
}

// Cancel stops a run, whichever fleet process runs it, or withdraws one that
// waits for approval. It does not wait for the end.
func (k *Keeper) Cancel(id string) (Run, error) {
	run, err := k.Get(id)
	if err != nil {
		return Run{}, err
	}
	switch {
	case Active(run.State):
		_ = k.App.Audit(k.audit+".cancel", run.Name, "run="+id)
		return run, k.Runs.RequestCancel(id)
	case run.State == StateWaiting:
		if err := k.Reject(id); err != nil {
			return Run{}, err
		}
		return k.Get(id)
	}
	return Run{}, ErrNotStoppable
}

// LastRun is a playbook's most recent run.
type LastRun struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Check     bool      `json:"check"`
	CreatedAt time.Time `json:"created_at"`
}

// LastRuns returns the most recent run of each playbook, by its path.
func (k *Keeper) LastRuns() map[string]*LastRun {
	last := map[string]*LastRun{}
	if list, _, err := k.List(KeepRuns, "", ""); err == nil {
		for _, run := range slices.Backward(list) {
			last[run.Playbook] = &LastRun{ID: run.ID, State: run.State, Check: run.Check, CreatedAt: run.CreatedAt}
		}
	}
	return last
}

// --- approval ---

func (k *Keeper) approvals() *core.ApprovalStore { return core.NewApprovalStore(k.App.ConfigDir) }

// Stage records a run that waits for an approval. request puts a copy of what is
// to run into dir, asks for the approval and returns its id; it is given where the
// names of the run's servers lead.
func (k *Keeper) Stage(run Run, request func(run *Run, dir string, store *core.ApprovalStore, targets map[string]string) (string, error)) (_ Run, err error) {
	k.tidy()
	if err := k.roomForOne(); err != nil {
		return Run{}, err
	}
	run.State = StateWaiting
	targets := map[string]string{}
	for _, name := range run.Servers {
		server, err := k.App.GetServer(name)
		if err != nil {
			return Run{}, err
		}
		targets[name] = core.ApprovalTarget(server)
	}
	if err := k.Runs.Create(run.ID); err != nil {
		return Run{}, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(k.Runs.Path(run.ID))
		}
	}()
	dir := k.Runs.Path(run.ID, requestedName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Run{}, err
	}
	if run.ApprovalID, err = request(&run, dir, k.approvals(), targets); err != nil {
		return Run{}, err
	}
	if err := k.Runs.Write(run); err != nil {
		return Run{}, err
	}
	log, err := k.Runs.OpenLog(run, nil)
	if err != nil {
		return Run{}, err
	}
	log.Update(true, func(*Run) {})
	log.Close()
	k.Runs.Prune()
	return run, k.App.Audit(k.audit+".stage", strings.Join(run.Servers, ","), Details(run)+" approval="+run.ApprovalID)
}

// tidy looks at all runs, which removes the copies nobody waits for any more.
func (k *Keeper) tidy() { _, _, _ = k.List(KeepRuns, "", "") }

// withApproval gives a waiting run the state its approval has.
func (k *Keeper) withApproval(run Run) Run {
	if run.State != StateWaiting {
		return run
	}
	approval, err := k.approvals().Get(run.ApprovalID)
	switch {
	case err != nil:
		run.State, run.Error = StateExpired, "its approval request is gone"
	case approval.Status == core.ApprovalRejected:
		run.State = StateRejected
	case approval.Status == core.ApprovalExpired:
		run.State = StateExpired
	case approval.Status == core.ApprovalFailed || approval.Status == core.ApprovalExecuted:
		run.State, run.Error = StateError, approval.Error
	}
	if err == nil && Finished(run.State) {
		k.Forget(run.ID)
	}
	return run
}

// Asked returns what an approval was asked for with, whether or not that is still
// valid.
func (k *Keeper) Asked(run Run) (*core.ApprovalRun, error) {
	approval, err := k.approvals().Get(run.ApprovalID)
	if err != nil {
		return nil, err
	}
	asked := approval.PlaybookRun()
	if asked == nil {
		return nil, errors.New("the request does not say which run it is for")
	}
	return asked, nil
}

// Waiting returns a run that waits for an approval, and what was asked for. It
// fails when that is not valid any more.
func (k *Keeper) Waiting(id string) (Run, *core.ApprovalRun, error) {
	run, err := k.Get(id)
	if err != nil {
		return Run{}, nil, err
	}
	if run.State != StateWaiting {
		return Run{}, nil, fmt.Errorf("the run is %s, not waiting for approval", run.State)
	}
	approval, err := k.approvals().Get(run.ApprovalID)
	if err != nil {
		return Run{}, nil, err
	}
	if err := approval.RunStillValid(core.NewTokenStore(k.App.ConfigDir), k.App.GetServer); err != nil {
		return Run{}, nil, fmt.Errorf("the run cannot be approved any more: %w", err)
	}
	return run, approval.PlaybookRun(), nil
}

// Approve uses up the approval of a waiting run and returns the run as it is
// then. The caller starts it, and calls Outcome when it has ended.
func (k *Keeper) Approve(run Run) (Run, error) {
	approval, err := k.approvals().ApproveBy(run.ApprovalID, k.App.Operator())
	if err != nil {
		return Run{}, err
	}
	_ = k.App.Audit(k.audit+".approve", strings.Join(run.Servers, ","), Details(run)+" approval="+approval.ID)
	run.ApprovedBy = approval.ApprovedBy
	return run, nil
}

// Outcome records with its approval what came of a run. err is why it did not
// start.
func (k *Keeper) Outcome(final Run, err error) {
	code := 0
	if err != nil {
		code = -1
	} else {
		if final.ExitCode != nil {
			code = *final.ExitCode
		}
		if final.State != StateSucceeded {
			text := final.State
			if final.Error != "" {
				text += ": " + final.Error
			}
			err = errors.New(text)
		}
	}
	_, _ = k.approvals().RecordResult(final.ApprovalID, code, err)
}

// Reject refuses a waiting run.
func (k *Keeper) Reject(id string) error {
	run, err := k.Get(id)
	if err != nil {
		return err
	}
	if run.State != StateWaiting {
		return fmt.Errorf("the run is %s, not waiting for approval", run.State)
	}
	if _, err := k.approvals().Reject(run.ApprovalID); err != nil {
		return err
	}
	k.Forget(id)
	return k.App.Audit(k.audit+".reject", strings.Join(run.Servers, ","), Details(run)+" approval="+run.ApprovalID)
}

// Details describes a run for the audit log.
func Details(run Run) string {
	details := fmt.Sprintf("run=%s source=%s playbook=%q", run.ID, run.Source, run.Playbook)
	if run.Digest != "" {
		details += " sha256=" + run.Digest
	} else {
		details += fmt.Sprintf(" sha256=none (%s)", run.DigestNote)
	}
	details += fmt.Sprintf(" check=%t", run.Check)
	if len(run.Options) > 0 {
		details += fmt.Sprintf(" options=%q", strings.Join(run.Options, " "))
	}
	return details
}

// Redactor returns the function that all texts of a run go through: secrets
// are masked, then what the redaction policy names. Without a readable policy
// nothing runs.
func Redactor(configDir string, secrets ...string) (func(string) string, error) {
	policy, err := core.NewRedactStore(configDir)
	if err != nil {
		return nil, fmt.Errorf("refusing to run: the output-redaction policy could not be loaded (fix or remove %s): %w", core.PolicyPath(configDir), err)
	}
	secrets = slices.DeleteFunc(slices.Clone(secrets), func(s string) bool { return len(s) < MinSecret })
	slices.SortStableFunc(secrets, func(a, b string) int { return len(b) - len(a) }) // one may be a part of another
	return func(text string) string {
		for _, secret := range secrets {
			text = strings.ReplaceAll(text, secret, core.RedactPlaceholder)
		}
		return policy.Redact(text)
	}, nil
}

// MinSecret is the length of the shortest secret Redactor masks. A shorter one
// would be found in any text.
const MinSecret = 4

// Changes notices changes that any fleet process made.
type Changes struct {
	keeper  *Keeper
	runs    string
	library time.Time
	stamp   string
	stampAt time.Time // when to look at the folders again
}

// stampEvery is how often the folders are looked at, at most. Large ones are
// looked at so seldom that it takes a fiftieth of the time.
const stampEvery = 2 * time.Second

// Changes returns a watcher that knows the present state.
func (k *Keeper) Changes() *Changes {
	c := &Changes{keeper: k}
	c.Look()
	return c
}

// Look reports what has changed since the last look: whether runs were added,
// removed or got another state, and whether the library is another.
func (c *Changes) Look() (runs, library bool) {
	var state strings.Builder
	if list, _, err := c.keeper.List(20, "", ""); err == nil {
		for _, run := range list {
			state.WriteString(run.ID + run.State + "\n")
		}
	}
	runs = state.String() != c.runs
	c.runs = state.String()
	if modified, ok := c.keeper.Library.modified(); ok {
		library = !modified.Equal(c.library)
		c.library = modified
	}
	if began := time.Now(); c.keeper.Stamp != nil && !began.Before(c.stampAt) {
		if stamp := c.keeper.Stamp(); stamp != c.stamp {
			library, c.stamp = true, stamp
		}
		c.stampAt = time.Now().Add(max(stampEvery, 50*time.Since(began)))
	}
	return runs, library
}
