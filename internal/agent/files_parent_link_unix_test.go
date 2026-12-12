// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// linksOwnedByAnotherUser makes every symlink this test creates count as owned
// by a local user who is neither root nor the agent: the agent's uid is
// pretended to be one the test user does not have. Root-owned links (macOS
// /var -> private/var) stay trusted, exactly as for a root agent.
func linksOwnedByAnotherUser(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("links made by root are always trusted; run as an ordinary user")
	}
	saved := agentEUID
	agentEUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { agentEUID = saved })
}

func noFileRoots(t *testing.T) {
	t.Helper()
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetAllowedFileRoots(nil) })
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// parentLinkLayout builds <base>/victim/passwd (a directory the attacker must
// not reach) and <base>/home/alice/site -> <base>/victim, the link an
// unprivileged user plants above an operator's target.
func parentLinkLayout(t *testing.T) (victim, site string) {
	t.Helper()
	base := realTempDir(t)
	victim = filepath.Join(base, "victim")
	alice := filepath.Join(base, "home", "alice")
	for _, d := range []string{victim, alice} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, "passwd"), []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	site = filepath.Join(alice, "site")
	if err := os.Symlink(victim, site); err != nil {
		t.Fatal(err)
	}
	return victim, site
}

func putPayload(path string, data []byte) proto.FilePutPayload {
	sum := sha256.Sum256(data)
	return proto.FilePutPayload{Path: path, Data: data, SHA256: hex.EncodeToString(sum[:])}
}

// FND-0143: without --file-root, a symlink owned by another user above the
// target must not redirect a create, replace or delete.
func TestParentSymlinkOwnedByAnotherUserIsRefused(t *testing.T) {
	noFileRoots(t)
	victim, site := parentLinkLayout(t)
	linksOwnedByAnotherUser(t)
	m := NewFileManager()
	ctx := context.Background()
	target := filepath.Join(site, "passwd")

	if _, err := m.Delete(ctx, proto.FileDeletePayload{Path: target}); rpcCode(err) != "invalid_path" {
		t.Fatalf("delete through a foreign parent link: err = %v, want invalid_path", err)
	}
	if _, err := m.Put(ctx, putPayload(target, []byte("evil"))); rpcCode(err) != "invalid_path" {
		t.Fatalf("put through a foreign parent link: err = %v, want invalid_path", err)
	}
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: filepath.Join(site, "new"), TransferID: "t1", TotalSize: 1}); rpcCode(err) != "invalid_path" {
		t.Fatalf("open_write through a foreign parent link: err = %v, want invalid_path", err)
	}
	if _, err := m.Mkdir(ctx, proto.FileMkdirPayload{Path: filepath.Join(site, "newdir", "sub")}); rpcCode(err) != "invalid_path" {
		t.Fatalf("mkdir through a foreign parent link: err = %v, want invalid_path", err)
	}
	if _, err := m.Rename(ctx, proto.FileRenamePayload{From: target, To: filepath.Join(filepath.Dir(site), "stolen")}); rpcCode(err) != "invalid_path" {
		t.Fatalf("rename through a foreign parent link: err = %v, want invalid_path", err)
	}
	src := filepath.Join(filepath.Dir(site), "src")
	if err := os.WriteFile(src, []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Copy(ctx, proto.FileCopyPayload{From: src, To: target}); rpcCode(err) != "invalid_path" {
		t.Fatalf("copy through a foreign parent link: err = %v, want invalid_path", err)
	}

	if got, err := os.ReadFile(filepath.Join(victim, "passwd")); err != nil || string(got) != "orig" {
		t.Fatalf("victim file = %q, %v; want it untouched", got, err)
	}
	for _, name := range []string{"new", "newdir"} {
		if _, err := os.Lstat(filepath.Join(victim, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was created in the victim directory (err %v)", name, err)
		}
	}
}

// Links owned by the agent's own user (and by root) are still followed.
func TestTrustedParentSymlinkIsFollowed(t *testing.T) {
	noFileRoots(t)
	victim, site := parentLinkLayout(t)
	m := NewFileManager()
	ctx := context.Background()

	if _, err := m.Put(ctx, putPayload(filepath.Join(site, "passwd"), []byte("new"))); err != nil {
		t.Fatalf("put through the agent's own parent link: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(victim, "passwd")); string(got) != "new" {
		t.Fatalf("file behind the link = %q, want %q", got, "new")
	}
	if _, err := m.Mkdir(ctx, proto.FileMkdirPayload{Path: filepath.Join(site, "a", "b")}); err != nil {
		t.Fatalf("mkdir through the agent's own parent link: %v", err)
	}
	if info, err := os.Stat(filepath.Join(victim, "a", "b")); err != nil || !info.IsDir() {
		t.Fatalf("nested mkdir did not land behind the link: %v", err)
	}
	if _, err := m.Delete(ctx, proto.FileDeletePayload{Path: filepath.Join(site, "passwd")}); err != nil {
		t.Fatalf("delete through the agent's own parent link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(victim, "passwd")); !os.IsNotExist(err) {
		t.Fatalf("file behind the link still exists: %v", err)
	}
}

// A root-owned link above the target (macOS /var -> private/var, which every
// temp dir there goes through) is followed even when the test's own links
// count as foreign.
func TestRootOwnedParentSymlinkIsFollowed(t *testing.T) {
	noFileRoots(t)
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if resolved == dir {
		t.Skip("the temp dir is not reached through a symlink on this host")
	}
	linksOwnedByAnotherUser(t)
	got, rerr := validateTransferEntryPath(filepath.Join(dir, "f"))
	if rerr != nil {
		t.Fatalf("path through root-owned links refused: %v", rerr)
	}
	if want := filepath.Join(resolved, "f"); got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

// A ".." in a link target that follows another link goes to that link's real
// parent, as the kernel resolves it, not to the lexical parent.
func TestParentResolutionMatchesKernelForDotDotAfterLink(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	for _, d := range []string{filepath.Join("real", "x"), filepath.Join("real", "y"), "y"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "real", "x"), filepath.Join(base, "l")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("l/../y", filepath.Join(base, "t")); err != nil {
		t.Fatal(err)
	}
	// The kernel goes l -> real/x, then up to real: t is real/y, not the
	// lexical <base>/y.
	kernel := filepath.Join(base, "real", "y")
	if err := os.WriteFile(filepath.Join(kernel, "marker"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "t", "marker")); err != nil {
		t.Fatalf("test setup: the kernel does not resolve t to %q: %v", kernel, err)
	}
	got, rerr := validateTransferEntryPath(filepath.Join(base, "t", "f"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if want := filepath.Join(kernel, "f"); got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

// FND-0150: a nested mkdir whose existing ancestor is an absolute symlink must
// land behind the link (os.Root refuses absolute links), and one through a
// relative link into /dev must be checked against /dev, not the typed path.
func TestNestedMkdirResolvesSymlinkedAncestor(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	srv := filepath.Join(base, "srv")
	if err := os.Mkdir(srv, 0o755); err != nil {
		t.Fatal(err)
	}
	www := filepath.Join(base, "www")
	if err := os.Symlink(srv, www); err != nil {
		t.Fatal(err)
	}
	m := NewFileManager()
	if _, err := m.Mkdir(context.Background(), proto.FileMkdirPayload{Path: filepath.Join(www, "a", "b")}); err != nil {
		t.Fatalf("nested mkdir under an absolute-symlinked ancestor: %v", err)
	}
	if info, err := os.Stat(filepath.Join(srv, "a", "b")); err != nil || !info.IsDir() {
		t.Fatalf("nested directory not created behind the link: %v", err)
	}

	rel, err := filepath.Rel(base, "/dev")
	if err != nil {
		t.Fatal(err)
	}
	devlink := filepath.Join(base, "devlink")
	if err := os.Symlink(rel, devlink); err != nil {
		t.Fatal(err)
	}
	if _, rerr := validateWriteTarget(filepath.Join(devlink, "fleet-new", "x")); rerr == nil {
		t.Fatal("nested write target through a relative link into /dev was accepted")
	}
	if _, err := m.Mkdir(context.Background(), proto.FileMkdirPayload{Path: filepath.Join(devlink, "fleet-new", "x")}); rpcCode(err) != "invalid_path" {
		t.Fatalf("nested mkdir through a link into /dev: err = %v, want invalid_path", err)
	}
}

// A directory above the target that is swapped for a symlink after the path
// was validated must not be followed when the operation opens it.
func TestParentSwappedForSymlinkAfterValidationIsRefused(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	victim := filepath.Join(base, "victim")
	dir := filepath.Join(base, "home", "alice", "dir")
	for _, d := range []string{victim, dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, "f"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	real, rerr := validateTransferEntryPath(filepath.Join(dir, "f"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	// The local user swaps their directory for a relative link to the victim.
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "victim"), dir); err != nil {
		t.Fatal(err)
	}
	root, rel, rerr := openTransferParent(real)
	if rerr == nil {
		defer root.Close()
		_ = root.Remove(rel)
		t.Fatalf("opened %q beneath %q through the swapped-in link", rel, root.Name())
	}
	if _, err := os.Stat(filepath.Join(victim, "f")); err != nil {
		t.Fatalf("victim file removed: %v", err)
	}
}

// Opening at the parent must keep cross-directory renames and mkdir of an
// existing symlinked directory working.
func TestParentRootedOperationsKeepWorking(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	m := NewFileManager()
	ctx := context.Background()
	for _, d := range []string{"a", "b", "elsewhere"} {
		if err := os.Mkdir(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "a", "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rename(ctx, proto.FileRenamePayload{From: filepath.Join(base, "a", "x"), To: filepath.Join(base, "b", "y")}); err != nil {
		t.Fatalf("cross-directory rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "b", "y")); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "elsewhere"), filepath.Join(base, "a", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mkdir(ctx, proto.FileMkdirPayload{Path: filepath.Join(base, "a", "link")}); err != nil {
		t.Fatalf("mkdir of an existing symlinked directory: %v", err)
	}
	if _, err := m.Delete(ctx, proto.FileDeletePayload{Path: "/"}); rpcCode(err) != "invalid_path" {
		t.Fatalf("delete of / : err = %v, want invalid_path", err)
	}
}

// FND-0206: oNoFollow does not make os.Root refuse a symlink at the final
// name; it follows the link inside the root. Only O_CREATE|O_EXCL refuses it.
// This pins the behaviour the oNoFollow comment now describes.
func TestONoFollowThroughRootFollowsFinalLink(t *testing.T) {
	base := realTempDir(t)
	if err := os.WriteFile(filepath.Join(base, "target"), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.OpenFile("link", os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		t.Fatalf("os.Root refused the final link (%v); revisit the oNoFollow comment", err)
	}
	got, _ := io.ReadAll(f)
	_ = f.Close()
	if string(got) != "t" {
		t.Fatalf("read %q through the link, want the target's bytes", got)
	}
	if _, err := root.OpenFile("link", os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600); !errors.Is(err, os.ErrExist) && !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("exclusive create over a link: err = %v, want exist", err)
	}
}
