// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Check is one thing `fleet ansible doctor` looks at.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// Report is what `fleet ansible doctor` finds out.
type Report struct {
	Supported   bool          `json:"supported"`
	Ready       bool          `json:"ready"`
	Ansible     *Installation `json:"ansible"`
	Installable bool          `json:"installable"`
	Checks      []Check       `json:"checks"`
}

// Doctor finds out whether playbooks can run here. fresh asks Ansible again
// instead of believing what is known from earlier.
func (e *Engine) Doctor(ctx context.Context, fresh bool) Report {
	r := Report{Supported: supported(), Checks: []Check{}}
	add := func(name string, ok bool, detail, hint string) {
		r.Checks = append(r.Checks, Check{Name: name, OK: ok, Detail: detail, Hint: hint})
	}
	if !r.Supported {
		add("system", false, "this computer runs Windows", ErrUnsupported.Error())
		return r
	}
	interpreter, pythonErr := findPython(ctx)
	r.Installable = pythonErr == nil

	how := askIfUnknown
	if fresh {
		how = askAgain
	}
	found, err := e.find(ctx, place{dir: "/"}, how)
	switch {
	case err == nil:
		r.Ready, r.Ansible = true, &found
		origin := "found at " + found.Path
		if found.Origin == "fleet" {
			origin = "installed by Fleet"
		}
		add("ansible-playbook", true, found.Version+", "+origin, "")
		if found.Structured {
			add("live results", true, jsonCallback, "")
		} else {
			add("live results", false, "the callback "+jsonCallback+" was not found; results are read from the ordinary output instead",
				"for full detail: ansible-galaxy collection install ansible.posix")
		}
	case errors.Is(err, ErrNotInstalled) && pythonErr == nil:
		add("ansible-playbook", false, "not installed", "`fleet ansible install` sets it up for Fleet only, with the Python "+interpreter.version+" at "+interpreter.path)
	case errors.Is(err, ErrNotInstalled):
		add("ansible-playbook", false, "not installed", "")
	default:
		add("ansible-playbook", false, err.Error(), "")
	}
	if pythonErr != nil && !r.Ready {
		add("python", false, "needed to install Ansible", pythonErr.Error())
	}

	records, err := e.app.ListServers()
	if err != nil {
		add("servers", false, err.Error(), "")
		return r
	}
	names := make([]string, 0, len(records))
	for _, record := range records {
		names = append(names, record.Name)
	}
	inv, err := BuildInventory(e.app, names)
	switch {
	case err != nil:
		add("servers", false, err.Error(), "")
	case len(names) == 0:
		add("servers", false, "there are none yet", "add one with `fleet server add`")
	case len(inv.Unsupported) > 0:
		hints := make([]string, 0, len(inv.Unsupported))
		for _, u := range inv.Unsupported {
			hints = append(hints, u.Server+": "+u.Reason)
		}
		add("servers", false, fmt.Sprintf("%d of %d cannot run playbooks", len(inv.Unsupported), len(names)), strings.Join(hints, "; "))
	default:
		add("servers", true, fmt.Sprintf("all %d can run playbooks", len(names)), "")
	}
	return r
}
