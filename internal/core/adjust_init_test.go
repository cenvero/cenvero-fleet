// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// dropConfigSettings removes whole lines "<key> = ..." from config.toml.
func dropConfigSettings(t *testing.T, configDir string, keys ...string) {
	t.Helper()
	data, err := os.ReadFile(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		re := regexp.MustCompile(`(?m)^\s*` + key + ` = .*\n`)
		if !re.Match(data) {
			t.Fatalf("config.toml has no %s line:\n%s", key, data)
		}
		data = re.ReplaceAll(data, nil)
	}
	if err := os.WriteFile(ConfigPath(configDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// FND-0460: adjust-init repairs a config with required settings missing. It
// used to fail with the very error it is meant to fix.
func TestAdjustInitRepairsMissingSettings(t *testing.T) {
	configDir := initConfigDir(t)
	dropConfigSettings(t, configDir, "default_transport_mode", "channel", "policy", "backend", "listen_address")
	if _, err := LoadConfig(ConfigPath(configDir)); err == nil || !strings.Contains(err.Error(), "fleet adjust-init") {
		t.Fatalf("LoadConfig() error = %v, want it to name adjust-init", err)
	}
	var out bytes.Buffer
	// Mode reverse, policy auto-update, a listen address.
	if err := AdjustInit(configDir, strings.NewReader("1\n2\n192.0.2.7:9443\n"), &out); err != nil {
		t.Fatalf("AdjustInit() error = %v\n%s", err, out.String())
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultMode != transport.ModeReverse || cfg.Updates.Channel != "stable" || cfg.Updates.Policy != update.PolicyAutoUpdate ||
		cfg.Database.Backend != store.BackendSQLite || cfg.Runtime.ListenAddress != "192.0.2.7:9443" {
		t.Fatalf("config after adjust-init: mode=%q updates=%+v backend=%q listen=%q\n%s", cfg.DefaultMode, cfg.Updates, cfg.Database.Backend, cfg.Runtime.ListenAddress, out.String())
	}
	out.Reset()
	if err := AdjustInit(configDir, strings.NewReader(""), &out); err != nil || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("second AdjustInit() = %v\n%s", err, out.String())
	}
}

// With nobody to answer, a missing listen address keeps the one in use until
// now instead of opening the controller on every interface.
func TestAdjustInitKeepsTheListenAddressWithoutAnAnswer(t *testing.T) {
	configDir := initConfigDir(t)
	dropConfigSettings(t, configDir, "default_transport_mode", "listen_address")
	var out bytes.Buffer
	if err := AdjustInit(configDir, strings.NewReader(""), &out); err != nil {
		t.Fatalf("AdjustInit() error = %v\n%s", err, out.String())
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil || cfg.Runtime.ListenAddress != "127.0.0.1:9443" {
		t.Fatalf("listen address = %q, %v", cfg.Runtime.ListenAddress, err)
	}
}

// changeOnRead runs change just before its first byte is read, standing in
// for another command that runs while adjust-init waits at a prompt.
type changeOnRead struct {
	change func()
	input  *strings.Reader
}

func (r *changeOnRead) Read(p []byte) (int, error) {
	if r.change != nil {
		r.change()
		r.change = nil
	}
	return r.input.Read(p)
}

// FND-0324: adjust-init writes only what it asked about, so a setting changed
// while it waited for an answer is kept.
func TestAdjustInitKeepsChangesMadeWhileItAsked(t *testing.T) {
	configDir := initConfigDir(t)
	dropConfigSettings(t, configDir, "policy")
	in := &changeOnRead{input: strings.NewReader("3\n"), change: func() {
		data, err := os.ReadFile(ConfigPath(configDir))
		if err != nil {
			t.Error(err)
			return
		}
		data = bytes.Replace(data, []byte(`channel = "stable"`), []byte(`channel = "beta"`), 1)
		data = bytes.Replace(data, []byte(`metrics_poll_interval = "1m"`), []byte(`metrics_poll_interval = "5m"`), 1)
		if err := os.WriteFile(ConfigPath(configDir), data, 0o600); err != nil {
			t.Error(err)
		}
	}}
	var out bytes.Buffer
	if err := AdjustInit(configDir, in, &out); err != nil {
		t.Fatalf("AdjustInit() error = %v\n%s", err, out.String())
	}
	cfg, err := LoadConfig(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Updates.Policy != update.PolicyDisabled || cfg.Updates.Channel != "beta" || cfg.Runtime.MetricsPollInterval != "5m" {
		t.Fatalf("updates = %+v, metrics_poll_interval = %q", cfg.Updates, cfg.Runtime.MetricsPollInterval)
	}
}
