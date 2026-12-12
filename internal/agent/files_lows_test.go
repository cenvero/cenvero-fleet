// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// TestOpenWriteDoesNotHoldManagerLockAcrossIO: while one open_write is in its
// filesystem I/O, the writes and finalize of another transfer still go
// through, and the transfer being opened answers transfer_busy to a second
// open_write and to a finalize. Not parallel: it installs testHookOpenWriteIO.
func TestOpenWriteDoesNotHoldManagerLockAcrossIO(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m := NewFileManager().(*fileManager)
	data := []byte("other transfer")
	destA, destB := filepath.Join(dir, "a.bin"), filepath.Join(dir, "b.bin")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: destA, TotalSize: int64(len(data)), TransferID: "tid-a"}); err != nil {
		t.Fatal(err)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	testHookOpenWriteIO = func(id string) {
		if id == "tid-b" {
			once.Do(func() { close(entered) })
			<-release
		}
	}
	t.Cleanup(func() { testHookOpenWriteIO = nil })
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	openB := make(chan error, 1)
	go func() {
		_, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: destB, TotalSize: int64(len(data)), TransferID: "tid-b"})
		openB <- err
	}()
	recvWithin(t, entered, 10*time.Second, "open_write of B reaching its I/O")

	doneA := make(chan error, 1)
	go func() {
		if err := writeChunk(t, m, "tid-a", destA, 0, data); err != nil {
			doneA <- err
			return
		}
		_, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-a", Path: destA, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)})
		doneA <- err
	}()
	if err := recvWithin(t, doneA, 10*time.Second, "write and finalize of A while B opens"); err != nil {
		t.Fatalf("transfer A: %v", err)
	}

	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: destB, TotalSize: int64(len(data)), TransferID: "tid-b"}); rpcCode(err) != "transfer_busy" {
		t.Fatalf("second open_write of B while the first runs: err = %v, want transfer_busy", err)
	}
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-b", Path: destB, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)}); rpcCode(err) != "transfer_busy" {
		t.Fatalf("finalize of B while its open_write runs: err = %v, want transfer_busy", err)
	}

	released = true
	close(release)
	if err := recvWithin(t, openB, 10*time.Second, "open_write of B"); err != nil {
		t.Fatalf("open_write of B: %v", err)
	}
	if err := writeChunk(t, m, "tid-b", destB, 0, data); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-b", Path: destB, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)}); err != nil {
		t.Fatalf("finalize of B: %v", err)
	}
	m.mu.Lock()
	left := len(m.opening)
	m.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d transfer ids still marked as opening", left)
	}
}

// TestFinalizeRequiresChecksum: a finalize with neither a whole-file digest
// nor a chunk digest installs nothing, and the upload stays open for a
// finalize that brings one.
func TestFinalizeRequiresChecksum(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "out.bin")
	data := []byte("unverified")
	m := NewFileManager()
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(data)), TransferID: "tid-nosum"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Write(ctx, proto.FileWritePayload{TransferID: "tid-nosum", Path: dest, Data: data}); err != nil {
		t.Fatal(err)
	}
	_, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-nosum", Path: dest, TotalSize: int64(len(data))})
	if rpcCode(err) != "checksum_required" {
		t.Fatalf("finalize without a digest: err = %v, want checksum_required", err)
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("finalize without a digest installed the file (stat err = %v)", err)
	}
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-nosum", Path: dest, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)}); err != nil {
		t.Fatalf("finalize with a digest after the refusal: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != string(data) {
		t.Fatalf("installed %q, %v", got, err)
	}
}

func TestUploadTempRelShape(t *testing.T) {
	t.Parallel()
	if got, want := uploadTempRel(filepath.Join("d", "f.txt"), "abc"), filepath.Join("d", "f.txt.fleet-abc.part"); got != want {
		t.Fatalf("short name: %q, want the unchanged %q", got, want)
	}
	long := strings.Repeat("n", 240)
	a, b := uploadTempRel(long, "id1"), uploadTempRel(long, "id2")
	for _, got := range []string{a, b} {
		if len(got) > maxTempNameBytes || !strings.Contains(got, ".fleet-") || !strings.HasSuffix(got, ".part") {
			t.Fatalf("long name temp %q: want at most %d bytes containing .fleet- and ending .part", got, maxTempNameBytes)
		}
	}
	if a == b {
		t.Fatal("two transfers to one long name share a temp file")
	}
	if a != uploadTempRel(long, "id1") {
		t.Fatal("the temp name of a long destination is not stable across attempts")
	}
}

// TestLongDestinationNames: a destination whose name is legal but leaves no
// room for the temp suffix can still be uploaded, put and copied.
func TestLongDestinationNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("names this long push the whole path past MAX_PATH")
	}
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	m := NewFileManager()
	data := []byte("long name")
	name := func(c string) string { return filepath.Join(dir, strings.Repeat(c, 250)) }

	up := name("u")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: up, TotalSize: int64(len(data)), TransferID: "tid-long"}); err != nil {
		t.Fatalf("open_write: %v", err)
	}
	// Another process (an agent restarted meanwhile) finds the same temp.
	if res, err := NewFileManager().Probe(ctx, proto.FileProbePayload{Path: up, TransferID: "tid-long"}); err != nil || !res.Exists {
		t.Fatalf("probe of the inactive upload = %+v, %v; want its temp file found", res, err)
	}
	if err := writeChunk(t, m, "tid-long", up, 0, data); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-long", Path: up, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)}); err != nil {
		t.Fatalf("finalize: %v", err)
	}

	put := name("p")
	if _, err := m.Put(ctx, proto.FilePutPayload{Path: put, Data: data, SHA256: sumHex(data)}); err != nil {
		t.Fatalf("put: %v", err)
	}
	cp := name("c")
	if _, err := m.Copy(ctx, proto.FileCopyPayload{From: put, To: cp}); err != nil {
		t.Fatalf("copy: %v", err)
	}
	for _, p := range []string{up, put, cp} {
		if got, err := os.ReadFile(p); err != nil || string(got) != string(data) {
			t.Fatalf("%s: %q, %v", filepath.Base(p)[:8], got, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.fleet-*.part")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".fleet-*.part")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// TestInstallSyncsParentDirectory: an upload, a put and a copy each sync the
// directory they renamed their file into before reporting success. Not
// parallel: it replaces syncInstalledDir.
func TestInstallSyncsParentDirectory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var mu sync.Mutex
	var synced []string
	saved := syncInstalledDir
	syncInstalledDir = func(root *os.Root, rel string) {
		mu.Lock()
		synced = append(synced, filepath.Join(root.Name(), rel))
		mu.Unlock()
		saved(root, rel)
	}
	t.Cleanup(func() { syncInstalledDir = saved })

	m := NewFileManager()
	data := []byte("durable")
	up := filepath.Join(dir, "up")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: up, TotalSize: int64(len(data)), TransferID: "tid-sync"}); err != nil {
		t.Fatal(err)
	}
	if err := writeChunk(t, m, "tid-sync", up, 0, data); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tid-sync", Path: up, TotalSize: int64(len(data)), WholeSHA256: sumHex(data)}); err != nil {
		t.Fatal(err)
	}
	put := filepath.Join(dir, "put")
	if _, err := m.Put(ctx, proto.FilePutPayload{Path: put, Data: data, SHA256: sumHex(data)}); err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(dir, "cp")
	if _, err := m.Copy(ctx, proto.FileCopyPayload{From: put, To: cp}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(synced) != 3 {
		t.Fatalf("installs synced %d times (%v), want once each for upload, put and copy", len(synced), synced)
	}
	for i, want := range []string{"up", "put", "cp"} {
		if filepath.Base(synced[i]) != want {
			t.Fatalf("sync %d was for %s, want %s", i, synced[i], want)
		}
	}
}

// TestReapLastStaysBounded: uploads into more than maxReapDirs fresh
// directories do not grow the sweep throttle map past its bound (where every
// later upload would scan all of it). Not parallel: it swaps reapLast.
func TestReapLastStaysBounded(t *testing.T) {
	reapMu.Lock()
	saved := reapLast
	reapLast = map[string]time.Time{}
	reapMu.Unlock()
	t.Cleanup(func() {
		reapMu.Lock()
		reapLast = saved
		reapMu.Unlock()
	})
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := time.Now()
	for i := range maxReapDirs + 1000 {
		maybeReapStalePartsRoot(root, fmt.Sprintf("d%d", i), "", now)
		reapMu.Lock()
		n := len(reapLast)
		reapMu.Unlock()
		if n > maxReapDirs {
			t.Fatalf("after %d directories the throttle map holds %d entries, want at most %d", i+1, n, maxReapDirs)
		}
	}
}

// TestTreeSkipsSubdirectoryRemovedDuringWalk: a subdirectory removed between
// the listing of its parent and its own open is skipped, not a failure of the
// whole tree. Not parallel: it installs testHookBeforeTreeOpen.
func TestTreeSkipsSubdirectoryRemovedDuringWalk(t *testing.T) {
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	gone := filepath.Join(top, "gone")
	if err := os.MkdirAll(filepath.Join(gone, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, "kept.txt"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	testHookBeforeTreeOpen = func(abs string) {
		if filepath.Base(abs) == "gone" {
			if err := os.RemoveAll(abs); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { testHookBeforeTreeOpen = nil })
	res, err := NewFileManager().Tree(context.Background(), proto.FileTreePayload{Path: top})
	if err != nil {
		t.Fatalf("tree with a subdirectory removed mid-walk: %v", err)
	}
	if res.Truncated {
		t.Fatal("tree reported truncated for a removed subdirectory")
	}
	found := false
	for _, e := range res.Entries {
		if e.Name == "kept.txt" {
			found = true
		}
		if e.Name == "inner" {
			t.Fatalf("tree reported %s below the removed directory", e.Path)
		}
	}
	if !found {
		t.Fatalf("tree lost the sibling file: %+v", res.Entries)
	}
}

// TestCopyAndTreeStopWhenCanceled: a canceled request stops a copy before it
// installs anything, and a tree before it walks.
func TestCopyAndTreeStopWhenCanceled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := NewFileManager()
	if _, err := m.Copy(ctx, proto.FileCopyPayload{From: src, To: dst}); rpcCode(err) != "canceled" {
		t.Fatalf("copy with a canceled context: err = %v, want canceled", err)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("a canceled copy installed its destination (stat err = %v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.fleet-*.part")); len(left) != 0 {
		t.Fatalf("a canceled copy left temp files: %v", left)
	}
	if _, err := m.Tree(ctx, proto.FileTreePayload{Path: dir}); rpcCode(err) != "canceled" {
		t.Fatalf("tree with a canceled context: err = %v, want canceled", err)
	}
}
