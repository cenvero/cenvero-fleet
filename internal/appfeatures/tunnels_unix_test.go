// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/tunnels"
)

func removeAll(paths ...string) error {
	for _, path := range paths {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// withAgent puts a real agent in this process behind the direct servers.
func withAgent(t *testing.T, app *core.App) {
	t.Helper()
	srv := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "host-key"), AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub")}
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		client, server := testutil.NewBufferedConnPair("127.0.0.1:40000", address)
		go func() { _ = srv.ServeConn(server) }()
		return client, nil
	}
}

func direct(r *core.ServerRecord) {
	r.Mode, r.Address, r.Port, r.User = transport.ModeDirect, "192.0.2.10", 2222, "cenvero-agent"
}

func TestATunnelThroughARealAgent(t *testing.T) {
	app := newController(t)
	withAgent(t, app)
	d := startDaemon(t, app)
	d.server("db-01", direct)
	d.server("far-01")
	database, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	go func() {
		for {
			c, err := database.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	remote := database.Addr().(*net.TCPAddr).Port

	tunnel := d.post("tunnels/open", m{"name": "Database", "server": "db-01", "host": "127.0.0.1", "port": remote, "local_port": 0, "keep": true})["tunnel"].(m)
	if tunnel["state"] != "open" || tunnel["name"] != "Database" || tunnel["port"] != float64(remote) || tunnel["keep"] != true {
		t.Fatalf("%v", tunnel)
	}
	local := int(tunnel["local_port"].(float64))
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(local)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "select 1"); err != nil {
		t.Fatal(err)
	}
	answer := make([]byte, 8)
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != "select 1" {
		t.Fatalf("%q, %v", answer, err)
	}
	if got := list(d.get("tunnels/list"), "tunnels")[0]; got["connections"] != 1.0 || got["sent"] != 8.0 || got["received"] != 8.0 {
		t.Errorf("%v", got)
	}
	if busy := d.get("hello")["busy"].(m); busy["extensions"] != 1.0 {
		t.Errorf("an update would cut it off: %v", busy)
	}
	if glance := d.get("glance")["tunnels"].(m); glance["open"] != 1.0 || glance["first"].(m)["local_port"] != float64(local) {
		t.Errorf("%v", glance)
	}
	if now := list(d.get("now"), "items"); len(now) != 1 || now[0]["kind"] != "tunnel" || now[0]["state"] != "open" || now[0]["id"] != tunnel["id"] {
		t.Errorf("%v", now)
	}
	_ = conn.Close()

	// The next daemon opens it again, also before an app connects.
	d.stop()
	if !tunnels.Wanted(app.ConfigDir) {
		t.Error("the next daemon does not know")
	}
	d = startDaemon(t, app)
	again := d.until("tunnels/list", func(a m) bool { l := list(a, "tunnels"); return len(l) == 1 && l[0]["state"] == "open" })
	if got := list(again, "tunnels")[0]; got["id"] != tunnel["id"] || got["local_port"] != float64(local) {
		t.Errorf("%v", got)
	}
	id := tunnel["id"].(string)
	if closed := d.post("tunnels/close?id="+id, nil)["tunnel"].(m); closed["state"] != "closed" {
		t.Errorf("%v", closed)
	}
	d.post("tunnels/forget?id="+id, nil)
	if left := d.get("tunnels/list")["tunnels"].([]any); len(left) != 0 {
		t.Errorf("%v", left)
	}
	d.refused("POST", "tunnels/close?id="+id, nil, 404, "not-found")
	d.refused("POST", "tunnels/open", m{"server": "far-01", "port": 80}, 501, "unsupported")
	d.refused("POST", "tunnels/open", m{"server": "nope", "port": 80}, 404, "unknown-server")
	d.refused("POST", "tunnels/open", m{"server": "db-01", "port": 0}, 400, "bad-request")
}
