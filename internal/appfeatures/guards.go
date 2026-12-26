// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
)

const (
	// goBackMinutes is how long a change has to be kept, when nobody says.
	goBackMinutes  = 3
	maxGoBack      = 24 * 60
	maxCommandSize = 16 << 10
	maxTitleSize   = 200
)

// goBackAfter reads the minutes of a request. When they are wrong it answers it
// and returns false.
func goBackAfter(w http.ResponseWriter, minutes int) (time.Duration, bool) {
	if minutes < 0 || minutes > maxGoBack {
		badRequest(w, "minutes must be a number from 1 to 1440")
		return 0, false
	}
	return time.Duration(cmp.Or(minutes, goBackMinutes)) * time.Minute, true
}

func guardsFeature(s *shared) appapi.Extension {
	return appapi.Extension{
		Feature: "guards",
		Register: func(r *appapi.Registrar) error {
			k := guards.New(r.Context(), r.App(), func() { r.Notify("guards") })
			s.guards = k
			r.Watch("guards", core.GuardsPath(r.App().ConfigDir))
			waiting := func() []guards.Item {
				list, _ := k.List()
				return slices.DeleteFunc(list, func(g guards.Item) bool { return g.State != guards.StateWaiting })
			}
			r.ShowGlance(func() any {
				list, out := waiting(), struct {
					Waiting int       `json:"waiting"`
					Until   time.Time `json:"until,omitzero"`
				}{}
				for _, g := range list {
					if out.Waiting++; out.Until.IsZero() || g.Until.Before(out.Until) {
						out.Until = g.Until
					}
				}
				return out
			})
			r.ShowNow(func() (out []appapi.NowItem) {
				for _, g := range waiting() {
					out = append(out, appapi.NowItem{ID: g.ID, Kind: "guard", Title: cmp.Or(g.Title, g.Command), Server: g.Server,
						State: appapi.NowWaiting, Started: g.Created, Until: g.Until, Detail: g.Error})
				}
				return out
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				list, err := k.List()
				if err != nil {
					r.Failed(w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"guards": list})
			})
			r.Handle(http.MethodPost, "/start", func(w http.ResponseWriter, req *http.Request) { startGuard(r, k, w, req) })
			decide := func(what func(ctx context.Context, id string) (guards.Item, error)) http.HandlerFunc {
				return func(w http.ResponseWriter, req *http.Request) {
					item, err := what(req.Context(), req.URL.Query().Get("id"))
					if err != nil {
						guardFailed(r, w, err)
						return
					}
					appapi.WriteJSON(w, map[string]any{"guard": item})
				}
			}
			r.Handle(http.MethodPost, "/keep", decide(k.Keep))
			r.Handle(http.MethodPost, "/undo", decide(k.Undo))
			return nil
		},
		Close: func() {
			if s.guards != nil {
				s.guards.Wait()
			}
		},
	}
}

func startGuard(r *appapi.Registrar, k *guards.Keeper, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server    string `json:"server"`
		Command   string `json:"command"`
		Undo      string `json:"undo"`
		Minutes   int    `json:"minutes"`
		Title     string `json:"title"`
		Confirmed bool   `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	body.Command, body.Undo, body.Title = strings.TrimSpace(body.Command), strings.TrimSpace(body.Undo), strings.TrimSpace(body.Title)
	switch {
	case body.Command == "":
		badRequest(w, "a command is required")
		return
	case body.Undo == "":
		badRequest(w, "say how the change is taken back")
		return
	case len(body.Command) > maxCommandSize || len(body.Undo) > maxCommandSize || strings.ContainsRune(body.Command+body.Undo, 0):
		badRequest(w, "a command has at most 16 KiB of text")
		return
	case len(body.Title) > maxTitleSize:
		badRequest(w, "a title has at most 200 characters")
		return
	}
	after, valid := goBackAfter(w, body.Minutes)
	if !valid {
		return
	}
	server, found := r.Server(w, body.Server)
	// The undo runs on the server, too, so it is held to the same policy.
	if !found || r.Refused(w, body.Confirmed, body.Command, body.Undo) {
		return
	}
	item, err := k.Start(req.Context(), guards.Request{Server: server.Name, Command: body.Command, Undo: body.Undo, After: after, Title: body.Title})
	if err != nil {
		guardFailed(r, w, err)
		return
	}
	appapi.WriteJSON(w, map[string]any{"guard": item})
}

// guardFailed answers when a change was not made, kept or taken back.
func guardFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	var notMade *guards.NotMadeError
	var unreachable *guards.UnreachableError
	var undo *guards.UndoFailedError
	switch {
	case errors.Is(err, guards.ErrGone):
		notFound(w, err.Error())
	case errors.Is(err, guards.ErrUndone), errors.Is(err, guards.ErrKept):
		conflict(w, err.Error(), "")
	case errors.Is(err, guards.ErrWindows):
		unsupported(w, err.Error())
	case errors.As(err, &notMade):
		appapi.WriteError(w, http.StatusBadGateway, "failed", err.Error(), r.Redact(notMade.Details))
	case errors.As(err, &unreachable):
		appapi.WriteError(w, http.StatusBadGateway, "failed", err.Error(), "It goes back when its time is over.")
	case errors.As(err, &undo):
		appapi.WriteError(w, http.StatusBadGateway, "failed", err.Error(), r.Redact(undo.Details))
	default:
		lost(r, w, err)
	}
}
