// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

// Work of several steps that the apps show as a list of stages: adding a
// server, and updating fleet with its agents. It runs in the daemon itself.

// maxKeptStaged is how many finished ones are remembered while the daemon runs.
const maxKeptStaged = 20

// stageInfo is one step.
type stageInfo struct {
	Stage   string `json:"stage"`
	State   string `json:"state"` // running, done or failed
	Summary string `json:"summary"`
	// Done and Total count the agents.
	Done  *int `json:"done,omitempty"`
	Total *int `json:"total,omitempty"`

	seq int
}

type stagesEnd struct {
	OK      bool            `json:"ok"`
	Error   *webui.AppError `json:"error,omitempty"`
	Details string          `json:"details,omitempty"`
}

// staged is one piece of such work. The hub's mu guards it.
type staged struct {
	id      string
	about   string // what it works on, which nothing else may do meanwhile
	started time.Time
	stages  []stageInfo
	end     *stagesEnd
	seq     int
	changed chan struct{}
	hub     *stageHub
}

type stageHub struct {
	ctx      context.Context
	onChange func()

	mu    sync.Mutex
	items []*staged // oldest first
	wg    sync.WaitGroup
}

func newStageHub(ctx context.Context, onChange func()) *stageHub {
	return &stageHub{ctx: ctx, onChange: onChange}
}

func (h *stageHub) running() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runningLocked()
}

func (h *stageHub) runningLocked() int {
	n := 0
	for _, item := range h.items {
		if item.end == nil {
			n++
		}
	}
	return n
}

func (h *stageHub) wait() { h.wg.Wait() }

var errStagedBusy = errors.New("it is running already")

// start runs do in the background. No more than limit run at once, and one for
// each about.
func (h *stageHub) start(limit int, about string, do func(ctx context.Context, s *staged) stagesEnd) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runningLocked() >= limit || slices.ContainsFunc(h.items, func(s *staged) bool { return s.end == nil && s.about == about }) {
		return "", errStagedBusy
	}
	if h.ctx.Err() != nil {
		return "", errors.New("the fleet daemon is stopping")
	}
	s := &staged{id: hex.EncodeToString(raw[:]), about: about, started: time.Now().UTC(), changed: make(chan struct{}), hub: h}
	h.items = append(h.items, s)
	if extra := len(h.items) - maxKeptStaged; extra > 0 {
		h.items = slices.DeleteFunc(h.items, func(item *staged) bool {
			extra--
			return extra >= 0 && item.end != nil
		})
	}
	h.wg.Go(func() {
		end := do(h.ctx, s)
		h.mu.Lock()
		// What was going on is what failed.
		if n := len(s.stages); n > 0 && s.stages[n-1].State == taskRunning {
			last := &s.stages[n-1]
			last.State = tasks.Done
			if !end.OK {
				last.State = tasks.Failed
				if end.Error != nil {
					last.Summary = end.Error.Message
				}
			}
			s.touch(last)
		}
		s.end = &end
		close(s.changed)
		s.changed = make(chan struct{})
		h.mu.Unlock()
		h.onChange()
	})
	return s.id, nil
}

func (s *staged) touch(changed *stageInfo) {
	s.seq++
	changed.seq = s.seq
	close(s.changed)
	s.changed = make(chan struct{})
}

// begin ends the stage that was going on, with the words of ended, and starts
// the next one.
func (s *staged) begin(ended, name, summary string) {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if n := len(s.stages); n > 0 && s.stages[n-1].State == taskRunning {
		last := &s.stages[n-1]
		last.State, last.Summary = tasks.Done, cmp.Or(ended, last.Summary)
		s.touch(last)
	}
	s.stages = append(s.stages, stageInfo{Stage: name, State: taskRunning, Summary: summary})
	s.touch(&s.stages[len(s.stages)-1])
}

// set changes the last stage.
func (s *staged) set(change func(*stageInfo)) {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	last := &s.stages[len(s.stages)-1]
	change(last)
	s.touch(last)
}

// after is taskHub.after for stages.
func (h *stageHub) after(id string, seq int) (stages []stageInfo, end *stagesEnd, changed <-chan struct{}, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.items, func(s *staged) bool { return s.id == id })
	if i < 0 {
		return nil, nil, nil, false
	}
	s := h.items[i]
	stages = []stageInfo{}
	for _, one := range s.stages {
		if one.seq > seq {
			stages = append(stages, one)
		}
	}
	slices.SortFunc(stages, func(a, b stageInfo) int { return cmp.Compare(a.seq, b.seq) })
	return stages, s.end, s.changed, true
}

func (h *stageHub) handleGet(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	stages, end, _, ok := h.after(id, 0)
	if !ok {
		unknownTask(w)
		return
	}
	slices.SortFunc(stages, func(a, b stageInfo) int { return cmp.Compare(a.seq, b.seq) })
	answer := map[string]any{"id": id, "state": taskRunning, "stages": stages}
	if end != nil {
		answer["state"], answer["result"] = tasks.Done, end
	}
	writeJSON(w, answer)
}

func (h *stageHub) handleStream(w http.ResponseWriter, r *http.Request) {
	id, sent := r.URL.Query().Get("id"), streamAfter(r)
	if _, _, _, ok := h.after(id, sent); !ok {
		unknownTask(w)
		return
	}
	send, ping := webui.AppSSE(w)
	heartbeat := time.NewTicker(webui.SSEHeartbeat)
	defer heartbeat.Stop()
	for {
		stages, end, changed, ok := h.after(id, sent)
		if !ok {
			return
		}
		for _, s := range stages {
			sent = s.seq
			if !send("stage", strconv.Itoa(s.seq), s) {
				return
			}
		}
		if end != nil {
			send("done", "", end)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-heartbeat.C:
			if !ping() {
				return
			}
		}
	}
}

func (h *stageHub) answer(w http.ResponseWriter, id string, err error, busy string) {
	switch {
	case errors.Is(err, errStagedBusy):
		WriteError(w, http.StatusConflict, "conflict", busy, "")
	case err != nil:
		WriteError(w, http.StatusInternalServerError, "internal", err.Error(), "")
	default:
		h.onChange()
		writeJSON(w, map[string]string{"id": id})
	}
}

// ---- adding a server ----

// maxAdding is how many servers are added at once.
const maxAdding = 8

type addRequest struct {
	Name     string `json:"name"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Key      string `json:"key"`
	Password string `json:"password"`
	Sudo     bool   `json:"sudo"`
}

func (a *API) handleServerAdd(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if !ReadJSON(w, r, &req) {
		return
	}
	req.Name, req.Address, req.User = strings.TrimSpace(req.Name), strings.TrimSpace(req.Address), cmp.Or(strings.TrimSpace(req.User), "root")
	req.Port = cmp.Or(req.Port, 22)
	agentPort := cmp.Or(a.app.Config.Runtime.DefaultAgentPort, 2222)
	switch {
	case req.Name == "" || req.Address == "":
		badRequest(w, "a name and an address are required")
		return
	case req.Port < 1 || req.Port > 65535:
		badRequest(w, "the port must be a number from 1 to 65535")
		return
	case req.Port == agentPort:
		badRequest(w, fmt.Sprintf("port %d is the one the agent will use, so it cannot be the SSH port", agentPort))
		return
	case req.Key != "" && req.Password != "":
		badRequest(w, "give a key or a password, not both")
		return
	}
	if req.Key != "" {
		key, err := localPath(req.Key)
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		if info, err := os.Stat(key); err != nil || !info.Mode().IsRegular() {
			badRequest(w, "there is no key file at this path")
			return
		}
		req.Key = key
	}
	record := core.ServerRecord{Name: req.Name, Address: req.Address, Mode: transport.ModeDirect, Port: agentPort, User: "root"}
	servers, unreadable, err := a.app.ListServerRecords()
	if err != nil {
		a.failed(w, err)
		return
	}
	known := slices.ContainsFunc(unreadable, func(u core.UnreadableServerRecord) bool { return u.Name == req.Name })
	again := false // an attempt that failed is on record with the same address
	for _, server := range servers {
		if server.Name == req.Name {
			known = true
			again = server.Address == req.Address && server.Mode == transport.ModeDirect && server.Agent.Status != "managed" && server.Agent.Status != "" && !server.Observed.Reachable
		}
	}
	if known && !again {
		WriteError(w, http.StatusConflict, "exists", fmt.Sprintf("there is a server named %q already", req.Name), "")
		return
	}
	if !again {
		if err := a.app.AddServer(record); err != nil {
			badRequest(w, err.Error())
			return
		}
	}
	id, err := a.adding.start(maxAdding, req.Name, func(ctx context.Context, s *staged) stagesEnd { return a.addServer(ctx, s, req, !again) })
	if err != nil && !again {
		a.forgetServer(req.Name)
	}
	a.adding.answer(w, id, err, "this server, or too many others, are being added already")
}

// localPath is the absolute form of a path on this machine.
func localPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("give the whole path of the key file")
	}
	return filepath.Clean(p), nil
}

// forgetServer takes back the record of a server on which nothing was changed.
func (a *API) forgetServer(name string) {
	if err := a.app.RemoveServerWithOptions(name, core.RemoveOptions{Force: true}); err != nil {
		logEndpoint("the server %q could not be taken off the list again: %v", name, err)
	}
}

// view opens a controller of its own for work that needs callbacks, with the
// configuration as it is now. The caller closes it.
func (a *API) view() (*core.App, error) {
	v, err := a.app.LocalView(core.AppAuditSource)
	if err != nil {
		return nil, err
	}
	v.ControllerUpdater, v.ExecutablePath = a.app.ControllerUpdater, a.app.ExecutablePath
	return v, nil
}

func (a *API) addServer(ctx context.Context, s *staged, req addRequest, isNew bool) stagesEnd {
	// The password is in memory only; no error may repeat it.
	hide := func(text string) string {
		if req.Password != "" {
			text = strings.ReplaceAll(text, req.Password, "[hidden]")
		}
		return tasks.Details(a.redactText(text))
	}
	s.begin("", core.InstallConnect, "Signing in")
	app, err := a.view()
	if err != nil {
		return stagesEnd{Error: &webui.AppError{Code: "internal", Message: hide(err.Error())}}
	}
	defer app.Close()
	started := false
	app.InstallProgress = func(stage string) {
		switch stage {
		case core.InstallCopy:
			s.begin("Signed in", stage, "Copying the agent")
		case core.InstallStart:
			started = true
			s.begin("Agent copied", stage, "Starting the agent")
		}
	}
	if err := app.AutoInstallAgentContext(ctx, req.Name, req.User, req.Key, req.Password, req.Port, req.Sudo); err != nil {
		// The script looks before it changes anything, and says so.
		if isNew && (!started && !core.AgentMayBeInstalled(err) || strings.Contains(err.Error(), "nothing was changed")) {
			a.forgetServer(req.Name) // so that it can be tried again
		}
		return stagesEnd{Error: installError(err, req), Details: hide(err.Error())}
	}
	s.begin("Agent started", "answer", "Waiting for the agent")
	for until := time.Now().Add(a.times.Answer); ; {
		if err = app.ReconnectServer(req.Name, false); err == nil {
			s.set(func(last *stageInfo) { last.Summary = "The agent answers" })
			return stagesEnd{OK: true}
		}
		if time.Now().After(until) || !a.worker().Pause(a.times.Poll) {
			break
		}
	}
	e := &webui.AppError{Code: "no-answer", Message: "The agent was installed, but cannot be reached",
		Hint: fmt.Sprintf("Allow port %d for this computer in the server's firewall, and in that of its provider.", cmp.Or(a.app.Config.Runtime.DefaultAgentPort, 2222))}
	if strings.Contains(strings.ToLower(err.Error()), "host key") {
		e = &webui.AppError{Code: "host-key-changed", Message: "Another agent than the one before answers there", Hint: "Remove the server and add it again if you have set it up anew."}
	}
	return stagesEnd{Error: e, Details: hide(err.Error())}
}

// installError says in plain words why an agent could not be installed.
func installError(err error, req addRequest) *webui.AppError {
	text := strings.ToLower(err.Error())
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(text, p) })
	}
	var dial *net.OpError
	switch {
	case has("unable to authenticate", "no supported methods remain"):
		return &webui.AppError{Code: "sign-in-failed", Message: "The server did not accept the sign-in", Hint: "Check the user name and the key or password."}
	case has("host key", "host-key"):
		return &webui.AppError{Code: "host-key-changed", Message: "The server's identity is not the one fleet knows", Hint: "If it was set up anew, add it with `fleet server add` in a terminal, which asks about the new key."}
	case has("load private key", "parse private key", "passphrase", "private key"):
		return &webui.AppError{Code: "bad-key", Message: "This key file cannot be used", Hint: "It must be a private SSH key without a passphrase."}
	case has("does not run systemd"):
		return &webui.AppError{Code: "unsupported", Message: "This server does not use systemd, which the agent needs"}
	case has("a password is required", "permission denied", "not in the sudoers", "a terminal is required", "operation not permitted"):
		hint := "Sign in as root, or turn on sudo."
		if req.Sudo {
			hint = "This user must be allowed to use sudo without a password."
		}
		return &webui.AppError{Code: "not-allowed", Message: "This user may not install software there", Hint: hint}
	case has("dial bootstrap target") || (errors.As(err, &dial) && dial.Op == "dial"):
		return &webui.AppError{Code: "unreachable", Message: fmt.Sprintf("Nothing answers at %s, port %d", req.Address, req.Port), Hint: "Check the address and the port."}
	case has("release acquisition", "download"):
		return &webui.AppError{Code: "download-failed", Message: "The server could not download the agent", Hint: "It needs a connection to the internet."}
	case has("no common algorithm"):
		return &webui.AppError{Code: "unsupported", Message: "This server's SSH is too old for fleet", Hint: "Update the SSH server there."}
	case has("handshake", "connection reset", "broken pipe", "unexpected eof", "connection lost", "remote side"):
		return &webui.AppError{Code: "unreachable", Message: "The connection to the server broke off", Hint: "Try again in a moment. If it goes on, look at the server's own log of sign-ins."}
	}
	return &webui.AppError{Code: "failed", Message: "The agent could not be installed"}
}

// ---- updating fleet ----

func (a *API) handleUpdateApply(w http.ResponseWriter, _ *http.Request) {
	if manager := core.RuntimeInstallManager(); manager.ManagesController() {
		WriteError(w, http.StatusConflict, "managed", manager.DisplayName()+" installed fleet, so it has to update it", manager.UpgradeCommand())
		return
	}
	id, err := a.updating.start(1, "fleet", a.updateFleet)
	a.updating.answer(w, id, err, "an update is running already")
}

func (a *API) updateFleet(ctx context.Context, s *staged) stagesEnd {
	app, err := a.view()
	if err != nil {
		return stagesEnd{Error: &webui.AppError{Code: "internal", Message: err.Error()}}
	}
	defer app.Close()
	app.UpdateProgress = func(stage string, done, total int) {
		switch stage {
		case update.StageDownload:
			s.begin("", stage, "Downloading")
		case update.StageVerify:
			s.begin("Downloaded", stage, "Checking the signatures")
		case update.StageInstall:
			s.begin("Signatures are valid", stage, "Installing")
		case core.UpdateAgents:
			if done == 0 {
				s.begin("Installed", stage, "Updating the agents")
			}
			s.set(func(last *stageInfo) { last.Done, last.Total = &done, &total })
		}
	}
	result, err := app.ApplyFleetUpdate(ctx, nil, false, false)
	var partial *core.PartialFailureError
	switch {
	case errors.As(err, &partial):
		text := fmt.Sprintf("%d of %d agents could not be updated", len(partial.Failed), partial.Total)
		var details []string
		for _, agent := range result.Agents {
			if agent.Error != "" {
				details = append(details, agent.Server+": "+agent.Error)
			}
		}
		return stagesEnd{Error: &webui.AppError{Code: "partial", Message: text, Hint: "Those servers keep their agent and go on working. Fleet tries again by itself."},
			Details: tasks.Details(a.redactText(strings.Join(details, "\n")))}
	case err != nil:
		return stagesEnd{Error: &webui.AppError{Code: "failed", Message: "Fleet could not be updated"}, Details: tasks.Details(a.redactText(err.Error()))}
	}
	ended := "Installed"
	if !result.Controller.Applied {
		ended = "Fleet " + version.Version + " is the newest already"
	}
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if len(s.stages) == 0 {
		s.stages = append(s.stages, stageInfo{Stage: update.StageDownload, State: taskRunning, Summary: ended})
	} else if last := &s.stages[len(s.stages)-1]; last.Stage == core.UpdateAgents {
		last.Summary = "Agents updated"
	} else {
		last.Summary = ended
	}
	return stagesEnd{OK: true}
}
