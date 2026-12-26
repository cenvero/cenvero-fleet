// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/syncs"
	"github.com/cenvero/fleet/internal/webui"
)

// previewTime is how long somebody waits for what a sync would do.
const previewTime = 25 * time.Second

func syncsFeature() appapi.Extension {
	var k *syncs.Keeper
	return appapi.Extension{
		Feature: "syncs",
		Wanted:  syncs.Wanted,
		Register: func(r *appapi.Registrar) (err error) {
			k, err = syncs.New(r.Context(), r.App(), syncs.Options{Local: r.LocalFolder, Clean: r.Redact, Changed: func() { r.Notify("syncs") }})
			if err != nil {
				return err
			}
			r.CountSyncs(func() int {
				n := 0
				for _, s := range k.List() {
					if s.State != syncs.StatePaused {
						n++
					}
				}
				return n
			})
			r.ShowNow(func() (out []appapi.NowItem) {
				for _, s := range k.List() {
					n := appapi.NowItem{ID: s.ID, Kind: "sync", Title: s.Name, Server: s.Server, State: appapi.NowOpen, Started: s.Since, Progress: s.Progress, Detail: s.Error}
					switch s.State {
					case syncs.StatePaused:
						continue
					case syncs.StateCopying:
						n.State = appapi.NowRunning
					case syncs.StateHeld:
						n.State, n.Detail = appapi.NowWaiting, count(s.Held, "deletion")+" to agree to"
					}
					out = append(out, n)
				}
				return out
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) { appapi.WriteJSON(w, map[string]any{"syncs": k.List()}) })
			r.Handle(http.MethodPost, "/preview", func(w http.ResponseWriter, req *http.Request) {
				var body syncRequest
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				ctx, cancel := context.WithTimeout(req.Context(), previewTime)
				defer cancel()
				preview, err := k.Preview(ctx, body.request())
				if err != nil {
					syncFailed(r, w, err)
					return
				}
				appapi.WriteJSON(w, preview)
			})
			r.Handle(http.MethodPost, "/start", func(w http.ResponseWriter, req *http.Request) { startSync(r, k, w, req) })
			do := func(what func(id string) (syncs.Item, error)) http.HandlerFunc {
				return func(w http.ResponseWriter, req *http.Request) {
					item, err := what(req.URL.Query().Get("id"))
					if err != nil {
						syncFailed(r, w, err)
						return
					}
					appapi.WriteJSON(w, map[string]any{"sync": item})
				}
			}
			r.Handle(http.MethodPost, "/pause", do(k.Pause))
			r.Handle(http.MethodPost, "/resume", do(k.Resume))
			r.Handle(http.MethodPost, "/allow", do(k.Allow))
			r.Handle(http.MethodPost, "/stop", func(w http.ResponseWriter, req *http.Request) {
				if err := k.Stop(req.URL.Query().Get("id")); err != nil {
					syncFailed(r, w, err)
					return
				}
				ok(w)
			})
			return nil
		},
		Busy: func() int { return k.Busy() },
		Close: func() {
			if k != nil {
				k.Wait()
			}
		},
	}
}

type syncRequest struct {
	Name      string `json:"name"`
	Server    string `json:"server"`
	Local     string `json:"local"`
	Remote    string `json:"remote"`
	From      string `json:"from"`
	NoDelete  bool   `json:"no_delete"`
	Keep      bool   `json:"keep"`
	Confirmed bool   `json:"confirmed"`
}

func (b syncRequest) request() syncs.Request {
	return syncs.Request{Name: b.Name, Server: b.Server, Local: b.Local, Remote: b.Remote, From: core.SyncDirection(b.From), NoDelete: b.NoDelete, Keep: b.Keep}
}

// startSync begins a sync. When that would delete something on the other side it
// asks first, and says what.
func startSync(r *appapi.Registrar, k *syncs.Keeper, w http.ResponseWriter, req *http.Request) {
	var body syncRequest
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	if !body.NoDelete && !body.Confirmed {
		ctx, cancel := context.WithTimeout(req.Context(), previewTime)
		defer cancel()
		preview, err := k.Preview(ctx, body.request())
		switch where := cmp.Or(map[string]string{string(core.SyncFromRemote): "this computer"}[body.From], body.Server); {
		case errors.Is(err, context.DeadlineExceeded):
			appapi.WriteQuestion(w, "What is only on "+where+" is deleted there. It takes too long to find out what that is", nil)
			return
		case err != nil:
			syncFailed(r, w, err)
			return
		case preview.Delete > 0:
			var names []string
			for _, f := range preview.Files {
				if f.Action == "delete" && len(names) < 5 {
					names = append(names, f.Path)
				}
			}
			if left := preview.Delete - len(names); left > 0 {
				names = append(names, strconv.Itoa(left)+" more")
			}
			appapi.WriteQuestion(w, "What is only on "+where+" is deleted there", []webui.Condition{{Label: "Deleted on " + where, Value: strings.Join(names, ", ")}})
			return
		}
	}
	item, err := k.Start(body.request())
	if err != nil {
		syncFailed(r, w, err)
		return
	}
	appapi.WriteJSON(w, map[string]any{"sync": item})
}

func syncFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	var bad *syncs.BadRequestError
	var overlap *syncs.OverlapError
	switch {
	case errors.Is(err, syncs.ErrGone):
		notFound(w, err.Error())
	case errors.Is(err, syncs.ErrTooMany):
		appapi.WriteError(w, http.StatusTooManyRequests, "busy", err.Error(), "")
	case errors.Is(err, syncs.ErrNothingHeld), errors.Is(err, syncs.ErrPaused), errors.As(err, &overlap):
		conflict(w, err.Error(), "")
	case errors.As(err, &bad):
		badRequest(w, err.Error())
	default:
		folderFailed(r, w, err)
	}
}

// folderFailed answers when a folder of this computer or of a server could not be
// read.
func folderFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	text := r.Redact(err.Error())
	lower := strings.ToLower(text)
	var local *appapi.LocalFolderError
	switch {
	case errors.As(err, &local) && local.Protected:
		appapi.WriteError(w, http.StatusForbidden, "forbidden", err.Error(), "")
	case errors.As(err, &local):
		badRequest(w, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		appapi.WriteError(w, http.StatusRequestEntityTooLarge, "too-large", "The folders are too large to be looked through in time", "")
	case serverwork.WhyNoAnswer(text) == serverwork.NoAnswer:
		appapi.WriteError(w, http.StatusBadGateway, "failed", serverwork.NoAnswer, text)
	case errors.Is(err, os.ErrNotExist) || strings.Contains(lower, "no such file") || strings.Contains(lower, "not found") || strings.Contains(lower, "cannot find the"):
		appapi.WriteError(w, http.StatusNotFound, "not-found", "One of the folders does not exist", text)
	case errors.Is(err, os.ErrPermission) || strings.Contains(lower, "permission denied"):
		appapi.WriteError(w, http.StatusBadGateway, "failed", "Fleet may not read one of the folders", text)
	default:
		appapi.WriteError(w, http.StatusBadGateway, "failed", "The folders could not be read", text)
	}
}
