// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"net/http"

	ansibleapi "github.com/cenvero/fleet/internal/ansible/api"
	"github.com/cenvero/fleet/internal/appapi"
)

func init() { appExtensions = append(appExtensions, ansibleExtension) }

// ansibleExtension adds /api/app/ansible/... to the app's API.
func ansibleExtension() appapi.Extension {
	var api *ansibleapi.API
	return appapi.Extension{
		Feature: "ansible",
		Register: func(r *appapi.Registrar) (err error) {
			if api, err = ansibleapi.New(r.App(), func(topic string) { r.Notify(topic) }); err != nil {
				return err
			}
			for _, route := range api.Routes() {
				r.Handle(route.Method, "/"+route.Path, http.HandlerFunc(api.ServeHTTP))
			}
			return nil
		},
		Busy:  func() int { return api.Busy() },
		Close: func() { api.Close() },
	}
}
