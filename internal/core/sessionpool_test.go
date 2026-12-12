// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// pooledTestFleet spins up an in-process agent behind a counting dialer so a test
// or benchmark can assert how many SSH connections the controller established.
func pooledTestFleet(t testing.TB) (app *App, dials *atomic.Int64, errCh chan error) {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })

	srv := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
		ServiceManager: &fakeServiceManager{services: []proto.ServiceInfo{
			{Name: "nginx.service", LoadState: "loaded", ActiveState: "active"},
		}},
	}
	dials = &atomic.Int64{}
	errCh = make(chan error, 16)
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
		go func() { errCh <- srv.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if err := app.AddServer(ServerRecord{
		Name: "loopback", Address: "127.0.0.1", Port: 2222,
		Mode: transport.ModeDirect, User: "cenvero-agent",
	}); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}
	return app, dials, errCh
}

// TestPooledSessionsReuseOneConnection is the point of the pool: a burst of
// control RPCs must ride a single SSH connection rather than handshaking each
// time. Before pooling this cost one full connection setup per call, which is
// what made remote directory browsing feel slow.
func TestPooledSessionsReuseOneConnection(t *testing.T) {
	t.Parallel()
	app, dials, errCh := pooledTestFleet(t)

	const calls = 8
	for range calls {
		if _, err := app.ListServices("loopback"); err != nil {
			t.Fatalf("ListServices() error = %v", err)
		}
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("expected %d RPCs to share 1 connection, got %d dials", calls, got)
	}

	app.DisconnectPooledSessions()
	drainAgentServeErrs(t, errCh)
}

// TestPooledSessionsSurviveConnectionLoss covers the failure the pool
// introduces: a cached connection can die between calls (agent restart, NAT
// eviction). The next call must transparently redial instead of surfacing the
// dead connection as an error.
func TestPooledSessionsSurviveConnectionLoss(t *testing.T) {
	t.Parallel()
	app, dials, errCh := pooledTestFleet(t)

	if _, err := app.ListServices("loopback"); err != nil {
		t.Fatalf("first ListServices() error = %v", err)
	}
	// Kill the pooled connection behind the caller's back, exactly as a remote
	// restart would.
	app.DisconnectPooledSessions()

	if _, err := app.ListServices("loopback"); err != nil {
		t.Fatalf("ListServices() after connection loss error = %v", err)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("expected a redial after the connection dropped, got %d dials", got)
	}

	app.DisconnectPooledSessions()
	drainAgentServeErrs(t, errCh)
}

// TestPooledSessionsConcurrentCalls checks that parallel callers to the same
// server are served safely — they multiplex extra channels onto the one
// connection rather than corrupting a shared one.
func TestPooledSessionsConcurrentCalls(t *testing.T) {
	t.Parallel()
	app, dials, errCh := pooledTestFleet(t)

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			if _, err := app.ListServices("loopback"); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ListServices() error = %v", err)
	}
	// Channels multiplex over one connection, so this must not fan out into one
	// connection per caller.
	if got := dials.Load(); got > 2 {
		t.Fatalf("expected concurrent calls to multiplex, got %d dials", got)
	}

	app.DisconnectPooledSessions()
	drainAgentServeErrs(t, errCh)
}

// TestRemoveServerDropsPooledSession makes sure a removed server leaves no
// cached connection behind.
func TestRemoveServerDropsPooledSession(t *testing.T) {
	t.Parallel()
	app, _, errCh := pooledTestFleet(t)

	if _, err := app.ListServices("loopback"); err != nil {
		t.Fatalf("ListServices() error = %v", err)
	}
	if _, ok := app.sessions.acquire("loopback"); !ok {
		t.Fatal("expected a pooled connection after an RPC")
	}
	app.sessions.entries["loopback"].idle = append(app.sessions.entries["loopback"].idle,
		app.sessions.entries["loopback"].root)

	if err := app.RemoveServerWithOptions("loopback", RemoveOptions{Force: true}); err != nil {
		t.Fatalf("RemoveServerWithOptions() error = %v", err)
	}
	if _, ok := app.sessions.acquire("loopback"); ok {
		t.Fatal("pooled connection survived server removal")
	}
	drainAgentServeErrs(t, errCh)
}

// makePoolQuiet backdates the last time a lease came back to sp's entry for
// name, as if the connection had been quiet for longer than the idle TTL.
func makePoolQuiet(sp *sessionPool, name string) {
	sp.mu.Lock()
	sp.entries[name].lastUsed = wallNow().Add(-2 * sessionIdleTTL)
	sp.mu.Unlock()
}

// FND-0436: a connection with a call still in progress (a lease out) is not
// idle, however long ago a lease last came back; an acquire must not retire
// it and kill that call. Once nothing is out, idle expiry still applies.
func TestPooledConnectionInUseIsNotRetiredAsIdle(t *testing.T) {
	sp := newSessionPool()
	long := sp.adopt("srv", &transport.Session{}) // a long call holds the root channel
	sp.mu.Lock()
	sp.entries["srv"].idle = append(sp.entries["srv"].idle, &transport.Session{})
	sp.mu.Unlock()
	makePoolQuiet(sp, "srv")

	other, ok := sp.acquire("srv")
	if !ok {
		t.Fatal("an acquire retired a connection whose lease is still out")
	}
	sp.mu.Lock()
	entry, present := sp.entries["srv"]
	dead := present && entry.dead
	sp.mu.Unlock()
	if !present || dead {
		t.Fatal("the connection under a running call was retired")
	}
	if !sp.has("srv") {
		t.Fatal("has() reports a busy connection as gone")
	}

	other.release()
	long.release()
	makePoolQuiet(sp, "srv")
	if _, ok := sp.acquire("srv"); ok {
		t.Fatal("an idle connection past the TTL was handed out")
	}
}

// FND-0437: a pooled connection remembers the target it was dialled for; a
// lookup for a record that now names another address, port, user or key
// retires it instead of sending the request to the old host.
func TestPooledConnectionFollowsTheRecordsTarget(t *testing.T) {
	sp := newSessionPool()
	record := ServerRecord{Name: "web", Address: "10.0.0.1", Port: 22, User: "cenvero-agent", Mode: transport.ModeDirect}
	sp.adoptTarget(record, &transport.Session{}).release()

	l, ok := sp.acquireTargetContext(context.Background(), record)
	if !ok {
		t.Fatal("the unchanged record did not get its pooled connection")
	}
	l.release()

	for _, change := range []func(*ServerRecord){
		func(r *ServerRecord) { r.Address = "10.0.0.2" },
		func(r *ServerRecord) { r.Port = 2222 },
		func(r *ServerRecord) { r.User = "root" },
		func(r *ServerRecord) { r.KeyPath = "/keys/other" },
	} {
		sp.adoptTarget(record, &transport.Session{}).release()
		moved := record
		change(&moved)
		if _, ok := sp.acquireTargetContext(context.Background(), moved); ok {
			t.Fatalf("record re-pointed to %q got the old connection", poolIdentity(moved))
		}
		sp.mu.Lock()
		_, still := sp.entries["web"]
		sp.mu.Unlock()
		if still {
			t.Fatalf("the connection for the old target stayed pooled after re-pointing to %q", poolIdentity(moved))
		}
	}

	// A connection dialled for the new target replaces one for the old.
	sp.adoptTarget(record, &transport.Session{}).release()
	moved := record
	moved.Address = "10.0.0.9"
	fresh := &transport.Session{}
	sp.adoptTarget(moved, fresh).release()
	l, ok = sp.acquireTargetContext(context.Background(), moved)
	if !ok || l.session() != fresh {
		t.Fatal("the connection for the new target did not replace the old one")
	}
	l.release()
}

// FND-0436: a lease its holder dropped without releasing it stops protecting
// its connection from idle expiry after maxLeaseHold.
func TestDroppedLeaseStopsPinningTheConnection(t *testing.T) {
	sp := newSessionPool()
	dropped := sp.adopt("srv", &transport.Session{})
	makePoolQuiet(sp, "srv")
	if !sp.has("srv") {
		t.Fatal("a connection with a fresh lease out reported idle")
	}
	sp.mu.Lock()
	sp.entries["srv"].out[dropped] = time.Now().Add(-maxLeaseHold - time.Minute)
	sp.mu.Unlock()
	if sp.has("srv") {
		t.Fatal("a lease dropped long ago still keeps the connection from idle expiry")
	}
	if _, ok := sp.acquire("srv"); ok {
		t.Fatal("an idle connection was handed out")
	}
}
