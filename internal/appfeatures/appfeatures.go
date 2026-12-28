// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appfeatures serves to the apps what the command line can do besides
// servers, files and playbooks, from tunnels to folders that are kept the same.
// The logic is in the packages the command line uses, too; here are the requests
// and answers, which docs/app-api.md describes.
package appfeatures

import (
	"net/http"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/guards"
	"github.com/cenvero/fleet/internal/ports"
	"github.com/cenvero/fleet/internal/serverwork"
)

// Extensions are the features, each with its own routes. What several of them
// need belongs to one of them, which is registered before the others.
// ensureHelper starts the background helper, which keeps an eye on jobs.
func Extensions(ensureHelper func(configDir string)) []appapi.Extension {
	s := &shared{}
	return []appapi.Extension{guardsFeature(s), portsFeature(s), tunnelsFeature(s), jobsFeature(ensureHelper), schedulesFeature(ensureHelper),
		secretsFeature(), tokensFeature(), rulesFeature(), keysFeature(), tagsFeature(),
		healthFeature(), inventoryFeature(), driftFeature(s), copiesFeature(), syncsFeature(),
		notifyFeature(), backupsFeature(ensureHelper), templatesFeature(s), scriptsFeature(), agentsFeature(), enrollFeature(), connectionFeature(), settingsFeature(), helpersFeature()}
}

type shared struct {
	guards *guards.Keeper
	ports  *asked[ports.State]
}

func ok(w http.ResponseWriter) { appapi.WriteJSON(w, map[string]string{"status": "ok"}) }

func badRequest(w http.ResponseWriter, message string) {
	appapi.WriteError(w, http.StatusBadRequest, "bad-request", message, "")
}

func notFound(w http.ResponseWriter, message string) {
	appapi.WriteError(w, http.StatusNotFound, "not-found", message, "")
}

func conflict(w http.ResponseWriter, message, hint string) {
	appapi.WriteError(w, http.StatusConflict, "conflict", message, hint)
}

func unsupported(w http.ResponseWriter, message string) {
	appapi.WriteError(w, http.StatusNotImplemented, "unsupported", message, "")
}

// lost answers for a server that did not do what it was asked: with why in a few
// words, and the technical text as the hint.
func lost(r *appapi.Registrar, w http.ResponseWriter, err error) {
	text := r.Redact(err.Error())
	why := serverwork.WhyNoAnswer(text)
	if why != serverwork.NoAnswer {
		why, text = text, ""
	}
	appapi.WriteError(w, http.StatusBadGateway, "failed", why, text)
}

// noAnswer puts why a server did not answer into a few words.
func noAnswer(r *appapi.Registrar) func(error) string {
	return func(err error) string { return serverwork.WhyNoAnswer(r.Redact(err.Error())) }
}
