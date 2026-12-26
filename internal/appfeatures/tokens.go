// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

const maxTokenActivity = 200

// tokenInfo is a token as the apps see it: neither its value nor what it is
// recognised by.
type tokenInfo struct {
	Prefix             string     `json:"prefix"`
	Name               string     `json:"name"`
	Kind               string     `json:"kind,omitempty"`
	Servers            []string   `json:"servers"`
	Groups             []string   `json:"groups"`
	AllowCommands      []string   `json:"allow_commands"`
	DenyCommands       []string   `json:"deny_commands"`
	AllowSecrets       []string   `json:"allow_secrets"`
	ReadOnlyDefault    bool       `json:"read_only_default"`
	DestructiveAllowed bool       `json:"destructive_allowed"`
	Scoped             bool       `json:"scoped"` // false: it may do everything
	Created            time.Time  `json:"created"`
	Expires            time.Time  `json:"expires,omitzero"`
	Expired            bool       `json:"expired,omitempty"`
	Use                appapi.Use `json:"use"`
}

func orEmpty(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func showToken(t core.Token) tokenInfo {
	return tokenInfo{Prefix: t.Prefix, Name: t.Name, Kind: t.Kind, Servers: orEmpty(t.Servers), Groups: orEmpty(t.Groups), AllowCommands: orEmpty(t.AllowCommands), DenyCommands: orEmpty(t.DenyCommands),
		AllowSecrets: orEmpty(t.AllowSecrets), ReadOnlyDefault: t.ReadOnlyDefault, DestructiveAllowed: t.DestructiveAllowed, Scoped: t.IsScoped(), Created: t.Created,
		Expires: t.Expires, Expired: !t.Expires.IsZero() && !time.Now().Before(t.Expires)}
}

func tokensFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "tokens",
		Register: func(r *appapi.Registrar) error {
			store := core.NewTokenStore(r.App().ConfigDir)
			// What tokens do is in the audit log, so their use changes with it.
			r.Watch("tokens", core.TokensPath(r.App().ConfigDir), core.AuditLogPath(r.App().ConfigDir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				tokens, err := store.List()
				if err != nil {
					r.Failed(w, err)
					return
				}
				made := map[string]time.Time{}
				for _, t := range tokens {
					made[t.Name] = t.Created
				}
				used, err := r.TokenUse(made)
				if err != nil {
					r.Failed(w, err)
					return
				}
				out := make([]tokenInfo, len(tokens))
				for i, t := range tokens {
					out[i] = showToken(t)
					out[i].Use = used[t.Name]
				}
				appapi.WriteJSON(w, map[string]any{"tokens": out})
			})
			r.Handle(http.MethodPost, "/create", func(w http.ResponseWriter, req *http.Request) { createToken(r, store, w, req) })
			r.Handle(http.MethodPost, "/revoke", func(w http.ResponseWriter, req *http.Request) {
				t, found := findToken(r, store, w, req)
				if !found {
					return
				}
				if _, err := store.RevokeRef(t.Hash); err != nil {
					r.Failed(w, err)
					return
				}
				_ = r.App().Audit("token.revoke", t.Name, "id="+t.Prefix+"…")
				r.Notify("tokens")
				ok(w)
			})
			r.Handle(http.MethodGet, "/activity", func(w http.ResponseWriter, req *http.Request) {
				t, found := findToken(r, store, w, req)
				if !found {
					return
				}
				entries, err := r.TokenActivity(t.Name, t.Created, maxTokenActivity)
				if err != nil {
					r.Failed(w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"entries": entries})
			})
			return nil
		},
	}
}

var tokenPrefix = regexp.MustCompile(`^[0-9a-f]{8}$`)

// findToken returns the token whose value begins with ?prefix=. When there is
// none, or more than one, it answers the request and returns false.
func findToken(r *appapi.Registrar, store *core.TokenStore, w http.ResponseWriter, req *http.Request) (core.Token, bool) {
	prefix := req.URL.Query().Get("prefix")
	if !tokenPrefix.MatchString(prefix) { // what it is may be a whole token, so it is not repeated
		badRequest(w, "prefix must be the first 8 characters of a token")
		return core.Token{}, false
	}
	tokens, err := store.List()
	if err != nil {
		r.Failed(w, err)
		return core.Token{}, false
	}
	tokens = slices.DeleteFunc(tokens, func(t core.Token) bool { return t.Prefix != prefix })
	switch len(tokens) {
	case 0:
		notFound(w, "there is no such token any more")
	case 1:
		return tokens[0], true
	default:
		conflict(w, "more than one token begins like this", "Revoke the one you mean by its name, with `fleet token revoke`.")
	}
	return core.Token{}, false
}

func createToken(r *appapi.Registrar, store *core.TokenStore, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Name               string    `json:"name"`
		Kind               string    `json:"kind"`
		Servers            []string  `json:"servers"`
		Groups             []string  `json:"groups"`
		AllowCommands      []string  `json:"allow_commands"`
		DenyCommands       []string  `json:"deny_commands"`
		AllowSecrets       []string  `json:"allow_secrets"`
		ReadOnlyDefault    bool      `json:"read_only_default"`
		DestructiveAllowed bool      `json:"destructive_allowed"`
		Expires            time.Time `json:"expires"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	clean := func(items []string) []string {
		var out []string
		for _, item := range items {
			if item = strings.TrimSpace(item); item != "" && !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
		return out
	}
	t := core.Token{Name: strings.TrimSpace(body.Name), Kind: body.Kind, Servers: clean(body.Servers), Groups: clean(body.Groups), AllowCommands: clean(body.AllowCommands),
		DenyCommands: clean(body.DenyCommands), AllowSecrets: clean(body.AllowSecrets), ReadOnlyDefault: body.ReadOnlyDefault, DestructiveAllowed: body.DestructiveAllowed, Expires: body.Expires}
	// A slip in a scope makes a token that is of no use, or of more use than
	// was meant once something gets that name.
	if len(t.Servers) > 0 {
		if _, found := r.Targets(w, t.Servers, ""); !found {
			return
		}
	}
	for _, expr := range t.Groups {
		if err := core.CheckTagExpr(expr); err != nil {
			badRequest(w, err.Error())
			return
		}
	}
	for _, command := range t.AllowCommands {
		if !core.IsTopLevelCommand(command) {
			badRequest(w, fmt.Sprintf("%q is not a fleet command, so allowing it would allow nothing", command))
			return
		}
	}
	if len(t.AllowSecrets) > 0 {
		secrets, err := core.NewSecretStore(r.App().ConfigDir).List()
		if err != nil {
			r.Failed(w, err)
			return
		}
		for _, name := range t.AllowSecrets {
			if !slices.ContainsFunc(secrets, func(m core.SecretMeta) bool { return m.Name == name }) {
				badRequest(w, fmt.Sprintf("there is no secret named %q", name))
				return
			}
		}
	}
	tokens, err := store.List()
	if err != nil {
		r.Failed(w, err)
		return
	}
	if slices.ContainsFunc(tokens, func(have core.Token) bool { return have.Name == t.Name }) {
		appapi.WriteError(w, http.StatusConflict, "exists", "there is a token of that name already", "The audit log tells tokens apart by their names.")
		return
	}
	created, err := store.Create(t)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	_ = r.App().Audit("token.create", created.Name, created.AuditDetails())
	r.Notify("tokens")
	// The only time its value is anywhere. The answer is not cached (no answer
	// of the endpoint is).
	appapi.WriteJSON(w, map[string]any{"token": showToken(created), "value": created.ID})
}
