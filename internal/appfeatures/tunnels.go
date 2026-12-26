// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/ports"
	"github.com/cenvero/fleet/internal/tunnels"
)

// service is something a tunnel could lead to.
type service struct {
	Port    int    `json:"port"`
	Name    string `json:"name,omitempty"`
	Program string `json:"program,omitempty"`
	// Host is where it listens, when that is not all of the server.
	Host string `json:"host,omitempty"`
	Web  bool   `json:"web"`
}

func tunnelsFeature(s *shared) appapi.Extension {
	var k *tunnels.Keeper
	return appapi.Extension{
		Feature: "tunnels",
		Wanted:  tunnels.Wanted,
		Register: func(r *appapi.Registrar) (err error) {
			if k, err = tunnels.New(r.Context(), r.App(), func() { r.Notify("tunnels") }); err != nil {
				return err
			}
			open := func() []tunnels.Tunnel {
				return slices.DeleteFunc(k.List(), func(t tunnels.Tunnel) bool { return t.State != tunnels.StateOpen && t.State != tunnels.StateConnecting })
			}
			r.ShowGlance(func() any {
				list := open()
				out := map[string]any{"open": len(list)}
				if len(list) > 0 {
					t := list[0]
					out["first"] = map[string]any{"name": t.Name, "server": t.Server, "port": t.Port, "local_port": t.LocalPort}
				}
				return out
			})
			r.ShowNow(func() (out []appapi.NowItem) {
				for _, t := range open() {
					n := appapi.NowItem{ID: t.ID, Kind: "tunnel", Title: t.Name, Server: t.Server, State: appapi.NowOpen, Started: t.Since, Detail: t.Error}
					if n.Detail == "" {
						n.Detail = fmt.Sprintf("localhost:%d", t.LocalPort)
					}
					out = append(out, n)
				}
				return out
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				appapi.WriteJSON(w, map[string]any{"tunnels": k.List()})
			})
			r.Handle(http.MethodGet, "/suggest", func(w http.ResponseWriter, req *http.Request) { suggestTunnels(s, r, w, req) })
			r.Handle(http.MethodPost, "/open", func(w http.ResponseWriter, req *http.Request) { openTunnel(r, k, w, req) })
			r.Handle(http.MethodPost, "/close", func(w http.ResponseWriter, req *http.Request) {
				t, err := k.Close(req.URL.Query().Get("id"))
				if err != nil {
					tunnelFailed(r, w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"tunnel": t})
			})
			r.Handle(http.MethodPost, "/forget", func(w http.ResponseWriter, req *http.Request) {
				if err := k.Forget(req.URL.Query().Get("id")); err != nil {
					tunnelFailed(r, w, err)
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

func openTunnel(r *appapi.Registrar, k *tunnels.Keeper, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Name      string `json:"name"`
		Server    string `json:"server"`
		Host      string `json:"host"`
		Port      int    `json:"port"`
		LocalPort int    `json:"local_port"`
		Keep      bool   `json:"keep"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	server, found := r.Server(w, body.Server)
	if !found {
		return
	}
	if body.Name == "" {
		body.Name, _ = ports.Name(body.Port, "")
	}
	t, err := k.Open(req.Context(), tunnels.Request{Name: body.Name, Server: server.Name, Host: body.Host, Port: body.Port, LocalPort: body.LocalPort, Keep: body.Keep})
	if err != nil {
		tunnelFailed(r, w, err)
		return
	}
	appapi.WriteJSON(w, map[string]any{"tunnel": t})
}

func tunnelFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	var bad *tunnels.BadRequestError
	switch {
	case errors.Is(err, tunnels.ErrGone):
		notFound(w, err.Error())
	case errors.Is(err, tunnels.ErrReverse):
		unsupported(w, err.Error())
	case errors.Is(err, tunnels.ErrTooMany):
		appapi.WriteError(w, http.StatusTooManyRequests, "busy", err.Error(), "")
	case errors.As(err, &bad):
		badRequest(w, err.Error())
	default:
		r.Failed(w, err)
	}
}

func suggestTunnels(s *shared, r *appapi.Registrar, w http.ResponseWriter, req *http.Request) {
	server, found := r.Server(w, req.URL.Query().Get("server"))
	if !found {
		return
	}
	age := portsAge
	if req.URL.Query().Get("refresh") == "1" {
		age = 0
	}
	s.ports.refresh([]core.ServerRecord{server}, age)
	s.ports.firstAnswer(req.Context(), server.Name, firstLook)
	known, asking := s.ports.look(server.Name)
	services := []service{}
	for _, item := range known.Value.Items {
		// Fleet's own port leads nowhere, and names are looked up without a tunnel.
		if item.Listening && item.Protocol == "tcp" && !item.Yours && item.Name != "DNS" {
			services = append(services, service{Port: item.Port, Name: item.Name, Program: item.Program, Host: item.Address, Web: item.Web})
		}
	}
	slices.SortStableFunc(services, func(a, b service) int { // those with a name first
		rank := func(s service) int {
			if s.Name == "" {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Port, b.Port))
	})
	appapi.WriteJSON(w, struct {
		Services   []service `json:"services"`
		AsOf       time.Time `json:"as_of,omitzero"`
		Error      string    `json:"error,omitempty"`
		Refreshing bool      `json:"refreshing"`
	}{services, known.AsOf, known.Error, asking})
}
