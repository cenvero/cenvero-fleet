// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// kex270 is the key-exchange list fleet 2.7.0 pinned on both sides: no
// post-quantum entry.
var kex270 = []string{
	"curve25519-sha256",
	"curve25519-sha256@libssh.org",
	"ecdh-sha2-nistp256",
	"ecdh-sha2-nistp384",
	"ecdh-sha2-nistp521",
	"diffie-hellman-group16-sha512",
	"diffie-hellman-group14-sha256",
}

func TestSupportedKEXPrefersPostQuantumAndKeepsClassical(t *testing.T) {
	t.Parallel()
	got := transport.SupportedKEX()
	if got[0] != "mlkem768x25519-sha256" || !transport.IsPostQuantumKEX(got[0]) {
		t.Fatalf("first key exchange = %q, want the post-quantum hybrid", got[0])
	}
	if !slices.Equal(got[1:], kex270) {
		t.Fatalf("classical key exchanges changed: %v", got[1:])
	}
	for _, name := range kex270 {
		if transport.IsPostQuantumKEX(name) {
			t.Fatalf("%s reported as post-quantum", name)
		}
	}
}

// TestPostQuantumControllerKeyAgainstAgent: a controller holding only the
// hybrid post-quantum key authenticates against a real agent server, and two
// current peers negotiate the post-quantum key exchange.
func TestPostQuantumControllerKeyAgainstAgent(t *testing.T) {
	t.Parallel()
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	tempDir := t.TempDir()
	keysDir := filepath.Join(tempDir, "controller-keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmMLDSA44Ed25519, nil); err != nil {
		t.Fatalf("GenerateKeySet() error = %v", err)
	}
	server := agent.Server{
		Mode:               transport.ModeDirect,
		HostKeyPath:        filepath.Join(tempDir, "agent_host_key"),
		AuthorizedKeysPath: filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519+".pub"),
	}
	dial := func(keyFile string) (*transport.Session, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
		t.Cleanup(func() { _ = clientConn.Close() })
		go func() { _ = server.ServeConn(serverConn) }()
		return transport.Connector{
			Mode:             transport.ModeDirect,
			Username:         "cenvero-agent",
			PrivateKeyPath:   filepath.Join(keysDir, keyFile),
			KnownHostsPath:   filepath.Join(tempDir, "known_hosts"),
			AcceptNewHostKey: true,
			NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
				return clientConn, nil
			},
		}.DialContext(context.Background(), transport.ServerTarget{Name: "a", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect})
	}

	session, err := dial(fleetcrypto.KeyFileMLDSA44Ed25519)
	if err != nil {
		t.Fatalf("DialContext() with the post-quantum key error = %v", err)
	}
	defer session.Close()
	if !transport.IsPostQuantumKEX(session.KeyExchange) {
		t.Fatalf("negotiated key exchange = %q, want the post-quantum hybrid", session.KeyExchange)
	}
	hello, err := session.Hello(context.Background(), "controller")
	if err != nil {
		t.Fatalf("Hello() error = %v", err)
	}
	if !slices.Contains(hello.Capabilities, proto.CapabilityAuthMLDSA44Ed25519) {
		t.Fatalf("agent does not advertise %s: %v", proto.CapabilityAuthMLDSA44Ed25519, hello.Capabilities)
	}

	// The Ed25519 key generated alongside (the reverse-mode host key) is not
	// authorized on the agent: only the post-quantum key logs in.
	if s, err := dial(fleetcrypto.KeyFileEd25519); err == nil {
		_ = s.Close()
		t.Fatal("a key that is not in authorized_keys was accepted")
	}
}

// serveOldStylePeer stands in for a 2.7.0 agent: its key-exchange list has no
// post-quantum entry, it accepts only Ed25519 public-key authentication (the
// hybrid type is unknown to it), and only authorized may log in.
func serveOldStylePeer(t *testing.T, conn net.Conn, authorized ssh.PublicKey, offered *[]string) {
	t.Helper()
	_, hostKeyPath := filepath.Split(t.Name())
	hostSigner, err := fleetcrypto.EnsureEd25519Signer(filepath.Join(t.TempDir(), hostKeyPath+"_host"))
	if err != nil {
		t.Errorf("host key: %v", err)
		return
	}
	cfg := &ssh.ServerConfig{
		Config:                  ssh.Config{Ciphers: transport.SupportedCiphers(), KeyExchanges: kex270, MACs: transport.SupportedMACs()},
		PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoED25519},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			*offered = append(*offered, key.Type())
			if string(key.Marshal()) == string(authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, os.ErrPermission
		},
	}
	cfg.AddHostKey(hostSigner)
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)
	var accepted []ssh.Channel
	defer func() {
		for _, ch := range accepted {
			_ = ch.Close()
		}
	}()
	for nc := range chans {
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go ssh.DiscardRequests(chReqs)
		accepted = append(accepted, ch)
	}
}

// TestOldStylePeerFallsBackToClassical: against a peer with the 2.7.0
// algorithm lists, the handshake falls back to a classical key exchange
// (reported, not refused), and offering the post-quantum key first costs
// nothing — the peer turns it down and the previous key is tried next.
func TestOldStylePeerFallsBackToClassical(t *testing.T) {
	t.Parallel()
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	tempDir := t.TempDir()
	keysDir := filepath.Join(tempDir, "controller-keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmMLDSA44Ed25519, nil); err != nil {
		t.Fatalf("GenerateKeySet() error = %v", err)
	}
	oldSigner, err := fleetcrypto.LoadPrivateKeySigner(filepath.Join(keysDir, fleetcrypto.KeyFileEd25519), nil)
	if err != nil {
		t.Fatal(err)
	}

	connect := func(extra []string) (*transport.Session, error) {
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40001", "127.0.0.1:2222")
		t.Cleanup(func() { _ = clientConn.Close() })
		var offered []string
		go serveOldStylePeer(t, serverConn, oldSigner.PublicKey(), &offered)
		return transport.Connector{
			Mode:                 transport.ModeDirect,
			Username:             "cenvero-agent",
			PrivateKeyPath:       filepath.Join(keysDir, fleetcrypto.KeyFileMLDSA44Ed25519),
			ExtraPrivateKeyPaths: extra,
			KnownHostsPath:       filepath.Join(tempDir, "known_hosts"),
			AcceptNewHostKey:     true,
			NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
				return clientConn, nil
			},
		}.DialContext(context.Background(), transport.ServerTarget{Name: "old", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect})
	}

	knownHosts := filepath.Join(tempDir, "known_hosts")

	// The post-quantum key alone is refused by the old peer: a clean
	// authentication failure, which is what key migration relies on. Although
	// new host keys are accepted, the refused login leaves no pin behind: the
	// pin is written only once the peer has accepted a key and opened the
	// fleet channel.
	if s, err := connect(nil); err == nil {
		_ = s.Close()
		t.Fatal("an old-style peer accepted the post-quantum key")
	}
	if data, err := os.ReadFile(knownHosts); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("a refused login pinned a host key:\n%s", data)
	}

	// Both keys go in one handshake, new first: the peer refuses the first and
	// accepts the second, and only then is its host key pinned, once. (Each
	// connect stands up a peer with a fresh host key, so a pin left by the
	// refused attempt above would make this one fail as a mismatch.)
	session, err := connect([]string{filepath.Join(keysDir, fleetcrypto.KeyFileEd25519)})
	if err != nil {
		t.Fatalf("DialContext() with the previous key as fallback error = %v", err)
	}
	defer session.Close()
	if session.HostKeyOutcome != "pinned" {
		t.Fatalf("host key outcome = %q, want pinned", session.HostKeyOutcome)
	}
	if data, err := os.ReadFile(knownHosts); err != nil || len(strings.Split(strings.TrimSpace(string(data)), "\n")) != 1 {
		t.Fatalf("known_hosts after the fallback login = %q, %v; want exactly one pin", data, err)
	}
	if session.KeyExchange != "curve25519-sha256" || transport.IsPostQuantumKEX(session.KeyExchange) {
		t.Fatalf("negotiated key exchange = %q, want the classical fallback curve25519-sha256", session.KeyExchange)
	}
}
