// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// The first page of the app shows a line or two about every feature. All of it
// comes from local files and from what is known already.

// glancePart is what one feature says. get returns nil when it knows nothing.
type glancePart struct {
	name string
	get  func() any
}

func (a *API) handleGlance(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{}
	for _, part := range a.glanceParts {
		if value := part.get(); value != nil {
			out[part.name] = value
		}
	}
	writeJSON(w, out)
}

type total struct {
	Total int `json:"total"`
}

// ownGlance are the parts that need no extension.
func (a *API) ownGlance() []glancePart {
	dir := a.app.ConfigDir
	return []glancePart{
		{"files", func() any {
			out := map[string]int{"moving": len(a.web.Moving()), "syncs": 0}
			if a.syncs != nil {
				out["syncs"] = a.syncs()
			}
			return out
		}},
		{"terminals", func() any { return map[string]int{"open": len(a.web.Terminals())} }},
		{"secrets", func() any {
			list, err := core.NewSecretStore(dir).List()
			if err != nil {
				return nil
			}
			out := struct {
				Total  int       `json:"total"`
				Oldest time.Time `json:"oldest,omitzero"`
			}{Total: len(list)}
			for _, secret := range list {
				if out.Oldest.IsZero() || secret.Created.Before(out.Oldest) {
					out.Oldest = secret.Created
				}
			}
			return out
		}},
		{"tokens", func() any {
			list, err := core.NewTokenStore(dir).List()
			if err != nil {
				return nil
			}
			return total{len(list)}
		}},
		{"rules", func() any {
			commands, err := core.NewCmdPolicyStore(dir)
			if err != nil {
				return nil
			}
			hidden, err := core.NewRedactStore(dir)
			if err != nil {
				return nil
			}
			return map[string]int{"never": len(commands.DenyPatterns()), "ask": len(commands.ConfirmPatterns()), "hide": len(hidden.Patterns())}
		}},
		{"keys", func() any {
			cfg, err := core.LoadConfigShared(core.ConfigPath(dir))
			if err != nil {
				return nil
			}
			out := struct {
				Algorithm   string    `json:"algorithm"`
				PostQuantum bool      `json:"post_quantum"`
				Since       time.Time `json:"since,omitzero"`
			}{Algorithm: cfg.Crypto.Algorithm, PostQuantum: cfg.Crypto.PostQuantumKey()}
			if info, err := os.Stat(filepath.Join(dir, "keys", filepath.Base(cfg.Crypto.PrimaryKey))); err == nil {
				out.Since = info.ModTime().UTC()
			}
			return out
		}},
		{"notify", func() any {
			list, err := core.NewNotifyStore(dir).List()
			if err != nil {
				return nil
			}
			return map[string]int{"targets": len(list)}
		}},
		{"templates", func() any {
			list, err := a.app.ListTemplates()
			if err != nil {
				return nil
			}
			return total{len(list)}
		}},
		{"scripts", func() any {
			entries, err := os.ReadDir(filepath.Join(dir, "automations"))
			if err != nil && !os.IsNotExist(err) {
				return nil
			}
			n := 0
			for _, entry := range entries {
				if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sh") {
					n++
				}
			}
			return total{n}
		}},
		{"tags", func() any {
			// Tag, value, and how many servers have it.
			out := map[string]map[string]int{}
			for _, tags := range core.NewTagStore(dir).AllTags() {
				for key, value := range tags {
					if out[key] == nil {
						out[key] = map[string]int{}
					}
					out[key][value]++
				}
			}
			return out
		}},
	}
}
