// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func writeTrustFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // whatever the umask
		t.Fatal(err)
	}
	return path
}

func readTrustFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantRPCCode(t *testing.T, err error, code string) {
	t.Helper()
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

// FND-0683: auth.update_keys over RPC: a key is added and one removed, and
// removing the last usable key is refused and changes nothing.
func TestUpdateKeysRPC(t *testing.T) {
	_, first := testUserKey(t)
	_, second := testUserKey(t)
	path := writeTrustFile(t, "authorized_keys", first+"\n", 0o600)
	session, _ := startRPCAgent(t, Server{AuthorizedKeysPath: path})
	call := func(payload proto.AuthorizedKeysPayload) proto.Envelope {
		return callAgent(t, session, proto.Envelope{Action: "auth.update_keys", Payload: payload}, 15*time.Second)
	}

	if resp := call(proto.AuthorizedKeysPayload{AddKeys: []string{second}, RemoveKeys: []string{first}}); resp.Error != nil {
		t.Fatalf("update: %+v", resp.Error)
	}
	if got := readTrustFile(t, path); got != second+"\n" {
		t.Fatalf("file = %q, want only the second key", got)
	}
	if resp := call(proto.AuthorizedKeysPayload{RemoveKeys: []string{second}}); resp.Error == nil || resp.Error.Code != "invalid_authorized_keys" {
		t.Fatalf("removing the last key: %+v, want it refused", resp)
	}
	if resp := call(proto.AuthorizedKeysPayload{AddKeys: []string{"not a key"}}); resp.Error == nil || resp.Error.Code != "invalid_authorized_key" {
		t.Fatalf("adding garbage: %+v, want it refused", resp)
	}
	if got := readTrustFile(t, path); got != second+"\n" {
		t.Fatalf("a refused update changed the file: %q", got)
	}
}

// FND-0130: an update never leaves a trust file writable by others, also when
// it changes nothing else. Who may read it stays the same.
func TestTrustFilesLoseLooseWriteBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	_, line := testUserKey(t)
	for mode, want := range map[os.FileMode]os.FileMode{0o666: 0o644, 0o660: 0o640, 0o640: 0o640, 0o600: 0o600} {
		keys := writeTrustFile(t, "authorized_keys", line+"\n", mode)
		if _, err := (fileAuthorizedKeysManager{path: keys}).Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{line}}); err != nil {
			t.Fatal(err)
		}
		hosts := writeTrustFile(t, "known_hosts", "[ctrl]:9443 "+line+"\n", mode)
		if _, err := (fileControllerKnownHostsManager{path: hosts, address: "ctrl:9443"}).Update(context.Background(), proto.ControllerKnownHostsPayload{AddKeys: []string{line}}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{keys, hosts} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s with mode %#o: %#o after an update, want %#o", filepath.Base(path), mode, got, want)
			}
		}
	}
}

// FND-0681: auth.update_controller_host_keys over RPC replaces the pin, and
// (FND-0133) a removal that would leave no pin is refused.
func TestUpdateControllerHostKeysRPC(t *testing.T) {
	_, oldKey := testUserKey(t)
	newPub, newKey := testUserKey(t)
	path := writeTrustFile(t, "known_hosts", "[ctrl]:9443 "+oldKey+"\n", 0o600)
	session, _ := startRPCAgent(t, Server{ControllerAddress: "ctrl:9443", ControllerKnownHostsPath: path})
	call := func(payload proto.ControllerKnownHostsPayload) proto.Envelope {
		return callAgent(t, session, proto.Envelope{Action: "auth.update_controller_host_keys", Payload: payload}, 15*time.Second)
	}

	if resp := call(proto.ControllerKnownHostsPayload{RemoveKeys: []string{oldKey}}); resp.Error == nil || resp.Error.Code != "controller_unpinned" {
		t.Fatalf("removing the only pin: %+v, want it refused", resp)
	}
	if got := readTrustFile(t, path); got != "[ctrl]:9443 "+oldKey+"\n" {
		t.Fatalf("a refused update changed the file: %q", got)
	}
	resp := call(proto.ControllerKnownHostsPayload{AddKeys: []string{newKey}, RemoveKeys: []string{oldKey}})
	if resp.Error != nil {
		t.Fatalf("update: %+v", resp.Error)
	}
	result, err := proto.DecodePayload[proto.ControllerKnownHostsResult](resp.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if want := ssh.FingerprintSHA256(newPub.PublicKey()); result.EntryCount != 1 || len(result.Fingerprints) != 1 || result.Fingerprints[0] != want {
		t.Fatalf("result = %+v, want one entry, %s", result, want)
	}
	if got := readTrustFile(t, path); got != "[ctrl]:9443 "+newKey+"\n" {
		t.Fatalf("file = %q, want only the new pin", got)
	}
}

// FND-0132: host keys are accepted only for the controller this agent is
// configured to use, never for a wildcard or for text that adds lines.
func TestUpdateControllerHostKeysRefusesOtherAddresses(t *testing.T) {
	_, key := testUserKey(t)
	for _, tc := range []struct{ configured, requested, code string }{
		{"ctrl:9443", "*:9443", "controller_address_mismatch"},
		{"ctrl:9443", "other:9443", "controller_address_mismatch"},
		{"ctrl:9443", "x\n[*]:9443", "controller_address_mismatch"},
		{"", "*:9443", "invalid_controller_address"},
		{"", "a,b:9443", "invalid_controller_address"},
		{"", "x\n[*]:9443", "invalid_controller_address"},
		{"", "", "missing_controller_address"},
	} {
		path := filepath.Join(t.TempDir(), "known_hosts")
		_, err := fileControllerKnownHostsManager{path: path, address: tc.configured}.Update(context.Background(), proto.ControllerKnownHostsPayload{Address: tc.requested, AddKeys: []string{key}})
		wantRPCCode(t, err, tc.code)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%+v: a refused address created the file", tc)
		}
	}
	path := filepath.Join(t.TempDir(), "known_hosts")
	if _, err := (fileControllerKnownHostsManager{path: path, address: "ctrl:9443"}).Update(context.Background(), proto.ControllerKnownHostsPayload{Address: "[ctrl]:9443", AddKeys: []string{key}}); err != nil {
		t.Fatalf("the configured address in its other form: %v", err)
	}
}

// FND-0134: every line that is not the pin being changed is kept as it is.
func TestUpdateControllerHostKeysKeepsOtherLines(t *testing.T) {
	_, oldKey := testUserKey(t)
	_, newKey := testUserKey(t)
	_, otherKey := testUserKey(t)
	kept := []string{
		"# a comment",
		"",
		"other.example " + otherKey + "  with a comment",
		"[ctrl]:9443 restrict " + otherKey, // the dial skips it, so it must not become a pin
		"@revoked [ctrl]:9443 " + otherKey,
		"[ctrl]:9443 ssh-future AAAA",
	}
	original := strings.Join(append(kept, "a.example,[ctrl]:9443,b.example "+oldKey+" shared", "[ctrl]:9443 "+oldKey), "\n") + "\n"
	path := writeTrustFile(t, "known_hosts", original, 0o600)
	manager := fileControllerKnownHostsManager{path: path, address: "ctrl:9443"}

	// Nothing to change but the second pin of the same key.
	result, err := manager.Update(context.Background(), proto.ControllerKnownHostsPayload{AddKeys: []string{oldKey}})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(append(kept, "a.example,[ctrl]:9443,b.example "+oldKey+" shared"), "\n") + "\n"
	if got := readTrustFile(t, path); got != want || result.EntryCount != 1 {
		t.Fatalf("after re-adding the pinned key (%d entries):\n%s\nwant:\n%s", result.EntryCount, got, want)
	}

	if _, err := manager.Update(context.Background(), proto.ControllerKnownHostsPayload{AddKeys: []string{newKey}, RemoveKeys: []string{oldKey}}); err != nil {
		t.Fatal(err)
	}
	want = strings.Join(append(kept, "a.example,b.example "+oldKey+" shared", "[ctrl]:9443 "+newKey), "\n") + "\n"
	if got := readTrustFile(t, path); got != want {
		t.Fatalf("after replacing the pin:\n%s\nwant:\n%s", got, want)
	}
}
