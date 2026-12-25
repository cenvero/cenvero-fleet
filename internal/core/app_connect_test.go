// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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

// connectHarness is a direct-mode controller whose server "loopback" is served
// by an in-process agent. The agent can be swapped between dials (a rebuilt
// host); dials counts the connections made.
type connectHarness struct {
	app   *App
	mu    sync.Mutex
	agent *agent.Server
	dials atomic.Int32
}

func newConnectHarness(t *testing.T, policy update.Policy, configure func(*agent.Server)) *connectHarness {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: policy,
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	h := &connectHarness{app: app}
	h.agent = h.newAgent(t, configure)
	errCh := make(chan error, 64)
	app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		h.dials.Add(1)
		h.mu.Lock()
		server := h.agent
		h.mu.Unlock()
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40031", "127.0.0.1:2222")
		go func() {
			err := server.ServeConn(serverConn)
			// A dial the controller abandons on purpose (a host key it
			// refuses) ends the agent's side with EOF, or with a closed pipe
			// when the agent was writing just then.
			if err != nil && (strings.Contains(err.Error(), "EOF") || errors.Is(err, io.ErrClosedPipe)) {
				err = nil
			}
			errCh <- err
		}()
		return clientConn, nil
	}
	if err := app.AddServer(ServerRecord{Name: "loopback", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatalf("AddServer() error = %v", err)
	}
	t.Cleanup(func() {
		app.DisconnectPooledSessions()
		drainAgentServeErrs(t, errCh)
		_ = app.Close()
	})
	return h
}

func (h *connectHarness) newAgent(t *testing.T, configure func(*agent.Server)) *agent.Server {
	t.Helper()
	server := &agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(t.TempDir(), "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(h.app.ConfigDir, "keys", "id_ed25519.pub"),
	}
	if configure != nil {
		configure(server)
	}
	return server
}

func (h *connectHarness) swapAgent(server *agent.Server) {
	h.mu.Lock()
	h.agent = server
	h.mu.Unlock()
}

// FND-0080, FND-0082: reconnect records what happened to the host key, and a
// changed host key is re-pinned only to the fingerprint the operator gave.
func TestReconnectRecordsHostKeyOutcomeAndChecksTheExpectedKey(t *testing.T) {
	h := newConnectHarness(t, update.PolicyNotifyOnly, nil)
	app := h.app
	if err := app.ReconnectServer("loopback", false); err != nil {
		t.Fatalf("first reconnect: %v", err)
	}
	entries := auditEntries(t, app, "server.reconnect")
	if len(entries) != 1 || !strings.Contains(entries[0].Details, "host_key_outcome=pinned") {
		t.Fatalf("first reconnect audit = %+v; want host_key_outcome=pinned", entries)
	}
	if pinned := auditEntries(t, app, "server.host_key.pinned"); len(pinned) != 1 {
		t.Fatalf("first contact pinned the host key without an audit entry: %+v", pinned)
	}

	// The host is rebuilt with a new host key.
	h.swapAgent(h.newAgent(t, nil))
	app.DisconnectPooledSessions()
	if err := app.ReconnectServerExpecting("loopback", true, "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); err == nil {
		t.Fatal("a changed host key was re-pinned although its fingerprint is not the one the operator verified")
	}
	if err := app.ReconnectServer("loopback", true); err != nil {
		t.Fatalf("reconnect accepting any new key: %v", err)
	}
	entries = auditEntries(t, app, "server.reconnect")
	if last := entries[len(entries)-1]; !strings.Contains(last.Details, "host_key_outcome=replaced") {
		t.Fatalf("re-pin audit = %q; want host_key_outcome=replaced", last.Details)
	}
	if replaced := auditEntries(t, app, "server.host_key.replaced"); len(replaced) != 1 {
		t.Fatalf("host key replacement audit entries = %+v", replaced)
	}
}

// FND-0437: a pooled connection made for the record's old target is not used
// after the record is re-pointed.
func TestPooledConnectionFollowsARepointedRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the in-process agent's shell.exec, which needs a Unix /bin/sh")
	}
	h := newConnectHarness(t, update.PolicyNotifyOnly, nil)
	app := h.app
	for i := 0; i < 2; i++ {
		if _, err := app.ExecCommand("loopback", "true"); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want one pooled connection", got)
	}
	if err := app.UpdateServer("loopback", func(s *ServerRecord) error { s.Port = 2223; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ExecCommand("loopback", "true"); err != nil {
		t.Fatal(err)
	}
	if got := h.dials.Load(); got != 2 {
		t.Fatalf("dials = %d after the record was re-pointed; the old connection was reused", got)
	}
}

// FND-0437 follow-up: a transfer channel retired after a failure no longer
// counts as a call in progress on the pooled connection.
func TestTransferRetireReleasesThePoolLease(t *testing.T) {
	pool := newSessionPool()
	entry := &pooledServer{lastUsed: wallNow()}
	pool.entries["s1"] = entry
	l := &lease{pool: pool, name: "s1", sess: &transport.Session{}, entry: entry}
	pool.mu.Lock()
	entry.trackLocked(l)
	pool.mu.Unlock()
	tc := &transferChannels{app: &App{sessions: pool}, server: ServerRecord{Name: "s1"}, leases: []*lease{l}}
	tc.retire(0, l)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(entry.out) != 0 || entry.busyLocked(time.Now()) {
		t.Fatalf("retired lease still tracked: %d out", len(entry.out))
	}
}

// FND-0345: an older agent reached by a direct dial outside the daemon is not
// updated from the dial path (the daemon's auto-sync or the helper's hourly
// sync does that, under the policy gate).
func TestDirectDialOutsideTheDaemonStartsNoAgentUpdate(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the connect-time update only ever applied to Linux agents; the in-process agent reports this host's OS")
	}
	setControllerVersion(t, "v2.7.0")
	h := newConnectHarness(t, update.PolicyAutoUpdate, func(s *agent.Server) { s.ReportedVersion = "v2.6.0" })
	if _, err := h.app.ProbeAgent(context.Background(), "loopback"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the old code updated from a goroutine
	if got := auditEntries(t, h.app, "agent.auto-update"); len(got) != 0 {
		t.Fatalf("a direct dial outside the daemon started an agent update: %+v", got)
	}
}

// FND-0344: when the record does not list exec.env, the agent running now is
// asked before --secret values are put on its command line.
func TestExecEnvAsksTheAgentBeforeUsingTheCommandLine(t *testing.T) {
	app := newDashboardTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "edge", Address: "192.0.2.5", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	var sent proto.ExecPayload
	fake := func(caps []string) func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
		return func(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
			switch env.Action {
			case "hello":
				return proto.Envelope{Payload: proto.HelloPayload{OS: "linux", Capabilities: caps}}, nil
			case "shell.exec":
				sent, _ = proto.DecodePayload[proto.ExecPayload](env.Payload)
				return proto.Envelope{Payload: proto.ExecResult{}}, nil
			}
			return proto.Envelope{Error: &proto.Error{Code: "unexpected", Message: env.Action}}, nil
		}
	}
	app.ReverseRPCContext = fake([]string{proto.CapabilityExecEnv})
	_, delivery, err := app.ExecCommandInputContext(context.Background(), "edge", "deploy", ExecInput{Env: map[string]string{"TOKEN": "s3cret"}})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Command != "deploy" || sent.Env["TOKEN"] != "s3cret" {
		t.Fatalf("sent %+v; want the value in the process environment, not the command line", sent)
	}
	if delivery != ExecEnvProcess {
		t.Fatalf("delivery = %q, want %q", delivery, ExecEnvProcess)
	}

	// An agent without exec.env: the prefix is used, and the caller is told.
	app.ReverseRPCContext = fake(nil)
	if _, delivery, err = app.ExecCommandInputContext(context.Background(), "edge", "deploy", ExecInput{Env: map[string]string{"TOKEN": "s3cret"}}); err != nil {
		t.Fatal(err)
	}
	if delivery != ExecEnvShellExport || !strings.HasPrefix(sent.Command, "export TOKEN=") {
		t.Fatalf("delivery %q, sent %+v", delivery, sent)
	}
}

// U209 follow-up: behind port forwarding the agent listens on another port
// than the record's. Closing that port, or a rule blocking it, locks fleet
// out just the same and is refused.
func TestFirewallGateUsesThePortTheAgentListensOn(t *testing.T) {
	ufw := newFakeUFW(t)
	ufw.set("Status: active\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n", "ufw allow 22222/tcp\nufw allow 2222/tcp\n")
	// The probe lists the agent's own sockets (`ss -tanp`, filtered on the
	// probing shell's parent, which is this test process): it listens on 2222.
	pid := strconv.Itoa(os.Getpid())
	ss := "#!/bin/sh\ncase \"$*\" in\n*tanp*) " +
		"echo 'LISTEN 0 4096 0.0.0.0:2222 0.0.0.0:* users:((\"fleet-agent\",pid=" + pid + ",fd=3))'; " +
		"echo 'ESTAB 0 0 10.0.0.5:2222 203.0.113.7:51514 users:((\"fleet-agent\",pid=" + pid + ",fd=7))' ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(ufw.dir, "ss"), []byte(ss), 0o700); err != nil { // #nosec G306 -- test fake must be executable
		t.Fatal(err)
	}
	app := directFirewallHarness(t, &fakeFirewallManager{})
	// The record names the forwarded port fleet dials.
	if err := app.UpdateServer("loopback", func(s *ServerRecord) error { s.Port = 22222; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := app.SetPort("loopback", 2222, false); err == nil {
		t.Fatal("closing the port the agent listens on behind port forwarding was not refused")
	}
	if err := app.AddFirewallRule("loopback", "deny 2222/tcp"); err == nil {
		t.Fatal("a rule denying the port the agent listens on was not refused")
	}
	if err := app.SetPort("loopback", 8080, false); err != nil {
		t.Fatalf("closing an unrelated port: %v", err)
	}
}
