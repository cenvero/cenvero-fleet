// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
)

// FND-0082: server reconnect takes the verified fingerprint like bootstrap and
// add do, and never mistakes a detached one for the bare flag.
func TestServerReconnectFingerprintFlag(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"web-01", "--accept-new-host-key", "SHA256:abc"}, "with '='"},
		{[]string{"web-01", "--accept-new-host-key=abc"}, "give the verified fingerprint as SHA256:"},
		{[]string{"no-such-server", "--accept-new-host-key=SHA256:abc"}, "no-such-server"},
		{[]string{"no-such-server", "--accept-new-host-key"}, "no-such-server"},
	} {
		_, stderr, _, err := runRoot(t, dir, "", append([]string{"server", "reconnect"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("server reconnect %v: err = %v, want %q", c.args, err, c.want)
		}
		bare := c.args[len(c.args)-1] == "--accept-new-host-key"
		if warned := strings.Contains(stderr, "re-pins whatever host key"); warned != bare {
			t.Errorf("server reconnect %v: warned about a blind re-pin = %t, want %t", c.args, warned, bare)
		}
	}
}

// FND-0103: a misspelled --policy is refused before anything is created.
func TestInitRefusesAnUnknownUpdatePolicy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	_, _, _, err := runRoot(t, dir, "", "init", "--non-interactive", "--policy", "disable")
	if err == nil || !strings.Contains(err.Error(), `unknown update policy "disable"`) {
		t.Fatalf("init --policy disable: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused init left %d entries in %s", len(entries), dir)
	}
}

// config set and config agent-port change the file as it is now and refuse a
// bad value without writing.
func TestConfigSetWritesOnlyItsOwnField(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	for _, args := range [][]string{
		{"config", "set", "session-grace", "15m"},
		{"config", "agent-port", "2300"},
		{"config", "set", "edit-backups", "7"},
	} {
		if _, _, _, err := runRoot(t, dir, "", args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"config", "set", "edit-backups", "1000"},
		{"config", "set", "session-grace", "soon"},
		{"config", "set", "no-such-key", "1"},
	} {
		if _, _, _, err := runRoot(t, dir, "", args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.SessionReconnectGrace != "15m" || cfg.Runtime.DefaultAgentPort != 2300 ||
		cfg.Runtime.FileEdit.Backups == nil || *cfg.Runtime.FileEdit.Backups != 7 {
		t.Fatalf("runtime settings = %+v", cfg.Runtime)
	}
}

// D14: server bootstrap --ttl sets the lifetime of a token it has to mint.
func TestServerBootstrapEnrollTTL(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(core.ServerRecord{Name: "edge-01", Address: "198.51.100.25", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateServer("edge-01", func(s *core.ServerRecord) error { s.EnrollSecret = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	_ = app.Close()

	binary := filepath.Join(t.TempDir(), "fleet-agent")
	if err := os.WriteFile(binary, testutil.LinuxProgram(), 0o700); err != nil { // #nosec G306 -- test fake
		t.Fatal(err)
	}
	base := []string{"server", "bootstrap", "edge-01", "--print-script", "--agent-binary", binary, "--login-user", "root", "--controller", "203.0.113.7:9443"}
	if _, _, _, err := runRoot(t, dir, "", append(base, "--ttl", "12")...); err == nil || !strings.Contains(err.Error(), "--ttl") {
		t.Fatalf("--ttl without a unit: %v", err)
	}
	if out, _, _, err := runRoot(t, dir, "", append(base, "--ttl", "2h")...); err != nil {
		t.Fatalf("bootstrap --print-script: %v\n%s", err, out)
	}
	if app, err = core.Open(dir); err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	server, err := app.GetServer("edge-01")
	if err != nil {
		t.Fatal(err)
	}
	expires, ok := core.EnrollSecretExpiry(server.EnrollSecret)
	if left := time.Until(expires); !ok || left < 100*time.Minute || left > 2*time.Hour {
		t.Fatalf("the minted token expires in %s, want just under 2h", left)
	}
}
