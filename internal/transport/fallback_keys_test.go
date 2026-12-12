// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
)

// TestUnloadableFallbackKeyIsSkipped (FND-0801): a fallback key that exists
// but cannot be loaded (corrupt, or readable by others) is left out of the
// handshake instead of failing the dial, so the primary key still gets its
// chance. When the login then fails anyway, the error says which fallback key
// was not offered.
func TestUnloadableFallbackKeyIsSkipped(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	keysDir := filepath.Join(tempDir, "keys")
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(tempDir, "corrupt_key")
	if err := os.WriteFile(corrupt, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ntruncated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	extras := []string{corrupt}
	if runtime.GOOS != "windows" {
		loose := filepath.Join(tempDir, "loose")
		if err := fleetcrypto.GenerateKeySet(loose, fleetcrypto.AlgorithmEd25519, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(loose, "id_ed25519"), 0o644); err != nil {
			t.Fatal(err)
		}
		extras = append(extras, filepath.Join(loose, "id_ed25519"))
	}

	dial := func(authorizedKeys string) (*transport.Session, error) {
		server := agent.Server{
			Mode:               transport.ModeDirect,
			HostKeyPath:        filepath.Join(tempDir, "agent_host_key"),
			AuthorizedKeysPath: authorizedKeys,
		}
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40010", "127.0.0.1:2222")
		t.Cleanup(func() { _ = clientConn.Close() })
		go func() { _ = server.ServeConn(serverConn) }()
		return transport.Connector{
			Mode:                 transport.ModeDirect,
			Username:             "cenvero-agent",
			PrivateKeyPath:       filepath.Join(keysDir, "id_ed25519"),
			ExtraPrivateKeyPaths: extras,
			KnownHostsPath:       filepath.Join(tempDir, "known_hosts"),
			AcceptNewHostKey:     true,
			NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
				return clientConn, nil
			},
		}.DialContext(context.Background(), transport.ServerTarget{Name: "a", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect})
	}

	session, err := dial(filepath.Join(keysDir, "id_ed25519.pub"))
	if err != nil {
		t.Fatalf("DialContext() with an unloadable fallback key error = %v", err)
	}
	_ = session.Close()

	// The agent authorizes some other key: the login fails, and the error
	// names the fallback key that could not be offered.
	other := filepath.Join(tempDir, "other")
	if err := fleetcrypto.GenerateKeySet(other, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	_, err = dial(filepath.Join(other, "id_ed25519.pub"))
	if err == nil || !strings.Contains(err.Error(), "cannot be loaded") || !strings.Contains(err.Error(), corrupt) {
		t.Fatalf("DialContext() refused by the agent error = %v; want it to name the skipped fallback key", err)
	}
}
