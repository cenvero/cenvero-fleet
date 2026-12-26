// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/transport"
)

// States of a check, and of a server: the worst of its checks.
const (
	checkOK      = "ok"
	checkProblem = "problem"
	checkUnknown = "unknown"
)

// check is one thing that was looked at.
type check struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	// Fix is a task that solves the problem.
	Fix *checkFix `json:"fix,omitempty"`
}

type checkFix struct {
	Task string `json:"task"`
}

// checked is a server with its checks.
type checked struct {
	Server string    `json:"server"`
	State  string    `json:"state"`
	Checks []check   `json:"checks"`
	AsOf   time.Time `json:"as_of,omitzero"`
	Error  string    `json:"error,omitempty"`
}

// doctorLimit is how long all questions to one server may take.
const doctorLimit = time.Minute

// onWindows is what there is to say about a server the checks cannot look into:
// they are made for systems with a shell.
var onWindows = []check{{ID: "system", State: checkUnknown, Title: "Windows servers cannot be checked yet"}}

func isWindows(server core.ServerRecord) bool {
	return strings.EqualFold(server.Observed.OS, "windows")
}

func healthFeature() appapi.Extension {
	var quick *asked[core.HealthResult]
	var whole *asked[[]check]
	return appapi.Extension{
		Feature: "health",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			quick = newAsked(r.Context(), filepath.Join(app.ConfigDir, "data", "health.json"), func(ctx context.Context, server core.ServerRecord) (core.HealthResult, error) {
				report := core.EvaluateHealth(core.ExecContext(ctx, app), []string{server.Name}, core.DefaultHealthThresholds(), time.Now().UTC())
				if one := report.Results[0]; one.AgentOffline {
					return core.HealthResult{}, errors.New(one.Error)
				}
				return report.Results[0], nil
			}, noAnswer(r), func() { r.Notify("health") })
			whole = newAsked(r.Context(), "", func(ctx context.Context, server core.ServerRecord) ([]check, error) { return doctor(ctx, app, server) },
				noAnswer(r), func() { r.Notify("health") })
			whole.limit = doctorLimit
			r.WatchNames("health", core.ServersPath(app.ConfigDir))

			list := func(w http.ResponseWriter, servers []core.ServerRecord, age time.Duration) {
				askable := slices.DeleteFunc(slices.Clone(servers), isWindows)
				quick.refresh(askable, age)
				asking := quick.asking(askable)
				known := quick.all()
				rows := make([]checked, len(servers))
				for i, server := range servers {
					rows[i] = healthRow(server, known[server.Name])
				}
				appapi.WriteJSON(w, map[string]any{"servers": rows, "refreshing": asking})
			}
			r.ShowGlance(func() any {
				servers, err := core.ServerNames(app.ConfigDir)
				if err != nil {
					return nil
				}
				known, out := quick.all(), struct {
					OK       int       `json:"ok"`
					Problems int       `json:"problems"`
					AsOf     time.Time `json:"as_of,omitzero"`
				}{}
				for _, server := range servers {
					row := known[server] // Windows servers have none
					switch healthRow(core.ServerRecord{Name: server}, row).State {
					case checkOK:
						out.OK++
					case checkProblem:
						out.Problems++
					}
					if row.Tried.After(out.AsOf) {
						out.AsOf = row.Tried
					}
				}
				if out.AsOf.IsZero() {
					return nil // nobody has looked yet
				}
				return out
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, req *http.Request) {
				servers, err := app.ListServers()
				if err != nil {
					r.Failed(w, err)
					return
				}
				list(w, servers, ageOf(req))
			})
			r.Handle(http.MethodPost, "/run", func(w http.ResponseWriter, req *http.Request) {
				servers, found := serversOf(r, w, req)
				if found {
					list(w, servers, 0)
				}
			})
			look := func(w http.ResponseWriter, req *http.Request, age time.Duration) {
				server, found := r.Server(w, req.URL.Query().Get("server"))
				if !found {
					return
				}
				if isWindows(server) {
					unsupported(w, "Windows servers cannot be checked yet")
					return
				}
				whole.refresh([]core.ServerRecord{server}, age)
				whole.firstAnswer(req.Context(), server.Name, firstLook)
				known, asking := whole.look(server.Name)
				row := checked{Server: server.Name, State: checkUnknown, Checks: known.Value, AsOf: known.AsOf, Error: known.Error}
				if row.Checks == nil {
					row.Checks = []check{}
				}
				if known.Error != "" || !known.AsOf.IsZero() {
					row.State = worst(row.Checks, known.Error)
				}
				appapi.WriteJSON(w, struct {
					checked
					Refreshing bool `json:"refreshing"`
				}{row, asking})
			}
			r.Handle(http.MethodGet, "/doctor", func(w http.ResponseWriter, req *http.Request) { look(w, req, ageOf(req)) })
			r.Handle(http.MethodPost, "/doctor", func(w http.ResponseWriter, req *http.Request) { look(w, req, 0) })
			return nil
		},
		Close: func() {
			if quick != nil {
				quick.wait()
				whole.wait()
			}
		},
	}
}

// ageOf is the age from which what is known is asked for again.
func ageOf(req *http.Request) time.Duration {
	if req.URL.Query().Get("refresh") == "1" {
		return 0
	}
	return askAgain
}

// serversOf returns the servers a request is about: ?server=, or all. When it is
// about none it answers and returns false.
func serversOf(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) ([]core.ServerRecord, bool) {
	if name := req.URL.Query().Get("server"); name != "" {
		server, found := r.Server(w, name)
		return []core.ServerRecord{server}, found
	}
	servers, err := r.App().ListServers()
	if err != nil {
		r.Failed(w, err)
	}
	return servers, err == nil
}

// worst is the state of a server with these checks. One that does not answer is
// a problem, whatever was known before.
func worst(checks []check, problem string) string {
	state := checkOK
	if problem != "" {
		return checkProblem
	}
	for _, c := range checks {
		if c.State == checkProblem {
			return checkProblem
		}
		if c.State == checkUnknown {
			state = checkUnknown
		}
	}
	return state
}

func healthRow(server core.ServerRecord, known answer[core.HealthResult]) checked {
	row := checked{Server: server.Name, State: checkUnknown, Checks: []check{}, AsOf: known.AsOf, Error: known.Error}
	switch {
	case isWindows(server):
		return checked{Server: server.Name, State: checkUnknown, Checks: onWindows}
	case !known.AsOf.IsZero():
		row.Checks = healthChecks(known.Value)
	case known.Error == "":
		return row // it was not asked yet
	}
	row.State = worst(row.Checks, row.Error)
	return row
}

// healthChecks puts the result of a check of `fleet health` into words.
func healthChecks(h core.HealthResult) []check {
	unknown := func(reading string) bool { return slices.Contains(h.Unknown, reading) }
	one := func(id, reading string, bad bool, good, problem, noIdea, detail, fix string) check {
		c := check{ID: id, State: checkOK, Title: good, Detail: detail}
		switch {
		case unknown(reading):
			return check{ID: id, State: checkUnknown, Title: noIdea}
		case bad:
			c.State, c.Title = checkProblem, problem
			if fix != "" {
				c.Fix = &checkFix{Task: fix}
			}
		}
		return c
	}
	disk, load, clock, swap := "", "", "", ""
	if h.DiskPercent >= 0 {
		disk = fmt.Sprintf("%.0f%% used", h.DiskPercent)
	}
	if h.CPUCount > 0 {
		load = fmt.Sprintf("%.1f on %s", h.Load1, count(h.CPUCount, "processor"))
	}
	if seconds := math.Round(math.Abs(h.ClockSkewSecs)); h.ClockSkew {
		clock = span(time.Duration(seconds)*time.Second) + " behind"
		if h.ClockSkewSecs < 0 {
			clock = span(time.Duration(seconds)*time.Second) + " ahead"
		}
	}
	if h.SwapTotalKB > 0 {
		swap = tasks.Bytes(h.SwapTotalKB << 10)
	} else if h.NoSwap {
		swap = "Programs are ended when the memory is full"
	}
	return []check{
		one("disk", core.HealthReadingDisk, h.DiskFull, "The disk has room", "The disk is nearly full", "The disk could not be looked at", disk, tasks.DiskSpace),
		one("load", core.HealthReadingLoad, h.HighLoad, "It has time for more", "It has more to do than it can", "The load could not be looked at", load, ""),
		one("swap", core.HealthReadingSwap, h.NoSwap, "It has swap space", "It has no swap space", "The swap space could not be looked at", swap, ""),
		one("restart", core.HealthReadingReboot, h.RebootRequired, "It needs no restart", "It needs a restart", "It does not say whether it needs a restart", "", tasks.Restart),
		one("clock", core.HealthReadingClock, h.ClockSkew, "Its clock is right", "Its clock is wrong", "Its clock could not be looked at", clock, ""),
	}
}

func span(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return count(int(d/(24*time.Hour)), "day")
	case d >= 2*time.Hour:
		return count(int(d/time.Hour), "hour")
	case d >= 2*time.Minute:
		return count(int(d/time.Minute), "minute")
	}
	return count(int(d/time.Second), "second")
}

// doctorWords are the names of the checks of `fleet doctor` for people: when all
// is well, when not, and when it is not known, and the task that helps.
var doctorWords = map[string][5]string{
	"agent online":         {"agent", "The agent answers", "The agent does not answer as it should", "The agent could not be asked", ""},
	"agent port reachable": {"agent-port", "The agent's port is open", "Nothing listens at the agent's port", "The agent's port could not be looked at", ""},
	"sshd reachable":       {"ssh", "SSH is open", "SSH does not answer", "SSH could not be looked at", ""},
	"disk usage":           {"disk", "The disk has room", "The disk is nearly full", "The disk could not be looked at", tasks.DiskSpace},
	"swap configured":      {"swap", "It has swap space", "It has no swap space", "The swap space could not be looked at", ""},
	"reboot required":      {"restart", "It needs no restart", "It needs a restart", "It does not say whether it needs a restart", tasks.Restart},
	"clock skew":           {"clock", "Its clock is right", "Its clock is wrong", "Its clock could not be looked at", ""},
}

// doctor runs the checks of `fleet doctor`. A server that does not answer is an
// error and is not asked the other questions.
func doctor(ctx context.Context, app *core.App, server core.ServerRecord) ([]check, error) {
	var gone error
	exec := core.ExecContext(ctx, app)
	report := core.RunDoctor(core.DoctorProbe{Server: server.Name, AgentPort: server.Port, Reverse: server.Mode == transport.ModeReverse, Now: time.Now()},
		func(command string) (core.ExecResultLike, error) {
			if gone != nil {
				return core.ExecResultLike{}, gone
			}
			result, err := exec(server.Name, command)
			gone = err
			return core.ExecResultLike{Stdout: result.Stdout, Stderr: result.Stderr, ExitCode: result.ExitCode}, err
		})
	if gone != nil {
		return nil, gone
	}
	out := []check{}
	for _, c := range report.Checks {
		words, known := doctorWords[c.Name]
		switch {
		case c.Status == core.DoctorSkip:
		case !known:
			out = append(out, check{ID: strings.ReplaceAll(c.Name, " ", "-"), State: map[bool]string{true: checkOK, false: checkProblem}[c.Status == core.DoctorOK], Title: c.Name, Detail: c.Detail})
		case c.Unknown:
			out = append(out, check{ID: words[0], State: checkUnknown, Title: words[3]})
		case c.Status == core.DoctorOK:
			out = append(out, check{ID: words[0], State: checkOK, Title: words[1], Detail: doctorDetail(c)})
		default:
			one := check{ID: words[0], State: checkProblem, Title: words[2], Detail: doctorDetail(c)}
			if words[4] != "" {
				one.Fix = &checkFix{Task: words[4]}
			}
			out = append(out, one)
		}
	}
	return out, nil
}

// doctorDetail is the detail of a check without what its title says already.
func doctorDetail(c core.DoctorCheck) string {
	switch c.Name {
	case "disk usage":
		return strings.TrimPrefix(c.Detail, "root filesystem ")
	case "clock skew":
		var seconds int
		if _, err := fmt.Sscanf(c.Detail, "%ds", &seconds); err == nil && c.Status != core.DoctorOK {
			side := "behind"
			if seconds < 0 {
				side = "ahead"
			}
			return span(time.Duration(max(seconds, -seconds))*time.Second) + " " + side
		}
		return ""
	case "swap configured":
		var kib int64
		if _, err := fmt.Sscanf(c.Detail, "%d KiB", &kib); err == nil {
			return tasks.Bytes(kib << 10)
		}
		return "Programs are ended when the memory is full"
	case "agent port reachable":
		return cmp.Or(strings.TrimPrefix(c.Detail, "nothing listening on "), c.Detail)
	}
	return ""
}
