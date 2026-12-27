// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

// notifyTitles say what each event is, in the order of display.
var notifyTitles = [][2]string{
	{core.NotifyEventOffline, "A server stops answering"},
	{core.NotifyEventOnline, "It answers again"},
	{core.NotifyEventAlert, "The processor, the memory or the disk is nearly full"},
	{core.NotifyEventJobFailed, "A background job fails"},
	{core.NotifyEventDrift, "A file that is looked after has changed"},
	{core.NotifyEventDestructive, "Something is deleted or restarted"},
}

// notifyTarget is a target as the apps see it: neither its address, with which
// anybody could send there, nor what its messages are signed with.
type notifyTarget struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Shown    string   `json:"shown"`
	Events   []string `json:"events"`
	Internal bool     `json:"internal"`
	Signed   bool     `json:"signed"`
}

func showTarget(t core.NotifyTarget) notifyTarget {
	return notifyTarget{ID: t.ID, Kind: string(t.Kind), Shown: strings.TrimPrefix(core.RedactNotifyURL(t.URL), "https://"), Events: orEmpty(t.Events), Internal: t.AllowInternal, Signed: t.Secret != ""}
}

func notifyFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "notify",
		Register: func(r *appapi.Registrar) error {
			store := core.NewNotifyStore(r.App().ConfigDir)
			r.Watch("notify", core.NotifyPath(r.App().ConfigDir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				targets, err := store.EnsureIDs()
				if err != nil {
					r.Failed(w, err)
					return
				}
				type event struct {
					ID    string `json:"id"`
					Title string `json:"title"`
				}
				shown, events := make([]notifyTarget, len(targets)), make([]event, len(notifyTitles))
				for i, t := range targets {
					shown[i] = showTarget(t)
				}
				for i, t := range notifyTitles {
					events[i] = event{t[0], t[1]}
				}
				appapi.WriteJSON(w, map[string]any{"targets": shown, "events": events})
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) { saveTarget(r, store, w, req) })
			r.Handle(http.MethodPost, "/remove", func(w http.ResponseWriter, req *http.Request) {
				removed, err := store.RemoveID(req.URL.Query().Get("id"))
				if err != nil {
					notifyFailed(r, w, err)
					return
				}
				_ = r.App().Audit("notify.remove", string(removed.Kind), fmt.Sprintf("url=%q events=%q", core.RedactNotifyURL(removed.URL), strings.Join(removed.Events, ",")))
				r.Notify("notify", "glance")
				ok(w)
			})
			r.Handle(http.MethodPost, "/test", func(w http.ResponseWriter, req *http.Request) {
				targets, err := store.EnsureIDs()
				if err != nil {
					r.Failed(w, err)
					return
				}
				for _, t := range targets {
					if t.ID != req.URL.Query().Get("id") {
						continue
					}
					err := store.Send(t, t.Events[0], "This is a test from Cenvero Fleet. Messages arrive here")
					answer := map[string]any{"arrived": err == nil}
					if err != nil {
						// Its errors name the address by its host only.
						answer["error"] = r.Redact(strings.ReplaceAll(err.Error(), t.URL, core.RedactNotifyURL(t.URL)))
					}
					appapi.WriteJSON(w, answer)
					return
				}
				notifyFailed(r, w, core.ErrNoNotifyTarget)
			})
			return nil
		},
	}
}

func saveTarget(r *appapi.Registrar, store *core.NotifyStore, w http.ResponseWriter, req *http.Request) {
	var body struct {
		ID       string   `json:"id"`
		Kind     string   `json:"kind"`
		URL      string   `json:"url"`
		Events   []string `json:"events"`
		Internal bool     `json:"internal"`
		// Secret signs the messages. "" keeps the one there is, unless Unsigned.
		Secret   string `json:"secret"`
		Unsigned bool   `json:"unsigned"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	body.URL = strings.TrimSpace(body.URL)
	switch {
	case body.ID == "" && body.URL == "":
		badRequest(w, "an address is required")
		return
	case body.URL != "" && !strings.HasPrefix(body.URL, "https://") && !strings.HasPrefix(body.URL, "http://"):
		badRequest(w, "an address begins with https://") // it is not repeated: it may be a secret
		return
	case len(body.Events) == 0:
		badRequest(w, "choose at least one event")
		return
	}
	saved, err := store.Put(core.NotifyTarget{ID: body.ID, Kind: core.NotifyKind(body.Kind), URL: body.URL, Events: body.Events, AllowInternal: body.Internal, Secret: body.Secret}, body.Unsigned)
	if err != nil {
		notifyFailed(r, w, err)
		return
	}
	_ = r.App().Audit("notify.add", string(saved.Kind), fmt.Sprintf("url=%q events=%q allow_internal=%t signed=%t", core.RedactNotifyURL(saved.URL), strings.Join(saved.Events, ","), saved.AllowInternal, saved.Secret != ""))
	r.Notify("notify", "glance")
	appapi.WriteJSON(w, map[string]any{"target": showTarget(saved)})
}

func notifyFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, core.ErrNoNotifyTarget):
		notFound(w, err.Error())
	case errors.Is(err, core.ErrNotifyTargetExists):
		appapi.WriteError(w, http.StatusConflict, "exists", err.Error(), "")
	default:
		badRequest(w, r.Redact(err.Error()))
	}
}
