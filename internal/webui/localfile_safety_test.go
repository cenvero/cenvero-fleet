// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// getLocal sends an authenticated GET and returns the status and body.
func getLocal(t *testing.T, s *Server, base, endpoint string, q url.Values) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequest(http.MethodGet, base+endpoint+"?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Fleet-Token", s.Token())
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", endpoint, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// localReadEndpoints are the requests that read a Local file's content.
var localReadEndpoints = []struct {
	endpoint string
	extra    url.Values
}{
	{"/api/read", nil},
	{"/api/download", nil},
	{"/api/checksum", nil},
	{"/api/preview", url.Values{"kind": {"text"}}},
}

func readQuery(p string, extra url.Values) url.Values {
	q := url.Values{"path": {p}}
	for k, v := range extra {
		q[k] = v
	}
	return q
}

// FND-0026: a hard link to a file inside the config dir that is not a
// protected root of its own (an agent key, a server record, the secret store)
// is the same file and must be refused like it, by every Local read and by
// CheckLocalPath.
func TestHardLinkToFileInsideConfigDirIsRefused(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	key := filepath.Join(s.app.ConfigDir, "keys", "agents", "web-01_ed25519")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := []byte("AGENT-PRIVATE-KEY-MATERIAL")
	if err := os.WriteFile(key, secret, 0o600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	link := filepath.Join(work, "notes.txt")
	if err := os.Link(key, link); err != nil {
		t.Skipf("hard links unsupported here: %v", err)
	}
	for _, ep := range localReadEndpoints {
		code, body := getLocal(t, s, ts.URL, ep.endpoint, readQuery(link, ep.extra))
		if code != http.StatusForbidden || strings.Contains(body, string(secret)) {
			t.Fatalf("%s of a hard link to a key in the config dir: %d %.120q, want 403", ep.endpoint, code, body)
		}
	}
	if code, body := postAPI(t, s, ts.URL, "/api/chmod", url.Values{"path": {link}, "mode": {"644"}}, ts.URL); code != http.StatusForbidden {
		t.Fatalf("chmod of a hard link to a key in the config dir: %d %s, want 403", code, body)
	}
	if code, body := postAPI(t, s, ts.URL, "/api/copy", url.Values{"srcPath": {link}, "dstPath": {filepath.Join(work, "copy.txt")}}, ts.URL); code != http.StatusForbidden {
		t.Fatalf("copy of a hard link to a key in the config dir: %d %s, want 403", code, body)
	}
	if err := CheckLocalPath(s.app, link, false); !isProtectedErr(err) {
		t.Fatalf("CheckLocalPath of a hard link to a key in the config dir: %v", err)
	}
	// An ordinary file beside it is still served.
	plain := filepath.Join(work, "plain.txt")
	if err := os.WriteFile(plain, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {plain}}); code != http.StatusOK {
		t.Fatalf("read of an ordinary file: %d %s", code, body)
	}
}

// FND-0028: while a server record cannot be read, the key paths of the
// readable records stay protected, and a guard that never had a complete list
// (a fresh process, CheckLocalPath) refuses everything instead of exposing the
// unreadable record's key.
func TestUnreadableServerRecordKeepsKeysProtected(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	keyDir := t.TempDir()
	key := filepath.Join(keyDir, "id_web01")
	if err := os.WriteFile(key, []byte("SERVER-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(keyDir, "notes.txt")
	if err := os.WriteFile(plain, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.app.SaveServer(core.ServerRecord{Name: "web-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect, KeyPath: key}); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(s.app.ConfigDir, "servers", "web-02.toml")
	if err := os.WriteFile(broken, []byte("name = [unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}

	// This server never read the records completely.
	if code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {key}}); code != http.StatusForbidden || strings.Contains(body, "SERVER-KEY") {
		t.Fatalf("read of a readable record's key while another record is broken: %d %s, want 403", code, body)
	}
	code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {plain}})
	if code != http.StatusForbidden || !strings.Contains(body, "server record") {
		t.Fatalf("read with no complete key list: %d %s, want a 403 naming the unreadable record", code, body)
	}
	if err := CheckLocalPath(s.app, plain, false); !errors.Is(err, errGuardUnavailable) {
		t.Fatalf("CheckLocalPath with an unreadable record: %v, want errGuardUnavailable", err)
	}

	// A server that read the records completely before one broke keeps
	// protecting the last known key paths and serves everything else.
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	key2 := filepath.Join(keyDir, "id_web03")
	if err := os.WriteFile(key2, []byte("SERVER-KEY-3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.app.SaveServer(core.ServerRecord{Name: "web-03", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect, KeyPath: key2}); err != nil {
		t.Fatal(err)
	}
	s.guardMu.Lock()
	s.guardAt = time.Time{}
	s.guardMu.Unlock()
	if err := s.pathGuard().check(plain); err != nil {
		t.Fatalf("complete record list: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.app.ConfigDir, "servers", "web-03.toml"), []byte("name = [unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.guardMu.Lock()
	s.guardAt = time.Time{}
	s.guardMu.Unlock()
	if code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {key2}}); code != http.StatusForbidden {
		t.Fatalf("read of a now-unreadable record's last known key: %d %s, want 403", code, body)
	}
	if code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {plain}}); code != http.StatusOK {
		t.Fatalf("read of an ordinary file after a complete list was loaded: %d %s, want 200", code, body)
	}
}

// FND-0032 (instance in protect.go): core opens a relative key name as
// ConfigDir/keys/<name>, so a name with ".." that lands outside the config dir
// is protected where core really reads it.
func TestRelativeKeyNameOutsideConfigDirIsProtected(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	outside := filepath.Join(filepath.Dir(s.app.ConfigDir), "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(outside, "id_old")
	if err := os.WriteFile(old, []byte("OLD-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.app.Config.Crypto.PreviousPrimaryKey = filepath.Join("..", "..", "outside", "id_old")
	if code, body := getLocal(t, s, ts.URL, "/api/read", url.Values{"path": {old}}); code != http.StatusForbidden {
		t.Fatalf("read of the previous key named relative to keys/: %d %s, want 403", code, body)
	}
}

// FND-0027 / FND-0023 / FND-0053 / FND-0014: the guard approves a path, and
// the path can be changed before it is opened. A final component swapped for
// a symlink, or a parent directory swapped for a link into the config dir,
// must not serve a protected file: the opened handle is checked itself.
// Not parallel: it sets localOpenHook.
func TestLocalReadsRefuseAPathSwappedAfterTheCheck(t *testing.T) {
	s, ts := newTestServer(t)
	keysDir := filepath.Join(s.app.ConfigDir, "keys")
	keyName := s.app.Config.Crypto.PrimaryKey
	secret, err := os.ReadFile(filepath.Join(keysDir, keyName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { localOpenHook = nil })
	work := t.TempDir()
	if err := os.Symlink(keysDir, filepath.Join(work, "probe")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	for i, ep := range localReadEndpoints {
		for _, swap := range []string{"parent", "final"} {
			dir := filepath.Join(work, fmt.Sprintf("%d-%s", i, swap), "d")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, keyName)
			if err := os.WriteFile(target, []byte("benign"), 0o600); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			localOpenHook = func(string) {
				once.Do(func() {
					if swap == "parent" {
						if err := os.Rename(dir, dir+".old"); err != nil {
							t.Error(err)
						}
						if err := os.Symlink(keysDir, dir); err != nil {
							t.Error(err)
						}
						return
					}
					if err := os.Remove(target); err != nil {
						t.Error(err)
					}
					if err := os.Symlink(filepath.Join(keysDir, keyName), target); err != nil {
						t.Error(err)
					}
				})
			}
			code, body := getLocal(t, s, ts.URL, ep.endpoint, readQuery(target, ep.extra))
			localOpenHook = nil
			if code == http.StatusOK || strings.Contains(body, string(secret[:16])) {
				t.Fatalf("%s after a %s swap into the config dir: %d %.160q, want a refusal", ep.endpoint, swap, code, body)
			}
			if swap == "parent" && code != http.StatusForbidden {
				t.Fatalf("%s after a parent swap into the config dir: %d %s, want 403", ep.endpoint, code, body)
			}
		}
	}
}

// FND-0037: a Local-to-Local copy of a folder into itself or one of its own
// subfolders (under any spelling) is refused instead of recursing forever.
func TestLocalCopyRefusesFolderIntoItself(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	work := t.TempDir()
	src := filepath.Join(work, "a")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dsts := []string{filepath.Join(src, "a"), filepath.Join(src, "sub", "a"), src}
	alias := filepath.Join(work, "alias")
	if err := os.Symlink(src, alias); err == nil {
		dsts = append(dsts, filepath.Join(alias, "a"))
	}
	for _, endpoint := range []string{"/api/copy", "/api/move"} {
		for _, dst := range dsts {
			code, body := postAPI(t, s, ts.URL, endpoint, url.Values{"srcPath": {src}, "dstPath": {dst}, "recursive": {"1"}}, ts.URL)
			if code != http.StatusBadRequest || !strings.Contains(body, "into itself") {
				t.Fatalf("%s %s -> %s: %d %s, want 400", endpoint, src, dst, code, body)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(src, "a")); err == nil {
		t.Fatal("a nested copy was created")
	}
	// A sibling is fine.
	_, body := postAPI(t, s, ts.URL, "/api/copy", url.Values{"srcPath": {src}, "dstPath": {filepath.Join(work, "b")}, "recursive": {"1"}}, ts.URL)
	if snap := waitTransfer(t, s, body); snap.Error != "" {
		t.Fatalf("copy to a sibling: %s", snap.Error)
	}
	if b, err := os.ReadFile(filepath.Join(work, "b", "f.txt")); err != nil || string(b) != "x" {
		t.Fatalf("sibling copy: %q %v", b, err)
	}
}

// FND-0038 (Local source): a move removes only what it copied unchanged.
// Files that changed or appeared while the copy ran stay, and the move says so.
func TestMoveLocalSourceKeepsWhatChangedDuringTheCopy(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "src")
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "a")
	write("sub/b.txt", "b")
	write("sub/c.log", "c")
	write("empty/keep-dir/x.txt", "x")
	err := (&Server{}).moveLocalSource(root, true, func() error {
		// The copy is running: the log grows and a new file appears.
		write("sub/c.log", "c and more")
		write("sub/new.txt", "new")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "kept") {
		t.Fatalf("move with changes during the copy: %v, want a kept-items error", err)
	}
	for _, gone := range []string{"a.txt", "sub/b.txt", "empty"} {
		if _, err := os.Lstat(filepath.Join(root, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should have been removed: %v", gone, err)
		}
	}
	for rel, want := range map[string]string{"sub/c.log": "c and more", "sub/new.txt": "new"} {
		if b, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(b) != want {
			t.Fatalf("%s should have been kept: %q %v", rel, b, err)
		}
	}

	// Nothing changed: the whole source goes.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	write("a.txt", "a")
	write("sub/b.txt", "b")
	if err := (&Server{}).moveLocalSource(root, true, func() error { return nil }); err != nil {
		t.Fatalf("unchanged move: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source folder left after an unchanged move: %v", err)
	}

	// A single file changed during the copy is kept; an unchanged one goes.
	write("one.txt", "1")
	file := filepath.Join(root, "one.txt")
	if err := (&Server{}).moveLocalSource(file, false, func() error { write("one.txt", "1 and more"); return nil }); err == nil {
		t.Fatal("changed single file was removed without an error")
	}
	if b, _ := os.ReadFile(file); string(b) != "1 and more" {
		t.Fatalf("changed single file: %q", b)
	}
	if err := (&Server{}).moveLocalSource(file, false, func() error { return nil }); err != nil {
		t.Fatalf("unchanged single file: %v", err)
	}
	if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unchanged single file left: %v", err)
	}
	// A failed copy removes nothing.
	write("two.txt", "2")
	if err := (&Server{}).moveLocalSource(filepath.Join(root, "two.txt"), false, func() error { return errors.New("boom") }); err == nil {
		t.Fatal("failed copy reported success")
	}
	if _, err := os.Lstat(filepath.Join(root, "two.txt")); err != nil {
		t.Fatalf("failed copy removed its source: %v", err)
	}
}

// fakeTree is an in-memory POSIX remote for move tests.
type fakeTree struct {
	mu      sync.Mutex
	entries map[string]proto.FileEntry // by absolute path
	deletes []string
}

func newFakeTree() *fakeTree { return &fakeTree{entries: map[string]proto.FileEntry{}} }

func (f *fakeTree) put(p string, dir bool, size int64, mod time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	typ := proto.FileEntryTypeRegular
	if dir {
		typ = proto.FileEntryTypeDirectory
	}
	f.entries[p] = proto.FileEntry{Name: filepath.Base(p), Path: p, IsDir: dir, Type: typ, Size: size, ModTime: mod}
}

func (f *fakeTree) ListRemoteDirHidden(_, dir string, _ bool) (proto.FileListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := proto.FileListResult{Path: dir}
	for p, e := range f.entries {
		if strings.HasPrefix(p, dir+"/") && !strings.Contains(p[len(dir)+1:], "/") {
			out.Entries = append(out.Entries, e)
		}
	}
	sort.Slice(out.Entries, func(i, j int) bool { return out.Entries[i].Name < out.Entries[j].Name })
	return out, nil
}

func (f *fakeTree) StatRemoteFile(_, p string) (proto.FileStatResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[p]
	if !ok {
		return proto.FileStatResult{}, os.ErrNotExist
	}
	return proto.FileStatResult{Entry: e}, nil
}

func (f *fakeTree) RemoteDelete(_, p string, recursive bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.entries[p]; !ok {
		return os.ErrNotExist
	}
	for q := range f.entries {
		if strings.HasPrefix(q, p+"/") {
			if !recursive {
				return fmt.Errorf("%s: directory not empty", p)
			}
			delete(f.entries, q)
		}
	}
	delete(f.entries, p)
	if recursive {
		p += " (recursive)"
	}
	f.deletes = append(f.deletes, p)
	return nil
}

func (f *fakeTree) has(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.entries[p]
	return ok
}

// FND-0038 (server source): a move from a server removes only the remote
// entries that are still what was there before the copy; an unchanged tree
// goes with one recursive delete.
func TestMoveRemoteTreeKeepsWhatChangedDuringTheCopy(t *testing.T) {
	t.Parallel()
	style := core.TargetPathStyleForServer(core.ServerRecord{Observed: core.ServerObservation{OS: "linux"}})
	mod := time.Unix(1_700_000_000, 0).UTC()
	tree := newFakeTree()
	tree.put("/src", true, 0, mod)
	tree.put("/src/a.txt", false, 1, mod)
	tree.put("/src/sub", true, 0, mod)
	tree.put("/src/sub/b.txt", false, 1, mod)
	tree.put("/src/sub/c.log", false, 1, mod)
	tree.put("/src/done", true, 0, mod)
	tree.put("/src/done/d.txt", false, 1, mod)
	s := &Server{tree: tree}

	err := s.moveRemoteTree("node", style, "/src", func() error {
		tree.put("/src/sub/c.log", false, 9, mod.Add(time.Minute)) // grew
		tree.put("/src/sub/new.txt", false, 3, mod)                // appeared
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "kept") {
		t.Fatalf("move with changes during the copy: %v, want a kept-items error", err)
	}
	for _, gone := range []string{"/src/a.txt", "/src/sub/b.txt", "/src/done/d.txt", "/src/done"} {
		if tree.has(gone) {
			t.Fatalf("%s should have been removed", gone)
		}
	}
	for _, kept := range []string{"/src", "/src/sub", "/src/sub/c.log", "/src/sub/new.txt"} {
		if !tree.has(kept) {
			t.Fatalf("%s should have been kept", kept)
		}
	}
	for _, d := range tree.deletes {
		if strings.HasSuffix(d, "(recursive)") {
			t.Fatalf("a changed tree was deleted recursively: %v", tree.deletes)
		}
	}

	// An unchanged tree goes in one recursive delete.
	clean := newFakeTree()
	clean.put("/src", true, 0, mod)
	clean.put("/src/a.txt", false, 1, mod)
	clean.put("/src/sub", true, 0, mod)
	clean.put("/src/sub/b.txt", false, 1, mod)
	s.tree = clean
	if err := s.moveRemoteTree("node", style, "/src", func() error { return nil }); err != nil {
		t.Fatalf("unchanged move: %v", err)
	}
	if len(clean.deletes) != 1 || clean.deletes[0] != "/src (recursive)" || clean.has("/src") {
		t.Fatalf("unchanged move deletes: %v", clean.deletes)
	}

	// A single file is removed only if it is still the version copied.
	one := newFakeTree()
	one.put("/f.txt", false, 5, mod)
	s.tree = one
	got := proto.FileEntry{Name: "f.txt", Type: proto.FileEntryTypeRegular, Size: 4, ModTime: mod}
	if err := s.removeRemoteFileIfUnchanged("node", "/f.txt", got); err == nil || !one.has("/f.txt") {
		t.Fatalf("changed single file: %v, present=%v", err, one.has("/f.txt"))
	}
	got.Size = 5
	if err := s.removeRemoteFileIfUnchanged("node", "/f.txt", got); err != nil || one.has("/f.txt") {
		t.Fatalf("unchanged single file: %v, present=%v", err, one.has("/f.txt"))
	}
}

// FND-0039: a transfer that outlives its request keeps the UI in use (a
// background console must not idle-stop under it), and stopping the server
// cancels it and waits for it.
func TestBackgroundTransfersCountAsUseAndStopWithTheServer(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	ready := make(chan struct{})
	go func() { served <- s.Serve(ctx, ln, func() { close(ready) }) }()
	<-ready // Serve has recorded its start time; backdate it below

	s.activity.last.Store(time.Now().Add(-time.Hour).UnixNano())
	if s.IdleFor() < 59*time.Minute {
		t.Fatalf("IdleFor before the transfer: %v", s.IdleFor())
	}
	var cleanedUp atomic.Bool
	started := make(chan struct{})
	if err := s.goBackground(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // the transfer stops at its next chunk
		cleanedUp.Store(true)
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	if idle := s.IdleFor(); idle != 0 {
		t.Fatalf("IdleFor while a transfer runs: %v, want 0", idle)
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Serve did not return")
	}
	if !cleanedUp.Load() {
		t.Fatal("Serve returned before the background transfer was cancelled and finished")
	}
	if idle := s.IdleFor(); idle > time.Minute {
		t.Fatalf("IdleFor after the transfer: %v", idle)
	}
	if err := s.goBackground(func(context.Context) {}); !errors.Is(err, errStopping) {
		t.Fatalf("background work after stop: %v, want errStopping", err)
	}
}

// Follow-up (U109): the compress endpoint passes an explicit overwrite
// request through; without it an existing archive name is refused.
func TestCompressOverwriteIsExplicit(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	params := func(overwrite string) url.Values {
		v := url.Values{"dir": {dir}, "name": {"a.txt"}, "archive": {"a.tar.gz"}, "format": {"tar.gz"}}
		if overwrite != "" {
			v.Set("overwrite", overwrite)
		}
		return v
	}
	if code, body := postAPI(t, s, ts.URL, "/api/compress", params(""), ts.URL); code != http.StatusOK {
		t.Fatalf("first compress: %d %s", code, body)
	}
	if code, body := postAPI(t, s, ts.URL, "/api/compress", params(""), ts.URL); code == http.StatusOK || !strings.Contains(body, "already exists") {
		t.Fatalf("compress over an existing archive without overwrite: %d %s, want a refusal", code, body)
	}
	if code, body := postAPI(t, s, ts.URL, "/api/compress", params("1"), ts.URL); code != http.StatusOK {
		t.Fatalf("compress with overwrite=1: %d %s", code, body)
	}
}
