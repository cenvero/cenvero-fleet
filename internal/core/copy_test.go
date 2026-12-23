// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// TestCopyFileRejectsBlankFinalizeDigest confirms the relay integrity check
// fails closed: a destination agent that writes the file but returns an EMPTY
// finalize digest must be treated as a verification FAILURE, not a silent pass.
func TestCopyFileRejectsBlankFinalizeDigest(t *testing.T) {
	t.Parallel()
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	// The single in-memory agent backs both servers; make its Finalize blank out
	// the digest so the destination leg returns no SHA.
	rig.fileMgr.setBlankFinalize(true)
	if err := rig.app.AddServer(ServerRecord{
		Name: "loopback2", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent",
	}); err != nil {
		t.Fatalf("AddServer loopback2: %v", err)
	}

	base := t.TempDir()
	src := filepath.Join(base, "src.txt")
	if err := os.WriteFile(src, []byte("integrity-or-bust"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(base, "dst.txt")

	_, err := rig.app.CopyFile("loopback", src, "loopback2", dst, FileTransferOptions{}, nil)
	if err == nil {
		t.Fatal("CopyFile must fail when the destination returns no finalize digest")
	}
	if !strings.Contains(err.Error(), "no finalize digest") {
		t.Fatalf("expected a blank-digest failure, got: %v", err)
	}
	// The destination installs the file before it answers, so it is there. The
	// error and the audit trail must say so.
	syncAssertFile(t, dst, "integrity-or-bust")
	if !strings.Contains(err.Error(), "already installed at "+dst) || !strings.Contains(err.Error(), "unverified") {
		t.Fatalf("error does not say the unverified file is in place: %v", err)
	}
	if got := auditDetailsOf(t, rig.app, "file.copy.failed"); len(got) != 1 || !strings.Contains(got[0], "loopback2:"+dst) {
		t.Fatalf("file.copy.failed entries = %q, want one naming the destination", got)
	}
	if got := auditDetailsOf(t, rig.app, "file.copy"); len(got) != 0 {
		t.Fatalf("a failed copy was recorded as done: %q", got)
	}

	// The same for a copy the agent makes itself, and for a wrong size.
	same := filepath.Join(base, "same.txt")
	if _, err := rig.app.CopyFile("loopback", src, "loopback", same, FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "already installed at "+same) {
		t.Fatalf("same-server copy without a digest = %v", err)
	}
	if err := checkRelayed("/t", proto.FileFinalizeResult{SHA256: "s", Size: 3}, 4, "s"); err == nil || !strings.Contains(err.Error(), "relayed 4 bytes") {
		t.Fatalf("size mismatch = %v", err)
	}
	if err := checkRelayed("/t", proto.FileFinalizeResult{SHA256: "s", Size: 4}, 4, "s"); err != nil {
		t.Fatalf("matching reply refused: %v", err)
	}
}

// auditDetailsOf returns the details of every audit entry with exactly action.
func auditDetailsOf(t *testing.T, app *App, action string) []string {
	t.Helper()
	entries, err := app.AuditLog.ReadAll()
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var out []string
	for _, e := range entries {
		if e.Action == action {
			out = append(out, e.Details)
		}
	}
	return out
}

// confinedFileManager is an agent's file manager that can only see one
// directory, so two of them stand in for two hosts: a request sent to the
// wrong server fails instead of quietly working on a shared filesystem.
type confinedFileManager struct {
	agent.FileManager
	root string
}

func (c *confinedFileManager) check(paths ...string) error {
	for _, p := range paths {
		if p != c.root && !strings.HasPrefix(p, c.root+string(filepath.Separator)) {
			return &agent.RPCError{Code: "stat_failed", Message: p + " does not exist on this server"}
		}
	}
	return nil
}

func (c *confinedFileManager) List(ctx context.Context, p proto.FileListPayload) (proto.FileListResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileListResult{}, err
	}
	return c.FileManager.List(ctx, p)
}

func (c *confinedFileManager) Stat(ctx context.Context, p proto.FileStatPayload) (proto.FileStatResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileStatResult{}, err
	}
	return c.FileManager.Stat(ctx, p)
}

func (c *confinedFileManager) Read(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileReadResult{}, err
	}
	return c.FileManager.Read(ctx, p)
}

func (c *confinedFileManager) OpenWrite(ctx context.Context, p proto.FileOpenWritePayload) (proto.FileOpenWriteResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileOpenWriteResult{}, err
	}
	return c.FileManager.OpenWrite(ctx, p)
}

func (c *confinedFileManager) Mkdir(ctx context.Context, p proto.FileMkdirPayload) (proto.FileOpResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileOpResult{}, err
	}
	return c.FileManager.Mkdir(ctx, p)
}

func (c *confinedFileManager) Delete(ctx context.Context, p proto.FileDeletePayload) (proto.FileOpResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileOpResult{}, err
	}
	return c.FileManager.Delete(ctx, p)
}

func (c *confinedFileManager) Rename(ctx context.Context, p proto.FileRenamePayload) (proto.FileOpResult, error) {
	if err := c.check(p.From, p.To); err != nil {
		return proto.FileOpResult{}, err
	}
	return c.FileManager.Rename(ctx, p)
}

func (c *confinedFileManager) Put(ctx context.Context, p proto.FilePutPayload) (proto.FileFinalizeResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	return c.FileManager.Put(ctx, p)
}

func (c *confinedFileManager) Copy(ctx context.Context, p proto.FileCopyPayload) (proto.FileFinalizeResult, error) {
	if err := c.check(p.From, p.To); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	return c.FileManager.Copy(ctx, p)
}

func (c *confinedFileManager) Tree(ctx context.Context, p proto.FileTreePayload) (proto.FileTreeResult, error) {
	if err := c.check(p.Path); err != nil {
		return proto.FileTreeResult{}, err
	}
	return c.FileManager.Tree(ctx, p)
}

// twoServerRig is a transfer rig whose "loopback" and "loopback2" are two
// agents, each confined to its own directory.
type twoServerRig struct {
	*transferTestRig
	secondMgr     *instrumentedFileManager
	first, second string // the only directory each server has
}

func newTwoServerRig(t *testing.T) *twoServerRig {
	t.Helper()
	rig := &twoServerRig{transferTestRig: quietRig(t), first: testutil.CanonicalTempDir(t), second: testutil.CanonicalTempDir(t)}
	rig.fileMgr.FileManager = &confinedFileManager{FileManager: agent.NewFileManager(), root: rig.first}
	rig.secondMgr = &instrumentedFileManager{FileManager: &confinedFileManager{FileManager: agent.NewFileManager(), root: rig.second}}
	dialFirst := rig.app.NetworkDialContext
	configDir := rig.app.ConfigDir
	rig.app.NetworkDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "127.0.0.1:2223" {
			return dialFirst(ctx, network, address)
		}
		server := agent.Server{
			Mode:               transport.ModeDirect,
			HostKeyPath:        filepath.Join(configDir, "second_agent_host_key"),
			AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"),
			FileManager:        rig.secondMgr,
		}
		clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40001", address)
		go func() { _ = server.ServeConn(serverConn) }()
		return clientConn, nil
	}
	if err := rig.app.AddServer(ServerRecord{
		Name: "loopback2", Address: "127.0.0.1", Port: 2223, Mode: transport.ModeDirect, User: "cenvero-agent",
	}); err != nil {
		t.Fatalf("AddServer loopback2: %v", err)
	}
	return rig
}

// TestServerToServerCopyMove exercises copy and move between two servers that
// share no filesystem.
func TestServerToServerCopyMove(t *testing.T) {
	t.Parallel()
	rig := newTwoServerRig(t)

	// CopyFile: loopback:src -> loopback2:dst (relayed through the controller).
	src := filepath.Join(rig.first, "src.txt")
	syncWrite(t, src, "server-to-server payload")
	dst := filepath.Join(rig.second, "dst.txt")
	if _, err := rig.app.CopyFile("loopback", src, "loopback2", dst, FileTransferOptions{}, nil); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	syncAssertFile(t, dst, "server-to-server payload")
	syncAssertFile(t, src, "server-to-server payload") // a copy keeps the source
	if first, second := rig.fileMgr.callCount("put"), rig.secondMgr.callCount("put"); first != 0 || second != 1 {
		t.Fatalf("puts: source server %d, destination server %d; want 0 and 1", first, second)
	}

	// CopyDir: recursive tree.
	srcDir := filepath.Join(rig.first, "tree")
	syncWrite(t, filepath.Join(srcDir, "a.txt"), "A")
	syncWrite(t, filepath.Join(srcDir, "sub", "b.txt"), "B")
	syncWrite(t, filepath.Join(srcDir, ".hidden"), "H")
	if err := os.MkdirAll(filepath.Join(srcDir, "empty", "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	dstDir := filepath.Join(rig.second, "tree-copy")
	if n, err := rig.app.CopyDir("loopback", srcDir, "loopback2", dstDir, FileTransferOptions{}, nil); err != nil || n != 3 {
		t.Fatalf("CopyDir n=%d err=%v", n, err)
	}
	syncAssertFile(t, filepath.Join(dstDir, "a.txt"), "A")
	syncAssertFile(t, filepath.Join(dstDir, "sub", "b.txt"), "B")
	syncAssertFile(t, filepath.Join(dstDir, ".hidden"), "H")
	if info, err := os.Stat(filepath.Join(dstDir, "empty", "nested")); err != nil || !info.IsDir() {
		t.Fatalf("copied empty directory missing: info=%v err=%v", info, err)
	}
	if got := rig.fileMgr.mkdirCount(); got != 0 {
		t.Fatalf("CopyDir made %d directories on the source server", got)
	}

	// MoveFile within one server == rename (source removed, nothing sent).
	mvSrc := filepath.Join(rig.first, "mv.txt")
	syncWrite(t, mvSrc, "M")
	mvDst := filepath.Join(rig.first, "mv-renamed.txt")
	if err := rig.app.MoveFile("loopback", mvSrc, "loopback", mvDst, FileTransferOptions{}, nil); err != nil {
		t.Fatalf("MoveFile rename: %v", err)
	}
	if _, err := os.Stat(mvSrc); !os.IsNotExist(err) {
		t.Fatalf("move must remove the source")
	}
	syncAssertFile(t, mvDst, "M")
	if got := rig.fileMgr.callCount("put") + rig.fileMgr.callCount("copy"); got != 0 {
		t.Fatalf("a move within one server transferred the file (%d calls) instead of renaming it", got)
	}

	// MoveFile across servers == copy then delete source.
	xSrc := filepath.Join(rig.first, "x.txt")
	syncWrite(t, xSrc, "X")
	xDst := filepath.Join(rig.second, "x-moved.txt")
	if err := rig.app.MoveFile("loopback", xSrc, "loopback2", xDst, FileTransferOptions{}, nil); err != nil {
		t.Fatalf("MoveFile cross: %v", err)
	}
	if _, err := os.Stat(xSrc); !os.IsNotExist(err) {
		t.Fatalf("cross-server move must remove the source")
	}
	syncAssertFile(t, xDst, "X")
}

// TestCopyDirKeepsPrivateDirectoriesPrivate: files that only a 0700 or 0750
// directory protected must not become readable by everyone on the destination.
func TestCopyDirKeepsPrivateDirectoriesPrivate(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no directory permission bits")
	}
	rig := newTwoServerRig(t)
	src := filepath.Join(rig.first, "vault")
	for rel, mode := range map[string]os.FileMode{"": 0o700, "shared": 0o750, "open": 0o777, "locked": 0o500} {
		dir := filepath.Join(src, rel)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if rel != "" {
			syncWrite(t, filepath.Join(dir, "f.txt"), "f")
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(src, "locked"), 0o700) })
	kept := filepath.Join(rig.second, "new", "copy", "shared")
	dst := filepath.Dir(kept)
	copyTree := func() {
		t.Helper()
		if n, err := rig.app.CopyDir("loopback", src, "loopback2", dst, FileTransferOptions{}, nil); err != nil || n != 3 {
			t.Fatalf("CopyDir n=%d err=%v", n, err)
		}
	}
	copyTree()
	umask := localUmask()
	for dir, want := range map[string]os.FileMode{
		filepath.Dir(dst):            0o755, // a missing parent, about which the source says nothing
		dst:                          0o700,
		kept:                         0o750,
		filepath.Join(dst, "open"):   0o755,
		filepath.Join(dst, "locked"): 0o700, // the copy must be able to write into it
	} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want&^umask {
			t.Errorf("%s has mode %o, want %o", dir, got, want&^umask)
		}
	}
	// A directory that is already there keeps its own mode.
	if err := os.Chmod(kept, 0o711); err != nil {
		t.Fatal(err)
	}
	copyTree()
	if info, err := os.Stat(kept); err != nil || info.Mode().Perm() != 0o711 {
		t.Fatalf("existing directory after a second copy: %v, %v; want its mode unchanged", info, err)
	}
}

func TestCopyDirRefusesRemoteSymlink(t *testing.T) {
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	if err := rig.app.AddServer(ServerRecord{
		Name: "loopback2", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent",
	}); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	target := filepath.Join(src, "target.txt")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(src, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := rig.app.CopyDir("loopback", src, "loopback2", filepath.Join(t.TempDir(), "dst"), FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("CopyDir symlink error = %v", err)
	}
}

func TestCopyFileValidatesDestinationBeforeRelay(t *testing.T) {
	rig := newTransferRig(t)
	server, err := rig.app.GetServer("loopback")
	if err != nil {
		t.Fatal(err)
	}
	server.Observed.OS = "windows"
	if err := rig.app.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	relayPattern := filepath.Join(rig.app.ConfigDir, "tmp", "fleet-relay-*")
	before, err := filepath.Glob(relayPattern)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rig.app.CopyFile("missing-source-server", "/source", "loopback", `C:\Data\CON`, FileTransferOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid destination path") {
		t.Fatalf("CopyFile destination error = %v", err)
	}
	after, err := filepath.Glob(relayPattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("relay files changed before destination validation: before=%v after=%v", before, after)
	}
}

// progressLog records every progress update of one transfer.
type progressLog struct {
	mu      sync.Mutex
	updates []ProgressUpdate
}

func (p *progressLog) add(u ProgressUpdate) {
	p.mu.Lock()
	p.updates = append(p.updates, u)
	p.mu.Unlock()
}

// check fails unless every update is bounded by want and the last one is a
// completed want/want.
func (p *progressLog) check(t *testing.T, what string, want int64) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.updates) == 0 {
		t.Fatalf("%s: no progress reported", what)
	}
	for _, u := range p.updates {
		if u.TotalBytes != want || u.BytesDone > want {
			t.Fatalf("%s: progress %d/%d; want at most %d/%d", what, u.BytesDone, u.TotalBytes, want, want)
		}
	}
	if last := p.updates[len(p.updates)-1]; !last.Done || last.BytesDone != want {
		t.Fatalf("%s: final progress %+v; want done at %d", what, last, want)
	}
}

// TestCopyProgressReportsFileSizeOnce is the regression for server-to-server
// copies reporting twice the file size (read + write) as their progress, so
// a 95.4 MiB copy showed "190.7 MiB/190.7 MiB" and a doubled rate.
func TestCopyProgressReportsFileSizeOnce(t *testing.T) {
	t.Parallel()
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	if err := rig.app.AddServer(ServerRecord{
		Name: "loopback2", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent",
	}); err != nil {
		t.Fatalf("AddServer loopback2: %v", err)
	}
	base := t.TempDir()
	big := filepath.Join(base, "big.bin")
	const bigSize = 300 << 10 // several 64 KiB chunks: the chunked relay
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), bigSize), 0o644); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(base, "small.txt")
	if err := os.WriteFile(small, []byte("one chunk"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := FileTransferOptions{ChunkSize: 64 << 10, Parallel: 3}

	for _, tc := range []struct {
		what, src, dstServer string
		size                 int64
	}{
		{"chunked relay", big, "loopback2", bigSize},
		{"single-request relay", small, "loopback2", int64(len("one chunk"))},
		{"same-server copy", big, "loopback", bigSize},
	} {
		var log progressLog
		dst := filepath.Join(base, strings.ReplaceAll(tc.what, " ", "-"))
		if _, err := rig.app.CopyFile("loopback", tc.src, tc.dstServer, dst, opts, log.add); err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		log.check(t, tc.what, tc.size)
	}

	tree := filepath.Join(base, "tree")
	if err := os.MkdirAll(tree, 0o750); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := os.WriteFile(filepath.Join(tree, fmt.Sprintf("f%d", i)), bytes.Repeat([]byte("y"), 100<<10), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var log progressLog
	if _, err := rig.app.CopyDir("loopback", tree, "loopback2", filepath.Join(base, "tree-copy"), opts, log.add); err != nil {
		t.Fatal(err)
	}
	log.check(t, "directory copy", 3*(100<<10))
}
