// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func newReverseTestSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// dialHub signs in to hub over a real SSH handshake. It returns the client's
// connection (nil when refused), a channel that gets ServeConn's result, and
// the client's error.
func dialHub(t *testing.T, hub *ReverseHub, user string, signer ssh.Signer) (ssh.Conn, <-chan error, error) {
	t.Helper()
	clientConn, serverConn := testutil.NewBufferedConnPair("192.0.2.9:41000", "127.0.0.1:9443")
	served := make(chan error, 1)
	go func() { served <- hub.ServeConn(serverConn) }()
	conn, chans, reqs, err := ssh.NewClientConn(clientConn, "127.0.0.1:9443", &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- test client against an in-process hub
	})
	if err != nil {
		_ = clientConn.Close()
		return nil, served, err
	}
	go ssh.DiscardRequests(reqs)
	go func() {
		for c := range chans {
			_ = c.Reject(ssh.Prohibited, "")
		}
	}()
	t.Cleanup(func() { _ = conn.Close() })
	return conn, served, nil
}

// querySigner offers a public key but cannot sign, so the handshake stops
// after the server has answered whether the key would do.
type querySigner struct{ key ssh.PublicKey }

func (q querySigner) PublicKey() ssh.PublicKey { return q.key }
func (querySigner) Sign(io.Reader, []byte) (*ssh.Signature, error) {
	return nil, errors.New("no private key")
}

// FND-0400, FND-0799: a key is pinned, and the one-time token spent, only once
// the agent has proved it holds the key. Offering it, or failing to sign with
// it, changes nothing: whoever has the token could otherwise bind the server
// to a key nobody holds.
func TestReverseEnrollmentNeedsProofOfTheKey(t *testing.T) {
	app := lifecycleApp(t)
	secret, err := GenerateEnrollSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	untouched := func(after string) {
		t.Helper()
		if pinned, err := hub.readPinnedAgentKey("rev"); err != nil || pinned != nil {
			t.Fatalf("after %s: pin = %v, %v; want none", after, pinned, err)
		}
		if record, err := app.GetServer("rev"); err != nil || record.EnrollSecret != secret {
			t.Fatalf("after %s: the token was spent (err %v)", after, err)
		}
	}

	_, served, err := dialHub(t, hub, "rev:"+secret, querySigner{newReverseTestKey(t)})
	if err == nil {
		t.Fatal("signed in without a signature")
	}
	waitOn(t, served, "the hub to finish with the key query")
	untouched("a key query")

	_, served, err = dialHub(t, hub, "rev:"+secret, splitSigner{public: newReverseTestKey(t), Signer: newReverseTestSigner(t)})
	if err == nil {
		t.Fatal("signed in with another key's signature")
	}
	waitOn(t, served, "the hub to finish with the bad signature")
	untouched("a bad signature")

	// The agent itself then enrolls with the same token.
	signer := newReverseTestSigner(t)
	if _, _, err := dialHub(t, hub, "rev:"+secret, signer); err != nil {
		t.Fatalf("enrollment: %v", err)
	}
	pinned, err := hub.readPinnedAgentKey("rev")
	if err != nil || pinned == nil || ssh.FingerprintSHA256(pinned) != ssh.FingerprintSHA256(signer.PublicKey()) {
		t.Fatalf("pin = %v, %v; want the enrolled key", pinned, err)
	}
	if record, _ := app.GetServer("rev"); record.EnrollSecret != "" {
		t.Fatal("the token was not spent by the enrollment")
	}
}

// FND-0800: after key loss, a freshly minted token enrolls the new key over
// the wire, once, and the old key is out.
func TestReverseReenrollmentOverTheWire(t *testing.T) {
	app := lifecycleApp(t)
	first, _ := GenerateEnrollSecret()
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: first}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	oldSigner, newSigner := newReverseTestSigner(t), newReverseTestSigner(t)
	conn, served, err := dialHub(t, hub, "rev:"+first, oldSigner)
	if err != nil {
		t.Fatalf("first enrollment: %v", err)
	}
	_ = conn.Close()
	waitOn(t, served, "the first connection to end")

	if _, _, err := dialHub(t, hub, "rev:"+first, newSigner); err == nil {
		t.Fatal("a spent token enrolled another key")
	}
	second, _ := GenerateEnrollSecret()
	if err := app.updateExistingServer("rev", func(s *ServerRecord) bool { s.EnrollSecret = second; return true }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dialHub(t, hub, "rev:"+second, newSigner); err != nil {
		t.Fatalf("re-enrollment with a fresh token: %v", err)
	}
	if _, _, err := dialHub(t, hub, "rev", oldSigner); err == nil {
		t.Fatal("the replaced key still signs in")
	}
	if _, _, err := dialHub(t, hub, "rev:"+second, newReverseTestSigner(t)); err == nil {
		t.Fatal("the second token enrolled a third key")
	}
}

// FND-0399: on a file system that ignores case one server's key signs in as
// WEB1 as well as web1; it must be the same server to the hub, or each
// spelling gets a connection quota and a session of its own.
func TestReverseAgentIsKnownByItsRecordsName(t *testing.T) {
	app := lifecycleApp(t)
	secret, _ := GenerateEnrollSecret()
	if err := app.AddServer(ServerRecord{Name: "web1", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	// Where case matters, a link stands in for the case-insensitive lookup.
	servers := filepath.Join(app.ConfigDir, "servers")
	if _, err := os.Stat(filepath.Join(servers, "WEB1.toml")); err != nil {
		if err := os.Symlink("web1.toml", filepath.Join(servers, "WEB1.toml")); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	key := newReverseTestKey(t)
	for _, user := range []string{"WEB1:" + secret, "WEB1", "web1"} {
		perms, err := signInAgent(hub, enrollFakeConn{user: user}, key)
		if err != nil {
			t.Fatalf("%s: %v", strings.TrimSuffix(user, ":"+secret), err)
		}
		if got := perms.Extensions["server"]; got != "web1" {
			t.Fatalf("signed in as %q, want the record's name", got)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(app.ConfigDir, "keys", "agents")); err != nil || len(entries) != 1 || entries[0].Name() != "web1.pub" {
		t.Fatalf("pins = %v, %v; want web1.pub alone", entries, err)
	}
}

// FND-0402: Close also ends and waits for connections that have no session
// yet, whether they are still in the handshake or have signed in and said
// nothing since, and refuses new ones.
func TestReverseHubCloseEndsUnfinishedConnections(t *testing.T) {
	app := lifecycleApp(t)
	secret, _ := GenerateEnrollSecret()
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")

	_, silent := testutil.NewBufferedConnPair("192.0.2.10:41000", "127.0.0.1:9443")
	silentServed := make(chan error, 1)
	go func() { silentServed <- hub.ServeConn(silent) }()
	_, signedInServed, err := dialHub(t, hub, "rev:"+secret, newReverseTestSigner(t))
	if err != nil {
		t.Fatal(err)
	}
	serving := func() int {
		hub.bgMu.Lock()
		defer hub.bgMu.Unlock()
		return len(hub.conns)
	}
	waitFor(t, "both connections to be served", func() bool { return serving() == 2 })

	closed := make(chan struct{})
	go func() { defer close(closed); hub.Close() }()
	waitOn(t, closed, "Close to return") // well before the 15s and 20s timeouts
	if n := serving(); n != 0 {
		t.Fatalf("Close returned while %d connections were still served", n)
	}
	waitOn(t, silentServed, "the silent connection to end")
	waitOn(t, signedInServed, "the signed-in connection to end")

	_, late := testutil.NewBufferedConnPair("192.0.2.11:41000", "127.0.0.1:9443")
	if err := hub.ServeConn(late); !errors.Is(err, errHubClosed) {
		t.Fatalf("a connection after Close: %v, want errHubClosed", err)
	}
}

// FND-0345, FND-0402: an older agent that connects is left to the daemon's
// agent sync; the hub starts no update of its own.
func TestReverseConnectStartsNoAgentUpdate(t *testing.T) {
	setControllerVersion(t, "v2.7.0")
	app := lifecycleApp(t)
	app.Config.Updates.Policy = update.PolicyAutoUpdate
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	channel := newIdleChannel()
	hub.setSession("rev", &transport.Session{Mode: transport.ModeReverse, Channel: channel},
		ReverseSessionInfo{Server: "rev", Hello: proto.HelloPayload{AgentVersion: "v2.6.0", OS: "linux"}}, nil)
	time.Sleep(200 * time.Millisecond) // the old code updated from a goroutine
	if n := channel.written.Load(); n != 0 {
		t.Fatalf("%d bytes were sent to an agent that only connected", n)
	}
	record, err := app.GetServer("rev")
	if err != nil || !record.Observed.Reachable || record.Observed.AgentVersion != "v2.6.0" {
		t.Fatalf("observation = %+v, %v", record.Observed, err)
	}
	hub.Close()
}

// A session that ended does not mark its server unreachable once the agent has
// connected again, and recording it keeps edits made to the record meanwhile.
func TestReverseDisconnectKeepsNewerState(t *testing.T) {
	app := lifecycleApp(t)
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	session := &transport.Session{Mode: transport.ModeReverse, Channel: newIdleChannel()}
	hub.setSession("rev", session, ReverseSessionInfo{Server: "rev", Hello: proto.HelloPayload{AgentVersion: "v2.7.0"}}, nil)
	if err := app.updateExistingServer("rev", func(s *ServerRecord) bool { s.User = "edited"; return true }); err != nil {
		t.Fatal(err)
	}
	hub.clearSession("rev", "", session)
	record, err := app.GetServer("rev")
	if err != nil || record.Observed.Reachable || record.User != "edited" {
		t.Fatalf("after the disconnect: reachable=%v user=%q err=%v", record.Observed.Reachable, record.User, err)
	}
}
