// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// TestAgentReadsPostQuantumAuthorizedKey: the agent advertises the capability
// the controller gates on, loads an ssh-mldsa44-ed25519 line for
// authentication, and accepts one through auth.update_keys.
func TestAgentReadsPostQuantumAuthorizedKey(t *testing.T) {
	if !fleetcrypto.PostQuantumSignaturesAvailable() {
		t.Skip("this build has no ssh-mldsa44-ed25519 support")
	}
	if !slices.Contains(DetectCapabilities(), proto.CapabilityAuthMLDSA44Ed25519) {
		t.Fatalf("agent does not advertise %s", proto.CapabilityAuthMLDSA44Ed25519)
	}

	keysDir := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmMLDSA44Ed25519, nil); err != nil {
		t.Fatalf("GenerateKeySet() error = %v", err)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(keysDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	pqLine, classicalLine := read(fleetcrypto.KeyFileMLDSA44Ed25519+".pub"), read(fleetcrypto.KeyFileEd25519+".pub")

	// Start from the classical key only, as an agent enrolled before the
	// controller moved; add the post-quantum key the way the controller does.
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(classicalLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := fileAuthorizedKeysManager{path: path}.Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{pqLine}})
	if err != nil {
		t.Fatalf("Update(add post-quantum key) error = %v", err)
	}
	if len(result.Keys) != 2 {
		t.Fatalf("authorized keys after add = %v, want both keys", result.Keys)
	}

	keys, err := loadAuthorizedKeys(path)
	if err != nil {
		t.Fatalf("loadAuthorizedKeys() error = %v", err)
	}
	pq, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pqLine))
	if err != nil {
		t.Fatal(err)
	}
	if pq.Type() != ssh.KeyAlgoMLDSA44Ed25519 {
		t.Fatalf("key type = %q", pq.Type())
	}
	if _, ok := keys[string(pq.Marshal())]; !ok || len(keys) != 2 {
		t.Fatalf("the post-quantum key was not loaded for authentication (%d keys)", len(keys))
	}
}

// TestUnknownKeyTypeInAuthorizedKeys pins down what an agent does with a key
// line whose type it cannot parse — the position an agent older than the
// post-quantum key is in when it meets one. An invented type stands in for it.
func TestUnknownKeyTypeInAuthorizedKeys(t *testing.T) {
	keysDir := t.TempDir()
	if err := fleetcrypto.GenerateKeySet(keysDir, fleetcrypto.AlgorithmEd25519, nil); err != nil {
		t.Fatal(err)
	}
	known, err := os.ReadFile(filepath.Join(keysDir, fleetcrypto.KeyFileEd25519+".pub"))
	if err != nil {
		t.Fatal(err)
	}
	knownLine := strings.TrimSpace(string(known))
	unknownLine := "ssh-future-algorithm AAAAFHNzaC1mdXR1cmUtYWxnb3JpdGhtAAAABAECAwQ= controller"

	// Authentication: the unknown line is skipped, wherever it sits, and the
	// keys after it still load.
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(unknownLine+"\n"+knownLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := loadAuthorizedKeys(path)
	if err != nil || len(keys) != 1 {
		t.Fatalf("loadAuthorizedKeys() = %d keys, %v; want the one parseable key", len(keys), err)
	}

	// auth.update_keys: an unparseable line already in the file does not
	// block updates (rotation and revocation must keep working on an agent
	// that meets a newer key type), and it is kept verbatim for whoever can
	// read it.
	if _, err := (fileAuthorizedKeysManager{path: path}).Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{knownLine}}); err != nil {
		t.Fatalf("an unparseable key line blocked an update: %v", err)
	}
	if kept, _ := os.ReadFile(path); !strings.Contains(string(kept), unknownLine+"\n") {
		t.Fatalf("the update dropped or changed the unparseable line: %q", kept)
	}

	// auth.update_keys: adding a key of an unknown type is refused and the
	// file is left exactly as it was.
	clean := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(clean, []byte(knownLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (fileAuthorizedKeysManager{path: clean}).Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{unknownLine}}); err == nil {
		t.Fatal("a key of an unknown type was added")
	}
	after, _ := os.ReadFile(clean)
	if string(after) != knownLine+"\n" {
		t.Fatalf("a refused update changed the file: %q", after)
	}
}
