// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/schedules"
	"github.com/cenvero/fleet/internal/serverwork"
)

const (
	nextTimes = 3
	// scheduleLimit is how long a change on one server may take.
	scheduleLimit = 30 * time.Second
)

// schedule is an entry as the apps see it.
type schedule struct {
	Server   string `json:"server"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Words    string `json:"words,omitempty"`
	// Next are the next times, as the clocks of the server will show them.
	Next    []time.Time `json:"next"`
	Zone    string      `json:"zone,omitempty"`
	Managed bool        `json:"managed"`
	Error   string      `json:"error,omitempty"`
}

// askedServer is how a server answered, and when.
type askedServer struct {
	Server string    `json:"server"`
	AsOf   time.Time `json:"as_of,omitzero"`
	Error  string    `json:"error,omitempty"`
}

type scheduleAPI struct {
	r            *appapi.Registrar
	ensureHelper func(string)
	tables       *asked[schedules.Table]
}

func schedulesFeature(ensureHelper func(string)) appapi.Extension {
	var a *scheduleAPI
	return appapi.Extension{
		Feature: "schedules",
		Register: func(r *appapi.Registrar) error {
			a = &scheduleAPI{r: r, ensureHelper: ensureHelper}
			a.tables = newAsked(r.Context(), filepath.Join(r.App().ConfigDir, "data", "schedules.json"), a.ask, a.explain, func() { r.Notify("schedules") })
			r.ShowGlance(a.glance)
			r.Handle(http.MethodGet, "/list", a.list)
			r.Handle(http.MethodGet, "/preview", a.preview)
			r.Handle(http.MethodPost, "/save", a.save)
			r.Handle(http.MethodPost, "/remove", a.remove)
			r.Handle(http.MethodPost, "/run", a.run)
			return nil
		},
		Close: func() {
			if a != nil && a.tables != nil {
				a.tables.wait()
			}
		},
	}
}

var errNoWindowsSchedules = errors.New("schedules are not available on Windows servers yet")

func (a *scheduleAPI) ask(ctx context.Context, server core.ServerRecord) (schedules.Table, error) {
	if strings.EqualFold(server.Observed.OS, "windows") {
		return schedules.Table{}, errNoWindowsSchedules
	}
	return schedules.Ask(ctx, a.r.App(), server.Name)
}

// explain puts into words why the schedules of a server are not known.
func (a *scheduleAPI) explain(err error) string {
	switch {
	case errors.Is(err, errNoWindowsSchedules):
		return "Not available on Windows servers yet"
	case errors.Is(err, schedules.ErrNoCron):
		return "It has no cron, which runs schedules"
	case errors.Is(err, schedules.ErrTooLong):
		return "Its list of schedules is larger than Fleet looks through"
	case strings.Contains(err.Error(), "read crontab on"):
		return "Fleet's agent may not read the schedules there"
	}
	return serverwork.WhyNoAnswer(a.r.Redact(err.Error()))
}

// describe completes the entries of a server with words and times.
func describe(server string, table schedules.Table, now time.Time, times int) []schedule {
	out := make([]schedule, 0, len(table.Entries))
	for _, e := range table.Entries {
		s := schedule{Server: server, Name: e.Name, Schedule: e.Schedule, Command: e.Command, Managed: e.Managed, Zone: e.Zone, Next: []time.Time{}}
		if s.Zone == "" {
			s.Zone = table.Zone
		}
		if parsed, err := schedules.Parse(e.Schedule); err != nil {
			s.Error = "This schedule cannot be read: " + err.Error()
		} else {
			s.Words, s.Next = parsed.Words(), parsed.Next(now.In(table.Location(e)), times)
		}
		out = append(out, s)
	}
	return out
}

func (a *scheduleAPI) list(w http.ResponseWriter, req *http.Request) {
	servers, err := a.r.App().ListServers()
	if err != nil {
		a.r.Failed(w, err)
		return
	}
	if name := req.URL.Query().Get("server"); name != "" {
		server, found := a.r.Server(w, name)
		if !found {
			return
		}
		servers = []core.ServerRecord{server}
	}
	age := askAgain
	if req.URL.Query().Get("refresh") == "1" {
		age = 0
	}
	a.tables.refresh(servers, age)
	out := struct {
		Schedules  []schedule    `json:"schedules"`
		Servers    []askedServer `json:"servers"`
		Refreshing bool          `json:"refreshing"`
	}{Schedules: []schedule{}, Servers: []askedServer{}}
	now := time.Now()
	for _, server := range servers {
		known, asking := a.tables.look(server.Name)
		out.Refreshing = out.Refreshing || asking
		if !known.Tried.IsZero() {
			out.Servers = append(out.Servers, askedServer{Server: server.Name, AsOf: known.AsOf, Error: known.Error})
		}
		out.Schedules = append(out.Schedules, describe(server.Name, known.Value, now, nextTimes)...)
	}
	appapi.WriteJSON(w, out)
}

func (a *scheduleAPI) glance() any {
	type next struct {
		Name   string    `json:"name"`
		Server string    `json:"server"`
		At     time.Time `json:"at"`
	}
	out := struct {
		Total   int       `json:"total"`
		Servers int       `json:"servers"` // that have any
		AsOf    time.Time `json:"as_of"`   // of the oldest answer
		Next    *next     `json:"next,omitempty"`
	}{}
	now := time.Now()
	for server, known := range a.tables.all() {
		if known.AsOf.IsZero() || a.r.App().ServerRemoved(server) {
			continue
		}
		if out.AsOf.IsZero() || known.AsOf.Before(out.AsOf) {
			out.AsOf = known.AsOf
		}
		if len(known.Value.Entries) > 0 {
			out.Servers++
		}
		for _, s := range describe(server, known.Value, now, 1) {
			out.Total++
			if len(s.Next) == 0 {
				continue
			}
			// Of two at the same time always the same one.
			first := out.Next
			if first == nil || cmp.Or(s.Next[0].Compare(first.At), strings.Compare(s.Server+"/"+s.Name, first.Server+"/"+first.Name)) < 0 {
				out.Next = &next{Name: s.Name, Server: s.Server, At: s.Next[0]}
			}
		}
	}
	if out.AsOf.IsZero() {
		return nil // no server was asked yet
	}
	return out
}

func (a *scheduleAPI) preview(w http.ResponseWriter, req *http.Request) {
	text := req.URL.Query().Get("schedule")
	parsed, err := checkSchedule(text)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var table schedules.Table
	location := time.Local
	if name := req.URL.Query().Get("server"); name != "" {
		known, _ := a.tables.look(name)
		if table = known.Value; !known.AsOf.IsZero() {
			location = table.Location(schedules.Entry{})
		}
	}
	next := parsed.Next(time.Now().In(location), nextTimes)
	if len(next) == 0 {
		badRequest(w, "this day never comes")
		return
	}
	appapi.WriteJSON(w, struct {
		Schedule string      `json:"schedule"`
		Words    string      `json:"words,omitempty"`
		Next     []time.Time `json:"next"`
		Zone     string      `json:"zone,omitempty"`
	}{strings.TrimSpace(text), parsed.Words(), next, table.Zone})
}

// checkSchedule is what a schedule has to pass that somebody typed.
func checkSchedule(text string) (schedules.Times, error) {
	parsed, err := schedules.Parse(text)
	if err != nil {
		return parsed, err
	}
	return parsed, core.ValidateCronSchedule(text)
}

// previous reads what the app took a schedule for: absent says nothing, null that
// there is none of that name.
func previous(raw json.RawMessage) (*schedules.Previous, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return &schedules.Previous{}, nil
	}
	var job core.CronJob
	if err := json.Unmarshal(raw, &job); err != nil || job.Name == "" {
		return nil, errors.New("previous must be the schedule as it was read, or null")
	}
	return &schedules.Previous{Job: &job}, nil
}

func (a *scheduleAPI) save(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server    string          `json:"server"`
		Servers   []string        `json:"servers"`
		Group     string          `json:"group"`
		Name      string          `json:"name"`
		Schedule  string          `json:"schedule"`
		Command   string          `json:"command"`
		Previous  json.RawMessage `json:"previous"`
		Confirmed bool            `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	job := core.CronJob{Name: strings.TrimSpace(body.Name), Schedule: strings.TrimSpace(body.Schedule), Command: strings.TrimSpace(body.Command)}
	parsed, err := checkSchedule(job.Schedule)
	before, errPrevious := previous(body.Previous)
	switch err = errors.Join(core.ValidateCronName(job.Name), core.ValidateCronCommand(job.Command), err, errPrevious); {
	case err != nil:
		badRequest(w, strings.Split(err.Error(), "\n")[0])
		return
	case len(job.Command) > maxCommandSize:
		badRequest(w, "a command has at most 16 KiB of text")
		return
	case len(parsed.Next(time.Now(), 1)) == 0:
		badRequest(w, "this day never comes")
		return
	}
	if body.Server != "" {
		body.Servers = append(body.Servers, body.Server)
	}
	servers, found := a.r.Targets(w, body.Servers, body.Group)
	if !found || a.r.Refused(w, body.Confirmed, job.Command, "crontab -") {
		return
	}
	policy := a.r.Policy(body.Confirmed)
	a.change(w, servers, "saved", func(ctx context.Context, server string) (string, error) {
		return schedules.Save(ctx, a.r.App(), policy, server, job, before)
	})
}

func (a *scheduleAPI) remove(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server    string          `json:"server"`
		Name      string          `json:"name"`
		Previous  json.RawMessage `json:"previous"`
		Confirmed bool            `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	before, err := previous(body.Previous)
	if err = errors.Join(core.ValidateCronName(body.Name), err); err != nil {
		badRequest(w, strings.Split(err.Error(), "\n")[0])
		return
	}
	server, found := a.r.Server(w, body.Server)
	if !found {
		return
	}
	policy := a.r.Policy(body.Confirmed)
	a.change(w, []string{server.Name}, "removed", func(ctx context.Context, server string) (string, error) {
		return schedules.Remove(ctx, a.r.App(), policy, server, body.Name, before)
	})
}

// change changes the crontabs of servers side by side, and answers with an error
// when that failed on any.
func (a *scheduleAPI) change(w http.ResponseWriter, servers []string, done string, change func(ctx context.Context, server string) (string, error)) {
	var mu sync.Mutex
	failed := map[string]error{}
	core.ForEachLimit(len(servers), askAtOnce, func(i int) {
		server := servers[i]
		// It goes on when the app does not wait for the answer.
		ctx, cancel := context.WithTimeout(a.r.Context(), scheduleLimit)
		defer cancel()
		record, err := a.r.App().GetServer(server)
		if err == nil && strings.EqualFold(record.Observed.OS, "windows") {
			err = errNoWindowsSchedules
		}
		crontab := ""
		if err == nil {
			crontab, err = change(ctx, server)
		}
		if err != nil {
			mu.Lock()
			failed[server] = err
			mu.Unlock()
			if record.Name != "" && !errors.Is(err, errNoWindowsSchedules) {
				a.tables.again(record) // what is there now is not certain
			}
			return
		}
		if known, _ := a.tables.look(server); !known.AsOf.IsZero() {
			table := known.Value // its time zone stays
			if table.Entries, err = schedules.Entries(crontab); err == nil {
				a.tables.learn(server, table)
				return
			}
		}
		a.tables.again(record)
	})
	a.r.Notify("schedules")
	if len(failed) == 0 {
		ok(w)
		return
	}
	if len(servers) == 1 {
		a.failed(w, failed[servers[0]])
		return
	}
	// One sentence for each reason.
	reasons := map[string][]string{}
	changed := true // all of them because the schedule was another one
	for _, server := range servers {
		err := failed[server]
		if err == nil {
			continue
		}
		changed = changed && (errors.Is(err, schedules.ErrChanged) || errors.Is(err, schedules.ErrExists))
		why := a.why(err)
		reasons[why] = append(reasons[why], server)
	}
	parts := make([]string, 0, len(reasons))
	for why, names := range reasons {
		if len(names) > 5 {
			names = append(names[:5:5], fmt.Sprintf("%d more", len(names)-5))
		}
		parts = append(parts, strings.Join(names, ", ")+" ("+why+")")
	}
	slices.Sort(parts)
	message := fmt.Sprintf("%s on %d of %d servers. Not on %s", strings.ToUpper(done[:1])+done[1:], len(servers)-len(failed), len(servers), strings.Join(parts, "; "))
	if changed {
		conflict(w, message, "")
		return
	}
	appapi.WriteError(w, http.StatusBadGateway, "failed", message, "")
}

// why is a few words for an error on one of several servers.
func (a *scheduleAPI) why(err error) string {
	var refusal *appapi.PolicyError
	switch {
	case errors.Is(err, schedules.ErrChanged), errors.Is(err, schedules.ErrCrontabChanged):
		return "it was changed there meanwhile"
	case errors.Is(err, schedules.ErrExists):
		return "there is one of that name already"
	case errors.As(err, &refusal):
		return "the command policy does not allow it"
	}
	return a.explain(err)
}

func (a *scheduleAPI) failed(w http.ResponseWriter, err error) {
	var refusal *appapi.PolicyError
	switch {
	case errors.As(err, &refusal):
		a.r.Failed(w, refusal)
	case errors.Is(err, schedules.ErrChanged), errors.Is(err, schedules.ErrCrontabChanged):
		conflict(w, "The schedule was changed on the server meanwhile, so nothing was written", "Look at it as it is now.")
	case errors.Is(err, schedules.ErrExists):
		appapi.WriteError(w, http.StatusConflict, "exists", err.Error(), "")
	case errors.Is(err, schedules.ErrGone):
		notFound(w, "there is no such schedule any more")
	case errors.Is(err, errNoWindowsSchedules):
		unsupported(w, err.Error())
	case errors.Is(err, schedules.ErrNoCron):
		conflict(w, "The server has no cron, which runs schedules", "Install the package cron or cronie there.")
	default:
		lost(a.r, w, err)
	}
}

// run runs the command of a schedule now, as a background job.
func (a *scheduleAPI) run(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server    string `json:"server"`
		Name      string `json:"name"`
		Confirmed bool   `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	server, found := a.r.Server(w, body.Server)
	if !found {
		return
	}
	if strings.EqualFold(server.Observed.OS, "windows") {
		unsupported(w, errNoWindowsSchedules.Error())
		return
	}
	// As it is on the server now, not as it was when the app read it.
	ctx, cancel := context.WithTimeout(req.Context(), scheduleLimit)
	defer cancel()
	entry, err := schedules.Find(ctx, a.r.App(), server.Name, body.Name)
	if err != nil {
		a.failed(w, err)
		return
	}
	if a.r.Refused(w, body.Confirmed, entry.Command) {
		return
	}
	launch(a.r, a.ensureHelper, w, entry.Job(server.Name), nil)
}
