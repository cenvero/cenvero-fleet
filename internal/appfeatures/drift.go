// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/drift"
	"github.com/cenvero/fleet/internal/textdiff"
)

const (
	maxDriftFiles = 100
	// driftLimit is how long the files of one server may take.
	driftLimit = time.Minute
	// maxDiffText bounds the texts that are compared line by line, and maxDiff
	// what is shown of the difference.
	maxDiffText = 1 << 20
	maxDiff     = 256 << 10
	notChecked  = "unknown"
)

// driftFile is what is known about a file. Only what is not shown as JSON has
// its content.
type driftFile struct {
	Path  string `json:"path"`
	State string `json:"state"`
	// Seen is since when it is known to be like this, unless it is unchanged.
	Seen    time.Time `json:"seen,omitzero"`
	Why     string    `json:"why,omitempty"`
	Link    string    `json:"link,omitempty"`
	Changes []string  `json:"changes,omitempty"`
	// Against is the stamp of the baseline it was compared with, and Sum its own.
	Against string `json:"against"`
	Sum     string `json:"sum,omitempty"`
	// SameContent: only what Changes says is different.
	SameContent bool `json:"same_content,omitempty"`

	now *string // the content, of a changed file, until the daemon ends
}

// driftRow is a server with the files that are looked after.
type driftRow struct {
	Server   string       `json:"server"`
	Captured time.Time    `json:"captured,omitzero"`
	Checked  time.Time    `json:"checked,omitzero"`
	Files    []driftShown `json:"files"`
	Error    string       `json:"error,omitempty"`
}

type driftShown struct {
	Path  string    `json:"path"`
	State string    `json:"state"`
	Seen  time.Time `json:"seen,omitzero"`
	Why   string    `json:"why,omitempty"`
	// Link is where the path leads when it is a link, and Changes what is
	// different besides the content, in words.
	Link    string   `json:"link,omitempty"`
	Changes []string `json:"changes,omitempty"`
	// ContentOnly: owner and permissions were not captured.
	ContentOnly bool `json:"content_only,omitempty"`
}

func (f driftFile) shown(contentOnly bool) driftShown {
	return driftShown{Path: f.Path, State: f.State, Seen: f.Seen, Why: f.Why, Link: f.Link, Changes: f.Changes, ContentOnly: contentOnly}
}

type driftAPI struct {
	r      *appapi.Registrar
	s      *shared
	app    *core.App
	store  *core.BaselineStore
	checks *asked[[]driftFile]
	tell   sync.WaitGroup

	mu    sync.Mutex
	known map[string]baselineSummary
	soon  map[string]time.Time // servers with a restored file, which may go back until then
}

// baselineSummary is a baseline without the contents.
type baselineSummary struct {
	stamp    string
	captured time.Time
	entries  map[string]baselineFile
}

type baselineFile struct {
	stamp string
	whole bool // with owner and permissions
}

func driftFeature(s *shared) appapi.Extension {
	var d *driftAPI
	return appapi.Extension{
		Feature: "drift",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			d = &driftAPI{r: r, s: s, app: app, store: core.NewBaselineStore(app.ConfigDir), known: map[string]baselineSummary{}, soon: map[string]time.Time{}}
			d.checks = newAsked(r.Context(), filepath.Join(app.ConfigDir, "data", "drift.json"), d.look, noAnswer(r), func() { r.Notify("drift") })
			d.checks.limit = driftLimit
			r.Watch("drift", core.BaselinesDir(app.ConfigDir))
			r.WatchNames("drift", core.ServersPath(app.ConfigDir))
			r.ShowGlance(d.glance)
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, req *http.Request) {
				if servers, found := serversOf(r, w, req); found {
					d.list(w, servers, ageOf(req))
				}
			})
			r.Handle(http.MethodPost, "/check", func(w http.ResponseWriter, req *http.Request) {
				if servers, found := serversOf(r, w, req); found {
					d.list(w, servers, 0)
				}
			})
			r.Handle(http.MethodGet, "/diff", d.diff)
			r.Handle(http.MethodPost, "/capture", d.capture)
			r.Handle(http.MethodPost, "/accept", d.accept)
			r.Handle(http.MethodPost, "/restore", d.restore)
			return nil
		},
		Close: func() {
			if d != nil {
				d.checks.wait()
				d.tell.Wait()
			}
		},
	}
}

// baseline returns the summary of a server's baseline. It is read again only when
// its file has changed.
func (d *driftAPI) baseline(server string) (baselineSummary, bool) {
	file, err := core.BaselineFile(d.app.ConfigDir, server)
	if err != nil {
		return baselineSummary{}, false
	}
	info, err := os.Stat(file)
	if err != nil {
		return baselineSummary{}, false
	}
	stamp := fmt.Sprint(info.Size(), info.ModTime().UnixNano())
	d.mu.Lock()
	defer d.mu.Unlock()
	if have, ok := d.known[server]; ok && have.stamp == stamp {
		return have, len(have.entries) > 0
	}
	b, _, err := d.store.Get(server)
	if err != nil {
		return baselineSummary{}, false
	}
	sum := baselineSummary{stamp: stamp, entries: map[string]baselineFile{}}
	sum.captured, _ = time.Parse(time.RFC3339, b.CapturedAt)
	for path, entry := range b.Paths {
		sum.entries[path] = baselineFile{entry.Stamp(), entry.Whole()}
	}
	d.known[server] = sum
	return sum, len(sum.entries) > 0
}

// look reads all captured files of a server again.
func (d *driftAPI) look(ctx context.Context, server core.ServerRecord) ([]driftFile, error) {
	b, _, err := d.store.Get(server.Name)
	if err != nil {
		return nil, err
	}
	before, _ := d.checks.look(server.Name)
	files := []driftFile{}
	news := 0
	for _, path := range b.SortedPaths() {
		entry := b.Paths[path]
		now, err := drift.Look(ctx, d.app, server.Name, path, entry)
		if err != nil {
			return nil, err
		}
		file := driftFile{Path: path, State: now.State, Why: d.r.Redact(now.Why), Link: now.Link, Changes: now.Changes, Against: entry.Stamp(), SameContent: now.SameContent}
		if now.State == drift.Changed || now.State == drift.Unchanged {
			file.Sum = now.Stamp()
		}
		if now.State == drift.Changed && now.Followed() && len(now.Content) <= maxDiffText {
			file.now = &now.Content
		}
		if now.State != drift.Unchanged {
			file.Seen = time.Now().UTC()
			i := slices.IndexFunc(before.Value, func(f driftFile) bool {
				return f.Path == path && f.State != drift.Unchanged && f.State != drift.Unknown && f.Against == entry.Stamp()
			})
			if i >= 0 {
				file.Seen = before.Value[i].Seen
			} else if now.State != drift.Unknown {
				news++
			}
		}
		files = append(files, file)
	}
	if news > 0 {
		// As `fleet drift` does, but only once for each change.
		d.tell.Go(func() {
			_ = core.NewNotifyStore(d.app.ConfigDir).Fire(core.NotifyEventDrift, fmt.Sprintf("config drift detected on %q", server.Name))
		})
	}
	return files, nil
}

// row is what is known about a server; ok is false when nothing is looked after
// there. stale says that it was captured anew since it was checked.
func (d *driftAPI) row(server string) (row driftRow, stale, ok bool) {
	b, ok := d.baseline(server)
	if !ok {
		return driftRow{}, false, false
	}
	known, _ := d.checks.look(server)
	row = driftRow{Server: server, Captured: b.captured, Checked: known.AsOf, Files: []driftShown{}, Error: known.Error}
	for path, entry := range b.entries {
		file := driftShown{Path: path, State: notChecked, ContentOnly: !entry.whole}
		if i := slices.IndexFunc(known.Value, func(f driftFile) bool { return f.Path == path && f.Against == entry.stamp }); i >= 0 {
			file = known.Value[i].shown(!entry.whole)
		} else {
			stale = stale || !known.AsOf.IsZero()
		}
		row.Files = append(row.Files, file)
	}
	slices.SortFunc(row.Files, func(a, b driftShown) int { return strings.Compare(a.Path, b.Path) })
	return row, stale, true
}

func (d *driftAPI) list(w http.ResponseWriter, servers []core.ServerRecord, age time.Duration) {
	for _, server := range servers {
		_, stale, ok := d.row(server.Name)
		if !ok {
			continue
		}
		again := age
		d.mu.Lock()
		if until, restored := d.soon[server.Name]; restored {
			again = min(again, 20*time.Second) // it may have gone back
			if time.Now().After(until) {
				delete(d.soon, server.Name)
			}
		}
		d.mu.Unlock()
		if stale && again > 0 {
			again = unlessAsked
		}
		d.checks.refresh([]core.ServerRecord{server}, again)
	}
	asking, rows := d.checks.asking(servers), []driftRow{}
	for _, server := range servers {
		if row, _, ok := d.row(server.Name); ok {
			rows = append(rows, row)
		}
	}
	appapi.WriteJSON(w, map[string]any{"servers": rows, "refreshing": asking})
}

func (d *driftAPI) glance() any {
	servers, err := core.ServerNames(d.app.ConfigDir)
	if err != nil {
		return nil
	}
	out := struct {
		Servers int       `json:"servers"`
		Changed int       `json:"changed"`
		AsOf    time.Time `json:"as_of,omitzero"`
	}{}
	for _, server := range servers {
		row, _, ok := d.row(server)
		if !ok {
			continue
		}
		out.Servers++
		if slices.ContainsFunc(row.Files, func(f driftShown) bool { return f.State == drift.Changed || f.State == drift.Missing }) {
			out.Changed++
		}
		if row.Checked.After(out.AsOf) {
			out.AsOf = row.Checked
		}
	}
	return out
}

// file finds the file a request is about, with its baseline. When there is none
// it answers the request and returns false.
func (d *driftAPI) file(w http.ResponseWriter, name, path string) (server core.ServerRecord, entry core.BaselineEntry, found bool) {
	if server, found = d.r.Server(w, name); !found {
		return server, entry, false
	}
	b, _, err := d.store.Get(server.Name)
	if err != nil {
		d.r.Failed(w, err)
		return server, entry, false
	}
	if entry, found = b.Paths[path]; !found {
		notFound(w, "this file is not looked after")
	}
	return server, entry, found
}

// checkedNow returns what the last check found out about a file, and has it
// looked at again when that is missing.
func (d *driftAPI) checkedNow(ctx context.Context, server core.ServerRecord, path string, entry core.BaselineEntry, content bool) (driftFile, string) {
	find := func() (driftFile, bool) {
		known, _ := d.checks.look(server.Name)
		i := slices.IndexFunc(known.Value, func(f driftFile) bool { return f.Path == path && f.Against == entry.Stamp() })
		if i < 0 {
			return driftFile{}, false
		}
		f := known.Value[i]
		return f, !content || f.State != drift.Changed || f.now != nil || f.SameContent || f.Why != "" || f.Sum == ""
	}
	if f, ok := find(); ok {
		return f, ""
	}
	d.checks.refresh([]core.ServerRecord{server}, unlessAsked)
	d.checks.nextAnswer(ctx, server.Name, askLimit)
	f, _ := find()
	known, _ := d.checks.look(server.Name)
	return f, known.Error
}

func (d *driftAPI) diff(w http.ResponseWriter, req *http.Request) {
	path := req.URL.Query().Get("path")
	server, entry, found := d.file(w, req.URL.Query().Get("server"), path)
	if !found {
		return
	}
	f, problem := d.checkedNow(req.Context(), server, path, entry, true)
	if f.State == "" {
		if problem == "" {
			problem = "The server takes too long to answer"
		}
		appapi.WriteError(w, http.StatusBadGateway, "failed", problem, "")
		return
	}
	out := struct {
		Server string `json:"server"`
		driftShown
		// Diff is a unified diff. Truncated: more has changed than it shows.
		Diff      string `json:"diff,omitempty"`
		Truncated bool   `json:"truncated,omitempty"`
		// Note says why there is no diff, or not all of it.
		Note string `json:"note,omitempty"`
	}{Server: server.Name, driftShown: f.shown(!entry.Whole())}
	switch {
	case f.State != drift.Changed:
	case f.Why != "":
		out.Note = "What the link leads to is not read"
	case f.SameContent:
		out.Note = "The content is as it was"
	case f.now == nil || len(entry.Content) > maxDiffText:
		out.Note = "The file is too large to be shown"
	default:
		// Each text is cleaned as a whole: in a diff, a part of a key would have
		// neither its beginning nor its end, by which it is known.
		before, now := d.r.Redact(entry.Content), d.r.Redact(*f.now)
		out.Diff, out.Truncated = textdiff.UnifiedLimit("captured", "now", before, now, maxDiff)
		switch {
		case before == now && *f.now != entry.Content:
			out.Note = "What has changed is hidden by the rules"
		case before == now:
			out.Note = "The change is in a part that cannot be shown as text"
		}
	}
	appapi.WriteJSON(w, out)
}

// capture sets which files of a server are looked after. Those that are already
// stay as they were captured; the others are read now.
func (d *driftAPI) capture(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server string    `json:"server"`
		Paths  *[]string `json:"paths"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	server, found := d.r.Server(w, body.Server)
	if !found {
		return
	}
	if body.Paths == nil || len(*body.Paths) > maxDriftFiles {
		badRequest(w, fmt.Sprintf("paths must be the list of all files to look after, at most %d", maxDriftFiles))
		return
	}
	if isWindows(server) {
		unsupported(w, "files on Windows servers cannot be looked after yet")
		return
	}
	var paths []string
	for _, p := range *body.Paths {
		if p = strings.TrimSpace(p); !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\n\r") || filepath.ToSlash(filepath.Clean(p)) != p {
			badRequest(w, fmt.Sprintf("%q is not the whole path of a file", p))
			return
		}
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	have, _, err := d.store.Get(server.Name)
	if err != nil {
		d.r.Failed(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), driftLimit)
	defer cancel()
	fresh := map[string]core.BaselineEntry{}
	for _, path := range paths {
		if _, ok := have.Paths[path]; ok {
			continue
		}
		entry, err := drift.Capture(ctx, d.app, server.Name, path)
		var refused *drift.ReadError
		var link *drift.NotFollowedError
		switch {
		case errors.As(err, &refused):
			appapi.WriteError(w, http.StatusBadGateway, "failed", "The server cannot read "+path, d.r.Redact(refused.Error()))
			return
		case errors.As(err, &link):
			appapi.WriteError(w, http.StatusBadGateway, "failed", path+" cannot be looked after", d.r.Redact(link.Error()))
			return
		case err != nil:
			lost(d.r, w, err)
			return
		}
		fresh[path] = entry
	}
	err = d.store.Update(server.Name, func(b *core.Baseline) error {
		for path := range b.Paths {
			if !slices.Contains(paths, path) {
				delete(b.Paths, path)
			}
		}
		for path, entry := range fresh {
			b.Paths[path] = entry
		}
		if len(fresh) > 0 {
			b.CapturedAt = time.Now().UTC().Format(time.RFC3339)
		}
		return nil
	})
	if err != nil {
		d.r.Failed(w, err)
		return
	}
	_ = d.app.Audit("drift.capture", server.Name, fmt.Sprintf("paths=%q", strings.Join(paths, ",")))
	d.changed(server)
	ok(w)
}

// changed has a server looked at again after a change of its baseline.
func (d *driftAPI) changed(server core.ServerRecord) {
	if _, any := d.baseline(server.Name); any {
		d.checks.again(server)
	}
	d.r.Notify("drift")
}

// accept takes a file as it was seen by the last check for its new baseline. One
// that is missing is not looked after any more.
func (d *driftAPI) accept(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server string `json:"server"`
		Path   string `json:"path"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	server, entry, found := d.file(w, body.Server, body.Path)
	if !found {
		return
	}
	seen, problem := d.checkedNow(req.Context(), server, body.Path, entry, false)
	if seen.State == "" {
		appapi.WriteError(w, http.StatusBadGateway, "failed", "The file could not be looked at", problem)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), driftLimit)
	defer cancel()
	now, err := drift.Look(ctx, d.app, server.Name, body.Path, entry)
	if err != nil {
		lost(d.r, w, err)
		return
	}
	if now.State != seen.State || now.State != drift.Missing && now.State != drift.Unknown && now.Stamp() != seen.Sum {
		d.checks.again(server)
		conflict(w, "The file was changed again since you looked at it, so nothing was accepted", "Look at it as it is now.")
		return
	}
	var fresh core.BaselineEntry
	if now.State != drift.Missing {
		if now.State == drift.Unknown {
			conflict(w, "It is not certain which file this is, so nothing was accepted", d.r.Redact(now.Why))
			return
		}
		if fresh, err = now.Entry(); err != nil {
			conflict(w, "This cannot be looked after, so nothing was accepted", d.r.Redact(err.Error()))
			return
		}
	}
	if err := d.store.Update(server.Name, func(b *core.Baseline) error {
		if now.State == drift.Missing {
			delete(b.Paths, body.Path)
		} else {
			b.Paths[body.Path] = fresh
		}
		return nil
	}); err != nil {
		d.r.Failed(w, err)
		return
	}
	_ = d.app.Audit("drift.accept", server.Name, fmt.Sprintf("path=%q state=%s", body.Path, now.State))
	d.changed(server)
	ok(w)
}

// restore writes a file as it was captured. That goes back by itself unless
// somebody keeps it.
func (d *driftAPI) restore(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server  string `json:"server"`
		Path    string `json:"path"`
		Minutes int    `json:"minutes"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	after, valid := goBackAfter(w, body.Minutes)
	if !valid {
		return
	}
	server, entry, found := d.file(w, body.Server, body.Path)
	if !found {
		return
	}
	item, err := drift.Restore(req.Context(), d.app, d.s.guards, server.Name, body.Path, entry, after)
	d.mu.Lock()
	d.soon[server.Name] = time.Now().Add(after + time.Minute)
	d.mu.Unlock()
	d.checks.again(server)
	var byHand *drift.NotRestoredError
	switch {
	case errors.Is(err, drift.ErrPartial), errors.Is(err, drift.ErrUnreadable), errors.As(err, &byHand):
		conflict(w, d.r.Redact(err.Error()), "")
	case err != nil:
		guardFailed(d.r, w, err)
	case item != nil && !entry.Whole():
		appapi.WriteJSON(w, map[string]any{"changed": true, "guard": item,
			"note": "Only its content was captured, so look whether its owner and its permissions are right"})
	default:
		writeChange(w, item)
	}
}
