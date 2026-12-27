// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

const (
	maxHistoryHours      = 30 * 24 // as long as the daemon keeps readings
	maxHistoryBuckets    = 720
	defaultHistoryEvents = 500
	maxHistoryEvents     = 2000

	// maxExactReadings is how many readings a chart may average in full, by
	// estimate. Beyond that a few of each bucket are read instead, at most
	// maxSampledReadings in all.
	maxExactReadings   = 100_000
	maxSampledReadings = 24_000
	maxBucketSamples   = 12
)

type historyServer struct {
	Name   string     `json:"name"`
	CPU    []*float64 `json:"cpu"`
	Memory []*float64 `json:"memory"`
	Disk   []*float64 `json:"disk"`
}

type historyAnswer struct {
	From            time.Time       `json:"from"`
	To              time.Time       `json:"to"`
	BucketSeconds   int             `json:"bucket_seconds"`
	Sampled         bool            `json:"sampled"`
	Servers         []historyServer `json:"servers"`
	Events          []Event         `json:"events"`
	EventsTruncated bool            `json:"events_truncated"`
}

// queryInt reads a number from the query, def when it is missing. It answers
// the request and returns false when it is not between lowest and highest.
func queryInt(w http.ResponseWriter, r *http.Request, name string, def, lowest, highest int) (int, bool) {
	text := r.URL.Query().Get(name)
	if text == "" {
		return def, true
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < lowest || n > highest {
		badRequest(w, fmt.Sprintf("%s must be a number from %d to %d", name, lowest, highest))
		return 0, false
	}
	return n, true
}

func (a *API) handleHistory(w http.ResponseWriter, r *http.Request) {
	hours, ok := queryInt(w, r, "hours", 24, 1, maxHistoryHours)
	if !ok {
		return
	}
	buckets, ok := queryInt(w, r, "buckets", 48, 1, maxHistoryBuckets)
	if !ok {
		return
	}
	limit, ok := queryInt(w, r, "events", defaultHistoryEvents, 0, maxHistoryEvents)
	if !ok {
		return
	}
	var names []string
	only := r.URL.Query().Get("server")
	if only != "" {
		if _, ok := a.findServer(w, only); !ok {
			return
		}
		names = []string{only}
	} else {
		servers, err := a.app.ListServers()
		if err != nil {
			a.failed(w, err)
			return
		}
		for _, server := range servers {
			names = append(names, server.Name)
		}
	}

	// Whole seconds, rounded up so that the buckets reach back far enough.
	width := time.Duration((hours*3600+buckets-1)/buckets) * time.Second
	q := core.MetricBucketQuery{Servers: names, Width: width, Count: buckets, Start: core.AlignedStart(time.Now(), width, buckets)}
	if poll := a.app.MetricsPollInterval(); poll > 0 {
		q.Samples = historySamples(len(names), buckets, int(width/poll))
	}
	readings, err := a.buckets.Read(r.Context(), q)
	if err != nil {
		if r.Context().Err() == nil {
			a.failed(w, err)
		}
		return
	}
	out := historyAnswer{
		From: q.Start, To: q.Start.Add(time.Duration(buckets) * width), BucketSeconds: int(width / time.Second),
		Sampled: q.Samples > 0, Servers: make([]historyServer, 0, len(names)), Events: []Event{},
	}
	for _, name := range names {
		row := historyServer{Name: name, CPU: make([]*float64, buckets), Memory: make([]*float64, buckets), Disk: make([]*float64, buckets)}
		for i, reading := range readings[name] {
			row.CPU[i], row.Memory[i], row.Disk[i] = percentOrNull(reading.CPU), percentOrNull(reading.Memory), percentOrNull(reading.Disk)
		}
		out.Servers = append(out.Servers, row)
	}
	if limit > 0 {
		events, cut, err := a.eventsSince(q.Start, only)
		if err != nil {
			a.failed(w, err)
			return
		}
		if len(events) > limit {
			events, cut = events[len(events)-limit:], true
		}
		out.Events, out.EventsTruncated = append(out.Events, events...), cut
	}
	writeJSON(w, out)
}

// historySamples returns how many readings of a bucket to read, or 0 for all
// of them. perBucket is how many there are when a server was never offline.
func historySamples(servers, buckets, perBucket int) int {
	cells := servers * buckets
	if cells == 0 || cells*perBucket <= maxExactReadings {
		return 0
	}
	samples := min(max(maxSampledReadings/cells, 1), maxBucketSamples)
	if samples >= perBucket {
		return 0
	}
	return samples
}

// percentOrNull rounds to one decimal; no reading is null.
func percentOrNull(v float32) *float64 {
	if v != v {
		return nil
	}
	rounded := math.Round(float64(v)*10) / 10
	return &rounded
}

// eventsSince returns what happened since then, oldest first: from the audit
// log, the background jobs and the open alerts. With server, only what
// concerns it. cut reports that events are missing at the beginning.
func (a *API) eventsSince(since time.Time, server string) (events []Event, cut bool, err error) {
	events, cut, err = a.audit.Since(since)
	if err != nil {
		return nil, false, err
	}
	jobs, err := a.app.Jobs().List()
	if err != nil {
		return nil, false, err
	}
	for _, job := range jobs {
		if job.Started.Before(since) {
			continue
		}
		if task, ok := tasks.Find(job.Task); ok {
			events = append(events, a.taskJobEvent(task, job))
			continue
		}
		if job.Run != "" {
			continue // the run of the playbook is an event
		}
		title := "Started a background job"
		if job.Status == core.JobDone {
			title = fmt.Sprintf("Ran a background job (exit %d)", job.ExitCode)
		} else if job.Status == core.JobLost {
			title = "Lost a background job"
		} else if job.Status == core.JobStopped {
			title = "Stopped a background job"
		}
		events = append(events, Event{At: job.Started.UTC(), Kind: kindExec, Server: job.Server, Title: title, Detail: eventText(a.redactCommand(job.Command)), Ref: "job:" + strconv.Itoa(job.ID)})
	}
	alerts, err := a.app.ListAlerts(server, "")
	if err != nil {
		return nil, false, err
	}
	redact := a.web.RedactPaths(nil)
	for _, alert := range alerts {
		if alert.CreatedAt.Before(since) || alert.Code == core.CollectionFailureAlertCode {
			continue // going offline is an event of its own
		}
		title, detail := alertWords(alert, eventText(redact(alert.Message)))
		events = append(events, Event{At: alert.CreatedAt.UTC(), Kind: kindAlert, Server: alert.Server, Title: title, Detail: detail, Ref: "alert:" + alert.ID})
	}
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
	if server != "" {
		events = slices.DeleteFunc(events, func(e Event) bool { return !e.concerns(server) })
		return events, cut, nil
	}
	return mergeEvents(events), cut, nil
}

// alertWords says what an alert is about without the name of its server, which
// the event has, so that the same on several servers is one event.
func alertWords(alert alerts.Alert, message string) (title, detail string) {
	switch subject := alertSubject(alert); {
	case strings.HasPrefix(alert.Code, "metrics.cpu."):
		title = "The CPU is busy"
	case subject == "memory":
		title = "The memory is nearly full"
	case subject == "disk":
		title = "The disk is nearly full"
	default:
		return strings.TrimSuffix(message, " on "+alert.Server), ""
	}
	return title, plainUsage(message)
}

// taskJobEvent describes a background job that does one of fleet's own tasks.
func (a *API) taskJobEvent(task tasks.Task, job core.JobRecord) Event {
	e := Event{At: job.Started.UTC(), Kind: cmp.Or(taskKinds[task.ID], kindExec), Server: job.Server, Title: "Began to " + strings.ToLower(task.Title[:1]) + task.Title[1:], Task: task.ID, Ref: "job:" + strconv.Itoa(job.ID)}
	if job.Status == core.JobRunning {
		return e
	}
	if !job.Finished.IsZero() {
		e.At = job.Finished.UTC()
	}
	e.Title, e.Detail = task.Done, eventText(a.tasks.installed(job.ID))
	if job.Status != core.JobDone || job.ExitCode != 0 {
		e.Title = task.Failed
	}
	return e
}

// redactCommand applies the output-redaction patterns, as the audit log does,
// to a command that a job record keeps as it was given.
func (a *API) redactCommand(command string) string {
	store, err := core.NewRedactStore(a.app.ConfigDir)
	if err != nil {
		return "" // a policy that cannot be read hides everything
	}
	return store.Redact(command)
}
