// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"net/http"

	"github.com/cenvero/fleet/internal/appapi"
	playbookapi "github.com/cenvero/fleet/internal/playbook/api"
)

func init() { appExtensions = append(appExtensions, playbookExtension) }

// playbookExtension adds /api/app/playbooks/... to the app's API.
func playbookExtension() appapi.Extension {
	var api *playbookapi.API
	return appapi.Extension{
		Feature: "playbooks",
		Register: func(r *appapi.Registrar) error {
			api = playbookapi.New(r.App(), func(topic string) { r.Notify(topic) })
			for _, route := range api.Routes() {
				r.Handle(route.Method, "/"+route.Path, http.HandlerFunc(api.ServeHTTP))
			}
			return nil
		},
		Busy:  func() int { return api.Busy() },
		Close: func() { api.Close() },
	}
}
