// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
)

const (
	maxTemplateItems = 200
	maxDescription   = 500
)

// templateText is a template as the apps read and write it.
type templateText struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Services    []core.TemplateService `json:"services"`
	Ports       []int                  `json:"ports"`
	Rules       []string               `json:"rules"`
	// Firewall is whether it switches the firewall on or off; left out when it
	// does neither.
	Firewall *bool `json:"firewall,omitempty"`
}

func showTemplate(name string, t core.ServerTemplate) templateText {
	out := templateText{Name: name, Description: t.Description, Services: t.Services, Ports: t.Firewall.OpenPorts, Rules: orEmpty(t.Firewall.Rules), Firewall: t.Firewall.Enabled}
	if out.Services == nil {
		out.Services = []core.TemplateService{}
	}
	if out.Ports == nil {
		out.Ports = []int{}
	}
	return out
}

func (t templateText) template() core.ServerTemplate {
	return core.ServerTemplate{Name: t.Name, Description: t.Description, Services: t.Services, Firewall: core.TemplateFirewall{Enabled: t.Firewall, OpenPorts: t.Ports, Rules: t.Rules}}
}

// planned is one thing a template would do.
type planned struct {
	Title string `json:"title"`
	// State is new, or same when it is so already.
	State string `json:"state"`
}

func templatesFeature(s *shared) appapi.Extension {
	return appapi.Extension{
		Feature: "templates",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			r.Watch("templates", core.TemplatesPath(app.ConfigDir))
			r.WatchServers("templates", func(s core.ServerRecord) string { return s.LastTemplate })
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				names, err := app.ListTemplates()
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					r.Failed(w, err)
					return
				}
				servers, err := app.ListServers()
				if err != nil {
					r.Failed(w, err)
					return
				}
				type item struct {
					Name        string   `json:"name"`
					Description string   `json:"description,omitempty"`
					Services    int      `json:"services"`
					Ports       []int    `json:"ports"`
					Rules       int      `json:"rules"`
					UsedBy      []string `json:"used_by"`
					Error       string   `json:"error,omitempty"`
				}
				out := []item{}
				for _, name := range names {
					if strings.HasPrefix(name, ".") {
						continue
					}
					t, err := app.ReadTemplate(name)
					one := item{Name: name, Description: t.Description, Services: len(t.Services), Ports: showTemplate(name, t).Ports, Rules: len(t.Firewall.Rules), UsedBy: []string{}}
					if err != nil {
						one.Error = r.Redact(err.Error())
					}
					for _, server := range servers {
						if server.LastTemplate == name {
							one.UsedBy = append(one.UsedBy, server.Name)
						}
					}
					out = append(out, one)
				}
				appapi.WriteJSON(w, map[string]any{"templates": out})
			})
			r.Handle(http.MethodGet, "/template", func(w http.ResponseWriter, req *http.Request) {
				if t, found := findTemplate(r, w, req.URL.Query().Get("name")); found {
					appapi.WriteJSON(w, map[string]any{"template": showTemplate(req.URL.Query().Get("name"), t)})
				}
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) { saveTemplate(r, w, req) })
			r.Handle(http.MethodPost, "/remove", func(w http.ResponseWriter, req *http.Request) {
				name := req.URL.Query().Get("name")
				if _, err := app.ReadTemplate(name); errors.Is(err, fs.ErrNotExist) {
					notFound(w, "there is no such template any more")
					return
				}
				if err := app.RemoveTemplate(name); err != nil {
					r.Failed(w, err)
					return
				}
				r.Notify("templates", "glance")
				ok(w)
			})
			plan := func(w http.ResponseWriter, req *http.Request) (body templateRequest, t core.ServerTemplate, steps []planned, found bool) {
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if t, found = findTemplate(r, w, body.Name); !found {
					return
				}
				server, found := r.Server(w, body.Server)
				if !found {
					return body, t, nil, false
				}
				body.Server = server.Name
				ctx, cancel := context.WithTimeout(req.Context(), askLimit)
				defer cancel()
				steps, err := planTemplate(ctx, app, server, t)
				if err != nil {
					lost(r, w, err)
					return body, t, nil, false
				}
				return body, t, steps, true
			}
			r.Handle(http.MethodPost, "/plan", func(w http.ResponseWriter, req *http.Request) {
				if _, _, steps, found := plan(w, req); found {
					appapi.WriteJSON(w, map[string]any{"steps": steps, "changes": changesOf(steps)})
				}
			})
			r.Handle(http.MethodPost, "/apply", func(w http.ResponseWriter, req *http.Request) {
				body, t, steps, found := plan(w, req)
				if !found || r.Refused(w, body.Confirmed, templateCommands(t)...) {
					return
				}
				if !body.Confirmed {
					var conditions []webui.Condition
					for _, step := range steps {
						if step.State != "same" {
							conditions = append(conditions, webui.Condition{Label: "This changes", Value: step.Title})
						}
					}
					message := "Nothing changes on " + body.Server + ", but its services are looked after from now on"
					if len(conditions) > 0 {
						message = body.Server + " is set up as " + body.Name + " says"
					}
					appapi.WriteQuestion(w, message, conditions)
					return
				}
				err := app.ApplyTemplate(body.Server, body.Name)
				if record, recordErr := app.GetServer(body.Server); recordErr == nil {
					s.ports.again(record)
				}
				r.Notify("templates", "overview")
				if err != nil {
					templateFailed(r, w, err)
					return
				}
				ok(w)
			})
			return nil
		},
	}
}

type templateRequest struct {
	Name      string `json:"name"`
	Server    string `json:"server"`
	Confirmed bool   `json:"confirmed"`
}

func changesOf(steps []planned) int {
	n := 0
	for _, step := range steps {
		if step.State != "same" {
			n++
		}
	}
	return n
}

func findTemplate(r *appapi.Registrar, w http.ResponseWriter, name string) (core.ServerTemplate, bool) {
	t, err := r.App().ReadTemplate(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		notFound(w, "there is no such template any more")
	case err != nil:
		badRequest(w, r.Redact(err.Error()))
	}
	return t, err == nil
}

func saveTemplate(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) {
	var body struct {
		templateText
		New      bool          `json:"new"`
		Previous *templateText `json:"previous"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	switch {
	case len(body.Services)+len(body.Ports)+len(body.Rules) > maxTemplateItems:
		badRequest(w, fmt.Sprintf("a template can have at most %d services, ports and rules", maxTemplateItems))
		return
	case len(body.Description) > maxDescription:
		badRequest(w, fmt.Sprintf("a description has at most %d characters", maxDescription))
		return
	}
	now, err := r.App().ReadTemplate(body.Name)
	exists := !errors.Is(err, fs.ErrNotExist)
	switch {
	case body.New && exists:
		appapi.WriteError(w, http.StatusConflict, "exists", "there is a template of that name already", "")
		return
	case body.Previous != nil && (err != nil || !reflect.DeepEqual(tidyTemplate(showTemplate(body.Name, now)), tidyTemplate(*body.Previous))):
		conflict(w, "The template was changed meanwhile, so nothing was saved", "Look at it as it is now.")
		return
	}
	if err := r.App().SaveTemplate(body.Name, body.template()); err != nil {
		badRequest(w, r.Redact(err.Error()))
		return
	}
	r.Notify("templates", "glance")
	ok(w)
}

// tidyTemplate makes two that say the same the same.
func tidyTemplate(t templateText) templateText { return showTemplate("", t.template()) }

// templateCommands are what the agent runs for a template, for the command
// policy.
func templateCommands(t core.ServerTemplate) []string {
	var out []string
	for _, port := range t.Firewall.OpenPorts {
		out = append(out, fmt.Sprintf("ufw allow %d", port))
	}
	for _, rule := range t.Firewall.Rules {
		out = append(out, "ufw "+rule)
	}
	if on := t.Firewall.Enabled; on != nil {
		out = append(out, map[bool]string{true: "ufw --force enable", false: "ufw disable"}[*on])
	}
	for _, s := range t.Services {
		if s.Action != "" {
			out = append(out, "systemctl "+s.Action+" "+s.Name)
		}
	}
	return out
}

// planTemplate says what a template would change on a server. It changes nothing.
func planTemplate(ctx context.Context, app *core.App, server core.ServerRecord, t core.ServerTemplate) ([]planned, error) {
	steps := []planned{}
	add := func(same bool, format string, args ...any) {
		state := "new"
		if same {
			state = "same"
		}
		steps = append(steps, planned{fmt.Sprintf(format, args...), state})
	}
	if f := t.Firewall; len(f.OpenPorts)+len(f.Rules) > 0 || f.Enabled != nil {
		view, err := app.ReadFirewall(ctx, server.Name)
		if err != nil {
			return nil, err
		}
		for _, port := range f.OpenPorts {
			from, open := view.Admits(core.PortSpec{Port: port, Proto: core.ProtoTCP})
			add(view.Active && open && from == core.Anywhere, "Open port %d", port)
		}
		for _, rule := range f.Rules {
			add(slices.Contains(view.Rules, "ufw "+rule), "Add the firewall rule %s", rule)
		}
		if f.Enabled != nil {
			add(view.Active == *f.Enabled, "%s", map[bool]string{true: "Switch the firewall on", false: "Switch the firewall off"}[*f.Enabled])
		}
	}
	for _, s := range t.Services {
		known := slices.ContainsFunc(server.Services, func(have core.ServiceRecord) bool {
			return have.Name == s.Name && have.Critical == s.Critical && (s.LogPath == "" || have.LogPath == s.LogPath)
		})
		name := strings.TrimSuffix(s.Name, ".service")
		add(known, "Look after the service %s", name)
		if s.Action != "" {
			add(false, "%s%s %s", strings.ToUpper(s.Action[:1]), s.Action[1:], name)
		}
	}
	return steps, nil
}

func templateFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	var lockout *core.AgentLockoutError
	if errors.As(err, &lockout) {
		appapi.WriteError(w, http.StatusConflict, "lockout", "Fleet would lose this server, so it was stopped there", r.Redact(err.Error()))
		return
	}
	appapi.WriteError(w, http.StatusBadGateway, "failed", "It was stopped by an error. What was done before that stays", r.Redact(err.Error()))
}
