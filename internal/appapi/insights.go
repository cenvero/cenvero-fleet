// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

// Insight is one thing that needs the user.
type Insight struct {
	ID       string `json:"id"`
	Server   string `json:"server,omitempty"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	// Pattern is Detail with {0}, {1} and so on in the place of Times, for a
	// client that writes times the way its user does.
	Pattern  string         `json:"pattern,omitempty"`
	Times    []time.Time    `json:"times,omitempty"`
	Since    time.Time      `json:"since,omitzero"`
	Metric   string         `json:"metric,omitempty"`
	Value    *float64       `json:"value,omitempty"`
	Series   []trendPoint   `json:"series,omitempty"`
	FullAt   time.Time      `json:"forecast_full_at,omitzero"`
	Basis    *forecastBasis `json:"basis,omitempty"`
	AlertIDs []string       `json:"alert_ids"`
	// Event is what was recorded for the server shortly before Since.
	Event   *Event   `json:"event,omitempty"`
	Actions []action `json:"actions"`
}

type forecastBasis struct {
	Method        string    `json:"method"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	Points        int       `json:"points"`
	PercentPerDay float64   `json:"percent_per_day"`
	FitError      float64   `json:"fit_error"`
}

// action is something the app can offer for an insight.
type action struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Server     string   `json:"server,omitempty"`
	Unit       string   `json:"unit,omitempty"`
	ApprovalID string   `json:"approval_id,omitempty"`
	AlertIDs   []string `json:"alert_ids,omitempty"`
}

// Kinds of insights, in the order in which equally severe ones are listed.
var insightKinds = []string{"offline", "disk-full", "service-failed", "memory", "alert", "approval", "update"}

const (
	// eventBefore is how long before a problem something must have happened to
	// be mentioned with it.
	eventBefore = 10 * time.Minute
	// maxListedApprovals bounds the insights about waiting approvals.
	maxListedApprovals = 20
	// insightChartPoints is how many points the small chart of an insight has.
	insightChartPoints = 48
	// maxChartedServers bounds for how many servers a chart is read.
	maxChartedServers = 20
)

type insightsAnswer struct {
	GeneratedAt time.Time `json:"generated_at"`
	Insights    []Insight `json:"insights"`
	Problems    []string  `json:"problems,omitempty"`
}

func (a *API) handleInsights(w http.ResponseWriter, r *http.Request) {
	insights, problems := a.insights(r.Context(), time.Now())
	if r.Context().Err() != nil {
		return
	}
	for i := range insights {
		insights[i].writeTimes()
	}
	writeJSON(w, insightsAnswer{GeneratedAt: time.Now().UTC(), Insights: insights, Problems: problems})
}

// serverAlerts are a server's alerts, sorted by what they are about.
type serverAlerts struct {
	open map[string][]alerts.Alert
	// muted says what the user acknowledged or suppressed, by the same names.
	muted map[string]bool
}

// alertSubject says what an alert is about: "offline", "disk", "memory", or ""
// for anything else.
func alertSubject(a alerts.Alert) string {
	switch {
	case a.Code == core.CollectionFailureAlertCode:
		return "offline"
	case strings.HasPrefix(a.Code, "metrics.disk."):
		return "disk"
	case strings.HasPrefix(a.Code, "metrics.memory."):
		return "memory"
	}
	return ""
}

// insights collects what needs the user. problems says what could not be
// looked at.
func (a *API) insights(ctx context.Context, now time.Time) (insights []Insight, problems []string) {
	redact := a.web.RedactPaths(nil)
	problem := func(what string, err error) {
		problems = append(problems, what+": "+redact(err.Error()))
	}
	servers, unreadable, err := a.app.ListServerRecords()
	if err != nil {
		problem("servers", err)
	}
	for _, record := range unreadable {
		problem("servers", record)
	}
	names := make([]string, len(servers))
	for i, server := range servers {
		names[i] = server.Name
	}
	byServer, err := a.alertsByServer(now)
	if err != nil {
		problem("alerts", err)
	}
	trends, err := a.diskTrends(ctx, names)
	if err != nil {
		problem("metric history", err)
	}
	events, _, err := a.audit.Since(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		problem("audit log", err)
	}

	insights = []Insight{}
	for _, server := range servers {
		found := a.serverInsights(server, byServer[server.Name], trends)
		for i := range found {
			if systemOf(server) == "windows" { // where the agent has no terminal
				found[i].Actions = slices.DeleteFunc(found[i].Actions, func(a action) bool { return a.ID == "open-terminal" })
			}
			until := found[i].Since
			if found[i].Kind == "offline" {
				until = until.Add(max(2*a.app.MetricsPollInterval(), time.Minute))
			}
			if event := eventNear(events, server.Name, found[i].Since, until); event != nil {
				found[i].Event = event
				found[i].Detail = strings.TrimSpace(found[i].Detail + " " + eventSentence(*event))
			}
		}
		insights = append(insights, found...)
	}
	// Alerts that belong to no server that exists.
	for name, list := range byServer {
		if slices.Contains(names, name) {
			continue
		}
		for _, subject := range []string{"offline", "disk", "memory", ""} {
			for _, alert := range list.open[subject] {
				insights = append(insights, alertInsight(name, alert))
			}
		}
	}
	if err := a.chartAlerts(ctx, insights); err != nil {
		problem("metric history", err)
	}

	if pending, err := core.NewApprovalStore(a.app.ConfigDir).List(); err != nil {
		problem("approvals", err)
	} else {
		insights = append(insights, approvalInsights(pending, now)...)
	}
	if known := core.ReadKnownUpdate(a.app.ConfigDir); known.Available {
		insights = append(insights, Insight{
			ID: "update:" + known.Latest, Kind: "update", Severity: string(alerts.SeverityInfo),
			Title:  "Fleet " + known.Latest + " is available",
			Detail: "You have " + version.Version + ".",
			Since:  known.CheckedAt, AlertIDs: []string{},
			Actions: []action{{ID: "apply-update", Label: "Update"}},
		})
	}
	slices.SortStableFunc(insights, func(x, y Insight) int {
		return cmp.Or(
			cmp.Compare(severityOrder(x.Severity), severityOrder(y.Severity)),
			cmp.Compare(slices.Index(insightKinds, x.Kind), slices.Index(insightKinds, y.Kind)),
			y.Since.Compare(x.Since),
			strings.Compare(x.ID, y.ID),
		)
	})
	return insights, problems
}

func severityOrder(severity string) int {
	switch alerts.Severity(severity) {
	case alerts.SeverityCritical:
		return 0
	case alerts.SeverityWarning:
		return 1
	}
	return 2
}

func (a *API) alertsByServer(now time.Time) (map[string]*serverAlerts, error) {
	list, err := a.app.ListAlerts("", "")
	if err != nil {
		return nil, err
	}
	open, err := a.web.OpenAlerts("")
	if err != nil {
		return nil, err
	}
	out := map[string]*serverAlerts{}
	of := func(server string) *serverAlerts {
		if out[server] == nil {
			out[server] = &serverAlerts{open: map[string][]alerts.Alert{}, muted: map[string]bool{}}
		}
		return out[server]
	}
	isOpen := map[string]bool{}
	for _, alert := range open {
		isOpen[alert.ID] = true
		s := of(alert.Server)
		subject := alertSubject(alert)
		s.open[subject] = append(s.open[subject], alert)
	}
	for _, alert := range list {
		if subject := alertSubject(alert); !isOpen[alert.ID] && subject != "" {
			of(alert.Server).muted[subject] = true
		}
	}
	return out, nil
}

// serverInsights returns what is the matter with one server.
func (a *API) serverInsights(server core.ServerRecord, list *serverAlerts, trends map[string]diskTrend) []Insight {
	if list == nil {
		list = &serverAlerts{}
	}
	var out []Insight
	name := server.Name
	redact := a.web.RedactPaths([]core.ServerRecord{server})

	if offline := list.open["offline"]; len(offline) > 0 || (webui.ServerStatus(server) == "offline" && !list.muted["offline"]) {
		in := Insight{ID: "offline:" + name, Server: name, Kind: "offline", Severity: string(alerts.SeverityCritical),
			Title: name + " is offline", Since: server.Observed.LastSeen.UTC(), AlertIDs: alertIDs(offline)}
		if server.Observed.LastSeen.IsZero() {
			in.Since = time.Time{}
			in.Detail = "It was never reached."
			if len(offline) > 0 {
				in.Since = offline[0].CreatedAt.UTC()
			}
		} else {
			in.Detail = "Last seen " + timeAt(server.Observed.LastSeen) + "."
		}
		if server.Observed.LastError != "" {
			in.Detail += " " + whyOffline(eventText(redact(server.Observed.LastError)))
		}
		in.Actions = ackAction(name, in.AlertIDs)
		out = append(out, in)
	}

	trend, growing := trends[name]
	if disk := list.open["disk"]; len(disk) > 0 || (growing && !list.muted["disk"]) {
		out = append(out, diskInsight(name, disk, trend, growing))
	}

	if memory := list.open["memory"]; len(memory) > 0 {
		in := alertInsight(name, memory[0])
		in.ID, in.Kind, in.Metric = "memory:"+name, "memory", "memory"
		in.AlertIDs = alertIDs(memory)
		in.Title = "The memory of " + name + " is nearly used up"
		in.Actions = append(ackAction(name, in.AlertIDs), action{ID: "open-terminal", Label: "Open terminal", Server: name})
		out = append(out, in)
	}
	for _, alert := range list.open[""] {
		out = append(out, alertInsight(name, alert))
	}

	for _, service := range server.Services {
		if service.ActiveState != "failed" {
			continue
		}
		severity := alerts.SeverityWarning
		if service.Critical {
			severity = alerts.SeverityCritical
		}
		in := Insight{ID: "service-failed:" + name + ":" + service.Name, Server: name, Kind: "service-failed", Severity: string(severity),
			Title: service.Name + " has failed on " + name, Since: service.ObservedAt.UTC(), AlertIDs: []string{},
			Actions: []action{
				{ID: "restart-service", Label: "Restart", Server: name, Unit: service.Name},
				{ID: "view-logs", Label: "Show log", Server: name, Unit: service.Name},
			}}
		if !service.ObservedAt.IsZero() {
			in.Detail = "Seen " + timeAt(service.ObservedAt) + "."
		}
		out = append(out, in)
	}
	return out
}

// diskInsight puts the open disk alerts and the trend of one server together.
func diskInsight(server string, open []alerts.Alert, trend diskTrend, growing bool) Insight {
	in := Insight{ID: "disk-full:" + server, Server: server, Kind: "disk-full", Severity: string(alerts.SeverityInfo), Metric: "disk", AlertIDs: alertIDs(open)}
	for _, alert := range open {
		if severityOrder(string(alert.Severity)) < severityOrder(in.Severity) {
			in.Severity = string(alert.Severity)
		}
	}
	if len(open) > 0 {
		in.Title = "The disk of " + server + " is nearly full"
		in.Detail = plainUsage(open[0].Message) + "."
		in.Since = open[0].CreatedAt.UTC()
	}
	if growing {
		first, last := trend.points[0], trend.points[len(trend.points)-1]
		value := round1(trend.now)
		in.Value, in.FullAt = &value, trend.fullAt.UTC().Truncate(time.Minute)
		in.Title = "The disk of " + server + " will be full around " + trend.fullAt.Local().Format("2 January")
		in.Detail = fmt.Sprintf("It is %.1f%% full and has grown by %.1f points a day since %s.", value, trend.perDay, first.At.Local().Format("2 January"))
		in.Series = chartPoints(trend.points, insightChartPoints)
		in.Basis = &forecastBasis{Method: "theil-sen", From: first.At.UTC(), To: last.At.UTC(), Points: len(trend.points),
			PercentPerDay: round2(trend.perDay), FitError: round2(trend.spread)}
		if in.Since.IsZero() {
			in.Since = first.At.UTC()
		}
		severity := alerts.SeverityInfo
		switch left := trend.fullAt.Sub(last.At); {
		case left <= 3*24*time.Hour:
			severity = alerts.SeverityCritical
		case left <= 14*24*time.Hour:
			severity = alerts.SeverityWarning
		}
		if severityOrder(string(severity)) < severityOrder(in.Severity) {
			in.Severity = string(severity)
		}
	}
	in.Actions = append(ackAction(server, in.AlertIDs),
		action{ID: "open-files", Label: "Show files", Server: server},
		action{ID: "open-terminal", Label: "Open terminal", Server: server})
	return in
}

func round2(v float64) float64 { return round1(v*10) / 10 }

// plainUsage says "88% in use" for the alert "disk usage is 88.0% on web-01",
// whose title names the disk and the server already.
func plainUsage(message string) string {
	m := usage.FindStringSubmatch(message)
	if m == nil {
		return message
	}
	percent, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return message
	}
	return strconv.FormatFloat(percent, 'f', 0, 64) + "% in use" // as the lists show it
}

var usage = regexp.MustCompile(`(?i)^(?:cpu|memory|disk) usage is ([0-9.]+)% on \S+$`)

// alertInsight shows an alert as it is.
func alertInsight(server string, alert alerts.Alert) Insight {
	ids := []string{alert.ID}
	in := Insight{ID: "alert:" + alert.ID, Server: server, Kind: "alert", Severity: string(alert.Severity),
		Title: eventText(alert.Message), Since: alert.CreatedAt.UTC(), AlertIDs: ids, Actions: ackAction(server, ids)}
	if strings.HasPrefix(alert.Code, "metrics.cpu.") {
		in.Metric = "cpu"
		in.Title = "The CPU of " + server + " is busy"
	}
	if in.Title != eventText(alert.Message) || alertSubject(alert) == "memory" {
		in.Detail = plainUsage(eventText(alert.Message)) + "."
	}
	return in
}

func approvalInsights(list []core.Approval, now time.Time) []Insight {
	var out []Insight
	for _, approval := range list {
		if approval.Status != core.ApprovalPending || approval.Expired(now) {
			continue
		}
		if len(out) == maxListedApprovals {
			break
		}
		by := approval.RequestedBy
		if by == "" {
			by = "Someone"
		}
		title, wants := "A command waits for your approval", "run a command"
		if task, ok := approvalTask(approval); ok {
			title, wants = "“"+task.Title+"” waits for your approval", "do this"
		}
		out = append(out, Insight{
			ID: "approval:" + approval.ID, Server: approval.Server, Kind: "approval", Severity: string(alerts.SeverityWarning),
			Title:  title,
			Detail: eventText(fmt.Sprintf("%s wants to %s on %s.", by, wants, approval.Server)) + " It can be decided until " + timeAt(approval.Expires) + ".",
			Since:  approval.Requested.UTC(), AlertIDs: []string{},
			Actions: []action{{ID: "review-approval", Label: "Review", Server: approval.Server, ApprovalID: approval.ID}},
		})
	}
	return out
}

// chartAlerts adds the course of the last day, and the newest value, to the
// insights about a reading that have none yet.
func (a *API) chartAlerts(ctx context.Context, insights []Insight) error {
	var names []string
	for _, in := range insights {
		if in.Metric != "" && in.Series == nil && in.Server != "" && !slices.Contains(names, in.Server) && len(names) < maxChartedServers {
			names = append(names, in.Server)
		}
	}
	if len(names) == 0 {
		return nil
	}
	width := 30 * time.Minute
	q := core.MetricBucketQuery{Servers: names, Width: width, Count: insightChartPoints, Samples: 5, Start: core.AlignedStart(time.Now(), width, insightChartPoints)}
	readings, err := a.buckets.Read(ctx, q)
	if err != nil {
		return err
	}
	for i := range insights {
		in := &insights[i]
		if in.Metric == "" || in.Series != nil {
			continue
		}
		for j, reading := range readings[in.Server] {
			v := map[string]float32{"cpu": reading.CPU, "memory": reading.Memory, "disk": reading.Disk}[in.Metric]
			if v != v {
				continue
			}
			value := round1(float64(v))
			in.Series = append(in.Series, trendPoint{At: q.Start.Add(time.Duration(j) * width), Value: value})
			in.Value = &value
		}
	}
	return nil
}

func alertIDs(list []alerts.Alert) []string {
	ids := make([]string, 0, len(list))
	for _, alert := range list {
		ids = append(ids, alert.ID)
	}
	return ids
}

func ackAction(server string, ids []string) []action {
	if len(ids) == 0 {
		return []action{}
	}
	return []action{{ID: "ack-alerts", Label: "Acknowledge", Server: server, AlertIDs: ids}}
}

// eventNear returns the last thing someone did to server, or its restart, in
// the minutes before since, and up to until, or nil.
func eventNear(events []Event, server string, since, until time.Time) *Event {
	if since.IsZero() {
		return nil
	}
	for _, e := range slices.Backward(events) {
		if e.At.After(until) || !e.concerns(server) {
			continue
		}
		if e.At.Before(since.Add(-eventBefore)) {
			return nil
		}
		if task, ok := tasks.Find(e.Task); ok && task.Reads {
			continue // it changed nothing
		}
		switch e.Kind {
		case kindConfig:
			if e.Title == auditEvents["server.add"].title {
				return nil // fleet knows nothing from before that
			}
			return &e
		case kindExec, kindPlaybook, kindDeploy, kindService, kindReboot:
			return &e
		}
	}
	return nil
}

// eventSentence states when the event was and what it was. It names no
// connection: that two things happened one after the other proves none. The
// text of a command is left to the event itself.
func eventSentence(e Event) string {
	s := timeAt(e.At) + ": " + strings.ToLower(e.Title[:1]) + e.Title[1:]
	if e.Title == auditEvents["exec.run"].title {
		s = timeAt(e.At) + ": a command was run"
	} else if e.Detail != "" && (e.Kind != kindExec || e.Task != "") {
		s += ", " + e.Detail
	}
	return strings.TrimSuffix(s, ".") + "."
}

// timeAt stands for a time in Insight.Detail until writeTimes.
func timeAt(t time.Time) string { return "\x00" + t.UTC().Format(time.RFC3339) + "\x00" }

var aTime = regexp.MustCompile("\x00([^\x00]*)\x00")

// writeTimes puts the times into Detail, and Detail without them into Pattern.
func (in *Insight) writeTimes() {
	detail := in.Detail
	in.Detail = aTime.ReplaceAllStringFunc(detail, func(mark string) string {
		at, _ := time.Parse(time.RFC3339, strings.Trim(mark, "\x00"))
		return localTime(at)
	})
	if in.Detail == detail || strings.Contains(detail, "{") {
		return // nothing to put in, or no telling where
	}
	in.Pattern = aTime.ReplaceAllStringFunc(detail, func(mark string) string {
		at, _ := time.Parse(time.RFC3339, strings.Trim(mark, "\x00"))
		in.Times = append(in.Times, at)
		return "{" + strconv.Itoa(len(in.Times)-1) + "}"
	})
}

// localTime writes a time as the user of this machine would: without the date
// when it was today.
func localTime(t time.Time) string {
	t = t.Local()
	if y, m, d := time.Now().Date(); t.Year() == y && t.Month() == m && t.Day() == d {
		return t.Format("15:04")
	}
	return t.Format("2 January, 15:04")
}

// whyOffline says in plain words why a server could not be reached. An error it
// does not know is shown as it is.
func whyOffline(text string) string {
	for _, known := range []struct{ part, words string }{
		{"connection refused", "It answers, but nothing listens on the agent's port."},
		{"actively refused it", "It answers, but nothing listens on the agent's port."}, // Windows, as below
		{"did not properly respond after a period of time", "It does not answer in time."},
		{"unreachable host", "There is no way to it over the network."},
		{"unreachable network", "This computer has no network connection to it."},
		{"forcibly closed by the remote host", "It broke off the connection."},
		{"i/o timeout", "It does not answer in time."},
		{"context deadline exceeded", "It does not answer in time."},
		{"operation timed out", "It does not answer in time."},
		{"connection timed out", "It does not answer in time."},
		{"no route to host", "There is no way to it over the network."},
		{"network is unreachable", "This computer has no network connection to it."},
		{"no such host", "Its name is not known to the network."},
		{"connection reset by peer", "It broke off the connection."},
	} {
		if strings.Contains(text, known.part) {
			return known.words
		}
	}
	return "Last error: " + strings.TrimSuffix(text, ".") + "."
}
