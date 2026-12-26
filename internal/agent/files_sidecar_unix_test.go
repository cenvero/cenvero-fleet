// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/pkg/proto"
)

// nobodyUID stands in for another local user on the managed server.
const nobodyUID = 65534

// openToOthers lets another user at path, so that it is not the agent's alone.
func openToOthers(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
}

func fileUID(t *testing.T, path string) uint32 {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Uid
}

// TestOpenWriteIgnoresSidecarOwnedByAnotherUser: a local user who pre-creates
// the predictable <dest>.fleet-<id>.part in a shared directory must neither own
// the installed file nor get their bytes installed; their file is left alone.
func TestOpenWriteIgnoresSidecarOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to create a file owned by another user")
	}
	ctx := context.Background()
	dir := testutil.CanonicalTempDir(t)
	if err := os.Chmod(dir, 0o1777); err != nil { // a shared, world-writable directory
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "out.bin")
	const id = "tid-planted"
	planted := dest + ".fleet-" + id + ".part"
	evil := []byte("EVILEVIL")
	if err := os.WriteFile(planted, evil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(planted, nobodyUID, nobodyUID); err != nil {
		t.Fatal(err)
	}

	m := NewFileManager()
	data := []byte("realdata")
	ow, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(data)), TransferID: id})
	if err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if ow.ResumeOffset != 0 || ow.TempPath == planted {
		t.Fatalf("resumed into another user's sidecar: %+v", ow)
	}
	if fileUID(t, ow.TempPath) != 0 {
		t.Fatalf("fresh temp file owned by uid %d", fileUID(t, ow.TempPath))
	}
	// A probe never reports the planted file's bytes.
	res, err := m.Probe(ctx, proto.FileProbePayload{Path: dest, TransferID: id, Ranges: []proto.FileRange{{Offset: 0, Length: int64(len(data))}}})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	for _, rc := range res.RangeChecksums {
		if rc.SHA256 == sumHex(evil) {
			t.Fatal("probe hashed the planted sidecar")
		}
	}
	if _, err := uploadWhole(t, m, id, dest, data); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatalf("installed %q", got)
	}
	if uid := fileUID(t, dest); uid != 0 {
		t.Fatalf("installed file is owned by uid %d, want the agent's", uid)
	}
	if got, err := os.ReadFile(planted); err != nil || !bytes.Equal(got, evil) || fileUID(t, planted) != nobodyUID {
		t.Fatalf("the other user's file was modified: %q %v", got, err)
	}
	// Aborting by the predictable name must not delete their file either.
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: id, Path: dest, TotalSize: -1, Abort: true}); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("abort removed another user's file: %v", err)
	}
}

// foreignInfo is a stat of a real file with its owner changed, standing in
// for a file another local user owns where the test cannot chown (not root).
type foreignInfo struct {
	os.FileInfo
	st syscall.Stat_t
}

func (f foreignInfo) Sys() any { return &f.st }

// TestSidecarChecksRefuseAnotherUsersFile is the non-root half of
// TestOpenWriteIgnoresSidecarOwnedByAnotherUser (which needs root, so CI's
// runner skips it): the checks that decide whether a leftover sidecar may be
// resumed (privateToAgent) or a temp installed (exclusivelyOwned) refuse a
// file owned by any uid but the agent's, and accept the agent's own.
func TestSidecarChecksRefuseAnotherUsersFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.bin.fleet-tid.part")
	if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !privateToAgent(info) || !exclusivelyOwned(info) {
		t.Fatal("the agent's own private temp file was refused")
	}
	st := *info.Sys().(*syscall.Stat_t)
	st.Uid = uint32(os.Geteuid()) + 1 // #nosec G115 -- a test uid
	other := foreignInfo{FileInfo: info, st: st}
	if privateToAgent(other) {
		t.Fatal("privateToAgent accepted a sidecar owned by another user")
	}
	if exclusivelyOwned(other) {
		t.Fatal("exclusivelyOwned accepted a temp file owned by another user")
	}
}
