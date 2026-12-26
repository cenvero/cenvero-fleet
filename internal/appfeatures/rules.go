// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

func rulesFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "rules",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			r.Watch("rules", core.CmdPolicyPath(dir), core.PolicyPath(dir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				rules, err := core.ReadRules(dir)
				if err != nil {
					rulesFailed(r, w, err)
					return
				}
				appapi.WriteJSON(w, rules)
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					// Pointers, as a list that was forgotten must not take all
					// rules of its kind away.
					Never     *[]string   `json:"never"`
					Ask       *[]string   `json:"ask"`
					Hide      *[]string   `json:"hide"`
					HideUsual *bool       `json:"hide_usual"`
					Previous  *core.Rules `json:"previous"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if body.Never == nil || body.Ask == nil || body.Hide == nil || body.HideUsual == nil {
					badRequest(w, "never, ask, hide and hide_usual are all required")
					return
				}
				rules := core.Rules{Never: *body.Never, Ask: *body.Ask, Hide: *body.Hide, HideUsual: *body.HideUsual}
				if err := rules.Check(); err != nil {
					badRequest(w, err.Error())
					return
				}
				before, err := core.SaveRules(dir, rules, body.Previous)
				if errors.Is(err, core.ErrRulesChanged) {
					conflict(w, "The rules were changed meanwhile, so nothing was saved", "Look at them as they are now.")
					return
				}
				if err != nil {
					rulesFailed(r, w, err)
					return
				}
				after, err := core.ReadRules(dir)
				if err != nil {
					rulesFailed(r, w, err)
					return
				}
				// As the command line records it. A pattern of what to hide may
				// itself be a secret, so only their number is.
				if !slices.Equal(before.Never, after.Never) {
					_ = r.App().Audit("cmd-policy.set", "controller", fmt.Sprintf("kind=deny patterns=%q", after.Never))
				}
				if !slices.Equal(before.Ask, after.Ask) {
					_ = r.App().Audit("cmd-policy.set", "controller", fmt.Sprintf("kind=confirm patterns=%q", after.Ask))
				}
				if !slices.Equal(before.Hide, after.Hide) {
					_ = r.App().Audit("policy.set", "controller", fmt.Sprintf("redact-patterns count=%d", len(after.Hide)))
				}
				if before.HideUsual != after.HideUsual {
					word := "off"
					if after.HideUsual {
						word = "on"
					}
					_ = r.App().Audit("policy.set", "controller", "redact-defaults "+word)
				}
				r.Notify("rules")
				appapi.WriteJSON(w, after)
			})
			r.Handle(http.MethodPost, "/try", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Command *string `json:"command"`
					Text    *string `json:"text"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				if (body.Command == nil) == (body.Text == nil) {
					badRequest(w, "give either a command or a text")
					return
				}
				if body.Text != nil {
					store, err := core.NewRedactStore(dir)
					if err != nil {
						rulesFailed(r, w, err)
						return
					}
					shown := store.Redact(*body.Text)
					appapi.WriteJSON(w, map[string]any{"text": shown, "hidden": shown != *body.Text})
					return
				}
				rules, err := core.ReadRules(dir)
				if err != nil {
					rulesFailed(r, w, err)
					return
				}
				result, rule := rules.Try(*body.Command)
				out := map[string]string{"result": result}
				if rule != "" {
					out["rule"] = rule
				}
				appapi.WriteJSON(w, out)
			})
			return nil
		},
	}
}

// rulesFailed answers when a file with rules cannot be read. Until it can,
// fleet runs no command.
func rulesFailed(r *appapi.Registrar, w http.ResponseWriter, err error) {
	appapi.WriteError(w, http.StatusBadGateway, "failed", "The rules could not be read or written", r.Redact(err.Error()))
}
