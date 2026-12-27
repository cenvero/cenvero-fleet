// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// treeState describes every entry below dir: its mode and, for a file, what it
// holds.
func treeState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		content := ""
		if info.Mode().IsRegular() {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			content = shaOf(string(raw))
		}
		fmt.Fprintf(&b, "%s %v %s\n", strings.TrimPrefix(p, dir), info.Mode(), content)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// localChange is one kind of change to the controller's own files. dir is the
// folder it works in; it holds item.txt, the folder tree with leaf.txt in it,
// and bundle.tar.gz with packed.txt in it. aside is a folder of its own.
type localChange struct {
	name     string
	endpoint string
	params   func(dir, aside string) url.Values
	body     string
	// transfer: the work runs in the background, and reports there.
	transfer bool
	// done checks the effect when nothing interferes.
	done func(t *testing.T, dir, aside string)
}

func wantFile(t *testing.T, path, content string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != content {
		t.Fatalf("%s = %q %v, want %q", path, b, err, content)
	}
}

var localChanges = []localChange{
	{name: "mkdir", endpoint: "/api/mkdir",
		params: func(dir, _ string) url.Values { return url.Values{"dir": {dir}, "name": {"made"}} },
		done: func(t *testing.T, dir, _ string) {
			if info, err := os.Stat(filepath.Join(dir, "made")); err != nil || !info.IsDir() {
				t.Fatalf("folder not made: %v", err)
			}
		}},
	{name: "create", endpoint: "/api/touch",
		params: func(dir, _ string) url.Values { return url.Values{"dir": {dir}, "name": {"new.txt"}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "new.txt"), "") }},
	{name: "save", endpoint: "/api/write", body: "saved",
		params: func(dir, _ string) url.Values { return url.Values{"path": {filepath.Join(dir, "item.txt")}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "item.txt"), "saved") }},
	{name: "save with base", endpoint: "/api/write", body: "saved",
		params: func(dir, _ string) url.Values {
			return url.Values{"path": {filepath.Join(dir, "item.txt")}, "base": {shaOf("item")}}
		},
		done: func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "item.txt"), "saved") }},
	{name: "upload", endpoint: "/api/upload", body: "sent",
		params: func(dir, _ string) url.Values { return url.Values{"dir": {dir}, "name": {"up.txt"}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "up.txt"), "sent") }},
	{name: "rename", endpoint: "/api/mv",
		params: func(dir, _ string) url.Values {
			return url.Values{"from": {filepath.Join(dir, "item.txt")}, "name": {"renamed.txt"}}
		},
		done: func(t *testing.T, dir, _ string) {
			wantFile(t, filepath.Join(dir, "renamed.txt"), "item")
			expectAbsent(t, filepath.Join(dir, "item.txt"))
		}},
	{name: "move out", endpoint: "/api/mv",
		params: func(dir, aside string) url.Values {
			return url.Values{"from": {filepath.Join(dir, "item.txt")}, "to": {filepath.Join(aside, "item.txt")}}
		},
		done: func(t *testing.T, dir, aside string) {
			wantFile(t, filepath.Join(aside, "item.txt"), "item")
			expectAbsent(t, filepath.Join(dir, "item.txt"))
		}},
	{name: "move in", endpoint: "/api/move", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {filepath.Join(aside, "other.txt")}, "dstPath": {filepath.Join(dir, "other.txt")}}
		},
		done: func(t *testing.T, dir, aside string) {
			wantFile(t, filepath.Join(dir, "other.txt"), "other")
			expectAbsent(t, filepath.Join(aside, "other.txt"))
		}},
	{name: "move a folder out", endpoint: "/api/move", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {filepath.Join(dir, "tree")}, "dstPath": {filepath.Join(aside, "tree")}, "recursive": {"1"}}
		},
		done: func(t *testing.T, dir, aside string) {
			wantFile(t, filepath.Join(aside, "tree", "leaf.txt"), "leaf")
			expectAbsent(t, filepath.Join(dir, "tree"))
		}},
	{name: "copy in", endpoint: "/api/copy", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {filepath.Join(aside, "other.txt")}, "dstPath": {filepath.Join(dir, "other.txt")}}
		},
		done: func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "other.txt"), "other") }},
	{name: "copy out", endpoint: "/api/copy", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {filepath.Join(dir, "item.txt")}, "dstPath": {filepath.Join(aside, "item.txt")}}
		},
		done: func(t *testing.T, _, aside string) { wantFile(t, filepath.Join(aside, "item.txt"), "item") }},
	{name: "copy a folder in", endpoint: "/api/copy", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {filepath.Join(aside, "stuff")}, "dstPath": {filepath.Join(dir, "tree")}, "recursive": {"1"}}
		},
		done: func(t *testing.T, dir, _ string) {
			wantFile(t, filepath.Join(dir, "tree", "leaf.txt"), "leaf")
			wantFile(t, filepath.Join(dir, "tree", "sub", "stuff.txt"), "stuff")
		}},
	{name: "copy a folder out", endpoint: "/api/copy", transfer: true,
		params: func(dir, aside string) url.Values {
			return url.Values{"srcPath": {dir}, "dstPath": {filepath.Join(aside, "copied")}, "recursive": {"1"}}
		},
		done: func(t *testing.T, _, aside string) {
			wantFile(t, filepath.Join(aside, "copied", "item.txt"), "item")
			wantFile(t, filepath.Join(aside, "copied", "tree", "leaf.txt"), "leaf")
		}},
	{name: "duplicate a file", endpoint: "/api/duplicate",
		params: func(dir, _ string) url.Values { return url.Values{"path": {filepath.Join(dir, "item.txt")}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "item copy.txt"), "item") }},
	{name: "duplicate a folder", endpoint: "/api/duplicate",
		params: func(dir, _ string) url.Values { return url.Values{"path": {filepath.Join(dir, "tree")}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "tree copy", "leaf.txt"), "leaf") }},
	{name: "delete a file", endpoint: "/api/rm",
		params: func(dir, _ string) url.Values { return url.Values{"path": {filepath.Join(dir, "item.txt")}} },
		done:   func(t *testing.T, dir, _ string) { expectAbsent(t, filepath.Join(dir, "item.txt")) }},
	{name: "delete a folder", endpoint: "/api/rm",
		params: func(dir, _ string) url.Values {
			return url.Values{"path": {filepath.Join(dir, "tree")}, "recursive": {"true"}}
		},
		done: func(t *testing.T, dir, _ string) { expectAbsent(t, filepath.Join(dir, "tree")) }},
	{name: "chmod a file", endpoint: "/api/chmod",
		params: func(dir, _ string) url.Values {
			return url.Values{"path": {filepath.Join(dir, "item.txt")}, "mode": {"444"}}
		},
		done: func(t *testing.T, dir, _ string) {
			if info, err := os.Stat(filepath.Join(dir, "item.txt")); err != nil || info.Mode().Perm() != 0o444 {
				t.Fatalf("mode not set: %v %v", info, err)
			}
		}},
	{name: "chmod a folder", endpoint: "/api/chmod",
		params: func(dir, _ string) url.Values {
			return url.Values{"path": {filepath.Join(dir, "tree")}, "mode": {"750"}}
		},
		done: func(t *testing.T, dir, _ string) {
			if info, err := os.Stat(filepath.Join(dir, "tree")); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o750) {
				t.Fatalf("mode not set: %v %v", info, err)
			}
		}},
	{name: "compress", endpoint: "/api/compress",
		params: func(dir, _ string) url.Values {
			return url.Values{"dir": {dir}, "name": {"item.txt", "tree"}, "archive": {"packed.tar"}, "format": {"tar"}}
		},
		done: func(t *testing.T, dir, _ string) {
			if b, err := os.ReadFile(filepath.Join(dir, "packed.tar")); err != nil || !strings.Contains(string(b), "leaf.txt") {
				t.Fatalf("archive missing or incomplete: %d bytes, %v", len(b), err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".fleet-compress-*")); len(left) != 0 {
				t.Fatalf("staging left behind: %v", left)
			}
		}},
	{name: "extract", endpoint: "/api/extract",
		params: func(dir, _ string) url.Values { return url.Values{"path": {filepath.Join(dir, "bundle.tar.gz")}} },
		done:   func(t *testing.T, dir, _ string) { wantFile(t, filepath.Join(dir, "packed.txt"), "packed") }},
	{name: "list", endpoint: "/api/list",
		params: func(dir, _ string) url.Values { return url.Values{"path": {dir}} },
		done:   func(*testing.T, string, string) {}},
}

// fillChangeDir puts what a localChange works on in dir.
func fillChangeDir(t *testing.T, dir, secret string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "tree"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"item.txt": secret + "item", filepath.Join("tree", "leaf.txt"): secret + "leaf"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTarGz(t, filepath.Join(dir, "bundle.tar.gz"), map[string]string{"packed.txt": secret + "packed"})
}

func fillAside(t *testing.T, aside string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(aside, "stuff", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"other.txt": "other", filepath.Join("stuff", "sub", "stuff.txt"): "stuff"} {
		if err := os.WriteFile(filepath.Join(aside, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// send runs the change and returns the status and what went wrong, if anything.
func (c localChange) send(t *testing.T, s *Server, base, dir, aside string) (int, string) {
	t.Helper()
	method := http.MethodPost
	if c.endpoint == "/api/list" {
		method = http.MethodGet
	}
	code, body := sendAPI(t, s, base, method, c.endpoint, c.params(dir, aside), strings.NewReader(c.body))
	if code != http.StatusOK {
		return code, body
	}
	if c.transfer {
		return code, waitTransfer(t, s, body).Error
	}
	return code, ""
}

// Every change to the controller's own files works when nothing interferes,
// also in a folder whose path goes through a link.
func TestLocalChangesWork(t *testing.T) {
	s, ts := newTestServer(t)
	for _, c := range localChanges {
		for _, linked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s linked=%v", c.name, linked), func(t *testing.T) {
				top := t.TempDir()
				dir, aside := filepath.Join(top, "case", "box"), filepath.Join(top, "aside")
				fillChangeDir(t, dir, "")
				fillAside(t, aside)
				if linked {
					link := filepath.Join(top, "link")
					if err := os.Symlink(filepath.Join(top, "case"), link); err != nil {
						t.Skipf("symlinks unsupported here: %v", err)
					}
					dir = filepath.Join(link, "box")
				}
				if code, msg := c.send(t, s, ts.URL, dir, aside); code != http.StatusOK || msg != "" {
					t.Fatalf("got %d %q, want success", code, msg)
				}
				c.done(t, dir, aside)
			})
		}
	}
}

// FND-0027: between the check of a path and the change, one of its folders is
// replaced by a link into the config dir. The change must fail and leave the
// protected folder, and everything a copy could have put elsewhere, untouched.
// Not parallel: it sets localOpenHook.
func TestLocalChangesRefuseAFolderSwappedAfterTheCheck(t *testing.T) {
	s, ts := newTestServer(t)
	t.Cleanup(func() { localOpenHook = nil })
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.Symlink(s.app.ConfigDir, probe); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	for i, c := range localChanges {
		// The link takes the place of the folder itself, or of one above it.
		for _, swap := range []string{"folder", "above"} {
			// Changes open more than one thing; the swap comes before each.
			for at := 1; at <= 3; at++ {
				// A protected folder made just now is not in the guard's
				// snapshot of identities yet.
				for _, fresh := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s at=%d fresh=%v", c.name, swap, at, fresh), func(t *testing.T) {
						top := t.TempDir()
						dir, aside := filepath.Join(top, "case", "box"), filepath.Join(top, "aside")
						fillChangeDir(t, dir, "")
						fillAside(t, aside)
						// The folder "box" of the config dir holds the same names.
						inside := filepath.Join(s.app.ConfigDir, fmt.Sprintf("p%d-%s-%d-%v", i, swap, at, fresh))
						protected := filepath.Join(inside, "box")
						if !fresh {
							fillChangeDir(t, protected, "SECRET-")
							resetGuard(s)
						}
						before, calls := "", 0
						var swapErr error
						from, to, real := filepath.Dir(dir), inside, filepath.Join(top, "case.old", "box")
						if swap == "folder" {
							from, to, real = dir, protected, dir+".old"
						}
						localOpenHook = func(string) {
							if calls++; calls != at {
								return
							}
							if fresh {
								s.pathGuard().protectsIdentity(mustStat(t, top)) // take the snapshot now
								fillChangeDir(t, protected, "SECRET-")
							}
							before = treeState(t, inside)
							if swapErr = os.Rename(from, from+".old"); swapErr == nil {
								swapErr = os.Symlink(to, from)
							}
						}
						code, msg := c.send(t, s, ts.URL, dir, aside)
						localOpenHook = nil
						if calls < at {
							t.Skip("the change opens fewer things")
						}
						if swapErr != nil && runtime.GOOS == "windows" {
							t.Skipf("Windows does not let go of a folder in use: %v", swapErr)
						}
						if swapErr != nil {
							t.Fatal(swapErr)
						}
						if after := treeState(t, inside); after != before {
							t.Fatalf("the protected folder changed:\n%s\nwas:\n%s", after, before)
						}
						_ = filepath.WalkDir(aside, func(p string, d fs.DirEntry, err error) error {
							if err != nil || !d.Type().IsRegular() {
								return err
							}
							if b, err := os.ReadFile(p); err != nil || strings.Contains(string(b), "SECRET-") {
								t.Errorf("%s holds protected content (%v)", p, err)
							}
							return nil
						})
						if code == http.StatusOK && msg == "" {
							// Everything the change uses in the folder was open
							// by then. It must have gone to the real one.
							c.done(t, real, aside)
						}
						if at == 1 && msg == "" {
							t.Fatalf("got %d, want a refusal", code)
						}
						if at == 1 && swap == "above" && !c.transfer && code != http.StatusForbidden {
							t.Fatalf("got %d %s, want 403", code, msg)
						}
					})
				}
			}
		}
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// resetGuard makes the next guard collect the protected identities anew.
func resetGuard(s *Server) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	s.guardIDs = nil
	s.guardAt = s.guardAt.Add(-guardTTL)
}

// The merge of a checked extraction goes into a folder that contains the config
// dir. A folder on the way that is a link into it is refused, whether the guard
// knows the protected folder already or not.
func TestTreeMergeRefusesALinkIntoTheConfigDir(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	members := t.TempDir()
	if err := os.MkdirAll(filepath.Join(members, "sub", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(members, "sub", "evil.txt"), []byte("evil"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := f.s.pathGuard()
	g.protectsIdentity(mustStat(t, members)) // take the snapshot now
	fresh := filepath.Join(f.cfg, "fresh")
	if err := os.Mkdir(fresh, 0o700); err != nil {
		t.Fatal(err)
	}
	from, err := os.OpenRoot(members)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	dest, err := os.OpenRoot(f.parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	link := filepath.Join(f.parent, "sub")
	for _, target := range []string{"keys", "fresh"} {
		// Relative, so that os.Root itself follows it.
		if err := os.Symlink(filepath.Join(filepath.Base(f.cfg), target), link); err != nil {
			t.Skipf("symlinks unsupported here: %v", err)
		}
		if err := core.CopyLocalTreeIn(from, dest, nil, g.entryCheck(false)); !errors.Is(err, errProtectedPath) {
			t.Fatalf("merge through a link to %s: %v, want errProtectedPath", target, err)
		}
		expectAbsent(t, filepath.Join(f.cfg, target, "evil.txt"), filepath.Join(f.cfg, target, "deep"))
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	if err := core.CopyLocalTreeIn(from, dest, nil, g.entryCheck(false)); err != nil {
		t.Fatalf("ordinary merge: %v", err)
	}
	wantFile(t, filepath.Join(link, "evil.txt"), "evil")
	f.expectIntact(t)
}

// A copy of a tree stops at a hard link to a protected file: the copy would be
// a new file that nothing protects.
func TestTreeCopyRefusesAHardLinkToAProtectedFile(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	if err := os.Link(f.sentinel, filepath.Join(f.work, "nested", "innocent.txt")); err != nil {
		t.Skipf("hard links unsupported here: %v", err)
	}
	dst := filepath.Join(f.parent, "copied")
	if err := f.s.copyLocal(f.work, dst); !errors.Is(err, errProtectedPath) {
		t.Fatalf("copy: %v, want errProtectedPath", err)
	}
	expectAbsent(t, filepath.Join(dst, "nested", "innocent.txt"))
}

// The Local side of a transfer with a server: an upload does not send a
// protected file its path was swapped for, and a download does not land in the
// config dir.
func TestServerTransfersCheckTheLocalSide(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	link := filepath.Join(f.parent, "swapped")
	if err := os.Symlink(f.cfg, link); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	src := filepath.Join(link, "keys", "sentinel_ed25519")
	for _, move := range []bool{false, true} {
		if err := f.s.transferLocalToServer(context.Background(), src, "web-01", "/tmp/x", false, move, nil); !errors.Is(err, errProtectedPath) {
			t.Fatalf("upload (move %v): %v, want errProtectedPath", move, err)
		}
	}
	access := localAccess{f.s}
	if root, err := access.OpenParent(filepath.Join(link, "keys", "new.txt")); !errors.Is(err, errProtectedPath) {
		t.Fatalf("OpenParent: %v %v, want errProtectedPath", root, err)
	}
	if root, err := access.OpenParent(filepath.Join(link, "made", "deep", "new.txt")); !errors.Is(err, errProtectedPath) {
		t.Fatalf("OpenParent of missing folders: %v %v, want errProtectedPath", root, err)
	}
	if root, err := access.OpenTree(filepath.Join(link, "made"), 0o700, true); !errors.Is(err, errProtectedPath) {
		t.Fatalf("OpenTree: %v %v, want errProtectedPath", root, err)
	}
	expectAbsent(t, filepath.Join(f.cfg, "made"))
	root, err := access.OpenParent(filepath.Join(f.work, "made", "deep", "new.txt"))
	if err != nil {
		t.Fatalf("OpenParent beside the config dir: %v", err)
	}
	_ = root.Close()
	if !mustStat(t, filepath.Join(f.work, "made", "deep")).IsDir() {
		t.Fatal("missing folders were not made")
	}
	f.expectIntact(t)
}

// A move to a server removes its source from the folder that was opened before
// the copy, not from what has that folder's name afterwards.
func TestMoveLocalSourceIgnoresAFolderSwappedDuringTheCopy(t *testing.T) {
	t.Parallel()
	for _, recursive := range []bool{false, true} {
		f := newTreeFixture(t)
		dir := filepath.Join(f.parent, "box")
		fillChangeDir(t, dir, "")
		protected := filepath.Join(f.cfg, "box")
		fillChangeDir(t, protected, "")
		before := treeState(t, protected)
		src := filepath.Join(dir, "item.txt")
		if recursive {
			src = filepath.Join(dir, "tree")
		}
		var swapErr error
		err := f.s.moveLocalSource(src, recursive, func() error {
			if swapErr = os.Rename(dir, dir+".old"); swapErr == nil {
				swapErr = os.Symlink(protected, dir)
			}
			return swapErr
		})
		if swapErr != nil && runtime.GOOS == "windows" {
			t.Skipf("Windows does not let go of a folder in use: %v", swapErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		if after := treeState(t, protected); after != before {
			t.Fatalf("the protected folder changed:\n%s\nwas:\n%s", after, before)
		}
		expectAbsent(t, filepath.Join(dir+".old", filepath.Base(src)))
	}
}

// chmod never follows a link, and works on a file nobody may read.
func TestLocalChmodActsOnTheEntryItself(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits on Windows")
	}
	s, _ := newTestServer(t)
	dir := t.TempDir()
	closed := filepath.Join(dir, "closed")
	if err := os.WriteFile(closed, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := s.chmodLocal(closed, "640"); err != nil {
		t.Fatal(err)
	}
	if got := mustStat(t, closed).Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %v, want 0640", got)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("closed", link); err != nil {
		t.Fatal(err)
	}
	if err := s.chmodLocal(link, "777"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("chmod of a link: %v, want a refusal", err)
	}
	if got := mustStat(t, closed).Mode().Perm(); got != 0o640 {
		t.Fatalf("the link's target changed to %v", got)
	}
}

// Errors keep naming the operation and the full path the operator gave.
func TestLocalChangeErrorsNameTheFullPath(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing", "x")
	for op, err := range map[string]error{
		"mkdir " + dir:      s.mkdirLocal(dir),
		"mkdir " + missing:  s.mkdirLocal(missing),
		"open " + missing:   s.createLocal(missing),
		"remove " + missing: s.removeLocal(missing, false),
		"rename " + missing: s.renameLocal(missing, filepath.Join(dir, "y")),
		"lstat " + missing:  s.chmodLocal(missing, "600"),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), op) {
			t.Errorf("error %v, want one that starts with %q", err, op)
		}
	}
	if err := s.removeLocal(missing, true); err != nil {
		t.Errorf("recursive delete of a missing path: %v", err)
	}
}
