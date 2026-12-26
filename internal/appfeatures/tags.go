// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

const maxTags = 50 // of a server

func tagsFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "tags",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			store := core.NewTagStore(dir)
			r.Watch("tags", core.TagsPath(dir), core.TagGroupsPath(dir))
			r.WatchNames("tags", core.ServersPath(dir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) { listTags(r, store, w) })
			r.Handle(http.MethodPost, "/set", func(w http.ResponseWriter, req *http.Request) { setTags(r, store, w, req) })
			r.Handle(http.MethodGet, "/match", func(w http.ResponseWriter, req *http.Request) {
				expr := req.URL.Query().Get("expr")
				if err := core.CheckTagExpr(expr); err != nil {
					badRequest(w, err.Error())
					return
				}
				names, err := serverNames(r)
				if err == nil {
					names, err = store.ServersMatching(expr, names)
				}
				if err != nil {
					r.Failed(w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"expr": expr, "servers": orEmpty(names)})
			})
			r.Handle(http.MethodPost, "/groups", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Groups   *[]core.TagGroup `json:"groups"`
					Previous *[]core.TagGroup `json:"previous"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if body.Groups == nil {
					badRequest(w, "groups must be the list of all groups")
					return
				}
				if err := core.CheckTagGroups(*body.Groups); err != nil {
					badRequest(w, err.Error())
					return
				}
				err := core.SetTagGroups(dir, *body.Groups, body.Previous)
				if errors.Is(err, core.ErrGroupsChanged) {
					conflict(w, "The groups were changed meanwhile, so nothing was saved", "Look at them as they are now.")
					return
				}
				if err != nil {
					r.Failed(w, err)
					return
				}
				_ = r.App().Audit("tag.groups", "controller", fmt.Sprintf("count=%d", len(*body.Groups)))
				r.Notify("tags")
				ok(w)
			})
			return nil
		},
	}
}

func serverNames(r *appapi.Registrar) ([]string, error) {
	servers, err := r.App().ListServers()
	names := make([]string, len(servers))
	for i, s := range servers {
		names[i] = s.Name
	}
	return names, err
}

func listTags(r *appapi.Registrar, store *core.TagStore, w http.ResponseWriter) {
	names, err := serverNames(r)
	if err != nil {
		r.Failed(w, err)
		return
	}
	groups, err := core.TagGroups(r.App().ConfigDir)
	if err != nil {
		r.Failed(w, err)
		return
	}
	type tagged struct {
		Server string            `json:"server"`
		Tags   map[string]string `json:"tags"`
	}
	type group struct {
		core.TagGroup
		Servers []string `json:"servers"`
	}
	all := store.AllTags()
	servers := make([]tagged, len(names))
	values := map[string][]string{} // of each tag, for suggestions
	for i, name := range names {
		if servers[i] = (tagged{name, all[name]}); servers[i].Tags == nil {
			servers[i].Tags = map[string]string{}
		}
		for key, value := range servers[i].Tags {
			if !slices.Contains(values[key], value) {
				values[key] = append(values[key], value)
			}
		}
	}
	for _, list := range values {
		slices.Sort(list)
	}
	shown := make([]group, len(groups))
	for i, g := range groups {
		matching, _ := store.ServersMatching(g.Expr, names) // it was checked when it was saved
		shown[i] = group{g, orEmpty(matching)}
	}
	appapi.WriteJSON(w, map[string]any{"servers": servers, "tags": values, "groups": shown})
}

// setTags sets some tags of servers and takes those with an empty value away.
// The others stay.
func setTags(r *appapi.Registrar, store *core.TagStore, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server  string            `json:"server"`
		Servers []string          `json:"servers"`
		Tags    map[string]string `json:"tags"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	if len(body.Tags) == 0 || len(body.Tags) > maxTags {
		badRequest(w, fmt.Sprintf("give 1 to %d tags", maxTags))
		return
	}
	tags := make(map[string]string, len(body.Tags))
	for key, value := range body.Tags {
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if err := core.CheckTag(key, value); err != nil {
			badRequest(w, err.Error())
			return
		}
		if len(key) > 100 || len(value) > 200 {
			badRequest(w, "a tag has at most 100 characters, and its value 200")
			return
		}
		tags[key] = value
	}
	if body.Server != "" {
		body.Servers = append(body.Servers, body.Server)
	}
	servers, found := r.Targets(w, body.Servers, "")
	if !found {
		return
	}
	for _, server := range servers {
		if err := store.SetTags(server, tags); err != nil {
			r.Failed(w, err)
			return
		}
		_ = r.App().Audit("tag.set", server, core.TagAuditDetails(tags))
	}
	r.Notify("tags", "overview")
	ok(w)
}
