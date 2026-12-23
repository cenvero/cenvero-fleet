// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
)

// treeFixture is a test server whose config dir sits in a private temp parent
// next to an ordinary working folder, reproducing the reviewer's setup (the
// Local pane pointed at $HOME, the parent of ~/.cenvero-fleet). Every path it
// creates lives under t.TempDir().
type treeFixture struct {
	s        *Server
	base     string // httptest URL
	cfg      string // the controller config dir
	parent   string // its parent directory
	work     string // an ordinary folder beside the config dir
	sentinel string // a secret inside the config dir
}

const sentinelSecret = "PRIVATE-KEY-MATERIAL"

func newTreeFixture(t *testing.T) *treeFixture {
	t.Helper()
	s, ts := newTestServer(t)
	f := &treeFixture{s: s, base: ts.URL, cfg: s.app.ConfigDir, parent: filepath.Dir(s.app.ConfigDir)}
	f.sentinel = filepath.Join(f.cfg, "keys", "sentinel_ed25519")
	if err := os.MkdirAll(filepath.Dir(f.sentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.sentinel, []byte(sentinelSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	f.work = filepath.Join(f.parent, "work")
	if err := os.MkdirAll(filepath.Join(f.work, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.work, "nested", "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.app.SaveServer(core.ServerRecord{Name: "web-01", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *treeFixture) post(t *testing.T, endpoint string, params url.Values) (int, string) {
	t.Helper()
	return postAPI(t, f.s, f.base, endpoint, params, f.base)
}

// expectRefused asserts a 403 carrying the guard's message.
func (f *treeFixture) expectRefused(t *testing.T, endpoint string, params url.Values) {
	t.Helper()
	code, body := f.post(t, endpoint, params)
	if code != http.StatusForbidden || !strings.Contains(body, "configuration directory") {
		t.Fatalf("POST %s %v: got %d %s, want 403 from the protected-path guard", endpoint, params, code, body)
	}
}

func (f *treeFixture) expectOK(t *testing.T, endpoint string, params url.Values) string {
	t.Helper()
	code, body := f.post(t, endpoint, params)
	if code != http.StatusOK {
		t.Fatalf("POST %s %v: got %d %s, want 200", endpoint, params, code, body)
	}
	return body
}

// expectIntact asserts the config dir and its secret were neither moved,
// deleted nor changed.
func (f *treeFixture) expectIntact(t *testing.T) {
	t.Helper()
	if b, err := os.ReadFile(f.sentinel); err != nil || string(b) != sentinelSecret {
		t.Fatalf("protected secret changed or gone: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg, "servers", "web-01.toml")); err != nil {
		t.Fatalf("server record gone: %v", err)
	}
}

func expectAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s was created", p)
		}
	}
}

// waitTransfer waits for a hub transfer started by /api/copy or /api/move.
func waitTransfer(t *testing.T, s *Server, body string) progressSnapshot {
	t.Helper()
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &started); err != nil || started.ID == "" {
		t.Fatalf("transfer response %q: %v", body, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := s.hub.snapshot(started.ID); ok && snap.Done {
			return snap
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("transfer %s did not finish", started.ID)
	return progressSnapshot{}
}

// writeTarGz writes a tar.gz whose regular-file members are files.
func writeTarGz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []io.Closer{tw, gz, out} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// Reviewer variant 1: archiving the config dir from its parent, then
// downloading the archive.
func TestCompressRefusesProtectedMembers(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	cfgName := filepath.Base(f.cfg)
	for _, format := range []string{"tar.gz", "zip", "tar"} {
		archive := "steal." + format
		f.expectRefused(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {cfgName}, "archive": {archive}, "format": {format}})
		// Every selected name is checked, not just the first.
		f.expectRefused(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {"work", cfgName}, "archive": {archive}, "format": {format}})
		expectAbsent(t, filepath.Join(f.parent, archive))
	}
	// The archive output itself may not land on a protected path.
	f.expectRefused(t, "/api/compress", url.Values{"dir": {filepath.Join(f.cfg, "keys")}, "name": {"x"}, "archive": {"a.zip"}, "format": {"zip"}})
	f.expectIntact(t)
}

// zip follows symlinks while archiving, so a symlink to the config dir inside a
// selected folder must not smuggle it into the archive.
func TestCompressZipRefusesSymlinkIntoProtectedTree(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	link := filepath.Join(f.work, "nested", "cfg-link")
	if err := os.Symlink(f.cfg, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	f.expectRefused(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {"work"}, "archive": {"w.zip"}, "format": {"zip"}})
	// A link to the parent (which contains the config dir) is refused too.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.parent, link); err != nil {
		t.Fatal(err)
	}
	f.expectRefused(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {"work"}, "archive": {"w.zip"}, "format": {"zip"}})
	expectAbsent(t, filepath.Join(f.parent, "w.zip"))
	f.expectIntact(t)
}

// Reviewer variants 2 and 3 plus rm/duplicate: whole-tree copy, move, rename,
// delete and duplicate of an ancestor of the config dir.
func TestTreeOperationsRefuseAncestorsOfProtectedRoots(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	out := t.TempDir()
	// A folder shaped like the config dir, to be merged over the parent.
	evil := filepath.Join(out, "evil")
	plantedSrc := filepath.Join(evil, filepath.Base(f.cfg), "keys", "planted.txt")
	if err := os.MkdirAll(filepath.Dir(plantedSrc), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plantedSrc, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, recursive := range []string{"1", ""} {
		f.expectRefused(t, "/api/copy", url.Values{"srcPath": {f.parent}, "dstPath": {filepath.Join(out, "copy")}, "recursive": {recursive}})
		f.expectRefused(t, "/api/move", url.Values{"srcPath": {f.parent}, "dstPath": {filepath.Join(out, "moved")}, "recursive": {recursive}})
		// Merging a tree into the parent could plant files in the config dir.
		f.expectRefused(t, "/api/copy", url.Values{"srcPath": {evil}, "dstPath": {f.parent}, "recursive": {recursive}})
		// Local → server upload of the parent, and server → local into it.
		f.expectRefused(t, "/api/copy", url.Values{"srcPath": {f.parent}, "dstServer": {"web-01"}, "dstPath": {"/srv/stolen"}, "recursive": {recursive}})
		f.expectRefused(t, "/api/move", url.Values{"srcPath": {f.parent}, "dstServer": {"web-01"}, "dstPath": {"/srv/stolen"}, "recursive": {recursive}})
		f.expectRefused(t, "/api/copy", url.Values{"srcServer": {"web-01"}, "srcPath": {"/srv/evil"}, "dstPath": {f.parent}, "recursive": {recursive}})
	}
	f.expectRefused(t, "/api/mv", url.Values{"from": {f.parent}, "name": {"renamed"}})
	f.expectRefused(t, "/api/mv", url.Values{"from": {f.parent}, "to": {filepath.Join(out, "renamed")}})
	// Renaming something ONTO the config dir's name.
	f.expectRefused(t, "/api/mv", url.Values{"from": {f.work}, "to": {f.cfg}})
	f.expectRefused(t, "/api/rm", url.Values{"path": {f.parent}, "recursive": {"true"}})
	f.expectRefused(t, "/api/rm", url.Values{"path": {f.parent}})
	f.expectRefused(t, "/api/duplicate", url.Values{"path": {f.parent}})

	expectAbsent(t, filepath.Join(out, "copy"), filepath.Join(out, "moved"), filepath.Join(out, "renamed"),
		filepath.Join(f.cfg, "keys", "planted.txt"), filepath.Join(filepath.Dir(f.parent), filepath.Base(f.parent)+" copy"))
	f.expectIntact(t)
}

// Reviewer variant 4: an archive in the config dir's parent must not be able
// to plant files inside it, whatever its format.
func TestExtractCannotPlantIntoProtectedRoot(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	member := filepath.Base(f.cfg) + "/keys/planted.txt"
	server := filepath.Base(f.cfg) + "/servers/evil.toml"
	tgz := filepath.Join(f.parent, "evil.tar.gz")
	writeTarGz(t, tgz, map[string]string{"harmless.txt": "x", member: "planted", server: "name = 'evil'"})
	zp := filepath.Join(f.parent, "evil.zip")
	writeZip(t, zp, map[string]string{"harmless.txt": "x", member: "planted"})
	for _, archive := range []string{tgz, zp} {
		f.expectRefused(t, "/api/extract", url.Values{"path": {archive}})
	}
	// Nothing at all is merged when any member is refused.
	expectAbsent(t, filepath.Join(f.cfg, "keys", "planted.txt"), filepath.Join(f.cfg, "servers", "evil.toml"), filepath.Join(f.parent, "harmless.txt"))
	expectNoStaging(t, f.cfg)
	f.expectIntact(t)
}

func expectNoStaging(t *testing.T, cfg string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(cfg, "tmp", "webui-extract-*"))
	if len(left) != 0 {
		t.Fatalf("staging directories left behind: %v", left)
	}
}

// Reviewer variant 5: key and known-hosts files configured OUTSIDE the config
// dir are protected exactly like it, and single-entry creates check the joined
// dir/name path rather than only the directory.
func TestKeyAndKnownHostsOutsideConfigDirAreProtected(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	sshDir := filepath.Join(f.parent, "ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(sshDir, "id_fleet")
	if err := os.WriteFile(key, []byte(sentinelSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte("Host *"), 0o600); err != nil {
		t.Fatal(err)
	}
	khDir := filepath.Join(f.parent, "hosts")
	if err := os.MkdirAll(khDir, 0o700); err != nil {
		t.Fatal(err)
	}
	kh := filepath.Join(khDir, "fleet_known_hosts") // does not exist yet
	if err := f.s.app.SaveServer(core.ServerRecord{Name: "web-02", Address: "127.0.0.1", Port: 1, Mode: transport.ModeDirect, KeyPath: key}); err != nil {
		t.Fatal(err)
	}
	f.s.app.Config.Crypto.KnownHostsPath = kh // before the first guarded request

	get := func(endpoint string, q url.Values) int {
		t.Helper()
		q.Set("t", f.s.Token())
		res, err := tokenGet(f.base + endpoint + "?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	for _, ep := range []string{"/api/read", "/api/download", "/api/checksum"} {
		if code := get(ep, url.Values{"path": {key}}); code != http.StatusForbidden {
			t.Fatalf("GET %s of the server key: %d, want 403", ep, code)
		}
	}
	if code := get("/api/preview", url.Values{"path": {key}, "kind": {"text"}}); code != http.StatusForbidden {
		t.Fatalf("preview of the server key: %d, want 403", code)
	}
	// The folder holding the key can still be browsed; only the key is off-limits.
	if code := get("/api/list", url.Values{"path": {sshDir}}); code != http.StatusOK {
		t.Fatalf("list of the key's folder: %d, want 200", code)
	}
	if code := get("/api/read", url.Values{"path": {filepath.Join(sshDir, "config")}}); code != http.StatusOK {
		t.Fatalf("read of a neighbouring file: %d, want 200", code)
	}

	f.expectRefused(t, "/api/copy", url.Values{"srcPath": {key}, "dstPath": {filepath.Join(f.work, "stolen")}})
	f.expectRefused(t, "/api/copy", url.Values{"srcPath": {sshDir}, "dstPath": {filepath.Join(f.work, "ssh-copy")}, "recursive": {"1"}})
	f.expectRefused(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {"ssh"}, "archive": {"ssh.tar.gz"}, "format": {"tar.gz"}})
	f.expectRefused(t, "/api/rm", url.Values{"path": {sshDir}, "recursive": {"true"}})
	f.expectRefused(t, "/api/mv", url.Values{"from": {key}, "name": {"id_other"}})
	f.expectRefused(t, "/api/copy", url.Values{"srcServer": {"web-01"}, "srcPath": {"/srv/id_fleet"}, "dstPath": {sshDir}})
	// Known-hosts: planting it through any create path is refused, including
	// the name-only endpoints that used to check only `dir`.
	f.expectRefused(t, "/api/touch", url.Values{"dir": {khDir}, "name": {filepath.Base(kh)}})
	f.expectRefused(t, "/api/mkdir", url.Values{"dir": {khDir}, "name": {filepath.Base(kh)}})
	f.expectRefused(t, "/api/upload", url.Values{"dir": {khDir}, "name": {filepath.Base(kh)}})
	f.expectRefused(t, "/api/write", url.Values{"path": {kh}})
	f.expectRefused(t, "/api/mv", url.Values{"from": {filepath.Join(sshDir, "config")}, "to": {kh}})
	f.expectRefused(t, "/api/mkdir", url.Values{"dir": {f.parent}, "name": {filepath.Base(f.cfg)}})
	expectAbsent(t, kh, filepath.Join(f.work, "stolen"), filepath.Join(f.work, "ssh-copy"), filepath.Join(f.parent, "ssh.tar.gz"))
	if b, err := os.ReadFile(key); err != nil || string(b) != sentinelSecret {
		t.Fatalf("server key changed: %q %v", b, err)
	}

	// A hard link to the key is the same file: refused by identity even though
	// no string comparison could tell.
	hard := filepath.Join(f.work, "innocent.txt")
	if err := os.Link(key, hard); err != nil {
		t.Skipf("hard links unsupported here, the hard-link checks did not run: %v", err)
	}
	for _, ep := range localReadEndpoints {
		if code := get(ep.endpoint, readQuery(hard, ep.extra)); code != http.StatusForbidden {
			t.Fatalf("%s of a hard link to the key: %d, want 403", ep.endpoint, code)
		}
	}
	f.expectRefused(t, "/api/copy", url.Values{"srcPath": {hard}, "dstPath": {filepath.Join(f.work, "stolen")}})
	f.expectRefused(t, "/api/chmod", url.Values{"path": {hard}, "mode": {"644"}})
	expectAbsent(t, filepath.Join(f.work, "stolen"))
}

// Ordinary work right next to the config dir keeps working: archiving,
// extracting, copying, renaming and deleting sibling folders.
func TestTreeOperationsBesideConfigDirStillWork(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	formats := []string{"tar.gz", "zip"}
	for _, tool := range []string{"tar", "zip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed: %v", tool, err)
		}
	}
	for _, format := range formats {
		f.expectOK(t, "/api/compress", url.Values{"dir": {f.parent}, "name": {"work"}, "archive": {"work." + format}, "format": {format}})
		if _, err := os.Stat(filepath.Join(f.parent, "work."+format)); err != nil {
			t.Fatalf("%s archive not created: %v", format, err)
		}
	}
	// Extracting straight into the parent works (via the private staging path)
	// and lands exactly where a direct extraction would.
	tgz := filepath.Join(f.parent, "fresh.tar.gz")
	writeTarGz(t, tgz, map[string]string{"fresh/a.txt": "alpha", "top.txt": "top"})
	f.expectOK(t, "/api/extract", url.Values{"path": {tgz}})
	zp := filepath.Join(f.parent, "fresh.zip")
	writeZip(t, zp, map[string]string{"zipped/b.txt": "beta"})
	f.expectOK(t, "/api/extract", url.Values{"path": {zp}})
	for p, want := range map[string]string{"fresh/a.txt": "alpha", "top.txt": "top", "zipped/b.txt": "beta"} {
		if b, err := os.ReadFile(filepath.Join(f.parent, p)); err != nil || string(b) != want {
			t.Fatalf("extracted %s = %q %v", p, b, err)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(f.parent, ".fleet-extract-*"))
	if len(matches) != 0 {
		t.Fatalf("staged archive copy leaked into the destination: %v", matches)
	}
	expectNoStaging(t, f.cfg)

	snap := waitTransfer(t, f.s, f.expectOK(t, "/api/copy", url.Values{"srcPath": {f.work}, "dstPath": {filepath.Join(f.parent, "work-copy")}, "recursive": {"1"}}))
	if snap.Error != "" {
		t.Fatalf("copy failed: %s", snap.Error)
	}
	if b, err := os.ReadFile(filepath.Join(f.parent, "work-copy", "nested", "note.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("copied file = %q %v", b, err)
	}
	f.expectOK(t, "/api/mv", url.Values{"from": {filepath.Join(f.parent, "work-copy")}, "name": {"work-renamed"}})
	f.expectOK(t, "/api/duplicate", url.Values{"path": {filepath.Join(f.parent, "work-renamed")}})
	f.expectOK(t, "/api/rm", url.Values{"path": {filepath.Join(f.parent, "work-renamed")}, "recursive": {"true"}})
	f.expectOK(t, "/api/mkdir", url.Values{"dir": {f.parent}, "name": {"new-folder"}})
	f.expectOK(t, "/api/touch", url.Values{"dir": {f.parent}, "name": {"new.txt"}})
	f.expectOK(t, "/api/upload", url.Values{"dir": {f.parent}, "name": {"uploaded.txt"}})
	f.expectIntact(t)
}

func TestLocalGuardTreeSemantics(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := filepath.Join(root, "home", ".fleet")
	if err := os.MkdirAll(filepath.Join(cfg, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(root, "ssh")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(keyDir, "id")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "later", "known_hosts") // neither exists yet
	g := newLocalGuard(cfg, key, missing)

	cases := []struct {
		path      string
		check     error
		checkTree error
	}{
		{cfg, errProtectedPath, errProtectedPath},
		{filepath.Join(cfg, "keys", "new"), errProtectedPath, errProtectedPath},
		{filepath.Join(root, "home"), nil, errContainsProtected},
		{root, nil, errContainsProtected},
		{filepath.Join(root, "home", "other"), nil, nil},
		{cfg + "-sibling", nil, nil},
		{key, errProtectedPath, errProtectedPath},
		{keyDir, nil, errContainsProtected},
		{filepath.Join(keyDir, "id.pub"), nil, nil},
		{missing, errProtectedPath, errProtectedPath},
		{filepath.Join(root, "later"), nil, errContainsProtected},
		{filepath.Join(root, "later2"), nil, nil},
	}
	for _, c := range cases {
		if err := g.check(c.path); !errors.Is(err, c.check) && (err != nil || c.check != nil) {
			t.Fatalf("check(%q) = %v, want %v", c.path, err, c.check)
		}
		if err := g.checkTree(c.path); !errors.Is(err, c.checkTree) && (err != nil || c.checkTree != nil) {
			t.Fatalf("checkTree(%q) = %v, want %v", c.path, err, c.checkTree)
		}
	}

	// Symlinks are judged by where they lead: a link to an ancestor of a
	// protected root contains it, a link into one is inside it.
	other := t.TempDir()
	up := filepath.Join(other, "up")
	in := filepath.Join(other, "in")
	if err := os.Symlink(filepath.Join(root, "home"), up); err == nil {
		if err := os.Symlink(filepath.Join(cfg, "keys"), in); err != nil {
			t.Fatal(err)
		}
		if err := g.checkTree(up); !errors.Is(err, errContainsProtected) {
			t.Fatalf("checkTree(link to ancestor) = %v", err)
		}
		if err := g.check(filepath.Join(up, ".fleet", "keys", "id")); !errors.Is(err, errProtectedPath) {
			t.Fatalf("check(through link to ancestor) = %v", err)
		}
		if err := g.check(filepath.Join(in, "new")); !errors.Is(err, errProtectedPath) {
			t.Fatalf("check(through link into root) = %v", err)
		}
	}
}

// spellingFold is how the test filesystem below compares names: without case,
// and with "é" composed or decomposed.
func spellingFold(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "e\u0301", "\u00e9")
}

// foldingStat is os.Stat on a filesystem that treats names equal under
// spellingFold as the same entry (macOS, Linux case-folding directories),
// played on top of a byte-exact one: beneath root every component is looked up
// in its directory by its folded name.
func foldingStat(root string) func(string) (os.FileInfo, error) {
	return func(p string) (os.FileInfo, error) {
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return os.Stat(p)
		}
		cur := root
		for _, name := range strings.Split(rel, string(filepath.Separator)) {
			entries, err := os.ReadDir(cur)
			if err != nil {
				return nil, err
			}
			found := ""
			for _, e := range entries {
				if spellingFold(e.Name()) == spellingFold(name) {
					found = e.Name()
				}
			}
			if found == "" {
				return nil, &os.PathError{Op: "stat", Path: p, Err: os.ErrNotExist}
			}
			cur = filepath.Join(cur, found)
		}
		return os.Stat(cur)
	}
}

// FND-0653: on filesystems that treat differently-spelled names as the same
// entry (macOS: Unicode NFC vs NFD, case-insensitive volumes), every spelling
// is refused by identity. The filesystem is played by foldingStat, so this runs
// on byte-exact ones (CI) too; where the real one folds, it is tried as well.
func TestLocalGuardEquivalentSpellings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	nfc := filepath.Join(root, "caf\u00e9", ".Fleet")
	if err := os.MkdirAll(filepath.Join(nfc, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	variants := map[string]string{
		"nfd":   filepath.Join(root, "cafe\u0301", ".Fleet"),
		"upper": filepath.Join(root, "CAF\u00c9", ".FLEET"),
	}
	guards := map[string]localGuard{"folding": newLocalGuardStat(foldingStat(root), nfc)}
	// The guard must not lean on the string folding it does on macOS and
	// Windows: identities have to catch these on their own.
	folding := guards["folding"]
	folding.fold = false
	guards["folding"] = folding
	for name, v := range variants {
		if _, err := os.Stat(v); err == nil {
			guards["real "+name] = newLocalGuard(nfc)
		}
	}
	for gname, g := range guards {
		for name, v := range variants {
			if strings.HasPrefix(gname, "real ") && gname != "real "+name {
				continue
			}
			if err := g.check(filepath.Join(v, "keys", "x")); !errors.Is(err, errProtectedPath) {
				t.Fatalf("%s guard, %s spelling inside the root: %v", gname, name, err)
			}
			if err := g.checkTree(filepath.Dir(v)); !errors.Is(err, errContainsProtected) {
				t.Fatalf("%s guard, %s spelling of the parent: %v", gname, name, err)
			}
		}
		if err := g.check(filepath.Join(root, "other")); err != nil {
			t.Fatalf("%s guard, an unrelated name: %v", gname, err)
		}
	}
}

// FND-0031: a protected path that does not exist yet has no identity, so
// another spelling of it must be refused by name: created now, it would be the
// controller's file later on a filesystem that folds names.
func TestLocalGuardMissingRootSpellings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	missing := filepath.Join(root, "Donn\u00e9es", "known_hosts")
	g := newLocalGuard(missing)
	for _, p := range []string{
		filepath.Join(root, "Donne\u0301es", "known_hosts"),
		filepath.Join(root, "DONN\u00c9ES", "KNOWN_HOSTS"),
		filepath.Join(root, "donn\u00e9es", "\u212anown_ho\u017fts"),
		filepath.Join(root, "Donn\u00e9es", "Known_Hosts", "x"),
	} {
		if err := g.check(p); !errors.Is(err, errProtectedPath) {
			t.Fatalf("check(%q) = %v, want errProtectedPath", p, err)
		}
	}
	if err := g.checkTree(filepath.Join(root, "Donne\u0301es")); !errors.Is(err, errContainsProtected) {
		t.Fatalf("checkTree of the missing parent's other spelling: %v", err)
	}
	for _, p := range []string{
		filepath.Join(root, "Donne\u0301es"),
		filepath.Join(root, "Donn\u00e9es", "known_hosts2"),
		filepath.Join(root, "Donnees", "known_hosts"),
	} {
		if err := g.check(p); err != nil {
			t.Fatalf("check(%q) = %v, want nil", p, err)
		}
	}

	// A name that exists while the protected one does not is another entry.
	if _, err := os.Stat(filepath.Join(root, "donn\u00e9es")); err == nil {
		t.Fatal("unexpected entry")
	}
	other := filepath.Join(root, "donn\u00e9es")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Dir(missing))
	if folds := err == nil; folds {
		if err := g.check(filepath.Join(other, "known_hosts")); !errors.Is(err, errProtectedPath) {
			t.Fatalf("the created parent under another spelling: %v", err)
		}
	} else if err := g.check(filepath.Join(other, "known_hosts")); err != nil {
		t.Fatalf("a different existing folder is refused: %v", err)
	}
}

// FND-0029: a link whose target does not exist yet is judged by that target,
// since writing through it would create it.
func TestLocalGuardFollowsDanglingLinks(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	link := func(name, target string) string {
		t.Helper()
		p := filepath.Join(f.work, name)
		if err := os.Symlink(target, p); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		return p
	}
	evil := filepath.Join(f.cfg, "servers", "evil.toml")
	g := f.s.pathGuard()
	abs := link("abs.tar", evil)
	rel := link("rel.tar", filepath.Join("..", filepath.Base(f.cfg), "servers", "evil.toml"))
	chained := link("chained.tar", "abs.tar")
	// ".." after a link goes up from where the link leads.
	link("keys", filepath.Join(f.cfg, "keys"))
	up := link("up.tar", "keys/../evil.toml")
	for _, p := range []string{abs, rel, chained, up, filepath.Join(abs, "x")} {
		if err := g.check(p); !errors.Is(err, errProtectedPath) {
			t.Fatalf("check(%q) = %v, want errProtectedPath", p, err)
		}
	}
	link("loop-a", "loop-b")
	loop := link("loop-b", "loop-a")
	plain := link("plain", filepath.Join(f.work, "later.txt"))
	for _, p := range []string{loop, plain} {
		if err := g.check(p); err != nil {
			t.Fatalf("check(%q) = %v, want nil", p, err)
		}
	}
	f.expectRefused(t, "/api/compress", url.Values{"dir": {f.work}, "name": {"nested"}, "archive": {"abs.tar"}, "format": {"tar"}})
	expectAbsent(t, evil)
}

// FND-0030: the guard looks at every ancestor, however deep the missing part
// of the path is, and refuses a path too long to check.
func TestLocalGuardDeepPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	if err := os.Mkdir(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	// "alias" stands for a bind mount of root: the same directory under a
	// name only its identity gives away.
	alias := filepath.Join(filepath.Dir(root), "alias")
	stat := func(p string) (os.FileInfo, error) {
		if rest, ok := strings.CutPrefix(p, alias); ok {
			p = root + rest
		}
		return os.Stat(p)
	}
	g := newLocalGuardStat(stat, cfg)
	sep := string(filepath.Separator)
	deep := strings.Repeat(sep+"a", 700)
	if err := g.check(filepath.Join(alias, "cfg") + deep); !errors.Is(err, errProtectedPath) {
		t.Fatalf("700 missing levels below a protected directory: %v, want errProtectedPath", err)
	}
	if err := g.check(filepath.Join(alias, "other") + deep); err != nil {
		t.Fatalf("700 missing levels elsewhere: %v", err)
	}
	for _, p := range []string{root + strings.Repeat(sep+"a", maxGuardComponents+1), root + sep + strings.Repeat("a", maxGuardPathBytes)} {
		if err := g.check(p); !errors.Is(err, errPathTooLong) || !isProtectedErr(err) {
			t.Fatalf("check of a %d-byte path: %v, want errPathTooLong", len(p), err)
		}
		if err := g.checkTree(p); !errors.Is(err, errPathTooLong) {
			t.Fatalf("checkTree of a %d-byte path: %v, want errPathTooLong", len(p), err)
		}
	}
}

// FND-0033: the mode of a directory above a protected location decides who can
// reach or replace it, so chmod refuses those like the other tree operations.
func TestChmodRefusesAncestorsOfProtectedRoots(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	before, err := os.Stat(f.parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"000", "777"} {
		f.expectRefused(t, "/api/chmod", url.Values{"path": {f.parent}, "mode": {mode}})
	}
	if after, err := os.Stat(f.parent); err != nil || after.Mode() != before.Mode() {
		t.Fatalf("mode of the config dir's parent: %v (%v), want %v", after.Mode(), err, before.Mode())
	}
	if runtime.GOOS == "windows" {
		return
	}
	f.expectOK(t, "/api/chmod", url.Values{"path": {f.work}, "mode": {"700"}})
	if info, err := os.Stat(f.work); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("chmod of a sibling folder: %v %v", info, err)
	}
}

// FND-0034: a controller running from a custom config dir still protects the
// default one: its .active-config locator decides which controller later
// commands load, and a former config dir still holds keys.
func TestDefaultConfigDirsAreProtectedFromACustomOne(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	native := core.DefaultConfigDir("")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory: %v", err)
	}
	if native == f.cfg {
		t.Fatal("the fixture uses the default config dir")
	}
	for _, p := range []string{
		filepath.Join(native, ".active-config"), filepath.Join(native, "keys", "id_ed25519"),
		filepath.Join(home, ".cenvero-fleet", "config.toml"),
	} {
		f.expectRefused(t, "/api/write", url.Values{"path": {p}})
		if err := CheckLocalPath(f.s.app, p, false); !errors.Is(err, errProtectedPath) {
			t.Fatalf("CheckLocalPath(%s) = %v, want errProtectedPath", p, err)
		}
	}
}

// extractAudit returns the file.extract entries of the audit log.
func extractAudit(t *testing.T, s *Server) (out []logs.AuditEntry) {
	t.Helper()
	entries, err := s.app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "file.extract") {
			out = append(out, e)
		}
	}
	return out
}

// The CLI refuses a scoped token the whole home folder with a reason of its
// own, so CheckLocalPath leaves that one to it; the web UI itself, and every
// other path to a default config dir, stay refused here.
func TestCheckLocalPathLeavesTheHomeTreeToTheCLI(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	if err := CheckLocalPath(s.app, home, true); err != nil {
		t.Fatalf("CheckLocalPath of the home tree: %v", err)
	}
	if err := s.pathGuard().checkTree(home); !errors.Is(err, errContainsProtected) {
		t.Fatalf("the web UI's guard on the home tree: %v, want errContainsProtected", err)
	}
	legacy := filepath.Join(home, ".cenvero-fleet")
	for _, tree := range []bool{false, true} {
		if err := CheckLocalPath(s.app, legacy, tree); !errors.Is(err, errProtectedPath) {
			t.Fatalf("CheckLocalPath of the legacy config dir (tree %v): %v", tree, err)
		}
	}
	// This controller's own config dir is refused whatever contains it.
	if err := CheckLocalPath(s.app, filepath.VolumeName(home)+string(filepath.Separator), true); !errors.Is(err, errContainsProtected) {
		t.Fatalf("CheckLocalPath of the file system root: %v", err)
	}
}

// FND-0036: an extraction next to the config dir is recorded once, under the
// archive's real path and never the private copy's, and one that fails is
// recorded as failed.
func TestGuardedExtractionAudit(t *testing.T) {
	t.Parallel()
	f := newTreeFixture(t)
	good := filepath.Join(f.parent, "good.tar.gz")
	writeTarGz(t, good, map[string]string{"fine.txt": "x"})
	f.expectOK(t, "/api/extract", url.Values{"path": {good}})
	got := extractAudit(t, f.s)
	if len(got) != 1 || got[0].Action != "file.extract" || !strings.Contains(got[0].Details, good) {
		t.Fatalf("audit of a guarded extraction: %+v, want one entry naming %s", got, good)
	}

	// The merge stops at a member whose place is taken by a folder.
	if err := os.MkdirAll(filepath.Join(f.parent, "taken", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(f.parent, "bad.tar.gz")
	writeTarGz(t, bad, map[string]string{"taken": "x"})
	if code, body := f.post(t, "/api/extract", url.Values{"path": {bad}}); code == http.StatusOK {
		t.Fatalf("extraction over a folder: %d %s, want an error", code, body)
	}
	// So does a plain extraction (no protected location in the folder).
	plain := filepath.Join(f.work, "broken.tar.gz")
	if err := os.WriteFile(plain, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := f.post(t, "/api/extract", url.Values{"path": {plain}}); code == http.StatusOK {
		t.Fatalf("extraction of a broken archive: %d %s, want an error", code, body)
	}
	got = extractAudit(t, f.s)
	if len(got) != 3 || got[1].Action != "file.extract.failed" || !strings.Contains(got[1].Details, bad) ||
		got[2].Action != "file.extract.failed" || !strings.Contains(got[2].Details, plain) {
		t.Fatalf("audit after two failed extractions: %+v", got)
	}
	for _, e := range got {
		if strings.Contains(e.Details, "webui-extract-") || strings.Contains(e.Details, ".fleet-extract-") {
			t.Fatalf("the private copy's path was recorded: %+v", e)
		}
	}
	expectNoStaging(t, f.cfg)
}
