// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package runs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// What is kept of runs.
const (
	KeepRuns = 200
	// MaxRunBytes bounds one run's events. Once it is reached, results are kept
	// without their texts, and at twice that nothing more but the outcome is.
	MaxRunBytes = 24 << 20
)

// Store keeps runs in Dir, a folder for each:
//
//	run.json      the Run as it was last
//	events.jsonl  its events, one a line
//	lock          held by the process that runs it
//	cancel        there once somebody asked to stop it
//	answer-N      the answer to its question N
//
// Everything is private to the user (0700 and 0600), and any fleet process can
// read a run while another one is running it.
type Store struct {
	Dir string
	// Latest: see Fold.
	Latest bool
}

// ErrNoRun: there is no run with that id.
var ErrNoRun = errors.New("there is no such run")

var runIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// NewID returns an id that sorts by time.
func NewID(now time.Time) (string, error) {
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return now.UTC().Format("20060102-150405-") + hex.EncodeToString(random[:]), nil
}

func (s Store) Path(id string, name ...string) string {
	return filepath.Join(append([]string{s.Dir, id}, name...)...)
}

// Create makes the folder of a new run.
func (s Store) Create(id string) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return os.Mkdir(s.Path(id), 0o700)
}

func (s Store) Write(run Run) error {
	data, err := json.Marshal(run)
	if err != nil {
		return err
	}
	path := s.Path(run.ID, "run.json")
	tmp, err := os.CreateTemp(s.Path(run.ID), ".run-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return fsx.Replace(tmp.Name(), path)
}

// Get reads a run. One whose process is gone without having finished it is
// interrupted.
func (s Store) Get(id string) (Run, error) {
	if !runIDPattern.MatchString(id) {
		return Run{}, ErrNoRun
	}
	run, err := s.read(id)
	if err != nil || !Active(run.State) || !s.abandoned(id) {
		return run, err
	}
	// It may have ended between the two looks.
	if run, err = s.read(id); err == nil && Active(run.State) {
		run.State, run.CurrentTask, run.Question = StateInterrupted, "", nil
		run.Error = "the fleet process that ran it went away"
	}
	return run, err
}

func (s Store) read(id string) (Run, error) {
	data, err := fsx.ReadFile(s.Path(id, "run.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Run{}, ErrNoRun
	}
	if err != nil {
		return Run{}, err
	}
	var run Run
	if err := json.Unmarshal(data, &run); err != nil {
		return Run{}, fmt.Errorf("run %s: %w", id, err)
	}
	if run.Recap == nil {
		run.Recap = []Recap{}
	}
	return run, nil
}

// Own takes the lock that says that this process runs the run.
func (s Store) Own(id string) (release func(), err error) {
	file, err := os.OpenFile(s.Path(id, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if ok, err := fsx.TryLock(file); err != nil || !ok {
		_ = file.Close()
		return nil, fmt.Errorf("run %s is already running (%v)", id, err)
	}
	return func() { _ = fsx.Unlock(file) }, nil
}

func (s Store) abandoned(id string) bool {
	file, err := os.OpenFile(s.Path(id, "lock"), os.O_RDWR, 0o600)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	ok, err := fsx.TryLockShared(file)
	if err != nil || !ok {
		_ = file.Close()
		return false
	}
	_ = fsx.Unlock(file)
	return true
}

// IDs lists the runs, newest first.
func (s Store) IDs() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if entry.IsDir() && runIDPattern.MatchString(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	slices.Sort(ids)
	slices.Reverse(ids)
	return ids, nil
}

// Prune removes the oldest finished runs beyond KeepRuns.
func (s Store) Prune() {
	ids, err := s.IDs()
	if err != nil {
		return
	}
	for _, id := range ids[min(len(ids), KeepRuns):] {
		if run, err := s.Get(id); err != nil || Finished(run.State) {
			_ = os.RemoveAll(s.Path(id))
		}
	}
}

func (s Store) RequestCancel(id string) error {
	return os.WriteFile(s.Path(id, "cancel"), nil, 0o600)
}

func (s Store) CancelRequested(id string) bool {
	_, err := os.Stat(s.Path(id, "cancel"))
	return err == nil
}

// Answer is a person's answer to a run's Question.
type Answer struct {
	Yes bool   `json:"yes"`
	By  string `json:"by"`
}

func (s Store) answerPath(id string, question int) string {
	return s.Path(id, fmt.Sprintf("answer-%d", question))
}

// ErrNotAsked: the run does not wait for an answer.
var ErrNotAsked = errors.New("the run does not ask anything right now")

// WriteAnswer answers a question of a run. The first answer counts.
func (s Store) WriteAnswer(id string, question int, answer Answer) error {
	data, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(s.answerPath(id, question), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return ErrNotAsked
	}
	if err != nil {
		return err
	}
	_, err = file.Write(data) // half of it is no answer to ReadAnswer
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// ReadAnswer returns the answer to a question, if there is one.
func (s Store) ReadAnswer(id string, question int) (Answer, bool) {
	var answer Answer
	data, err := fsx.ReadFile(s.answerPath(id, question))
	return answer, err == nil && json.Unmarshal(data, &answer) == nil
}

// Events reads the events of a run after seq.
func (s Store) Events(id string, after int) ([]Event, error) {
	reader := eventReader{path: s.Path(id, "events.jsonl"), after: after}
	defer reader.close()
	return reader.next()
}

// eventReader reads a run's events, also while they are being written.
type eventReader struct {
	path  string
	after int
	file  *os.File
	rest  []byte // of a line that is not complete yet
}

func (r *eventReader) close() {
	if r.file != nil {
		_ = r.file.Close()
	}
}

// next returns the events written since the last call.
func (r *eventReader) next() ([]Event, error) {
	if r.file == nil {
		file, err := os.Open(r.path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		r.file = file
	}
	var events []Event
	reader := bufio.NewReaderSize(r.file, 256<<10)
	for {
		line, err := reader.ReadBytes('\n')
		line = append(r.rest, line...)
		r.rest = nil
		if err != nil {
			r.rest = line
			if errors.Is(err, io.EOF) {
				return events, nil
			}
			return events, err
		}
		var event Event
		if json.Unmarshal(line, &event) == nil && event.Seq > r.after {
			events = append(events, event)
		}
	}
}

// Follow calls each with a run's events after seq, in order, until the run has
// ended, ctx ends or each fails. idle is called about every 15 seconds without
// an event.
func (s Store) Follow(ctx context.Context, id string, after int, each func(Event) error, idle func() error) error {
	reader := eventReader{path: s.Path(id, "events.jsonl"), after: after}
	defer reader.close()
	quiet := time.Now()
	for {
		// Looked at before the events are read, so none is missed at the end.
		run, err := s.Get(id)
		if err != nil {
			return err
		}
		events, err := reader.next()
		if err != nil {
			return err
		}
		ended := false
		for _, event := range events {
			if err := each(event); err != nil {
				return err
			}
			reader.after = event.Seq
			quiet = time.Now()
			ended = event.Run != nil && Finished(event.Run.State)
		}
		if ended {
			return nil
		}
		if Finished(run.State) {
			// Its process did not live to write the last events.
			if s.Latest {
				events, err := s.Events(id, 0)
				if err != nil {
					return err
				}
				known := run
				known.State = StateRunning
				detail := Fold(known, events, true)
				for _, r := range detail.open() {
					result := NotFinished(*r)
					reader.after++
					if err := each(Event{Seq: reader.after, At: time.Now().UTC(), Type: EventResult, Result: &result}); err != nil {
						return err
					}
				}
			}
			return each(Event{Seq: reader.after + 1, At: time.Now().UTC(), Type: EventRun, Run: &run})
		}
		if time.Since(quiet) > 15*time.Second {
			if err := idle(); err != nil {
				return err
			}
			quiet = time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// EventLog writes a run's events and keeps its run.json up to date.
type EventLog struct {
	store Store
	// each, when set, is given every event as it happens.
	each func(Event)

	mu      sync.Mutex
	run     Run
	file    *os.File
	seq     int
	size    int
	written time.Time // when run.json was last written
}

func (s Store) OpenLog(run Run, each func(Event)) (*EventLog, error) {
	file, err := os.OpenFile(s.Path(run.ID, "events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	l := &EventLog{store: s, run: run, file: file, each: each}
	// A run that waited for approval has events already.
	if events, err := s.Events(run.ID, 0); err == nil && len(events) > 0 {
		l.seq = events[len(events)-1].Seq
	}
	return l, nil
}

// Add writes one event.
func (l *EventLog) Add(event Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addLocked(event)
}

func (l *EventLog) addLocked(event Event) {
	if l.size > MaxRunBytes && event.Run == nil {
		l.run.Truncated = true
		if event.Output != nil || l.size > 2*MaxRunBytes {
			return
		}
		if event.Result != nil {
			short := *event.Result
			short.Message, short.Stdout, short.Stderr, short.Diff = "", "", "", ""
			event.Result = &short
		}
	}
	l.seq++
	event.Seq = l.seq
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(event) == nil {
		n, _ := l.file.Write(line.Bytes()) // a full disk must not stop the run
		l.size += n
	}
	if l.each != nil {
		l.each(event)
	}
}

// Update changes the run. announce makes it an event as well.
func (l *EventLog) Update(announce bool, change func(*Run)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(&l.run)
	write := func() {
		_ = l.store.Write(l.run)
		l.written = time.Now()
	}
	if !announce {
		if time.Since(l.written) > time.Second {
			write()
		}
		return
	}
	// Whoever hears of a question may answer at once, so it is on disk by then.
	// The end is the other way round: Follow takes a run that has ended without
	// its last event for one whose process died.
	ended := Finished(l.run.State)
	if !ended {
		write()
	}
	copied := l.run
	l.addLocked(Event{Type: EventRun, Run: &copied})
	if ended {
		write()
	}
}

// Current is the run as it is now.
func (l *EventLog) Current() Run {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.run
}

// Close closes the file.
func (l *EventLog) Close() { _ = l.file.Close() }
