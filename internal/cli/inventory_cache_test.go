// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// FND-0586: bare `fleet inventory` must not serve a cache that does not cover
// the fleet as it is now (a one-server cache, servers added or removed since),
// and tags come from the tag store now, not from probe time.
func TestInventoryCacheFollowsTheFleet(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web-01", "web-02"} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "192.0.2.1", Mode: transport.ModeReverse}); err != nil {
			t.Fatal(err)
		}
	}
	_ = app.Close()

	// A cache left by `fleet inventory web-01` before web-02 existed, holding a
	// server removed since.
	stale := core.Inventory{GeneratedAt: time.Now().Add(-time.Hour).UTC(), Items: []core.InventoryItem{
		{Server: "web-01", Hostname: "cached-web-01", Tags: map[string]string{"env": "old"}},
		{Server: "gone", Hostname: "cached-gone"},
	}}
	if err := core.SaveInventory(configDir, stale); err != nil {
		t.Fatal(err)
	}
	inv, err := loadOrBuildInventory(configDir, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, it := range inv.Items {
		got[it.Server] = true
	}
	if !got["web-01"] || !got["web-02"] || got["gone"] || len(got) != 2 {
		t.Fatalf("bare inventory served the stale cache: %+v", inv.Items)
	}

	// A cache that covers the fleet is served, with the tags as they are now.
	if err := core.NewTagStore(configDir).SetTags("web-01", map[string]string{"env": "staging"}); err != nil {
		t.Fatal(err)
	}
	inv, err = loadOrBuildInventory(configDir, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv.Items {
		if it.Server == "web-01" && it.Tags["env"] != "staging" {
			t.Fatalf("web-01 tags = %v, want the current ones", it.Tags)
		}
	}
}
