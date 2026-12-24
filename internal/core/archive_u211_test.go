// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// newArchiveTestApp opens a real controller in a temp config dir, so calls
// that write an audit entry have a log to write to.
func newArchiveTestApp(t *testing.T) *App {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func auditHas(t *testing.T, app *App, action, detail string) bool {
	t.Helper()
	entries, err := app.AuditLog.ReadAll()
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, e := range entries {
		if e.Action == action && strings.Contains(e.Details, detail) {
			return true
		}
	}
	return false
}

// writeTarBytes builds an uncompressed tar from headers; a regular member's
// body is its name.
func writeTarBytes(t *testing.T, path string, headers []*tar.Header) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range headers {
		body := []byte(h.Name)
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// FND-0380: git archive and GitHub source tarballs start with a pax global
// header. It carries no file, so it is skipped, not refused. GNU tar names its
// global headers with an absolute path, which must not trip the escape check.
func TestExtractArchiveSkipsPaxGlobalHeaders(t *testing.T) {
	app := newArchiveTestApp(t)
	for _, globalName := range []string{"pax_global_header", "/tmp/GlobalHead.123.1"} {
		dir := t.TempDir()
		archivePath := filepath.Join(dir, "src.tar")
		writeTarBytes(t, archivePath, []*tar.Header{
			{Typeflag: tar.TypeXGlobalHeader, Name: globalName, PAXRecords: map[string]string{"comment": "0123456789abcdef"}},
			{Typeflag: tar.TypeDir, Name: "proj/", Mode: 0o755},
			{Typeflag: tar.TypeReg, Name: "proj/README", Mode: 0o644},
		})
		if err := app.ExtractArchive("", archivePath); err != nil {
			t.Fatalf("global header %q: ExtractArchive: %v", globalName, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "proj", "README")); err != nil || string(got) != "proj/README" {
			t.Fatalf("global header %q: README = %q, %v", globalName, got, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, globalName)); err == nil && !filepath.IsAbs(globalName) {
			t.Fatalf("the global header %q was extracted as a file", globalName)
		}
	}
}

// FND-0383: the special bits are applied, not silently dropped.
func TestChmodPathLocalAppliesSpecialBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no setuid/sticky bits on Windows")
	}
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "tool")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.ChmodPath("", file, "4755"); err != nil {
		t.Fatalf("ChmodPath 4755: %v", err)
	}
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSetuid == 0 || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode after chmod 4755 = %v, want setuid and 0755", info.Mode())
	}
	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := app.ChmodPath("", shared, " 1777 "); err != nil {
		t.Fatalf("ChmodPath 1777: %v", err)
	}
	if info, err = os.Lstat(shared); err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSticky == 0 || info.Mode().Perm() != 0o777 {
		t.Fatalf("mode after chmod 1777 = %v, want sticky and 0777", info.Mode())
	}
	if !auditHas(t, app, "file.chmod", file) {
		t.Fatal("local chmod wrote no audit entry")
	}
	for _, bad := range []string{"", "8", "17777", "-755", "u+x"} {
		if err := app.ChmodPath("", file, bad); err == nil {
			t.Fatalf("ChmodPath accepted mode %q", bad)
		}
	}
}

// FND-0632: chmod on a symlink is refused instead of changing the target.
func TestChmodPathLocalRefusesSymlink(t *testing.T) {
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "secret")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := app.ChmodPath("", link, "777"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("chmod on a symlink = %v, want a symlink refusal", err)
	}
	if info, _ := os.Stat(target); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("chmod through the link changed the target to %v", info.Mode())
	}
}

// FND-0378: remote chmod refuses a symlink (it would change the link's
// target), puts the path after "--", and is audited.
func TestChmodPathRemoteRefusesSymlinkAndAudits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote chmod runs chmod(1)")
	}
	if _, err := exec.LookPath("chmod"); err != nil {
		t.Skip("chmod not available")
	}
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	dir := t.TempDir()
	target := filepath.Join(dir, "secret")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := rig.app.ChmodPath("loopback", link, "777"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("remote chmod on a symlink = %v, want a symlink refusal", err)
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o600 {
		t.Fatalf("remote chmod through the link changed the target to %v", info.Mode())
	}

	dashed := filepath.Join(dir, "-rf")
	if err := os.WriteFile(dashed, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.app.ChmodPath("loopback", dashed, " 0640 "); err != nil {
		t.Fatalf("remote chmod: %v", err)
	}
	if info, _ := os.Stat(dashed); info.Mode().Perm() != 0o640 {
		t.Fatalf("remote chmod set %v, want 0640", info.Mode())
	}
	if !auditHas(t, rig.app, "file.chmod", dashed) {
		t.Fatal("remote chmod wrote no audit entry")
	}
}

// FND-0378: a link that takes the target's place after it was checked is not
// followed.
func TestChmodPathRemoteRefusesALinkSwappedInAfterTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod is refused for Windows nodes")
	}
	rig := quietRig(t)
	dir := t.TempDir()
	secret, file := filepath.Join(dir, "secret"), filepath.Join(dir, "file")
	for _, path := range []string{secret, file} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rig.fileMgr.FileManager = &hookedFileManager{FileManager: agent.NewFileManager(), chmod: func(proto.FileChmodPayload) {
		_ = os.Remove(file)
		if err := os.Symlink("secret", file); err != nil {
			t.Error(err)
		}
	}}
	if err := rig.app.ChmodPath("loopback", file, "777"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("chmod of a file swapped for a link = %v, want a refusal", err)
	}
	if info, err := os.Stat(secret); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the link's target now has mode %v, %v", info.Mode(), err)
	}
	if auditHas(t, rig.app, "file.chmod", file) {
		t.Fatal("a refused chmod is audited as done")
	}
}

// An agent from before file.chmod still gets chmod(1).
func TestChmodPathOnAnAgentWithoutFileChmod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote chmod runs chmod(1)")
	}
	rig := quietRig(t)
	rig.fileMgr.FileManager = legacyFileManager{agent.NewFileManager()}
	file := filepath.Join(t.TempDir(), "-rf")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.app.ChmodPath("loopback", file, "2750"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("mode = %v, %v; want 0750", info.Mode(), err)
	}
	if !auditHas(t, rig.app, "file.chmod", file) {
		t.Fatal("no audit entry")
	}
}

// FND-0379: tar.xz extraction is held to the same member and byte budgets as
// the other formats, and nothing reaches the destination when it is exceeded.
func TestExtractTarXZHonoursExtractionBudgets(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz not available")
	}
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	files := map[string]string{
		"a.txt": strings.Repeat("a", 4096),
		"b.txt": strings.Repeat("b", 4096),
		"c.txt": strings.Repeat("c", 4096),
	}
	cases := []struct {
		name string
		caps extractCaps
	}{
		{"total bytes", extractCaps{members: 100, fileBytes: 1 << 20, totalBytes: 6000}},
		{"file bytes", extractCaps{members: 100, fileBytes: 1000, totalBytes: 1 << 20}},
		{"members", extractCaps{members: 2, fileBytes: 1 << 20, totalBytes: 1 << 20}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "bomb.tar.xz")
			writeTarXZ(t, src, files)
			dest := t.TempDir()
			err := extractTarXZBounded(src, dest, c.caps)
			if err == nil || !errors.Is(err, errExtractBudgetExceeded) {
				t.Fatalf("over-budget tar.xz = %v, want the extraction budget error", err)
			}
			if entries, _ := os.ReadDir(dest); len(entries) != 0 {
				t.Fatalf("an over-budget tar.xz left %d entries in the destination", len(entries))
			}
		})
	}
	t.Run("within budget", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "ok.tar.xz")
		writeTarXZ(t, src, files)
		dest := t.TempDir()
		if err := extractTarXZBounded(src, dest, extractCaps{members: 3, fileBytes: 4096, totalBytes: 3 * 4096}); err != nil {
			t.Fatalf("within-budget tar.xz: %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dest, "c.txt")); string(got) != files["c.txt"] {
			t.Fatal("within-budget tar.xz did not extract c.txt")
		}
	})
}

// The bounded tool reader stops a listing that is too long instead of
// reading all of it into memory.
func TestBoundedToolLinesStopsALongListing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	_, err := boundedToolLines(10, 1<<20, "sh", "-c", "while :; do echo line; done")
	if err == nil || !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("endless listing = %v, want the budget error", err)
	}
	_, err = boundedToolLines(1000, 64, "sh", "-c", "while :; do printf x; done")
	if err == nil || !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("endless line = %v, want the budget error", err)
	}
	lines, err := boundedToolLines(10, 1<<20, "sh", "-c", "printf 'a\\nb\\n'")
	if err != nil || strings.Join(lines, ",") != "a,b" {
		t.Fatalf("short listing = %q, %v", lines, err)
	}
}

// D8 / FND-0633: the terminal file manager asks before extracting over
// existing entries; ExistingArchiveMembers names them.
func TestExistingArchiveMembersNamesWhatExtractionWouldReplace(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "bundle.zip")
	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for _, name := range []string{"keep.txt", "new.txt", "sub/", "sub/inner.txt", "fresh/", "fresh/x.txt"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(name, "/") {
			if _, err := w.Write([]byte(name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "inner.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ExistingArchiveMembers(archivePath)
	if err != nil {
		t.Fatalf("ExistingArchiveMembers: %v", err)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "keep.txt,sub/inner.txt" {
		t.Fatalf("ExistingArchiveMembers = %q, want keep.txt and sub/inner.txt", got)
	}
	if _, err := ExistingArchiveMembers(filepath.Join(dir, "keep.txt")); err == nil {
		t.Fatal("a non-archive was listed without an error")
	}
}

// The compress refusal can be recognised, so a caller can ask before it
// replaces the archive.
func TestCompressExistingArchiveErrorIsRecognisable(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.tar"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := app.CompressPaths("", dir, []string{"a.txt"}, "a.tar", "tar")
	if !errors.Is(err, ErrArchiveExists) {
		t.Fatalf("compress over an existing archive = %v, want ErrArchiveExists", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("message changed: %v", err)
	}
}

// The tar of macOS adds a "._name" member per file unless it is told not to.
func TestLocalCompressDisablesAppleDoubleMembers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a /bin/sh script as tar")
	}
	bin, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	if err := os.WriteFile(filepath.Join(bin, "tar"), []byte("#!/bin/sh\nprintf %s \"$COPYFILE_DISABLE\" > '"+seen+"'\n"), 0o700); err != nil { // #nosec G306 -- must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := runLocalTool(t.TempDir(), "tar", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(seen); err != nil || string(got) != "1" {
		t.Fatalf("COPYFILE_DISABLE = %q, %v", got, err)
	}
}
