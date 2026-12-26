// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"errors"
	"net/http"
	"strings"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/helpers"
	"github.com/cenvero/fleet/internal/webui"
)

func helpersFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "helpers",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			r.Watch("helpers", helpers.Path(dir))
			r.Handle(http.MethodGet, "/agents", func(w http.ResponseWriter, _ *http.Request) {
				type item struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					// Found: the program is on this computer.
					Found bool `json:"found"`
					// State is none, current, old or changed: somebody has changed a
					// file, or it is not Fleet's.
					State string   `json:"state"`
					Files []string `json:"files"`
					Error string   `json:"error,omitempty"`
				}
				out := []item{}
				for _, p := range helpers.Programs() {
					one := item{ID: p.ID, Name: p.Name, Found: p.Found(), Files: []string{}}
					files, err := p.Files("")
					if err == nil {
						one.State, _, err = p.Look(dir)
					}
					if err != nil {
						one.State, one.Error = helpers.StateNone, r.Redact(err.Error())
					}
					for _, f := range files {
						one.Files = append(one.Files, f.Path)
					}
					out = append(out, one)
				}
				appapi.WriteJSON(w, map[string]any{"agents": out})
			})
			do := func(action, question string, what func(p helpers.Program, force bool) ([]string, error)) http.HandlerFunc {
				return func(w http.ResponseWriter, req *http.Request) {
					var body struct {
						ID        string `json:"id"`
						Confirmed bool   `json:"confirmed"`
					}
					if !appapi.ReadJSON(w, req, &body) {
						return
					}
					p, found := helpers.Find(body.ID)
					if !found {
						notFound(w, "Fleet does not know this program")
						return
					}
					copies, err := what(p, body.Confirmed)
					var changed *helpers.ChangedError
					switch {
					case errors.As(err, &changed):
						var conditions []webui.Condition
						for _, file := range changed.Files {
							conditions = append(conditions, webui.Condition{Label: "Not as Fleet has written it", Value: file, Code: true})
						}
						appapi.WriteQuestion(w, question, conditions)
						return
					case err != nil:
						r.Failed(w, err)
						return
					}
					_ = r.App().Audit(action, p.ID, strings.Join(copies, ","))
					r.Notify("helpers")
					appapi.WriteJSON(w, map[string]any{"status": "ok", "copies": orEmpty(copies)})
				}
			}
			r.Handle(http.MethodPost, "/install", do("helper.install", "Somebody has changed these files. They are written anew, and a copy of each is kept beside it",
				func(p helpers.Program, force bool) ([]string, error) {
					_, copies, err := p.Install(dir, "", force)
					return copies, err
				}))
			r.Handle(http.MethodPost, "/remove", do("helper.remove", "Somebody has changed these files. They are deleted, and a copy of each is kept beside it",
				func(p helpers.Program, force bool) ([]string, error) { return p.Remove(dir, force) }))
			return nil
		},
	}
}
