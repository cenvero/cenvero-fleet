// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/webui"
)

const (
	// connectWithin is how long another place of a server has to answer.
	connectWithin = 12 * time.Second
	maxStreams    = 32 // as the setting transfer-streams
)

// connection is how a server is reached, and what is used there.
type connection struct {
	Server      string           `json:"server"`
	Mode        transport.Mode   `json:"mode"`
	Address     string           `json:"address"`
	Port        int              `json:"port"`
	Key         string           `json:"key"`
	Identity    string           `json:"identity"`
	Managed     bool             `json:"managed"`
	DefaultPort int              `json:"default_port"`
	Login       connectionLogin  `json:"login"`
	Transfer    connectionCopies `json:"transfer"`
}

type connectionLogin struct {
	User string `json:"user"`
	Port int    `json:"port"`
	Key  string `json:"key"`
	Sudo bool   `json:"sudo"`
}

type connectionCopies struct {
	Folder  string `json:"folder"`
	Streams int    `json:"streams"`
}

func connectionFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "connection",
		Register: func(r *appapi.Registrar) error {
			r.WatchServers("connection", func(s core.ServerRecord) string {
				return fmt.Sprint(s.Mode, s.Place(), s.Observed.HostKeyFingerprint, s.Agent.Managed, s.Agent.LoginUser, s.Agent.LoginPort, s.Agent.LoginKey, s.Agent.UseSudo, s.FileTransfer)
			})
			r.Handle(http.MethodGet, "/server", func(w http.ResponseWriter, req *http.Request) {
				if server, ok := r.Server(w, req.URL.Query().Get("name")); ok {
					appapi.WriteJSON(w, connectionOf(r.App(), server))
				}
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) { saveConnection(r, w, req) })
			return nil
		},
	}
}

func connectionOf(app *core.App, s core.ServerRecord) connection {
	c := connection{Server: s.Name, Mode: app.ServerMode(s), Identity: s.Observed.HostKeyFingerprint, Managed: s.Agent.Managed, DefaultPort: app.DefaultAgentPort(),
		Login:    connectionLogin{User: cmp.Or(s.Agent.LoginUser, "root"), Port: cmp.Or(s.Agent.LoginPort, 22), Key: s.Agent.LoginKey, Sudo: s.Agent.UseSudo},
		Transfer: connectionCopies{Folder: s.FileTransfer.RemoteDir, Streams: s.FileTransfer.ParallelStreams}}
	if c.Mode == transport.ModeDirect {
		place := s.Place()
		c.Address, c.Port, c.Key = place.Address, place.Port, place.KeyPath
	}
	if c.Login.Key == ownKey(app) {
		c.Login.Key = ""
	}
	return c
}

// ownKey is the path of fleet's own key, which is shown as none.
func ownKey(app *core.App) string {
	return filepath.Join(core.KeysPath(app.ConfigDir), app.Config.Crypto.PrimaryKey)
}

func saveConnection(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Server  string  `json:"server"`
		Address *string `json:"address"`
		Port    *int    `json:"port"`
		Key     *string `json:"key"`
		Login   struct {
			User *string `json:"user"`
			Port *int    `json:"port"`
			Key  *string `json:"key"`
			Sudo *bool   `json:"sudo"`
		} `json:"login"`
		Transfer struct {
			Folder  *string `json:"folder"`
			Streams *int    `json:"streams"`
		} `json:"transfer"`
		Previous *struct {
			Address string `json:"address"`
			Port    int    `json:"port"`
		} `json:"previous"`
		Confirmed bool `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	server, found := r.Server(w, body.Server)
	if !found {
		return
	}
	app := r.App()

	// Everything is looked at before anything is saved.
	for _, key := range []*string{body.Key, body.Login.Key} {
		if key == nil {
			continue
		}
		if *key = strings.TrimSpace(*key); *key != "" {
			whole, err := appapi.KeyFile(*key)
			if err != nil {
				badRequest(w, err.Error())
				return
			}
			*key = whole
		}
	}
	login, copies := server.Agent, server.FileTransfer
	if v := body.Login.User; v != nil {
		if login.LoginUser = strings.TrimSpace(*v); login.LoginUser == "" || strings.HasPrefix(login.LoginUser, "-") || strings.ContainsAny(login.LoginUser, " \t\r\n") {
			badRequest(w, "the user to sign in with must be one word")
			return
		}
	}
	if v := body.Login.Port; v != nil {
		if login.LoginPort = *v; *v < 1 || *v > 65535 {
			badRequest(w, "the SSH port must be a number from 1 to 65535")
			return
		}
	}
	if v := body.Login.Key; v != nil {
		login.LoginKey = *v
	}
	if v := body.Login.Sudo; v != nil {
		login.UseSudo = *v
	}
	if v := body.Transfer.Folder; v != nil {
		copies.RemoteDir = strings.TrimSpace(*v)
		if strings.ContainsAny(copies.RemoteDir, "\r\n\x00") {
			badRequest(w, "the folder cannot be on several lines")
			return
		}
	}
	if v := body.Transfer.Streams; v != nil {
		if copies.ParallelStreams = *v; *v < 0 || *v > maxStreams {
			badRequest(w, fmt.Sprintf("the number of streams must be from 1 to %d, or 0 for Fleet's own choice", maxStreams))
			return
		}
	}

	if body.Address != nil || body.Port != nil || body.Key != nil {
		if app.ServerMode(server) != transport.ModeDirect {
			conflict(w, body.Server+" connects to Fleet itself, so there is no address to change", "")
			return
		}
		from := server.Place()
		if p := body.Previous; p != nil && (p.Address != from.Address || p.Port != from.Port) {
			conflict(w, "The configuration was changed meanwhile, so nothing was saved", "Look at it as it is now.")
			return
		}
		to := from
		if body.Address != nil {
			to.Address = strings.TrimSpace(*body.Address)
		}
		if body.Port != nil {
			to.Port = *body.Port
		}
		if body.Key != nil {
			to.KeyPath = *body.Key
		}
		if to != from && !moveServer(r, w, req.Context(), body.Server, from, to, body.Confirmed) {
			return
		}
	}

	if login != server.Agent || copies != server.FileTransfer {
		if err := app.UpdateServer(body.Server, func(s *core.ServerRecord) error {
			// The rest of it may have changed since.
			s.Agent.LoginUser, s.Agent.LoginPort, s.Agent.LoginKey, s.Agent.UseSudo = login.LoginUser, login.LoginPort, login.LoginKey, login.UseSudo
			s.FileTransfer = copies
			return nil
		}); err != nil {
			r.Failed(w, err)
			return
		}
		_ = app.Audit("server.configure", body.Server, fmt.Sprintf("login_user=%s login_port=%d own_key=%t sudo=%t folder=%q streams=%d",
			login.LoginUser, login.LoginPort, login.LoginKey == "" || login.LoginKey == ownKey(app), login.UseSudo, copies.RemoteDir, copies.ParallelStreams))
	}
	r.Notify("connection", "overview")
	if server, found = r.Server(w, body.Server); found {
		appapi.WriteJSON(w, connectionOf(app, server))
	}
}

// moveServer looks for the agent at another place and saves it. When that is not
// possible it answers the request and returns false.
func moveServer(r *appapi.Registrar, w http.ResponseWriter, ctx context.Context, name string, from, to core.ServerPlace, confirmed bool) bool {
	if err := core.CheckServerPlace(to); err != nil {
		badRequest(w, r.Redact(err.Error()))
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, connectWithin)
	defer cancel()
	switch err := r.App().TryServerPlace(ctx, name, to); {
	case err == nil:
	case errors.Is(err, core.ErrOtherAgent):
		appapi.WriteError(w, http.StatusConflict, "another-server", fmt.Sprintf("Another server than %s answers at %s, port %d", name, to.Address, to.Port),
			"Nothing was saved. If "+name+" was set up anew there, remove it from Fleet and add it again.")
		return false
	case !confirmed:
		appapi.WriteQuestion(w, fmt.Sprintf("%s does not answer at %s, port %d. Save it anyway?", name, to.Address, to.Port), []webui.Condition{{Label: "Why", Value: noAnswer(r)(err)}})
		return false
	}
	err := r.App().MoveServer(name, from, to)
	if errors.Is(err, core.ErrServerRecordConflict) {
		conflict(w, "The configuration was changed meanwhile, so nothing was saved", "Look at it as it is now.")
		return false
	}
	if err != nil {
		r.Failed(w, err)
		return false
	}
	return true
}
