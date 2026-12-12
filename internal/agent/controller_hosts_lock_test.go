// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// FND-0131 and the known_hosts.lock follow-up: an update of the reverse
// agent's controller known_hosts takes the same known_hosts.lock the
// transport's first-use pinning takes, so it waits for another writer
// instead of interleaving with it.
func TestControllerKnownHostsUpdateWaitsForTheKnownHostsLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	controllerKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newTestHostSigner(t).PublicKey())))
	release := holdFileLock(t, path+".lock")

	done := make(chan error, 1)
	go func() {
		_, err := fileControllerKnownHostsManager{path: path, address: "controller.example:9443"}.Update(context.Background(), proto.ControllerKnownHostsPayload{AddKeys: []string{controllerKey}})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Update finished (%v) while another writer held known_hosts.lock", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update after the lock was released: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Update did not finish after the lock was released")
	}
}

// FND-0131: the file is replaced through a temporary file and a rename,
// never truncated and rewritten in place, so a crash or a failed write
// cannot leave it empty or holding part of a line. A reader that opened the
// old file keeps reading the old contents whole.
func TestControllerKnownHostsUpdateReplacesTheFileAtomically(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename over a file another handle holds open, and has no Unix modes")
	}
	path := filepath.Join(t.TempDir(), "known_hosts")
	oldKey := newTestHostSigner(t).PublicKey()
	original := "[controller.example]:9443 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(oldKey))) + "\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	newKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newTestHostSigner(t).PublicKey())))
	result, err := fileControllerKnownHostsManager{path: path, address: "controller.example:9443"}.Update(context.Background(), proto.ControllerKnownHostsPayload{AddKeys: []string{newKey}})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if result.EntryCount != 2 {
		t.Fatalf("entries = %d, want the old and the new key", result.EntryCount)
	}

	held := make([]byte, len(original)+16)
	n, _ := reader.ReadAt(held, 0)
	if string(held[:n]) != original {
		t.Fatalf("the file was rewritten in place: an open reader now sees %q", held[:n])
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, want the file's own mode kept", info.Mode().Perm())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".known_hosts.*")); len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}
