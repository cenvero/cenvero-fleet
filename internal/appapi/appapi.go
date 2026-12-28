// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appapi serves the local API of the Mac and Windows apps from the
// fleet daemon: the web console's handlers under /api/... and its own under
// /api/app/..., over the socket of internal/appsock. docs/app-api.md is its
// reference.
//
// Endpoint is the part that runs in every daemon: it holds the socket open and
// costs nothing else until an app connects. The API behind it is built on the
// first request.
package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

// Version is the version of the API. A change that breaks clients raises it.
const Version = 1

// Extension adds endpoints of another package to the API.
type Extension struct {
	// Feature is the name hello lists it under ("ansible"). Its routes are
	// below /api/app/<Feature>/.
	Feature string
	// Register adds the routes and what the extension watches. It runs once,
	// on the first request to the endpoint, so work that takes time belongs
	// into the handlers. An error leaves the extension out and is logged.
	Register func(*Registrar) error
	// Busy, when set, counts what a restart of the daemon would interrupt.
	Busy func() int
	// Wanted, when set, reports for a config dir whether the extension has
	// something to do before an app connects. The API is built at once then.
	Wanted func(configDir string) bool
	// Close, when set, runs when the daemon stops, after Registrar.Context
	// has ended. The daemon waits a few seconds for it.
	Close func()
}

// Registrar is what an Extension registers with, and what its handlers use
// afterwards.
type Registrar struct {
	api     *API
	mux     *http.ServeMux
	feature string
}

// Handle serves method (GET or POST) requests for path, which is relative to
// /api/app/<feature> and begins with a slash. The caller is the user the daemon
// runs as; everything else, such as the command policy, is up to the handler.
func (r *Registrar) Handle(method, path string, handler http.HandlerFunc) {
	if !strings.HasPrefix(path, "/") {
		panic("appapi: a route begins with a slash: " + path)
	}
	r.api.handle(r.mux, method, "/api/app/"+r.feature+path, handler)
}

// App is the controller. Its audit entries name the app.
func (r *Registrar) App() *core.App { return r.api.app }

// Context ends when the daemon stops. What outlives its request uses it.
func (r *Registrar) Context() context.Context { return r.api.ctx }

// Notify tells connected apps that something about topics changed. Topics the
// API does not know itself should begin with the feature's name. It never blocks.
func (r *Registrar) Notify(topics ...string) { r.api.events.notify(topics...) }

// Watch makes the endpoint notify topic when a file at one of paths changes,
// or a file in a folder at one of them (not in folders below it). The files
// are looked at only while an app is connected.
func (r *Registrar) Watch(topic string, paths ...string) { r.api.events.watch(topic, paths...) }

// WatchNames makes the endpoint notify topic when a file appears in a folder or
// goes, but not when one is only written again.
func (r *Registrar) WatchNames(topic, folder string) { r.api.events.watchNames(topic, folder) }

// WatchServers makes the endpoint notify topic when what about says of the servers
// changes. Their records are written with every reading, so a list that shows
// something of them uses this.
func (r *Registrar) WatchServers(topic string, about func(core.ServerRecord) string) {
	app := r.api.app
	r.api.events.add(watchedPath{topics: []string{topic}, path: core.ServersPath(app.ConfigDir), said: func() uint64 {
		servers, _ := app.ListServers() // one that cannot be read is not on the list either
		h := fnv.New64a()
		for _, server := range servers {
			fmt.Fprintf(h, "%s\x00%s\x00", server.Name, about(server))
		}
		return h.Sum64()
	}})
}

// ShowNow adds to the list of what is going on. list must not wait for a server.
// The topic for it is one of those that stand for "now" too (see follows).
func (r *Registrar) ShowNow(list func() []NowItem) { r.api.nowSources = append(r.api.nowSources, list) }

// ShowGlanceAs is ShowGlance under another name than the feature's.
func (r *Registrar) ShowGlanceAs(name string, part func() any) {
	r.api.glanceParts = append(r.api.glanceParts, glancePart{name: name, get: part})
}

// ShowGlance adds the extension's part to the first page: whatever part
// returns, or nothing for nil. It has a few milliseconds and must not wait for a
// server.
func (r *Registrar) ShowGlance(part func() any) {
	r.api.glanceParts = append(r.api.glanceParts, glancePart{name: r.feature, get: part})
}

// Policy returns the command policy: a function that refuses a command with a
// *PolicyError. confirmed says that the user agreed to what the policy asks
// about; nothing lifts a refusal.
func (r *Registrar) Policy(confirmed bool) func(command string) error {
	return func(command string) error {
		err := r.api.opts.Policy(r.api.app.ConfigDir, command)
		var refusal *PolicyError
		switch {
		case err == nil:
			return nil
		case !errors.As(err, &refusal):
			// A policy that cannot be read refuses everything.
			return &PolicyError{Reason: err.Error()}
		case refusal.Confirm && confirmed:
			return nil
		}
		return &PolicyError{Pattern: refusal.Pattern, Confirm: refusal.Confirm, Command: command}
	}
}

// Refused answers a request when the command policy refuses one of commands or
// asks about any, and reports whether it did. A question is about all of them.
func (r *Registrar) Refused(w http.ResponseWriter, confirmed bool, commands ...string) bool {
	policy := r.Policy(confirmed)
	var question *PolicyError
	var conditions []webui.Condition
	for _, command := range commands {
		var refusal *PolicyError
		if !errors.As(policy(command), &refusal) {
			continue
		}
		if !refusal.Confirm {
			r.api.writeRefusal(w, refusal)
			return true
		}
		question = refusal
		conditions = append(conditions, r.api.policyConditions(refusal)...)
	}
	if question != nil {
		WriteQuestion(w, question.Error(), conditions)
	}
	return question != nil
}

// Failed answers a request that failed: with a refusal or a question of the
// command policy, and with "failed" otherwise.
func (r *Registrar) Failed(w http.ResponseWriter, err error) {
	var refusal *PolicyError
	if errors.As(err, &refusal) {
		r.api.writeRefusal(w, refusal)
		return
	}
	r.api.failed(w, err)
}

// Server returns the record of the named server. When there is none it answers
// the request and returns false.
func (r *Registrar) Server(w http.ResponseWriter, name string) (core.ServerRecord, bool) {
	return r.api.findServer(w, name)
}

// Targets returns the servers a request means: names, or those with the tags
// expr says. When there are none it answers the request and returns false.
func (r *Registrar) Targets(w http.ResponseWriter, names []string, expr string) ([]string, bool) {
	return r.api.execTargets(w, execRequest{Servers: names, Expr: expr})
}

// View opens an App of its own for work that changes the App it is done with,
// such as a change of the controller's key. Close it afterwards.
func (r *Registrar) View() (*core.App, error) { return r.api.view() }

// LocalFolderError says why a folder of this computer cannot be used.
type LocalFolderError struct {
	// Protected: it is one of the controller's own, or holds one.
	Protected bool
	text      string
}

func (e *LocalFolderError) Error() string { return e.text }

// LocalFolder checks a folder of this computer that a request names, as the file
// manager does, and returns its whole path. "~" is the user's home folder. The
// error is a *LocalFolderError.
func (r *Registrar) LocalFolder(path string) (string, error) {
	return r.local(path, r.api.web.LocalFolder)
}

func (r *Registrar) local(path string, check func(string) (string, error)) (string, error) {
	whole, err := localPath(path)
	if err != nil {
		return "", &LocalFolderError{text: "give the whole path on this computer"}
	}
	folder, err := check(whole)
	switch {
	case webui.IsProtected(err):
		return "", &LocalFolderError{Protected: true, text: "fleet's own files are in this folder, so it cannot be used for this"}
	case err != nil:
		return "", &LocalFolderError{text: err.Error()}
	}
	return folder, nil
}

// ExecRequest runs a stored script on servers.
type ExecRequest struct {
	Script    string
	Servers   []string
	Expr      string
	All       bool
	Secrets   []string // "VARIABLE=@name of a stored secret"
	TimeoutS  int
	Confirmed bool
}

// RunScript starts it like POST /api/app/exec does, and answers like that.
func (r *Registrar) RunScript(w http.ResponseWriter, req ExecRequest) {
	r.api.runCommand(w, execRequest{Script: req.Script, Servers: req.Servers, Expr: req.Expr, All: req.All, Secrets: req.Secrets, TimeoutS: req.TimeoutS, Confirm: req.Confirmed})
}

// LocalPath checks a file or folder of this computer that a request names, as the
// file manager does, and returns its whole path. Unlike LocalFolder it allows a
// folder that holds one of the controller's own. The error is a
// *LocalFolderError.
func (r *Registrar) LocalPath(path string) (string, error) {
	return r.local(path, r.api.web.LocalPath)
}

// BackupPath is LocalPath for a backup of the controller, or the folder for these.
// Everything else refuses them, as they hold its keys and secrets.
func (r *Registrar) BackupPath(path string) (string, error) {
	return r.local(path, r.api.web.LocalBackupPath)
}

// CountSyncs tells the first page how many folders are kept the same.
func (r *Registrar) CountSyncs(count func() int) { r.api.syncs = count }

// Redact takes out of a text what must not be shown: what the output-redaction
// policy names, and the paths of the controller's keys.
func (r *Registrar) Redact(text string) string { return r.api.redactText(text) }

// FleetCommand returns a fleet command that runs as the app's child: with this
// binary, this controller, and audit entries that name the app.
func (r *Registrar) FleetCommand(ctx context.Context, args ...string) (*exec.Cmd, error) {
	return r.api.opts.Command(ctx, args)
}

// Options says what the API is built from.
type Options struct {
	// App is a core.App.LocalView of the daemon's.
	App *core.App
	// Web has the shared handlers, with its console and terminal set.
	Web *webui.Server
	// Command builds `fleet <args>` as a child process, with exec.CommandContext.
	Command func(ctx context.Context, args []string) (*exec.Cmd, error)
	// Journal follows the systemd journal of a unit and writes it to out line by line.
	Journal func(ctx context.Context, app *core.App, server, unit, search string, lines int, out io.Writer) error
	// Policy reports why the command policy refuses a command: nil, or a
	// *PolicyError.
	Policy     func(configDir, command string) error
	Extensions []Extension
	StartedAt  time.Time

	times taskTimes // those of tasks when set, in tests
}

// PolicyError is a refusal by the command policy.
type PolicyError struct {
	Pattern string
	// Confirm says that the command runs once the user has confirmed it.
	Confirm bool
	// Command is the command it is about, when it is known.
	Command string
	// Reason is why every command is refused: the policy cannot be read.
	Reason string
}

func (e *PolicyError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	if e.Confirm {
		return fmt.Sprintf("the command policy asks for a confirmation of commands that match %q", e.Pattern)
	}
	return fmt.Sprintf("the command policy blocks commands that match %q", e.Pattern)
}

// API is the app's API over one controller.
type API struct {
	ctx    context.Context
	opts   Options
	app    *core.App
	web    *webui.Server
	events *events

	audit   *eventLog
	buckets *core.MetricBuckets
	trends  trendCache
	uses    useBook
	syncs   func() int // nil without that feature
	execs   *execHub
	tasks   *taskHub
	times   taskTimes
	// adding and updating follow servers/add and updates/apply.
	adding, updating *stageHub
	installedBy      func() core.InstallManager

	features    []string
	extensions  []Extension
	nowSources  []func() []NowItem
	glanceParts []glancePart
	handler     http.Handler
}

// New builds the API. What it starts ends with ctx.
func New(ctx context.Context, opts Options) *API {
	a := &API{ctx: ctx, opts: opts, app: opts.App, web: opts.Web, installedBy: core.RuntimeInstallManager}
	a.events = newEvents(ctx, opts.App.ConfigDir)
	a.audit = newEventLog(core.AuditLogPath(opts.App.ConfigDir))
	a.uses.scan = logs.NewAuditScanner(core.AuditLogPath(opts.App.ConfigDir))
	a.buckets = core.NewMetricBuckets(opts.App)
	a.execs = newExecHub(ctx, a.runExecTarget, func() { a.events.notify(topicExec) })
	if a.times = opts.times; a.times == (taskTimes{}) {
		a.times = defaultTaskTimes
	}
	a.tasks = newTaskHub(ctx, filepath.Join(opts.App.ConfigDir, "data", "tasks"), a.doTask, func() { a.events.notify(topicTasks, topicHistory) })
	a.adding = newStageHub(ctx, func() { a.events.notify(topicOverview, topicInsights, topicHistory, topicNow) })
	a.updating = newStageHub(ctx, func() { a.events.notify(topicUpdates, topicOverview, topicInsights, topicHistory) })
	a.features = []string{"alerts", "approvals", "events", "exec", "files", "glance", "history", "insights", "log", "logs", "now", "overview", "runs", "server", "services", "tasks", "transfers", "updates"}
	if webui.TerminalSupported() {
		a.features = append(a.features, "terminal")
	}
	a.events.moving = func() bool { return len(a.web.Moving()) > 0 }
	a.glanceParts = a.ownGlance()
	a.web.ForApp(ctx, func(topic string) { a.events.notify(topic) })
	a.handler = a.web.AppHandler(a.mount)
	slices.Sort(a.features)
	a.tasks.load()
	return a
}

// Handler serves the API.
func (a *API) Handler() http.Handler { return a.handler }

// Close ends what the app started and waits up to grace for it. The context
// New was given has ended by then.
func (a *API) Close(grace time.Duration) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.web.StopApp(grace)
		a.execs.wait()
		a.tasks.wait()
		a.adding.wait()
		a.updating.wait()
		for _, ext := range a.extensions {
			if ext.Close != nil {
				ext.Close()
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(grace):
	}
}

func (a *API) mount(mux *http.ServeMux) {
	get := func(path string, h http.HandlerFunc) { a.handle(mux, http.MethodGet, "/api/app/"+path, h) }
	post := func(path string, h http.HandlerFunc) { a.handle(mux, http.MethodPost, "/api/app/"+path, h) }
	get("hello", a.handleHello)
	get("events", a.events.serve)
	get("glance", a.handleGlance)
	get("now", a.handleNow)
	get("log/list", a.handleLog)
	get("log/verify", a.handleLogVerify)
	get("insights", a.handleInsights)
	get("history", a.handleHistory)
	get("server", a.handleServer)
	get("services", a.handleServices)
	post("services", a.handleServiceAction)
	get("logs/stream", a.handleLogStream)
	get("exec", a.handleExecGet)
	post("exec", a.handleExecStart)
	get("exec/stream", a.handleExecStream)
	post("exec/cancel", a.handleExecCancel)
	get("approvals", a.handleApprovals)
	post("approvals", a.handleApprovalDecision)
	post("alerts", a.handleAlertAction)
	get("alerts/list", a.handleAlertList)
	get("alerts/limits", a.handleLimits)
	post("alerts/limits", a.handleLimitsSave)
	get("updates", a.handleUpdates)
	post("updates/apply", a.handleUpdateApply)
	get("updates/apply", a.updating.handleGet)
	get("updates/apply/stream", a.updating.handleStream)
	post("servers/add", a.handleServerAdd)
	post("servers/setup", a.handleServerSetup)
	get("servers/add", a.adding.handleGet)
	get("servers/add/stream", a.adding.handleStream)
	get("tasks/catalog", a.handleTaskCatalog)
	post("tasks/run", a.handleTaskStart)
	post("tasks/preview", a.handleTaskPreview)
	get("tasks/run", a.handleTaskGet)
	get("tasks/runs", a.handleTaskRuns)
	get("tasks/stream", a.handleTaskStream)
	post("tasks/cancel", a.handleTaskCancel)
	for _, ext := range a.opts.Extensions {
		// Routes of an extension that fails to register are left out too.
		sub := http.NewServeMux()
		if err := ext.Register(&Registrar{api: a, mux: sub, feature: ext.Feature}); err != nil {
			fmt.Fprintf(os.Stderr, "fleet app endpoint: %s is not available: %v\n", ext.Feature, err)
			continue
		}
		mux.Handle("/api/app/"+ext.Feature+"/", sub)
		a.features = append(a.features, ext.Feature)
		a.extensions = append(a.extensions, ext)
	}
}

func (a *API) handle(mux *http.ServeMux, method, path string, handler http.HandlerFunc) {
	mux.HandleFunc(method+" "+path, handler)
}

// helloAnswer is GET /api/app/hello. `fleet app connect` reads it too.
type helloAnswer struct {
	API        int             `json:"api"`
	Version    string          `json:"version"`
	PID        int             `json:"pid"`
	StartedAt  time.Time       `json:"started_at"`
	OS         string          `json:"os"`
	Arch       string          `json:"arch"`
	ConfigDir  string          `json:"config_dir"`
	Features   []string        `json:"features"`
	Controller helloController `json:"controller"`
	Update     helloUpdate     `json:"update"`
	Busy       Busy            `json:"busy"`
}

type helloController struct {
	Alias              string `json:"alias"`
	DefaultMode        string `json:"default_mode"`
	MetricsPollSeconds int    `json:"metrics_poll_seconds"`
}

type helloUpdate struct {
	Available bool      `json:"available"`
	Current   string    `json:"current"`
	Latest    string    `json:"latest,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

// Busy counts what a restart of the daemon would interrupt.
type Busy struct {
	webui.AppBusy
	Exec int `json:"exec"`
	// Tasks are the tasks, updates of fleet and servers being added that would
	// not go on by themselves.
	Tasks int `json:"tasks"`
	// Calls are what other fleet processes are doing through the daemon.
	Calls int `json:"calls"`
	// Extensions is the sum over the extensions.
	Extensions int `json:"extensions,omitempty"`
}

// Any reports whether anything is in progress.
func (b Busy) Any() bool {
	return b.Transfers+b.Runs+b.Terminals+b.Exec+b.Tasks+b.Calls+b.Extensions > 0
}

func (a *API) busy() Busy {
	b := Busy{AppBusy: a.web.Busy(), Exec: a.execs.running(), Tasks: a.tasks.interruptible() + a.adding.running() + a.updating.running(), Calls: a.app.ControlCallsInProgress()}
	for _, ext := range a.extensions {
		if ext.Busy != nil {
			b.Extensions += ext.Busy()
		}
	}
	return b
}

func (a *API) handleHello(w http.ResponseWriter, _ *http.Request) {
	cfg := a.app.Config
	if now, err := core.LoadConfigShared(core.ConfigPath(a.app.ConfigDir)); err == nil {
		cfg = now // it may have changed since the daemon started
	}
	known := core.ReadKnownUpdate(a.app.ConfigDir)
	writeJSON(w, helloAnswer{
		API: Version, Version: version.Version, PID: os.Getpid(), StartedAt: a.opts.StartedAt.UTC(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, ConfigDir: a.app.ConfigDir, Features: a.features,
		Controller: helloController{
			Alias: cfg.Alias, DefaultMode: string(cfg.DefaultMode),
			MetricsPollSeconds: int(a.app.MetricsPollInterval() / time.Second),
		},
		Update: helloUpdate{Available: known.Available, Current: version.Version, Latest: known.Latest, CheckedAt: known.CheckedAt},
		Busy:   a.busy(),
	})
}

// ---- answers ----

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteJSON answers with payload.
func WriteJSON(w http.ResponseWriter, payload any) { writeJSON(w, payload) }

// WriteError answers with an error in the API's form. code is a short name a
// client can decide on, message is for people, and hint (or "") says what to
// do about it.
func WriteError(w http.ResponseWriter, status int, code, message, hint string) {
	webui.WriteAppError(w, status, webui.AppError{Code: code, Message: message, Hint: hint})
}

// maxRequestBody bounds the JSON body of a request to /api/app.
const maxRequestBody = 1 << 20

// ReadJSON decodes a request's JSON body into v. When that fails it answers
// the request itself and returns false. Unknown fields are ignored: a newer app
// may send them.
func ReadJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody)).Decode(v)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return true
	case errors.As(err, &tooLarge):
		WriteError(w, http.StatusRequestEntityTooLarge, "too-large", fmt.Sprintf("the request is larger than %d KiB", maxRequestBody>>10), "")
	default:
		WriteError(w, http.StatusBadRequest, "bad-request", "the request is not valid JSON of the expected form: "+err.Error(), "")
	}
	return false
}

// OpenStream starts an event stream. send writes one event (id may be "") and
// ping keeps the stream alive while there is none; call it every
// StreamHeartbeat. Both return false once the client is gone.
func OpenStream(w http.ResponseWriter) (send func(event, id string, payload any) bool, ping func() bool) {
	return webui.AppSSE(w)
}

// StreamHeartbeat is how often an idle stream must be pinged.
const StreamHeartbeat = webui.SSEHeartbeat

// MaxStreamLifetime is how long a stream lasts that has no end of its own.
const MaxStreamLifetime = webui.MaxSSELifetime

func badRequest(w http.ResponseWriter, message string) {
	WriteError(w, http.StatusBadRequest, "bad-request", message, "")
}

// failed answers a request that a server, or fleet itself, could not fulfil.
func (a *API) failed(w http.ResponseWriter, err error) {
	WriteError(w, http.StatusBadGateway, "failed", a.web.RedactPaths(nil)(err.Error()), "")
}

// findServer returns the record of the named server. When there is none it
// answers the request and returns false.
func (a *API) findServer(w http.ResponseWriter, name string) (core.ServerRecord, bool) {
	if name == "" {
		badRequest(w, "a server is required")
		return core.ServerRecord{}, false
	}
	servers, err := a.app.ListServers()
	if err != nil {
		a.failed(w, err)
		return core.ServerRecord{}, false
	}
	for _, server := range servers {
		if server.Name == name {
			return server, true
		}
	}
	WriteError(w, http.StatusNotFound, "unknown-server", fmt.Sprintf("there is no server named %q", name), "")
	return core.ServerRecord{}, false
}

// refusedByPolicy answers a request whose command the command policy refuses,
// and reports whether it did. confirmed says that the user agreed.
func (a *API) refusedByPolicy(w http.ResponseWriter, command string, confirmed bool) bool {
	err := (&Registrar{api: a}).Policy(confirmed)(command)
	var refusal *PolicyError
	if !errors.As(err, &refusal) {
		return false
	}
	a.writeRefusal(w, refusal)
	return true
}

func (a *API) writeRefusal(w http.ResponseWriter, refusal *PolicyError) {
	message := a.web.RedactPaths(nil)(refusal.Error())
	if !refusal.Confirm {
		WriteError(w, http.StatusForbidden, "blocked", message, "")
		return
	}
	WriteQuestion(w, message, a.policyConditions(refusal))
}

func (a *API) policyConditions(refusal *PolicyError) []webui.Condition {
	return []webui.Condition{
		{Label: "The policy asks about", Value: refusal.Pattern, Code: true},
		{Label: "This would run", Value: a.redactCommand(refusal.Command), Code: true},
	}
}

// WriteQuestion answers a request that needs the user's yes: the app shows
// message with conditions, and sends the request again with "confirmed": true.
func WriteQuestion(w http.ResponseWriter, message string, conditions []webui.Condition) {
	webui.WriteAppError(w, http.StatusConflict, webui.AppError{Code: "confirm-required", Message: message, Conditions: conditions})
}
