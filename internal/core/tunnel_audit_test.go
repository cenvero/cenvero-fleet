// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// TestTunnelIsAudited: opening a tunnel, and each forwarded target, wrote no
// audit entry, although exec and file actions are audited (FND-0439).
func TestTunnelIsAudited(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.SetActingOperator("token:ci")
	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
	}
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40014", "127.0.0.1:2222")
		go func() { _ = server.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if err := app.AddServer(ServerRecord{Name: "db-jump", Address: "127.0.0.1", Port: 2222,
		Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	dialer, err := app.OpenTunnelDialer(context.Background(), "db-jump")
	if err != nil {
		t.Fatalf("OpenTunnelDialer: %v", err)
	}
	defer dialer.Close()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, err := dialer.Dial("tcp", target.Addr().String()); err == nil {
				_ = c.Close()
			}
		}()
	}
	wg.Wait()

	entries, err := app.AuditLog.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var opened, connects int
	for _, e := range entries {
		switch e.Action {
		case "tunnel.open":
			opened++
			if e.Target != "db-jump" || e.Operator != "token:ci" {
				t.Fatalf("tunnel.open entry = %+v", e)
			}
		case "tunnel.connect":
			connects++
			if e.Target != "db-jump" || e.Operator != "token:ci" || !strings.Contains(e.Details, "target="+target.Addr().String()) {
				t.Fatalf("tunnel.connect entry = %+v", e)
			}
		}
	}
	if opened != 1 || connects != 1 {
		t.Fatalf("audited %d tunnel.open and %d tunnel.connect entries, want 1 and 1 (one per target)", opened, connects)
	}
}
