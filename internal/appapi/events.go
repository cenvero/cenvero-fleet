// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
)

// Topics of change notifications; docs/app-api.md says what to fetch for each.
const (
	topicOverview  = "overview"
	topicInsights  = "insights"
	topicHistory   = "history"
	topicAlerts    = "alerts"
	topicApprovals = "approvals"
	topicExec      = "exec"
	topicTasks     = "tasks"
	topicUpdates   = "updates"
	topicConfig    = "config"
	topicNow       = "now"
	topicGlance    = "glance"
	topicLog       = "log"
)

// follows are the topics that change along with others. Extensions name theirs
// after their feature.
var follows = map[string][]string{
	topicTasks: {topicNow}, topicExec: {topicNow}, topicApprovals: {topicNow}, topicUpdates: {topicNow},
	webui.TopicTransfers: {topicNow, topicGlance}, webui.TopicTerminals: {topicNow, topicGlance},
	"playbooks.runs": {topicNow}, "ansible.runs": {topicNow},
	// Which secrets are used is read from the playbooks.
	"playbooks.library": {"secrets"},
	"tunnels":           {topicNow, topicGlance}, "jobs": {topicNow, topicGlance}, "guards": {topicNow, topicGlance}, "syncs": {topicNow, topicGlance},
	"schedules": {topicGlance}, "health": {topicGlance}, "drift": {topicGlance}, "backups": {topicGlance},
}

const (
	// eventInterval is the shortest time between two notifications.
	eventInterval = 350 * time.Millisecond
	// watchInterval is how often the watched files are looked at while an app
	// is connected.
	watchInterval = 1500 * time.Millisecond
	// maxEventStreams bounds the event streams at once.
	maxEventStreams = 32
	// maxWatchedEntries bounds how many files of a watched folder are looked at.
	maxWatchedEntries = 5000
	// glanceInterval is the shortest time between two notifications of "glance",
	// which stands for a bit of everything.
	glanceInterval = time.Second
)

// events tells connected apps what changed. Changes made in this process are
// reported by those who make them; those of other fleet processes show in the
// files they write, which are looked at while anyone listens.
type events struct {
	ctx context.Context

	mu       sync.Mutex
	rev      uint64
	streams  map[*eventStream]struct{}
	watched  []watchedPath
	watching bool
	// moving, when set, says that something goes on whose progress nobody
	// reports.
	moving func() bool
}

// eventStream collects the topics one client was not told about yet.
type eventStream struct {
	topics map[string]struct{}
	rev    uint64
	wake   chan struct{} // has room for one
	// glanced is when "glance" was last told, and held that it is to be told
	// later.
	glanced time.Time
	held    bool
}

func (s *eventStream) stir() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type watchedPath struct {
	topics []string
	path   string
	names  bool // only which files there are counts
	// said, when set, reads what counts of the files. It is asked only when they
	// have changed, which files then says.
	said  func() uint64
	files uint64
	print uint64
}

// look reports whether anything that counts has changed since the last time.
func (w *watchedPath) look() bool {
	before := w.print
	switch {
	case w.said != nil:
		if files := fingerprint(w.path); files != w.files || files == 0 {
			w.files, w.print = files, w.said()
		}
	case w.names:
		w.print = nameprint(w.path)
	default:
		w.print = fingerprint(w.path)
	}
	return w.print != before
}

func nameprint(path string) uint64 {
	h := fnv.New64a()
	entries, _ := os.ReadDir(path)
	for _, entry := range entries[:min(len(entries), maxWatchedEntries)] {
		if name := entry.Name(); name[0] != '.' {
			fmt.Fprintf(h, "%s\x00", name)
		}
	}
	return h.Sum64()
}

func newEvents(ctx context.Context, configDir string) *events {
	e := &events{ctx: ctx, streams: map[*eventStream]struct{}{}}
	in := func(parts ...string) string { return filepath.Join(append([]string{configDir}, parts...)...) }
	e.watchAll([]string{topicOverview, topicInsights, topicHistory}, in("servers"))
	e.watchAll([]string{topicOverview, topicAlerts, topicInsights}, in("alerts"))
	e.watchAll([]string{topicOverview}, core.TagsPath(configDir))
	e.watchAll([]string{topicApprovals, topicInsights}, core.ApprovalsPath(configDir))
	e.watchAll([]string{topicHistory}, core.JobsPath(configDir))
	e.watchAll([]string{topicHistory, topicLog}, core.AuditLogPath(configDir))
	e.watchAll([]string{topicUpdates, topicInsights}, core.UpdateCachePath(configDir))
	e.watchAll([]string{topicConfig, topicGlance}, core.ConfigPath(configDir))
	e.watchAll([]string{topicGlance}, core.SecretsPath(configDir), core.TokensPath(configDir), core.CmdPolicyPath(configDir), core.PolicyPath(configDir),
		core.NotifyPath(configDir), core.TagsPath(configDir), in("templates"), in("automations"))
	return e
}

func (e *events) watch(topic string, paths ...string) { e.watchAll([]string{topic}, paths...) }

func (e *events) watchNames(topic, folder string) {
	e.add(watchedPath{topics: []string{topic}, path: folder, names: true})
}

func (e *events) add(w watchedPath) {
	w.look()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.watched = append(e.watched, w)
}

func (e *events) watchAll(topics []string, paths ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, path := range paths {
		e.watched = append(e.watched, watchedPath{topics: topics, path: path, print: fingerprint(path)})
	}
}

// notify marks topics as changed for every connected client.
func (e *events) notify(topics ...string) {
	if len(topics) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rev++
	for s := range e.streams {
		for _, topic := range topics {
			s.topics[topic] = struct{}{}
			for _, along := range follows[topic] {
				s.topics[along] = struct{}{}
			}
		}
		s.rev = e.rev
		s.stir()
	}
}

// fingerprint changes when the file at path, or a file in the folder there,
// does. A missing one has a fingerprint too.
func fingerprint(path string) uint64 {
	h := fnv.New64a()
	add := func(info os.FileInfo) {
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00", info.Name(), info.Size(), info.ModTime().UnixNano())
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		add(info)
		return h.Sum64()
	}
	entries, _ := os.ReadDir(path)
	for _, entry := range entries[:min(len(entries), maxWatchedEntries)] {
		if name := entry.Name(); name[0] == '.' {
			continue // a file being written, or a lock
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			add(info)
		}
	}
	return h.Sum64()
}

// startWatching looks at the files as long as a client is connected.
func (e *events) startWatching() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.watching {
		return
	}
	e.watching = true
	go func() {
		tick := time.NewTicker(watchInterval)
		defer tick.Stop()
		for {
			select {
			case <-e.ctx.Done():
				return
			case <-tick.C:
			}
			if !e.look() {
				return
			}
		}
	}()
}

// look compares the watched files with what they were and notifies. It
// returns false once nobody listens any more.
func (e *events) look() bool {
	e.mu.Lock()
	if len(e.streams) == 0 {
		e.watching = false
		e.mu.Unlock()
		return false
	}
	watched := slices.Clone(e.watched)
	e.mu.Unlock()
	if e.moving != nil && e.moving() {
		e.notify(topicNow)
	}

	var changed []string
	for i := range watched {
		if watched[i].look() {
			changed = append(changed, watched[i].topics...)
		}
	}
	e.mu.Lock()
	copy(e.watched, watched) // it only ever grows at the end
	e.mu.Unlock()
	if len(changed) > 0 {
		e.notify(changed...)
	}
	return true
}

func (e *events) join() (*eventStream, uint64, bool) {
	s := &eventStream{topics: map[string]struct{}{}, wake: make(chan struct{}, 1)}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.streams) >= maxEventStreams {
		return nil, 0, false
	}
	e.streams[s] = struct{}{}
	return s, e.rev, true
}

func (e *events) leave(s *eventStream) {
	e.mu.Lock()
	delete(e.streams, s)
	e.mu.Unlock()
}

// take returns what s was not told about yet, sorted.
func (e *events) take(s *eventStream) ([]string, uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	topics := make([]string, 0, len(s.topics))
	_, glance := s.topics[topicGlance]
	early := glanceInterval - time.Since(s.glanced)
	for topic := range s.topics {
		if topic != topicGlance || early <= 0 {
			topics = append(topics, topic)
		}
	}
	clear(s.topics)
	switch {
	case !glance:
	case early <= 0:
		s.glanced, s.held = time.Now(), false
	default:
		s.topics[topicGlance] = struct{}{}
		if !s.held {
			s.held = true
			time.AfterFunc(early, s.stir)
		}
	}
	slices.Sort(topics)
	return topics, s.rev
}

// serve is GET /api/app/events.
func (e *events) serve(w http.ResponseWriter, r *http.Request) {
	stream, rev, ok := e.join()
	if !ok {
		WriteError(w, http.StatusTooManyRequests, "busy", "too many event streams are open", "")
		return
	}
	defer e.leave(stream)
	e.startWatching()
	send, ping := webui.AppSSE(w)
	if !send("ready", "", map[string]uint64{"rev": rev}) {
		return
	}
	heartbeat := time.NewTicker(webui.SSEHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !ping() {
				return
			}
			continue
		case <-stream.wake:
		}
		topics, rev := e.take(stream)
		if len(topics) == 0 {
			continue
		}
		if !send("changed", strconv.FormatUint(rev, 10), map[string]any{"topics": topics, "rev": rev}) {
			return
		}
		// What changes in the meantime goes into the next event.
		select {
		case <-r.Context().Done():
			return
		case <-time.After(eventInterval):
		}
	}
}
