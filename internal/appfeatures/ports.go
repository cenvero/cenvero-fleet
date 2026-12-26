// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
	"github.com/cenvero/fleet/internal/ports"
	"github.com/cenvero/fleet/internal/webui"
)

// portsAge is the age from which the ports of a server are looked at again when
// somebody opens them.
const portsAge = time.Minute

func portsFeature(s *shared) appapi.Extension {
	return appapi.Extension{
		Feature: "ports",
		Register: func(r *appapi.Registrar) error {
			s.ports = newAsked(r.Context(), "", func(ctx context.Context, server core.ServerRecord) (ports.State, error) {
				return ports.Ask(ctx, r.App(), server)
			}, noAnswer(r), func() { r.Notify("ports") })
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, req *http.Request) {
				if known, answer, found := s.portsOf(r, w, req); found {
					if answer["ports"] = known.Value.Items; known.Value.Items == nil {
						answer["ports"] = []ports.Item{}
					}
					appapi.WriteJSON(w, answer)
				}
			})
			r.Handle(http.MethodGet, "/firewall", func(w http.ResponseWriter, req *http.Request) {
				if known, answer, found := s.portsOf(r, w, req); found {
					if answer["rules"] = known.Value.Rules; known.Value.Rules == nil {
						answer["rules"] = []string{}
					}
					appapi.WriteJSON(w, answer)
				}
			})
			r.Handle(http.MethodPost, "/set", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					portChange
					Port     int    `json:"port"`
					Protocol string `json:"protocol"`
					Open     *bool  `json:"open"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				spec := core.PortSpec{Port: body.Port, Proto: core.FirewallProtocol(body.Protocol)}
				if spec.Proto == "" {
					spec.Proto = core.ProtoTCP
				}
				switch {
				case body.Open == nil:
					badRequest(w, `say "open": true or "open": false`)
					return
				case spec.Port < 1 || spec.Port > 65535 || spec.Proto != core.ProtoTCP && spec.Proto != core.ProtoUDP:
					badRequest(w, "a port is a number from 1 to 65535, with the protocol tcp or udp")
					return
				}
				s.changePorts(r, w, body.portChange, func(c ports.Changer, server core.ServerRecord) (*guards.Item, error) {
					return c.Set(req.Context(), server.Name, spec, *body.Open)
				})
			})
			r.Handle(http.MethodPost, "/firewall", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					portChange
					Enabled *bool `json:"enabled"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if body.Enabled == nil {
					badRequest(w, `say "enabled": true or "enabled": false`)
					return
				}
				s.changePorts(r, w, body.portChange, func(c ports.Changer, server core.ServerRecord) (*guards.Item, error) {
					return c.Switch(req.Context(), server, *body.Enabled, body.Confirmed)
				})
			})
			r.Handle(http.MethodPost, "/rule", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					portChange
					Rule string `json:"rule"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				s.changePorts(r, w, body.portChange, func(c ports.Changer, server core.ServerRecord) (*guards.Item, error) {
					return c.AddRule(req.Context(), server.Name, body.Rule)
				})
			})
			return nil
		},
		Close: func() {
			if s.ports != nil {
				s.ports.wait()
			}
		},
	}
}

// portsOf returns what is known about the server of a request, with the parts
// every answer has. It answers the request when there is no such server.
func (s *shared) portsOf(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) (answer[ports.State], map[string]any, bool) {
	server, found := r.Server(w, req.URL.Query().Get("server"))
	if !found {
		return answer[ports.State]{}, nil, false
	}
	age := portsAge
	if req.URL.Query().Get("refresh") == "1" {
		age = 0
	}
	s.ports.refresh([]core.ServerRecord{server}, age)
	s.ports.firstAnswer(req.Context(), server.Name, firstLook)
	known, asking := s.ports.look(server.Name)
	out := map[string]any{"server": server.Name, "refreshing": asking}
	if !known.AsOf.IsZero() {
		out["as_of"], out["firewall"] = known.AsOf, known.Value.Firewall
	}
	if known.Error != "" {
		out["error"] = known.Error
	}
	return known, out, true
}

// portChange is what every change of a firewall has in its request.
type portChange struct {
	Server    string `json:"server"`
	Minutes   int    `json:"minutes"`
	Confirmed bool   `json:"confirmed"`
}

func (s *shared) changePorts(r *appapi.Registrar, w http.ResponseWriter, body portChange, change func(ports.Changer, core.ServerRecord) (*guards.Item, error)) {
	after, valid := goBackAfter(w, body.Minutes)
	if !valid {
		return
	}
	server, found := r.Server(w, body.Server)
	if !found {
		return
	}
	item, err := change(ports.Changer{App: r.App(), Guards: s.guards, Policy: r.Policy(body.Confirmed), After: after}, server)
	s.ports.again(server)
	if err != nil {
		portsFailed(r, w, err)
		return
	}
	writeChange(w, item)
}

// writeChange answers with a change that goes back by itself, or with none when
// it was so already.
func writeChange(w http.ResponseWriter, item *guards.Item) {
	out := map[string]any{"changed": item != nil}
	if item != nil {
		out["guard"] = item
	}
	appapi.WriteJSON(w, out)
}

func portsFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	var refusal *appapi.PolicyError
	var lockout *core.AgentLockoutError
	var still *core.PortStillOpenError
	var cut *ports.CutOffError
	switch {
	case errors.As(err, &refusal):
		r.Failed(w, refusal)
	case errors.As(err, &cut):
		conditions := make([]webui.Condition, len(cut.Programs))
		for i, program := range cut.Programs {
			conditions[i] = webui.Condition{Label: "Cut off", Value: program}
		}
		appapi.WriteQuestion(w, "These cannot be reached from outside any more once the firewall is on", conditions)
	case errors.As(err, &lockout):
		appapi.WriteError(w, http.StatusConflict, "lockout", "Fleet could lose the server with this change, so it was not made", r.Redact(lockout.Reason))
	case errors.As(err, &still):
		conflict(w, "It would still be open, as another rule opens it too, so nothing was changed", still.Rule)
	case errors.Is(err, core.ErrFirewallAcceptsAll):
		conflict(w, "The firewall lets everything in, so one port cannot be closed", "")
	case errors.Is(err, core.ErrNoFirewall):
		conflict(w, "There is no firewall there that Fleet knows, so every port is open", "")
	case errors.Is(err, core.ErrCannotSwitchOff), errors.Is(err, ports.ErrOnlyUFW):
		unsupported(w, err.Error())
	case errors.Is(err, ports.ErrBadRule):
		badRequest(w, err.Error())
	default:
		guardFailed(r, w, err)
	}
}
