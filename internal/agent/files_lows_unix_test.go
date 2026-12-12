// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// TestReapSkipsTempsNotOwnedByAgent: the stale-temp sweep removes an old temp
// the agent made, but leaves a file with a second hard link, a FIFO and a
// symlink that merely carry a temp's name.
func TestReapSkipsTempsNotOwnedByAgent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	own := filepath.Join(dir, "own.fleet-a.part")
	linked := filepath.Join(dir, "linked.fleet-b.part")
	elsewhere := filepath.Join(dir, "keep-me")
	fifo := filepath.Join(dir, "fifo.fleet-c.part")
	link := filepath.Join(dir, "link.fleet-d.part")
	for _, p := range []string{own, elsewhere} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(elsewhere, linked); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{own, linked, fifo} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	reapStaleParts(dir, "", time.Now())

	if _, err := os.Lstat(own); !os.IsNotExist(err) {
		t.Fatalf("the agent's own stale temp was not reaped (lstat err = %v)", err)
	}
	for _, p := range []string{linked, fifo, link, elsewhere} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s was removed by the sweep: %v", filepath.Base(p), err)
		}
	}
}

// TestTreeDoesNotFailOnBlockedSubdirectory: a tree of / meets /dev; it is
// answered as truncated (so the controller lists per directory, where /dev
// gets file.list's own answer) instead of failing outright.
func TestTreeDoesNotFailOnBlockedSubdirectory(t *testing.T) {
	if info, err := os.Lstat("/dev"); err != nil || !info.IsDir() {
		t.Skip("no /dev directory on this host")
	}
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	res, err := NewFileManager().Tree(context.Background(), proto.FileTreePayload{Path: "/", MaxDepth: 1})
	if err != nil {
		t.Fatalf("tree of / failed: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("tree of / walked past /dev without saying it is incomplete (%d entries)", len(res.Entries))
	}
}

// TestTreeTruncatesAtUnreadableSubdirectory: a subdirectory that cannot be
// opened neither fails the whole tree nor shows up as empty.
func TestTreeTruncatesAtUnreadableSubdirectory(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can open any directory")
	}
	top := t.TempDir()
	locked := filepath.Join(top, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	res, err := NewFileManager().Tree(context.Background(), proto.FileTreePayload{Path: top})
	if err != nil {
		t.Fatalf("tree with an unreadable subdirectory: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("an unreadable subdirectory was reported as if complete: %+v", res.Entries)
	}
}

// TestCopyKeepsSparseFileSparse: file.copy skips the holes of a sparse
// source instead of writing them out as zeros, and still copies (and hashes)
// exactly the bytes the source reads as.
func TestCopyKeepsSparseFileSparse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "sparse"), filepath.Join(dir, "copy")
	const size = 64 << 20
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte("data"), 1024), 32<<20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if allocated(t, src) >= 8<<20 {
		t.Skip("this file system does not keep holes")
	}

	res, err := NewFileManager().Copy(context.Background(), proto.FileCopyPayload{From: src, To: dst})
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	want := fileSHA256(t, src)
	if got := fileSHA256(t, dst); got != want {
		t.Fatalf("copy holds sha256 %s, source %s", got, want)
	}
	if res.SHA256 != want || res.Size != size {
		t.Fatalf("copy reported size %d sha256 %s, want %d %s", res.Size, res.SHA256, size, want)
	}
	if info, err := os.Stat(dst); err != nil || info.Size() != size {
		t.Fatalf("copy size = %v, %v; want %d", info, err, size)
	}
	if got := allocated(t, dst); got >= 8<<20 {
		t.Fatalf("the copy of a sparse %d-byte file allocates %d bytes", size, got)
	}
}

// allocated is the disk space a file uses.
func allocated(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Blocks * 512
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
