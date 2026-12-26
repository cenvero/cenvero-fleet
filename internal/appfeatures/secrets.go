// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/playbook"
)

const (
	secretLength    = 40 // of one that is made, when nobody says
	maxSecretLength = 4096
	maxSecretValue  = 512 << 10
)

// secretInfo is a secret as the apps see it: everything but the value.
type secretInfo struct {
	Name    string      `json:"name"`
	Created time.Time   `json:"created"` // or when it got a new value by rotating
	UsedBy  []secretUse `json:"used_by"`
}

type secretUse struct {
	Kind string `json:"kind"` // playbook or token
	Name string `json:"name"`
}

func secretsFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "secrets",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			store := core.NewSecretStore(dir)
			books := playbook.NewSecretUse(r.App())
			r.Watch("secrets", core.SecretsPath(dir), core.TokensPath(dir), playbook.OwnFolder(dir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				list, err := store.List()
				if err != nil {
					r.Failed(w, err)
					return
				}
				// What uses them is a help, so a broken playbook or token file
				// does not hide them.
				titles, _ := books.Titles()
				tokens, _ := core.NewTokenStore(dir).List()
				out := make([]secretInfo, len(list))
				for i, meta := range list {
					out[i] = secretInfo{Name: meta.Name, Created: meta.Created, UsedBy: []secretUse{}}
					for _, title := range titles[meta.Name] {
						out[i].UsedBy = append(out[i].UsedBy, secretUse{"playbook", title})
					}
					for _, t := range tokens {
						if slices.Contains(t.AllowSecrets, meta.Name) {
							out[i].UsedBy = append(out[i].UsedBy, secretUse{"token", t.Name})
						}
					}
				}
				appapi.WriteJSON(w, map[string]any{"secrets": out})
			})
			// change answers a request that does something to one secret.
			change := func(path string, do func(body secretRequest, exists bool) (audit, details string, problem error)) {
				r.Handle(http.MethodPost, path, func(w http.ResponseWriter, req *http.Request) {
					var body secretRequest
					if !appapi.ReadJSON(w, req, &body) {
						return
					}
					body.Name = strings.TrimSpace(body.Name)
					if err := core.ValidateSecretName(body.Name); err != nil {
						badRequest(w, err.Error())
						return
					}
					list, err := store.List()
					if err != nil {
						r.Failed(w, err)
						return
					}
					exists := slices.ContainsFunc(list, func(m core.SecretMeta) bool { return m.Name == body.Name })
					action, details, err := do(body, exists)
					if err != nil {
						if answer, known := err.(*answerError); known {
							appapi.WriteError(w, answer.status, answer.code, answer.message, "")
						} else {
							r.Failed(w, err)
						}
						return
					}
					_ = r.App().Audit(action, body.Name, details)
					r.Notify("secrets")
					ok(w)
				})
			}
			taken := &answerError{http.StatusConflict, "exists", "there is a secret of that name already"}
			gone := &answerError{http.StatusNotFound, "not-found", "there is no such secret any more"}
			length := func(body secretRequest) (int, error) {
				n := cmp.Or(body.Length, secretLength)
				if n < 8 || n > maxSecretLength {
					return 0, &answerError{http.StatusBadRequest, "bad-request", fmt.Sprintf("the length must be a number from 8 to %d", maxSecretLength)}
				}
				return n, nil
			}
			change("/set", func(body secretRequest, exists bool) (string, string, error) {
				switch {
				case body.Value == "":
					return "", "", &answerError{http.StatusBadRequest, "bad-request", "the value is empty"}
				case len(body.Value) > maxSecretValue:
					return "", "", &answerError{http.StatusRequestEntityTooLarge, "too-large", "the value is larger than 512 KiB"}
				case body.New && exists:
					return "", "", taken
				}
				return "secret.set", "", store.Set(body.Name, body.Value)
			})
			change("/make", func(body secretRequest, exists bool) (string, string, error) {
				n, err := length(body)
				if err != nil {
					return "", "", err
				}
				if exists {
					return "", "", taken // a new value for it is /rotate
				}
				return "secret.set", fmt.Sprintf("generated length=%d", n), store.Generate(body.Name, n)
			})
			change("/rotate", func(body secretRequest, exists bool) (string, string, error) {
				n, err := length(body)
				if err != nil {
					return "", "", err
				}
				if !exists {
					return "", "", gone
				}
				return "secret.rotate", fmt.Sprintf("length=%d", n), store.Rotate(body.Name, n)
			})
			change("/remove", func(body secretRequest, exists bool) (string, string, error) {
				if !exists {
					return "", "", gone
				}
				return "secret.remove", "", store.Remove(body.Name)
			})
			return nil
		},
	}
}

type secretRequest struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Length int    `json:"length"`
	// New says that there must not be one of that name.
	New bool `json:"new"`
}

// answerError is an error with its answer.
type answerError struct {
	status        int
	code, message string
}

func (e *answerError) Error() string { return e.message }
