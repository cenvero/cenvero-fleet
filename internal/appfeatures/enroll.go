// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/webui"
)

const (
	enrollHours    = 24
	maxEnrollHours = 24 * 30
	// arrivedFor is how long a server that has arrived stays on the list.
	arrivedFor = 24 * time.Hour
)

type enrolling struct {
	Server string `json:"server"`
	// State is waiting, arrived, or expired when nobody came in time.
	State   string    `json:"state"`
	Until   time.Time `json:"until,omitzero"`
	Arrived time.Time `json:"arrived,omitzero"`
}

func enrollFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "enroll",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			r.WatchServers("enroll", func(s core.ServerRecord) string {
				until, _ := core.EnrollSecretExpiry(s.EnrollSecret)
				return fmt.Sprint(s.Mode, s.EnrollSecret != "", until.Unix())
			})
			r.Watch("enroll", filepath.Join(core.KeysPath(app.ConfigDir), "agents"))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				states, err := app.EnrollStates(time.Now().Add(-arrivedFor))
				if err != nil {
					r.Failed(w, err)
					return
				}
				out := []enrolling{}
				for _, s := range states {
					one := enrolling{Server: s.Server, State: "waiting", Until: s.Until, Arrived: s.Arrived}
					switch {
					case !s.Arrived.IsZero():
						one.State = "arrived"
					case !s.Until.IsZero() && time.Now().After(s.Until):
						one.State = "expired"
					}
					out = append(out, one)
				}
				port, listening := app.ListenPort()
				appapi.WriteJSON(w, map[string]any{"servers": out, "listening": listening, "port": port, "addresses": orEmpty(core.ReachableAddresses())})
			})
			r.Handle(http.MethodPost, "/start", func(w http.ResponseWriter, req *http.Request) { startEnroll(r, w, req) })
			r.Handle(http.MethodPost, "/cancel", func(w http.ResponseWriter, req *http.Request) {
				if err := app.CancelEnroll(req.URL.Query().Get("name")); err != nil {
					enrollFailed(r, w, err)
					return
				}
				r.Notify("enroll", "overview")
				ok(w)
			})
			return nil
		},
	}
}

func startEnroll(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Name string `json:"name"`
		// Address is where the server finds this computer, with or without a port.
		Address   string `json:"address"`
		Hours     int    `json:"hours"`
		Confirmed bool   `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	if body.Name == "" {
		badRequest(w, "a name is required")
		return
	}
	if body.Hours < 0 || body.Hours > maxEnrollHours {
		badRequest(w, "hours must be from 1 to 720")
		return
	}
	record, err := r.App().GetServer(body.Name)
	if err == nil && record.Mode == transport.ModeReverse && r.App().AgentArrived(body.Name) && !body.Confirmed {
		appapi.WriteQuestion(w, body.Name+" gets a new code. The agent that uses it takes the place of the one there is", []webui.Condition{{Label: "Server", Value: body.Name}})
		return
	}
	e, err := r.App().StartEnroll(req.Context(), body.Name, body.Address, time.Duration(cmp.Or(body.Hours, enrollHours))*time.Hour)
	if err != nil {
		enrollFailed(r, w, err)
		return
	}
	r.Notify("enroll", "overview")
	out := struct {
		Server      string    `json:"server"`
		Code        string    `json:"code"`
		Until       time.Time `json:"until"`
		Controller  string    `json:"controller"`
		Fingerprint string    `json:"fingerprint"`
		// Line is what somebody types on the new server, and Script what it does.
		Line   string `json:"line,omitempty"`
		Script string `json:"script,omitempty"`
		// By hand: with an agent that is there already, when there is no line, and why
		// there is none.
		ByHand string `json:"by_hand"`
		Note   string `json:"note,omitempty"`
	}{Server: e.Server, Code: e.Code, Until: e.Until, Controller: e.Controller, Fingerprint: e.Fingerprint, Script: e.Script, Note: r.Redact(e.NoScript),
		ByHand: "sudo fleet-agent reverse --controller " + core.ShellQuote(e.Controller) + " --server-name " + core.ShellQuote(e.Server) + " --controller-fingerprint " + core.ShellQuote(e.Fingerprint) + " --enroll-token-file /root/fleet-code"}
	if e.Script != "" {
		out.Line = scriptLine(e.Script)
	}
	appapi.WriteJSON(w, out)
}

// scriptLine is one line that runs a script as root. The script is a file, so that
// it can ask for something on the terminal.
func scriptLine(script string) string {
	var packed bytes.Buffer
	z, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	_, _ = z.Write([]byte(script)) // to memory, which does not fail
	_ = z.Close()
	return `f=$(mktemp) && echo ` + base64.StdEncoding.EncodeToString(packed.Bytes()) + ` | base64 -d | gzip -d >"$f" && $(command -v sudo) sh "$f"; rm -f "$f"`
}

func enrollFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, core.ErrNoEnrollment):
		notFound(w, err.Error())
	case errors.Is(err, core.ErrNotReverse):
		appapi.WriteError(w, http.StatusConflict, "exists", err.Error(), "")
	case errors.Is(err, core.ErrNotListening):
		conflict(w, err.Error(), "Change the setting listen-address to 0.0.0.0:9443, and start Fleet again.")
	default:
		badRequest(w, r.Redact(err.Error()))
	}
}
