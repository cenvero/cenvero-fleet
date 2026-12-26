// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/jobs"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
)

const (
	jobPoll = 2 * time.Second
	// jobAnswer is how long a server has to answer about a job.
	jobAnswer = 30 * time.Second
)

// jobInfo is a job as the apps see it: without what its server is asked with.
type jobInfo struct {
	ID         int            `json:"id"`
	Name       string         `json:"name,omitempty"`
	Server     string         `json:"server"`
	Command    string         `json:"command"`
	Task       string         `json:"task,omitempty"` // of the catalogue, when it is one
	Run        string         `json:"run,omitempty"`  // of a playbook, when it is a step of one
	Secrets    []string       `json:"secrets,omitempty"`
	Status     core.JobStatus `json:"status"`
	ExitCode   int            `json:"exit_code"`
	Started    time.Time      `json:"started"`
	Finished   time.Time      `json:"finished,omitzero"`
	LostReason string         `json:"lost_reason,omitempty"`
	StoppedBy  string         `json:"stopped_by,omitempty"`
}

func showJob(r *appapi.Registrar, j core.JobRecord) jobInfo {
	info := jobInfo{ID: j.ID, Name: j.Name, Server: j.Server, Command: r.Redact(j.Command), Task: j.Task, Run: j.Run, Secrets: j.Secrets, Status: j.Status,
		ExitCode: j.ExitCode, Started: j.Started, Finished: j.Finished, LostReason: strings.Replace(j.LostReason, " "+j.Logfile, "", 1), StoppedBy: j.StoppedBy}
	if task, ok := tasks.Find(j.Task); ok {
		info.Name = cmp.Or(j.Name, task.Title)
	}
	return info
}

// watcher asks the servers of running jobs whether they are over, while an app
// shows them. Otherwise the background helper does so, at its own pace.
type watcher struct {
	r     *appapi.Registrar
	store *core.JobStore
	slots chan struct{} // room for the servers asked at once
	first time.Duration // between the first two looks; it grows to maxJobPause

	mu      sync.Mutex
	watched map[int]bool
	shown   time.Time // when an app asked last
	wg      sync.WaitGroup
}

const (
	maxJobPause = 30 * time.Second
	// jobsShown is how long after an app asked for the jobs they are still
	// looked after.
	jobsShown = 10 * time.Minute
)

// look begins to watch the running ones of list.
func (o *watcher) look(list []core.JobRecord) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.shown = time.Now()
	for _, j := range list {
		if j.Status == core.JobRunning && !o.watched[j.ID] && o.r.Context().Err() == nil {
			o.watched[j.ID] = true
			o.wg.Go(func() { o.watch(j.ID) })
		}
	}
}

func (o *watcher) watch(id int) {
	defer func() {
		o.mu.Lock()
		delete(o.watched, id)
		o.mu.Unlock()
	}()
	for pause := o.first; ; pause = min(pause*3/2, maxJobPause) {
		select {
		case <-o.r.Context().Done():
			return
		case <-time.After(pause):
		}
		o.mu.Lock()
		unseen := time.Since(o.shown) > jobsShown
		o.mu.Unlock()
		if unseen {
			return
		}
		select {
		case o.slots <- struct{}{}:
		case <-o.r.Context().Done():
			return
		}
		ctx, cancel := context.WithTimeout(o.r.Context(), askLimit)
		j, err := o.store.Check(jobs.Exec(ctx, o.r.App()), id)
		cancel()
		<-o.slots
		if err == nil && j.Status != core.JobRunning {
			o.r.Notify("jobs")
			return
		}
		if _, gone := o.store.Get(id); gone != nil {
			return
		}
	}
}

func jobsFeature(ensureHelper func(string)) appapi.Extension {
	var o *watcher
	return appapi.Extension{
		Feature: "jobs",
		Register: func(r *appapi.Registrar) error {
			store := r.App().Jobs()
			r.Watch("jobs", core.JobsPath(r.App().ConfigDir))
			o = &watcher{r: r, store: store, slots: make(chan struct{}, askAtOnce), first: jobPoll, watched: map[int]bool{}}
			r.ShowGlance(func() any {
				list, err := store.List()
				if err != nil {
					return nil
				}
				running, failed := 0, 0
				year, month, day := time.Now().Date()
				today := time.Date(year, month, day, 0, 0, 0, 0, time.Local)
				for _, j := range list {
					switch {
					case j.Status == core.JobRunning:
						running++
					case !j.Finished.Before(today) && (j.Status == core.JobLost || j.Status == core.JobDone && j.ExitCode != 0):
						failed++
					}
				}
				return map[string]int{"running": running, "failed_today": failed}
			})
			r.ShowNow(func() (out []appapi.NowItem) {
				list, _ := store.List()
				for _, j := range list {
					if j.Status == core.JobRunning && j.Run == "" { // the run of the playbook is there itself
						info := showJob(r, j)
						title, _, _ := strings.Cut(cmp.Or(info.Name, info.Command), "\n")
						out = append(out, appapi.NowItem{ID: strconv.Itoa(j.ID), Kind: "job", Title: title, Server: j.Server, State: appapi.NowRunning, Started: j.Started})
					}
				}
				return out
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				list, err := store.List() // newest first
				if err != nil {
					r.Failed(w, err)
					return
				}
				o.look(list)
				out := make([]jobInfo, len(list))
				for i, j := range list {
					out[i] = showJob(r, j)
				}
				appapi.WriteJSON(w, map[string]any{"jobs": out})
			})
			r.Handle(http.MethodGet, "/job", func(w http.ResponseWriter, req *http.Request) {
				if j, found := findJob(store, w, req); found {
					o.look([]core.JobRecord{j})
					appapi.WriteJSON(w, map[string]any{"job": showJob(r, j)})
				}
			})
			r.Handle(http.MethodPost, "/start", func(w http.ResponseWriter, req *http.Request) { startJob(r, ensureHelper, w, req) })
			r.Handle(http.MethodGet, "/stream", func(w http.ResponseWriter, req *http.Request) { streamJob(r, store, w, req, jobPoll) })
			r.Handle(http.MethodPost, "/stop", func(w http.ResponseWriter, req *http.Request) {
				j, found := findJob(store, w, req)
				if !found {
					return
				}
				// Once begun, it is recorded whether the app waits or not.
				ctx, cancel := context.WithTimeout(r.Context(), jobAnswer)
				defer cancel()
				j, err := jobs.Stop(ctx, r.App(), j.ID)
				r.Notify("jobs")
				switch {
				case errors.Is(err, jobs.ErrOver), errors.Is(err, jobs.ErrUpdates), errors.Is(err, jobs.ErrUnknownProcess):
					conflict(w, err.Error(), "")
				case err != nil:
					lost(r, w, err)
				default:
					appapi.WriteJSON(w, map[string]any{"job": showJob(r, j)})
				}
			})
			r.Handle(http.MethodPost, "/forget", func(w http.ResponseWriter, req *http.Request) {
				j, found := findJob(store, w, req)
				if !found {
					return
				}
				j, err := store.Remove(j.ID)
				if errors.Is(err, core.ErrJobRunning) {
					conflict(w, "the job is still running", "Stop it first.")
					return
				}
				if err != nil {
					r.Failed(w, err)
					return
				}
				// Its server may be away. What stays there is swept up later.
				go func() {
					ctx, cancel := context.WithTimeout(r.Context(), jobAnswer)
					defer cancel()
					store.DeleteLog(jobs.Exec(ctx, r.App()), j)
				}()
				_ = r.App().Audit("job.forget", j.Server, fmt.Sprintf("id=%d", j.ID))
				r.Notify("jobs")
				ok(w)
			})
			return nil
		},
		Close: func() {
			if o != nil {
				o.wg.Wait()
			}
		},
	}
}

// findJob returns the job of a request. When there is none it answers the
// request and returns false.
func findJob(store *core.JobStore, w http.ResponseWriter, req *http.Request) (core.JobRecord, bool) {
	id, err := strconv.Atoi(req.URL.Query().Get("id"))
	if err != nil {
		badRequest(w, "id must be the number of a job")
		return core.JobRecord{}, false
	}
	j, err := store.Get(id)
	if err != nil {
		notFound(w, "there is no such job any more")
		return core.JobRecord{}, false
	}
	return j, true
}

var secretSpec = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=@(.+)$`)

// storedSecrets reads secrets given as "VAR=@name", as on the command line. When
// one is wrong it answers the request and returns false.
func storedSecrets(r *appapi.Registrar, w http.ResponseWriter, specs []string) ([]jobs.Secret, bool) {
	store := core.NewSecretStore(r.App().ConfigDir)
	var out []jobs.Secret
	for _, spec := range specs {
		m := secretSpec.FindStringSubmatch(spec)
		if m == nil {
			badRequest(w, "a secret is given as VARIABLE=@name of a stored one") // the text may be a value
			return nil, false
		}
		value, err := store.Get(m[2])
		if err != nil {
			badRequest(w, fmt.Sprintf("there is no secret named %q", m[2]))
			return nil, false
		}
		out = append(out, jobs.Secret{Name: m[1], Value: value, Shown: spec})
	}
	return out, true
}

func startJob(r *appapi.Registrar, ensureHelper func(string), w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server    string   `json:"server"`
		Name      string   `json:"name"`
		Command   string   `json:"command"`
		Secrets   []string `json:"secrets"`
		Confirmed bool     `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	switch {
	case strings.TrimSpace(body.Command) == "":
		badRequest(w, "a command is required")
		return
	case len(body.Command) > maxCommandSize || strings.ContainsRune(body.Command, 0):
		badRequest(w, "a command has at most 16 KiB of text")
		return
	case len(body.Name) > maxTitleSize:
		badRequest(w, "a name has at most 200 characters")
		return
	}
	server, found := r.Server(w, body.Server)
	if !found || r.Refused(w, body.Confirmed, body.Command) {
		return
	}
	secrets, valid := storedSecrets(r, w, body.Secrets)
	if !valid {
		return
	}
	shown := body.Command
	for i := len(body.Secrets) - 1; i >= 0; i-- {
		shown = body.Secrets[i] + " " + shown
	}
	launch(r, ensureHelper, w, core.JobSpec{Server: server.Name, Name: body.Name, Command: body.Command, Shown: shown}, secrets)
}

// launch starts a job and answers with it. It goes on when the app does not
// wait for the answer.
func launch(r *appapi.Registrar, ensureHelper func(string), w http.ResponseWriter, spec core.JobSpec, secrets []jobs.Secret) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	j, _, err := jobs.Start(ctx, r.App(), spec, secrets)
	r.Notify("jobs")
	if j.ID != 0 {
		ensureHelper(r.App().ConfigDir)
	}
	switch {
	case errors.Is(err, jobs.ErrWindows):
		unsupported(w, jobs.ErrWindows.Error())
	case err != nil && j.ID != 0:
		appapi.WriteError(w, http.StatusBadGateway, "failed", "The connection was lost, so the job may have started or not", "It is on the list, which says so as soon as the server answers.")
	case err != nil && strings.Contains(err.Error(), "nothing was started"):
		appapi.WriteError(w, http.StatusBadGateway, "failed", "The job could not be started there", r.Redact(err.Error()))
	case err != nil:
		lost(r, w, err)
	default:
		appapi.WriteJSON(w, map[string]any{"job": showJob(r, j)})
	}
}

// streamJob sends the output of a job and, once it is over, the job.
func streamJob(r *appapi.Registrar, store *core.JobStore, w http.ResponseWriter, req *http.Request, poll time.Duration) {
	j, found := findJob(store, w, req)
	if !found {
		return
	}
	from := int64(-1)
	for _, text := range []string{req.URL.Query().Get("after"), req.Header.Get("Last-Event-ID")} {
		if n, err := strconv.ParseInt(text, 10, 64); err == nil && n > from {
			from = n
		}
	}
	policy, err := core.NewRedactStore(r.App().ConfigDir)
	if err != nil {
		appapi.WriteError(w, http.StatusForbidden, "blocked", "the output is not shown, as the rules for what to hide could not be read", r.Redact(err.Error()))
		return
	}
	values, _, err := jobs.LogSecrets(r.App().ConfigDir, j)
	if err != nil {
		appapi.WriteError(w, http.StatusForbidden, "blocked", "the output is not shown, as the secrets to hide in it could not be read", r.Redact(err.Error()))
		return
	}
	mask := jobs.NewMask(policy, values)
	ctx, cancel := context.WithTimeout(req.Context(), appapi.MaxStreamLifetime)
	defer cancel()
	send, ping := appapi.OpenStream(w)
	gone := errors.New("the app is gone")
	first, offline, last, end := true, false, time.Now(), int64(0)
	say := func(text string, after int64) error {
		if text == "" {
			return nil
		}
		last = time.Now()
		if !send("chunk", strconv.FormatInt(after, 10), map[string]any{"text": text, "after": after}) {
			return gone
		}
		return nil
	}
	alive := func() bool {
		if time.Since(last) < appapi.StreamHeartbeat/2 {
			return true
		}
		last = time.Now()
		return ping()
	}
	// Shorter than the app waits for a sign of life.
	exec := func(server, command string) (string, int, error) {
		ctx, cancel := context.WithTimeout(ctx, askLimit)
		defer cancel()
		return jobs.Exec(ctx, r.App())(server, command)
	}
	over, err := jobs.Follow(ctx, store, exec, j.ID, from, poll, func(chunk core.JobLogChunk) error {
		if first && from < 0 && chunk.Start > 0 && !send("skipped", "", map[string]int64{"bytes": chunk.Start}) {
			return gone // the beginning of a long log is left out
		}
		first, offline, end = false, false, chunk.Next
		if err := say(mask.Chunk(chunk), chunk.Next-mask.Held()); err != nil {
			return err
		}
		if !alive() {
			return gone
		}
		return nil
	}, func(err error) bool {
		if !offline {
			offline = true
			last = time.Now()
			return send("offline", "", map[string]string{"message": serverwork.WhyNoAnswer(r.Redact(err.Error()))})
		}
		return alive()
	})
	if err != nil {
		return
	}
	if rest := mask.Rest(); rest != "" && say(rest, end) != nil {
		return
	}
	send("done", "", map[string]any{"job": showJob(r, over)})
}
