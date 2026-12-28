// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
)

// realAgent runs an agent with the identity in the file hostKey and returns its port.
func realAgent(t *testing.T, app *core.App, hostKey string) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: hostKey, AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub")}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(ctx, listener) }()
	t.Cleanup(func() { stop(); _ = listener.Close(); <-served })
	return listener.Addr().(*net.TCPAddr).Port
}

// closedPort is one at which nothing answers.
func closedPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// A server can move to another address or port, and only the agent that was there
// before is taken for it.
func TestTheConfigurationOfAServer(t *testing.T) {
	d := newDaemon(t)
	keys := t.TempDir()
	same, other := filepath.Join(keys, "same"), filepath.Join(keys, "other")
	first := realAgent(t, d.core, same)
	d.server("web-01", func(s *core.ServerRecord) {
		s.Mode, s.Address, s.Port, s.User = transport.ModeDirect, "127.0.0.1", first, "root"
	})
	d.server("behind")
	if err := d.core.ReconnectServer("web-01", false); err != nil {
		t.Fatal(err)
	}
	pins := func() string {
		data, err := os.ReadFile(d.core.Config.Crypto.KnownHostsPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	at := func(port int) string { return "[127.0.0.1]:" + strconv.Itoa(port) + " " }

	const read, save = "connection/server?name=web-01", "connection/save"
	got := d.get(read)
	identity, _ := got["identity"].(string)
	if got["mode"] != "direct" || got["address"] != "127.0.0.1" || got["port"] != float64(first) || got["key"] != "" || !strings.HasPrefix(identity, "SHA256:") || got["default_port"] != float64(2222) {
		t.Errorf("%v", got)
	}
	if login := got["login"].(m); login["user"] != "root" || login["port"] != float64(22) || login["key"] != "" || login["sudo"] != false {
		t.Errorf("login %v", login)
	}
	d.refused("GET", "connection/server?name=nobody", nil, 404, "unknown-server")

	// The same agent at another port: it is taken, and its identity moves along.
	second := realAgent(t, d.core, same)
	got = d.post(save, m{"server": "web-01", "port": second, "previous": m{"address": "127.0.0.1", "port": first}})
	if got["port"] != float64(second) || got["identity"] != identity || !strings.Contains(pins(), at(second)) || strings.Contains(pins(), at(first)) {
		t.Errorf("%v, pins:\n%s", got, pins())
	}
	if err := d.core.ReconnectServer("web-01", false); err != nil {
		t.Errorf("afterwards: %v", err)
	}
	d.refused("POST", save, m{"server": "web-01", "port": first, "previous": m{"address": "127.0.0.1", "port": first}}, 409, "conflict")

	// Another one is not, whatever is sent, and nothing is remembered of it.
	stranger := realAgent(t, d.core, other)
	for _, confirmed := range []bool{false, true} {
		d.refused("POST", save, m{"server": "web-01", "port": stranger, "login": m{"user": "ada"}, "confirmed": confirmed}, 409, "another-server")
	}
	if got = d.get(read); got["port"] != float64(second) || got["login"].(m)["user"] != "root" || strings.Contains(pins(), at(stranger)) {
		t.Errorf("after a stranger: %v, pins:\n%s", got, pins())
	}

	// Where nobody answers it asks. When somebody does later, it must be the same agent.
	nobody := closedPort(t)
	question := d.refused("POST", save, m{"server": "web-01", "port": nobody}, 409, "confirm-required")
	if text(question) == "" || d.get(read)["port"] != float64(second) {
		t.Errorf("%v", question)
	}
	if record, err := d.core.GetServer("web-01"); err != nil || !record.Observed.Reachable {
		t.Errorf("a try says that the server is not reachable: %+v, %v", record.Observed, err)
	}
	d.post(save, m{"server": "web-01", "port": nobody, "confirmed": true})
	if !strings.Contains(pins(), at(nobody)) || strings.Contains(pins(), at(second)) {
		t.Errorf("the identity did not move along:\n%s", pins())
	}
	d.post(save, m{"server": "web-01", "port": second})

	// The rest is only saved.
	key := filepath.Join(keys, "login")
	if err := os.WriteFile(key, []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.post(save, m{"server": "web-01", "login": m{"user": "ada", "port": 2022, "key": key, "sudo": true}, "transfer": m{"folder": " /srv/in ", "streams": 4}})
	got = d.post(save, m{"server": "web-01", "transfer": m{"streams": 0}})
	if login, copies := got["login"].(m), got["transfer"].(m); login["user"] != "ada" || login["port"] != float64(2022) || login["key"] != key || login["sudo"] != true || copies["folder"] != "/srv/in" || copies["streams"] != float64(0) || got["port"] != float64(second) {
		t.Errorf("%v", got)
	}
	for _, wrong := range []m{{"address": ""}, {"address": "a b"}, {"address": "host:22"}, {"port": 0}, {"port": 70000}, {"key": "/no/such/key"}, {"login": m{"user": ""}}, {"login": m{"user": "-l"}},
		{"login": m{"port": 0}}, {"login": m{"key": "relative"}}, {"transfer": m{"streams": 33}}, {"transfer": m{"folder": "a\nb"}}} {
		wrong["server"] = "web-01"
		d.refused("POST", save, wrong, 400, "bad-request")
	}

	// A server that connects to Fleet itself has no address, but has the rest.
	if got = d.get("connection/server?name=behind"); got["mode"] != "reverse" || got["address"] != "" || got["port"] != float64(0) {
		t.Errorf("%v", got)
	}
	d.refused("POST", save, m{"server": "behind", "address": "127.0.0.1"}, 409, "conflict")
	if got = d.post(save, m{"server": "behind", "transfer": m{"folder": "/srv"}}); got["transfer"].(m)["folder"] != "/srv" {
		t.Errorf("%v", got)
	}
}
