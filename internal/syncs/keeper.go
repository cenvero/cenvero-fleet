// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package syncs keeps folders of servers the same as folders of this computer
// while the daemon runs. What is copied and deleted, and what is held back, is
// decided by core.App.SyncDir, which `fleet sync` uses as well.
package syncs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/serverwork"
)

// States of a sync.
const (
	StateWatching = "watching" // both sides are the same, and changes are looked for
	StateCopying  = "copying"
	StateHeld     = "held"   // deletions wait for a person; everything else goes on
	StatePaused   = "paused" // by a person
	StateFailed   = "failed" // Error says why; it is tried again by itself
)

// Item is a sync as it is now.
type Item struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Server string `json:"server"`
	Local  string `json:"local"`
	Remote string `json:"remote"`
	// From is the side that is copied: "local" or "remote". The other one becomes
	// the same.
	From string `json:"from"`
	// NoDelete: what is only on the other side stays there.
	NoDelete bool `json:"no_delete"`
	// Keep: it goes on after a restart of the daemon.
	Keep  bool   `json:"keep"`
	State string `json:"state"`
	// Files is how many files the side has that is copied, once it was read.
	Files *int `json:"files,omitempty"`
	// Progress is from 0 to 1 while it copies.
	Progress *float64 `json:"progress,omitempty"`
	// Last is when something was copied or deleted last.
	Last time.Time `json:"last,omitzero"`
	// Held is how many deletions wait, and HeldWhy why.
	Held    int    `json:"held,omitempty"`
	HeldWhy string `json:"held_why,omitempty"`
	// Skipped counts links and other things that are left alone.
	Skipped int       `json:"skipped,omitempty"`
	Error   string    `json:"error,omitempty"`
	Since   time.Time `json:"since,omitzero"`
}

// Request is what a sync is started with.
type Request struct {
	Name, Server, Local, Remote string
	From                        core.SyncDirection
	NoDelete, Keep              bool
}

const (
	maxSyncs    = 32
	maxErrorLen = 300
	// maxPreview bounds the files a preview names.
	maxPreview = 500
)

var (
	// ErrGone: there is no such sync.
	ErrGone = errors.New("there is no such sync any more")
	// ErrTooMany: no room for one more.
	ErrTooMany = fmt.Errorf("%d folders are kept the same already", maxSyncs)
	// ErrNothingHeld: no deletions wait.
	ErrNothingHeld = errors.New("nothing waits to be deleted there")
	// ErrPaused: it does nothing at the moment.
	ErrPaused = errors.New("it is paused")
)

// BadRequestError says what is wrong with a request.
type BadRequestError struct{ text string }

func (e *BadRequestError) Error() string { return e.text }

// OverlapError refuses a sync that would write into another one.
type OverlapError struct{ Name string }

func (e *OverlapError) Error() string { return "this would write into the folders of " + e.Name }

// Options are what a keeper needs besides the controller.
type Options struct {
	// Local checks a path of this computer and returns the one to use. It is asked
	// each time a sync begins.
	Local func(path string) (string, error)
	// Clean takes out of a text what must not be shown.
	Clean func(string) string
	// Changed is called when a sync changes. It must not block.
	Changed func()
}

// Keeper keeps folders the same until its context ends.
type Keeper struct {
	ctx  context.Context
	app  *core.App
	opts Options
	path string
	// dir is App.SyncDir, and interval how often a folder is looked at.
	dir      func(ctx context.Context, server, local, remote string, opts core.SyncOptions, events func(core.SyncEvent)) error
	interval time.Duration
	maxPause time.Duration

	mu    sync.Mutex
	items []*mirror // oldest first
	wg    sync.WaitGroup
}

// mirror is one sync. The keeper's mu guards it.
type mirror struct {
	Item
	stop func() // nil while it is paused
	turn int    // counts its sessions; what an old one says does not count

	allowed bool // the deletions that are held may be made, once
	// Of the present pass.
	todo, did, problems int
	problem             string
}

// kept is a sync on disk.
type kept struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Server   string `json:"server"`
	Local    string `json:"local"`
	Remote   string `json:"remote"`
	From     string `json:"from"`
	NoDelete bool   `json:"no_delete,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
}

type keptFile struct {
	Syncs []kept `json:"syncs"`
}

// Path is the file with the syncs that go on after a restart.
func Path(configDir string) string { return filepath.Join(configDir, "data", "syncs.json") }

func readKept(path string) ([]kept, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file beneath the controller data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var file keptFile
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return nil, fmt.Errorf("read the folders to keep the same: %w", err)
	}
	return file.Syncs, nil
}

// Wanted reports whether a daemon that starts has something to go on with.
func Wanted(configDir string) bool {
	list, err := readKept(Path(configDir))
	return err == nil && slices.ContainsFunc(list, func(s kept) bool { return !s.Paused })
}

// New returns a keeper and goes on with the syncs that are to be kept.
func New(ctx context.Context, app *core.App, opts Options) (*Keeper, error) {
	return newKeeper(ctx, app, opts, core.DefaultSyncInterval, time.Minute)
}

func newKeeper(ctx context.Context, app *core.App, opts Options, interval, maxPause time.Duration) (*Keeper, error) {
	k := &Keeper{ctx: ctx, app: app, opts: opts, path: Path(app.ConfigDir), dir: app.SyncDir, interval: interval, maxPause: maxPause}
	list, err := readKept(k.path)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, s := range list {
		m := &mirror{Item: Item{ID: s.ID, Name: s.Name, Server: s.Server, Local: s.Local, Remote: s.Remote, From: s.From, NoDelete: s.NoDelete, Keep: true, State: StatePaused}}
		k.items = append(k.items, m)
		if !s.Paused {
			k.begin(m)
		}
	}
	return k, nil
}

// save records those that are to be kept. The caller holds mu.
func (k *Keeper) save() error {
	file := keptFile{Syncs: []kept{}}
	for _, m := range k.items {
		if m.Keep {
			file.Syncs = append(file.Syncs, kept{m.ID, m.Name, m.Server, m.Local, m.Remote, m.From, m.NoDelete, m.stop == nil})
		}
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err == nil {
		err = fsx.WritePrivate(k.path, data)
	}
	if err != nil {
		return fmt.Errorf("the folders to keep the same could not be recorded: %w", err)
	}
	return nil
}

// List returns all syncs, the oldest first.
func (k *Keeper) List() []Item {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]Item, len(k.items))
	for i, m := range k.items {
		out[i] = m.now()
	}
	return out
}

func (m *mirror) now() Item {
	item := m.Item
	if m.State == StateCopying && m.todo > 0 {
		part := min(float64(m.did)/float64(m.todo), 1)
		item.Progress = &part
	}
	return item
}

// Busy counts those a restart of the daemon would do harm to: what is being
// copied, and what does not go on afterwards.
func (k *Keeper) Busy() int {
	n := 0
	for _, item := range k.List() {
		if item.State != StatePaused && (!item.Keep || item.State == StateCopying) {
			n++
		}
	}
	return n
}

// Wait returns once nothing goes on any more. The keeper's context has ended.
func (k *Keeper) Wait() { k.wg.Wait() }

// check completes a request, or says what is wrong with it.
func (k *Keeper) check(req *Request) error {
	server, err := k.app.GetServer(req.Server)
	if err != nil {
		return err
	}
	req.Server, req.Name = server.Name, strings.TrimSpace(req.Name)
	if req.From == "" {
		req.From = core.SyncFromLocal
	}
	style := core.TargetPathStyleForServer(server)
	switch {
	case req.From != core.SyncFromLocal && req.From != core.SyncFromRemote:
		return &BadRequestError{"from must be local or remote"}
	case !style.IsAbs(req.Remote):
		return &BadRequestError{"give the whole path of the folder on the server"}
	case len(req.Name) > 100 || safetext.Terminal(req.Name, false) != req.Name:
		return &BadRequestError{"a name has at most 100 characters, on one line"}
	}
	if err := core.ValidateTargetPath(style, req.Remote); err != nil {
		return &BadRequestError{err.Error()}
	}
	if req.Local, err = k.opts.Local(req.Local); err != nil {
		return err
	}
	if req.Remote = style.Clean(req.Remote); style.Dir(req.Remote) == req.Remote || filepath.Dir(req.Local) == req.Local {
		return &BadRequestError{"a whole disk cannot be kept the same"}
	}
	if req.From == core.SyncFromLocal {
		if info, err := os.Stat(req.Local); err != nil || !info.IsDir() {
			return &BadRequestError{"there is no such folder on this computer"}
		}
	}
	if req.Name == "" {
		req.Name = path.Base(filepath.ToSlash(req.Local))
	}
	return nil
}

// side is a folder at one end of a sync. written says that it is made the same
// as the other end.
type side struct {
	at, path string
	written  bool
}

func sidesOf(server, local, remote string, from string) [2]side {
	key := func(p string) string { return strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/") + "/" }
	local = key(local)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		local = strings.ToLower(local)
	}
	return [2]side{{"", local, from == string(core.SyncFromRemote)}, {server, key(remote), from != string(core.SyncFromRemote)}}
}

// overlap finds a sync whose folders the request would write into, or which
// would write into those of the request. The caller holds mu.
func (k *Keeper) overlap(req Request) error {
	mine := sidesOf(req.Server, req.Local, req.Remote, string(req.From))
	for _, m := range k.items {
		for _, theirs := range sidesOf(m.Server, m.Local, m.Remote, m.From) {
			for _, s := range mine {
				if s.at == theirs.at && (s.written || theirs.written) && (strings.HasPrefix(s.path, theirs.path) || strings.HasPrefix(theirs.path, s.path)) {
					return &OverlapError{Name: m.Name}
				}
			}
		}
	}
	return nil
}

// Start begins a sync.
func (k *Keeper) Start(req Request) (Item, error) {
	if err := k.check(&req); err != nil {
		return Item{}, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ctx.Err() != nil {
		return Item{}, errors.New("the fleet daemon is stopping")
	}
	if len(k.items) >= maxSyncs {
		return Item{}, ErrTooMany
	}
	if err := k.overlap(req); err != nil {
		return Item{}, err
	}
	m := &mirror{Item: Item{ID: strings.ToLower(rand.Text()[:12]), Name: req.Name, Server: req.Server, Local: req.Local, Remote: req.Remote, From: string(req.From), NoDelete: req.NoDelete, Keep: req.Keep}}
	k.items = append(k.items, m)
	k.begin(m)
	if err := k.save(); err != nil {
		m.stop()
		m.turn++
		k.items = k.items[:len(k.items)-1]
		return Item{}, err
	}
	k.opts.Changed()
	return m.now(), nil
}

// begin starts a session. The caller holds mu.
func (k *Keeper) begin(m *mirror) {
	ctx, stop := context.WithCancel(k.ctx)
	m.turn++
	m.stop, m.State, m.Since, m.Error = stop, StateCopying, time.Now().UTC(), ""
	m.allowed, m.todo, m.did, m.problems, m.problem, m.Held, m.HeldWhy, m.Skipped = false, 0, 0, 0, "", 0, "", 0
	turn, item := m.turn, m.Item
	k.wg.Go(func() { k.run(ctx, m, turn, item) })
}

func (k *Keeper) run(ctx context.Context, m *mirror, turn int, item Item) {
	// change does something to the sync, unless its session is over.
	change := func(do func()) {
		k.mu.Lock()
		over := m.turn != turn
		if !over {
			do()
		}
		k.mu.Unlock()
		if !over {
			k.opts.Changed()
		}
	}
	opts := core.SyncOptions{Interval: k.interval, NoDelete: item.NoDelete, From: core.SyncDirection(item.From), MaxErrorWait: k.maxPause,
		AllowHeld: func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			allowed := m.allowed && m.turn == turn
			m.allowed = m.allowed && !allowed
			return allowed
		}}
	mayGoOn := func() error {
		local, err := k.opts.Local(item.Local) // it may lead somewhere else by now
		if err == nil && local != item.Local {
			err = errors.New("the folder on this computer is another one now")
		}
		return err
	}
	opts.BeforeChange = mayGoOn // something of the controller's, such as a backup, may be in it by now
	for pause := k.interval; ; pause = min(pause*2, k.maxPause) {
		err := mayGoOn()
		if err == nil {
			err = k.dir(ctx, item.Server, item.Local, item.Remote, opts, func(e core.SyncEvent) { change(func() { k.heard(m, e) }) })
		}
		if ctx.Err() != nil {
			return
		}
		change(func() { m.State, m.Error = StateFailed, k.words("", err) })
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// heard takes down what a sync says. The caller holds mu.
func (k *Keeper) heard(m *mirror, e core.SyncEvent) {
	switch e.Kind {
	case core.SyncWork:
		m.State, m.todo, m.did = StateCopying, e.Count, 0
	case core.SyncSame:
		m.did++
	case core.SyncCopy:
		m.did++
		m.Last = time.Now().UTC()
	case core.SyncDelete:
		m.Last = time.Now().UTC()
	case core.SyncSkip:
		m.Skipped++
	case core.SyncHeld:
		// A yes was to other deletions than these.
		m.allowed, m.HeldWhy = false, heldWhy(e.Reason)
	case core.SyncError:
		if m.did++; m.problems == 0 {
			m.problem = k.words(e.Path, e.Err)
		}
		m.problems++
	case core.SyncPass:
		if e.Files >= 0 {
			m.Files = &e.Files
		}
		if m.Held = e.Count; m.Held == 0 {
			m.HeldWhy = ""
		}
		switch m.Error = ""; {
		case m.problems > 0:
			m.State, m.Error = StateFailed, m.problem
			if m.problems > 1 {
				m.Error = fmt.Sprintf("%s, and %d more", m.problem, m.problems-1)
			}
		case m.Held > 0:
			m.State = StateHeld
		default:
			m.State = StateWatching
		}
		m.todo, m.did, m.problems, m.problem = 0, 0, 0, ""
	}
}

// heldWhy puts the reason of App.SyncDir into words for people.
func heldWhy(reason string) string {
	switch {
	case strings.Contains(reason, "is empty"):
		return "The folder that is copied is empty"
	case strings.Contains(reason, "half"):
		return "That is more than half of what is there"
	}
	return "That is a lot at once"
}

// words says what went wrong, for people.
func (k *Keeper) words(file string, err error) string {
	if err == nil {
		return "It ended for no reason fleet knows"
	}
	text := k.opts.Clean(err.Error())
	why := serverwork.WhyNoAnswer(text)
	switch {
	case why == serverwork.NoAnswer:
		return why
	case errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(text), "permission denied"):
		if why = "Fleet may not read or write there"; file != "" {
			why = "Fleet may not read or write " + file
		}
		return why
	case file != "":
		text = file + ": " + text
	}
	if len(text) > maxErrorLen {
		text = strings.ToValidUTF8(text[:maxErrorLen], "") + "…"
	}
	return text
}

// find returns a sync. The caller holds mu.
func (k *Keeper) find(id string) (*mirror, error) {
	i := slices.IndexFunc(k.items, func(m *mirror) bool { return m.ID == id })
	if i < 0 {
		return nil, ErrGone
	}
	return k.items[i], nil
}

// change does something to one sync and records it.
func (k *Keeper) change(id string, do func(m *mirror) error) (Item, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.find(id)
	if err == nil && k.ctx.Err() != nil {
		err = errors.New("the fleet daemon is stopping")
	}
	if err == nil {
		err = do(m)
	}
	if err != nil {
		return Item{}, err
	}
	if m.Keep {
		err = k.save()
	}
	k.opts.Changed()
	return m.now(), err
}

func (m *mirror) end() {
	if m.stop != nil {
		m.stop()
		m.stop = nil
		m.turn++
	}
	m.State, m.Error, m.Held, m.HeldWhy, m.Since = StatePaused, "", 0, "", time.Time{}
}

// Pause stops a sync until Resume.
func (k *Keeper) Pause(id string) (Item, error) {
	return k.change(id, func(m *mirror) error { m.end(); return nil })
}

// Resume goes on with one that was paused.
func (k *Keeper) Resume(id string) (Item, error) {
	return k.change(id, func(m *mirror) error {
		if m.stop == nil {
			k.begin(m)
		}
		return nil
	})
}

// Stop ends a sync for good. The files stay as they are.
func (k *Keeper) Stop(id string) error {
	_, err := k.change(id, func(m *mirror) error {
		m.end()
		k.items = slices.DeleteFunc(k.items, func(other *mirror) bool { return other == m })
		return nil
	})
	return err
}

// Allow lets the deletions through that are held now.
func (k *Keeper) Allow(id string) (Item, error) {
	return k.change(id, func(m *mirror) error {
		switch {
		case m.stop == nil:
			return ErrPaused
		case m.Held == 0:
			return ErrNothingHeld
		}
		m.allowed = true
		_ = k.app.Audit("file.sync.allow", m.Server, fmt.Sprintf("deletions=%d local=%s remote=%s from=%s", m.Held, m.Local, m.Remote, m.From))
		return nil
	})
}

// PreviewFile is what would happen to a file.
type PreviewFile struct {
	Path   string `json:"path"`
	Action string `json:"action"` // copy or delete
	Bytes  int64  `json:"bytes,omitempty"`
}

// Preview is what a sync would do at first.
type Preview struct {
	Copy   int           `json:"copy"`
	Bytes  int64         `json:"bytes"` // of what is copied
	Delete int           `json:"delete"`
	Files  []PreviewFile `json:"files"`
	// More says that not all files are listed.
	More bool `json:"more"`
	// Held says why the deletions would wait for a yes.
	Held string `json:"held,omitempty"`
	// Skipped counts links and other things that are left alone.
	Skipped int `json:"skipped,omitempty"`
}

// Preview finds out what a sync would do, and changes nothing. The deletions
// come first.
func (k *Keeper) Preview(ctx context.Context, req Request) (Preview, error) {
	if err := k.check(&req); err != nil {
		return Preview{}, err
	}
	k.mu.Lock()
	err := k.overlap(req)
	k.mu.Unlock()
	if err != nil {
		return Preview{}, err
	}
	var copies, deletes []PreviewFile
	out := Preview{}
	ended := make(chan error, 1)
	k.wg.Go(func() {
		ended <- k.dir(ctx, req.Server, req.Local, req.Remote, core.SyncOptions{NoDelete: req.NoDelete, From: req.From, DryRun: true}, func(e core.SyncEvent) {
			switch e.Kind {
			case core.SyncCopy:
				out.Copy++
				if out.Bytes += e.Bytes; len(copies) < maxPreview {
					copies = append(copies, PreviewFile{e.Path, "copy", e.Bytes})
				}
			case core.SyncDelete:
				if out.Delete++; len(deletes) < maxPreview {
					deletes = append(deletes, PreviewFile{e.Path, "delete", 0})
				}
			case core.SyncHeld:
				out.Held = heldWhy(e.Reason)
			case core.SyncSkip:
				out.Skipped++
			}
		})
	})
	select {
	case err := <-ended:
		if ctx.Err() != nil {
			return Preview{}, ctx.Err()
		}
		if err != nil {
			return Preview{}, err
		}
	case <-ctx.Done(): // what still goes on writes to variables nobody reads
		return Preview{}, ctx.Err()
	}
	out.Files = append(append([]PreviewFile{}, deletes...), copies...)
	out.Files = out.Files[:min(len(out.Files), maxPreview)]
	out.More = len(out.Files) < out.Copy+out.Delete
	return out, nil
}
