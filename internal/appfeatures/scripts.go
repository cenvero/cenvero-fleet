// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

const maxScript = 256 << 10

type scriptInfo struct {
	Name string `json:"name"`
	// Title is its first comment.
	Title   string    `json:"title,omitempty"`
	Lines   int       `json:"lines"`
	Changed time.Time `json:"changed"`
	Text    *string   `json:"text,omitempty"`
}

func showScript(a core.Automation, text bool) scriptInfo {
	info := scriptInfo{Name: a.Name, Changed: a.Changed}
	for line := range strings.Lines(a.Text) {
		info.Lines++
		line = strings.TrimSpace(line)
		if comment, ok := strings.CutPrefix(line, "#"); ok && info.Title == "" && !strings.HasPrefix(line, "#!") {
			info.Title = cutTitle(strings.TrimSpace(strings.TrimLeft(comment, "#")))
		}
	}
	if text {
		info.Text = &a.Text
	}
	return info
}

func cutTitle(title string) string {
	if len(title) > maxTitleSize {
		title = strings.ToValidUTF8(title[:maxTitleSize], "") + "…"
	}
	return title
}

func scriptsFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "scripts",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			r.Watch("scripts", core.AutomationsPath(dir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				all, err := core.Automations(dir)
				if err != nil {
					r.Failed(w, err)
					return
				}
				out := make([]scriptInfo, len(all))
				for i, a := range all {
					out[i] = showScript(a, false)
				}
				appapi.WriteJSON(w, map[string]any{"scripts": out})
			})
			r.Handle(http.MethodGet, "/script", func(w http.ResponseWriter, req *http.Request) {
				a, err := core.ReadAutomation(dir, req.URL.Query().Get("name"))
				if err != nil {
					scriptFailed(r, w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"script": showScript(a, true)})
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Name     string  `json:"name"`
					Text     string  `json:"text"`
					New      bool    `json:"new"`
					Previous *string `json:"previous"` // its text as it was read
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if len(body.Text) > maxScript {
					appapi.WriteError(w, http.StatusRequestEntityTooLarge, "too-large", fmt.Sprintf("a script has at most %d KiB", maxScript>>10), "")
					return
				}
				now, err := core.ReadAutomation(dir, body.Name)
				switch {
				case body.New && err == nil:
					appapi.WriteError(w, http.StatusConflict, "exists", "there is a script of that name already", "")
					return
				case body.Previous != nil && (err != nil || now.Text != *body.Previous):
					conflict(w, "The script was changed meanwhile, so nothing was saved", "Look at it as it is now.")
					return
				}
				details, err := core.SaveAutomation(dir, body.Name, []byte(strings.ReplaceAll(body.Text, "\r\n", "\n")))
				if err != nil {
					scriptFailed(r, w, err)
					return
				}
				_ = r.App().Audit("automation.set", body.Name, details)
				r.Notify("scripts", "glance")
				ok(w)
			})
			r.Handle(http.MethodPost, "/remove", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Name string `json:"name"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if err := core.RemoveAutomation(dir, body.Name); err != nil {
					scriptFailed(r, w, err)
					return
				}
				_ = r.App().Audit("automation.remove", body.Name, "")
				r.Notify("scripts", "glance")
				ok(w)
			})
			r.Handle(http.MethodPost, "/run", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Name      string   `json:"name"`
					Servers   []string `json:"servers"`
					Expr      string   `json:"expr"`
					All       bool     `json:"all"`
					Secrets   []string `json:"secrets"`
					TimeoutS  int      `json:"timeout_s"`
					Confirmed bool     `json:"confirmed"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if body.Name == "" {
					badRequest(w, "say which script")
					return
				}
				r.RunScript(w, appapi.ExecRequest{Script: body.Name, Servers: body.Servers, Expr: body.Expr, All: body.All, Secrets: body.Secrets, TimeoutS: body.TimeoutS, Confirmed: body.Confirmed})
			})
			return nil
		},
	}
}

func scriptFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	if errors.Is(err, fs.ErrNotExist) {
		notFound(w, "there is no such script any more")
		return
	}
	badRequest(w, r.Redact(err.Error()))
}
