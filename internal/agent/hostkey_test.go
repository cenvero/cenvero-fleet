// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

// `fleet-agent host-key` prints the key that `serve` shows, whichever of the two
// makes it, and nothing else.
func TestHostKeyCommandPrintsTheKeyOfTheListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "host_key")
	print := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := NewRootCommand()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		err := cmd.Execute()
		return out.String(), err
	}
	first, err := print("host-key", "--host-key", path)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := hostSigner(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := string(ssh.MarshalAuthorizedKey(signer.PublicKey())); first != want {
		t.Fatalf("printed %q, want %q", first, want)
	}
	if again, err := print("host-key", "--host-key", path); err != nil || again != first {
		t.Fatalf("the second time: %q, %v", again, err)
	}
	if out, err := print("host-key", "extra", "--host-key", path); err == nil {
		t.Fatalf("an argument was accepted: %q", out)
	}
}
