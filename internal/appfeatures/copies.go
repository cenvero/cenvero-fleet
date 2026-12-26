// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"net/http"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

const (
	maxCompared = 5000
	// compareTime is how long two folders are compared at most. What was not
	// looked into by then is unsure.
	compareTime = 25 * time.Second
)

// place is a folder as a request names it. Without a server it is on this
// computer.
type place struct {
	Server string `json:"server"`
	Path   string `json:"path"`
}

// find checks a place. When something is wrong with it, it answers the request
// and returns false.
func (p place) find(r *appapi.Registrar, w http.ResponseWriter) (core.Place, bool) {
	if p.Server == "" {
		folder, err := r.LocalFolder(p.Path)
		if err != nil {
			folderFailed(r, w, err)
			return core.Place{}, false
		}
		return core.Place{Path: folder}, true
	}
	server, found := r.Server(w, p.Server)
	if !found {
		return core.Place{}, false
	}
	style := core.TargetPathStyleForServer(server)
	if !style.IsAbs(p.Path) {
		badRequest(w, "give the whole path of the folder on "+server.Name)
		return core.Place{}, false
	}
	return core.Place{Server: server.Name, Path: style.Clean(p.Path)}, true
}

func copiesFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "copies",
		Register: func(r *appapi.Registrar) error {
			r.Handle(http.MethodPost, "/compare", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					A place `json:"a"`
					B place `json:"b"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				a, found := body.A.find(r, w)
				if !found {
					return
				}
				b, found := body.B.find(r, w)
				if !found {
					return
				}
				ctx, cancel := context.WithTimeout(req.Context(), compareTime)
				defer cancel()
				result, err := r.App().CompareDirs(ctx, a, b, maxCompared)
				if err != nil {
					folderFailed(r, w, err)
					return
				}
				appapi.WriteJSON(w, result)
			})
			return nil
		},
	}
}
