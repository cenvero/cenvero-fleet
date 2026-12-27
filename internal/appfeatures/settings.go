// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
)

// settingInfo is a setting with all somebody needs to know to change it.
type settingInfo struct {
	Key     string               `json:"key"`
	Section string               `json:"section"`
	Title   string               `json:"title"`
	Help    string               `json:"help"`
	Kind    string               `json:"kind"`
	Value   any                  `json:"value"` // true or false, a number or a text
	Default any                  `json:"default"`
	Choices []core.SettingOption `json:"choices,omitempty"`
	Min     *int                 `json:"min,omitempty"`
	Max     *int                 `json:"max,omitempty"`
	Restart bool                 `json:"restart,omitempty"`
	Warning string               `json:"warning,omitempty"`
}

// typed gives a value the type of its setting.
func typed(kind, value string) any {
	switch kind {
	case core.SettingSwitch:
		return value == "on"
	case core.SettingNumber:
		if n, err := strconv.Atoi(value); err == nil {
			return n
		}
	}
	return value
}

func showSetting(s core.Setting, now, usual core.Config) settingInfo {
	value := s.Get(now)
	info := settingInfo{Key: s.Key, Section: s.Section, Title: s.Title, Help: s.Help, Kind: s.Kind, Value: typed(s.Kind, value), Default: typed(s.Kind, s.Get(usual)), Choices: slices.Clone(s.Choices),
		Restart: s.Restart, Warning: s.Warning}
	if s.Kind == core.SettingNumber {
		info.Min, info.Max = &s.Min, &s.Max
	}
	// The same time can be written in several ways, and somebody may have chosen
	// one that is not on the list.
	if s.Kind == core.SettingChoice {
		for _, given := range []*any{&info.Value, &info.Default} {
			text := (*given).(string)
			i := slices.IndexFunc(info.Choices, func(c core.SettingOption) bool { return core.SameSetting(c.Value, text) })
			if i < 0 {
				info.Choices = append(info.Choices, core.SettingOption{Value: text, Title: text})
			} else {
				*given = info.Choices[i].Value
			}
		}
	}
	return info
}

func settingsFeature() appapi.Extension {
	return appapi.Extension{
		Feature: "settings",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			r.Watch("settings", core.ConfigPath(dir))
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				now, err := core.LoadConfigShared(core.ConfigPath(dir))
				if err != nil {
					r.Failed(w, err)
					return
				}
				usual, out := core.DefaultConfig(dir), []settingInfo{}
				for _, s := range core.Settings() {
					out = append(out, showSetting(s, now, usual))
				}
				appapi.WriteJSON(w, map[string]any{"settings": out})
			})
			r.Handle(http.MethodPost, "/save", func(w http.ResponseWriter, req *http.Request) { saveSetting(r, w, req) })
			return nil
		},
	}
}

// settingText reads a value of a request as `fleet config set` would get it.
func settingText(raw json.RawMessage) (string, bool) {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	switch v := value.(type) {
	case bool:
		return map[bool]string{true: "on", false: "off"}[v], true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case string:
		return strings.TrimSpace(v), true
	}
	return "", false
}

func saveSetting(r *appapi.Registrar, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Key       string          `json:"key"`
		Value     json.RawMessage `json:"value"`
		Previous  json.RawMessage `json:"previous"`
		Confirmed bool            `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	dir := r.App().ConfigDir
	s, found := core.FindSetting(body.Key)
	if !found {
		notFound(w, "there is no such setting")
		return
	}
	value, valid := settingText(body.Value)
	if !valid {
		badRequest(w, "value must be true or false, a number or a text")
		return
	}
	now, err := core.LoadConfigShared(core.ConfigPath(dir))
	if err != nil {
		r.Failed(w, err)
		return
	}
	current := s.Get(now)
	var previous *string
	if len(body.Previous) > 0 {
		before, valid := settingText(body.Previous)
		if !valid || !core.SameSetting(before, current) {
			settingConflict(w)
			return
		}
		previous = &current // the same in the words of the file
	}
	if err := s.Set(&now, value); err == nil {
		err = now.Validate()
		if err != nil {
			badRequest(w, r.Redact(err.Error()))
			return
		}
	} else {
		badRequest(w, r.Redact(err.Error()))
		return
	}
	changed := s.Get(now)
	if s.Warning != "" && !body.Confirmed && changed != current && (s.Danger == "" || s.Danger == changed) && !harmless(s, changed) {
		appapi.WriteQuestion(w, s.Warning, []webui.Condition{{Label: s.Title, Value: changed}})
		return
	}
	if err := core.SaveSetting(dir, s, value, previous); errors.Is(err, core.ErrSettingChanged) {
		settingConflict(w)
		return
	} else if err != nil {
		r.Failed(w, err)
		return
	}
	_ = r.App().Audit("config.set", s.Key, fmt.Sprintf("value=%q", value))
	r.Notify("settings", "config")
	if now, err = core.LoadConfigShared(core.ConfigPath(dir)); err != nil {
		r.Failed(w, err)
		return
	}
	appapi.WriteJSON(w, map[string]any{"setting": showSetting(s, now, core.DefaultConfig(dir)), "restart": s.Restart && changed != current})
}

// harmless reports whether a change needs no question: an address only this
// computer can reach.
func harmless(s core.Setting, value string) bool {
	return s.Key == "listen-address" && (strings.HasPrefix(value, "127.") || strings.HasPrefix(value, "localhost:") || strings.HasPrefix(value, "[::1]:"))
}

func settingConflict(w http.ResponseWriter) {
	conflict(w, "The setting was changed meanwhile, so nothing was saved", "Look at it as it is now.")
}
