// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
)

// Ansible gets everything that Fleet says of a server as text. Only what a tag or a
// server says can have brackets in it; names of servers and groups can't.
func TestTheInventoryIsText(t *testing.T) {
	app := &core.App{ConfigDir: t.TempDir()}
	const odd = "{{ 1 + 1 }}"
	if err := app.SaveServer(core.ServerRecord{Name: "web-01", Address: "10.0.0.1", Mode: transport.ModeDirect, Observed: core.ServerObservation{OS: odd}}); err != nil {
		t.Fatal(err)
	}
	if err := core.NewTagStore(app.ConfigDir).SetTags("web-01", map[string]string{"role": odd, "{{x}}": "a", "__ansible_vault": "b", "team.name": "c"}); err != nil {
		t.Fatal(err)
	}
	inv, err := BuildInventory(app, []string{"web-01"})
	if err != nil {
		t.Fatal(err)
	}
	text := func(s string) map[string]any { return map[string]any{"__ansible_unsafe": s} }
	want := map[string]any{"ansible_host": text("10.0.0.1"), "fleet_mode": text("direct"), "fleet_os": text(odd), "fleet_tags": map[string]any{"role": text(odd), "team.name": text("c")}}
	var list struct {
		Meta struct {
			Hostvars map[string]map[string]any `json:"hostvars"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(inv.ListJSON(), &list); err != nil || !reflect.DeepEqual(list.Meta.Hostvars["web-01"], want) {
		t.Errorf("%v, %v", list, err)
	}
	var host map[string]any
	if err := json.Unmarshal(inv.HostJSON("web-01"), &host); err != nil || !reflect.DeepEqual(host, want) {
		t.Errorf("%v, %v", host, err)
	}
	if slices.ContainsFunc(inv.Groups, func(g InventoryGroup) bool { return strings.ContainsAny(g.Name, "{}+. ") }) || len(inv.Groups) != 4 {
		t.Errorf("%+v", inv.Groups)
	}
	// The apps show it as it is.
	if inv.Servers[0].Vars["fleet_os"] != odd {
		t.Errorf("%v", inv.Servers[0].Vars)
	}
	// What is left out counts for an approval all the same.
	before := inv.covered("x")
	inv.Servers[0].tags = map[string]string{"role": odd}
	if inv.covered("x") == before {
		t.Error("a tag that Ansible is not told is not covered")
	}
}
