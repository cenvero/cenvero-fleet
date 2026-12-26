// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
)

func TestCompressCmdNeutralizesOptionInjection(t *testing.T) {
	// A file literally named like a tar flag must reach tar as a path (./-prefixed),
	// never as a bare option.
	cmd, err := compressCmd("/srv/data", []string{"--checkpoint-action=exec=evil", "ok.txt"}, "out.tar.gz", "tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, "'./--checkpoint-action=exec=evil'") {
		t.Fatalf("operand not ./-prefixed+quoted: %s", cmd)
	}
	if strings.Contains(cmd, " '--checkpoint") {
		t.Fatalf("flag-like operand leaked unprefixed: %s", cmd)
	}
}

func TestCompressCmdNeutralizesShellInjection(t *testing.T) {
	cmd, err := compressCmd("/d", []string{"a'; rm -rf ~ #"}, "o.zip", "zip")
	if err != nil {
		t.Fatal(err)
	}
	// The single quote in the name must be escaped via the '"'"' idiom, so it
	// cannot terminate the quoting and inject a command.
	if !strings.Contains(cmd, `'"'"'`) {
		t.Fatalf("single-quote in name not escaped: %s", cmd)
	}
}

func TestExtractCmdByExtension(t *testing.T) {
	if got := extractCmd("/srv/a.zip"); !strings.HasPrefix(got, "unzip ") {
		t.Fatalf("zip extract should use unzip: %s", got)
	}
	for _, p := range []string{"/srv/a.tar.gz", "/srv/a.tgz", "/srv/a.tar.xz", "/srv/a.tar"} {
		if got := extractCmd(p); !strings.HasPrefix(got, "tar -xf") {
			t.Fatalf("%s should use tar: %s", p, got)
		}
	}
}

func TestFormatFromName(t *testing.T) {
	cases := map[string]string{
		"x.zip": "zip", "x.tar.gz": "tar.gz", "x.tgz": "tar.gz",
		"x.tar.bz2": "tar.bz2", "x.tar.xz": "tar.xz", "x.tar": "tar", "x.bin": "tar.gz",
	}
	for name, want := range cases {
		if got := FormatFromName(name); got != want {
			t.Errorf("FormatFromName(%q)=%q want %q", name, got, want)
		}
	}
}

func TestArchiveMemberSafe(t *testing.T) {
	safe := []string{"a.txt", "dir/b.txt", "./c.txt", "a/b/c/d.txt", "weird..name.txt", "x/..y/z"}
	for _, m := range safe {
		if !archiveMemberSafe(m) {
			t.Errorf("expected %q to be safe", m)
		}
	}
	unsafe := []string{
		"../evil", "../../etc/passwd", "a/../../b", "/etc/passwd",
		"/abs/path", "dir/../../x", "..", "", "   ",
		"a/../..", `..\windows`, `dir\..\..\evil`,
		`C:\Windows\System32\evil.dll`, `D:/absolute/file`, `\\server\share\evil`,
	}
	for _, m := range unsafe {
		if archiveMemberSafe(m) {
			t.Errorf("expected %q to be rejected", m)
		}
	}
}

func TestRejectUnsafeMembers(t *testing.T) {
	if err := rejectUnsafeMembers([]string{"a.txt", "dir/b.txt"}); err != nil {
		t.Fatalf("all-safe listing should pass: %v", err)
	}
	err := rejectUnsafeMembers([]string{"ok.txt", "../evil", "more.txt"})
	if err == nil {
		t.Fatal("a listing containing ../evil must be rejected")
	}
	if !strings.Contains(err.Error(), "../evil") {
		t.Fatalf("error should name the offending member, got: %v", err)
	}
}

// TestExtractZipNativeRefusesZipSlip builds a real zip whose member name escapes
// the destination and confirms the Go-native extractor refuses it AND writes
// nothing outside the destination directory.
func TestExtractZipNativeRefusesZipSlip(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	if err := os.MkdirAll(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dest, "evil.zip")

	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	// A traversal member that would land in `root` (one level above dest).
	w, err := zw.Create("../evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("pwned")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	err = extractZipNative(archivePath, dest)
	if err == nil {
		t.Fatal("zip-slip member must be refused")
	}
	if !strings.Contains(err.Error(), "escapes") && !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("unexpected error (want a refusal): %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "evil.txt")); statErr == nil {
		t.Fatal("zip-slip wrote a file outside the destination directory")
	}
}

// TestExtractTarNativeRefusesTraversal does the same for the tar extractor.
func TestExtractTarNativeRefusesTraversal(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	if err := os.MkdirAll(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dest, "evil.tar")

	tf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(tf)
	body := []byte("pwned")
	if err := tw.WriteHeader(&tar.Header{Name: "../evil.txt", Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tf.Close(); err != nil {
		t.Fatal(err)
	}

	if err := extractTarNative(archivePath, dest); err == nil {
		t.Fatal("tar traversal member must be refused")
	}
	if _, statErr := os.Stat(filepath.Join(root, "evil.txt")); statErr == nil {
		t.Fatal("tar traversal wrote a file outside the destination directory")
	}
}

// TestExtractZipNativeExtractsSafeArchive confirms the hardened path still
// extracts a well-formed archive correctly (no regression).
func TestExtractZipNativeExtractsSafeArchive(t *testing.T) {
	dest := t.TempDir()
	archivePath := filepath.Join(dest, "ok.zip")

	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, content := range map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo"} {
		w, werr := zw.Create(name)
		if werr != nil {
			t.Fatal(werr)
		}
		if _, werr := w.Write([]byte(content)); werr != nil {
			t.Fatal(werr)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	if err := extractZipNative(archivePath, dest); err != nil {
		t.Fatalf("safe archive should extract: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "sub", "b.txt"))
	if err != nil {
		t.Fatalf("expected extracted file: %v", err)
	}
	if string(got) != "bravo" {
		t.Fatalf("extracted content mismatch: %q", got)
	}
}

// TestExtractLimiterMemberCap confirms the whole-archive member-count cap fires
// once the archive exceeds maxExtractedMembers, so a many-member archive bomb is
// refused even when every individual member is tiny.
func TestExtractLimiterMemberCap(t *testing.T) {
	lim := newExtractLimiter()
	for i := 0; i < maxExtractedMembers; i++ {
		if err := lim.member(); err != nil {
			t.Fatalf("member %d should be within the cap: %v", i, err)
		}
	}
	if err := lim.member(); err == nil {
		t.Fatal("the member past the cap must be refused")
	} else if !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("expected the budget-exceeded error, got: %v", err)
	}
}

// TestWriteArchiveFileAggregateByteCap confirms writeArchiveFile refuses a member
// whose bytes would push the WHOLE-archive total past maxExtractedTotalBytes,
// even though that member is individually under the per-member cap.
func TestWriteArchiveFileAggregateByteCap(t *testing.T) {
	dir := t.TempDir()
	lim := newExtractLimiter()
	// Pretend the archive has already extracted all but 8 bytes of the budget.
	lim.addBytes(maxExtractedTotalBytes - 8)

	// 8 bytes fit exactly in the remaining budget.
	if err := writeArchiveFile(filepath.Join(dir, "fits.bin"), bytes.NewReader(bytes.Repeat([]byte("x"), 8)), 0o600, lim); err != nil {
		t.Fatalf("a member within the remaining budget must extract: %v", err)
	}
	// Budget is now exhausted; one more byte must be refused.
	err := writeArchiveFile(filepath.Join(dir, "over.bin"), bytes.NewReader([]byte("y")), 0o600, lim)
	if err == nil {
		t.Fatal("a member exceeding the aggregate byte budget must be refused")
	}
	if !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("expected the budget-exceeded error, got: %v", err)
	}
}

// TestWriteArchiveFileReplacesSymlinkEntry confirms atomic publication replaces
// a pre-planted final symlink rather than opening and truncating its target.
func TestWriteArchiveFileReplacesSymlinkEntry(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "dest")
	if err := os.MkdirAll(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dest, "member.txt")
	if err := os.Symlink(outside, target); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	if err := writeArchiveFile(target, bytes.NewReader([]byte("safe")), 0o600, newExtractLimiter()); err != nil {
		t.Fatalf("atomic member write: %v", err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "original" {
		t.Fatalf("symlink target was followed and overwritten: %q", got)
	}
	if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("symlink entry was not replaced: err=%v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "safe" {
		t.Fatalf("member content mismatch: %q", got)
	}
}

// TestStageLocalArchiveCopyPrivate confirms the local staging helper produces an
// independent 0600 copy (preserving the base name for extension detection) in a
// private 0700 dir, and that its cleanup removes everything.
func TestStageLocalArchiveCopyPrivate(t *testing.T) {
	src := filepath.Join(t.TempDir(), "data.tar.xz")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	staged, cleanup, err := stageLocalArchiveCopy(src)
	if err != nil {
		t.Fatalf("stageLocalArchiveCopy: %v", err)
	}
	if filepath.Base(staged) != "data.tar.xz" {
		t.Fatalf("staged copy must preserve the base name, got %q", staged)
	}
	if got, _ := os.ReadFile(staged); string(got) != "payload" {
		t.Fatalf("staged copy content mismatch: %q", got)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(staged); fi.Mode().Perm() != 0o600 {
			t.Errorf("staged file perm = %o, want 0600", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(filepath.Dir(staged)); fi.Mode().Perm() != 0o700 {
			t.Errorf("staged dir perm = %o, want 0700", fi.Mode().Perm())
		}
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(staged)); !os.IsNotExist(err) {
		t.Fatal("cleanup must remove the staging directory")
	}
}

// TestExtractLocalTarXZRoundTrip confirms the tar.xz path still extracts a
// well-formed archive correctly after being routed through the private staged
// copy (no regression), and leaves the original archive in place.
func TestExtractLocalTarXZRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz not available")
	}
	app := &App{}
	dest := t.TempDir()
	archivePath := filepath.Join(dest, "ok.tar.xz")
	writeTarXZ(t, archivePath, map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo"})

	if err := app.extractLocal(archivePath, dest); err != nil {
		t.Fatalf("safe tar.xz should extract: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "sub", "b.txt")); string(got) != "bravo" {
		t.Fatalf("extracted content mismatch: %q", got)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("the original archive must remain after extraction: %v", err)
	}
}

// TestExtractLocalTarXZRefusesTraversal confirms a traversal member in a tar.xz
// is still refused (validation runs against the staged copy).
func TestExtractLocalTarXZRefusesTraversal(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz not available")
	}
	app := &App{}
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	if err := os.MkdirAll(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dest, "evil.tar.xz")
	writeTarXZ(t, archivePath, map[string]string{"../evil.txt": "pwned"})

	if err := app.extractLocal(archivePath, dest); err == nil {
		t.Fatal("a traversal member in tar.xz must be refused")
	}
	if _, err := os.Stat(filepath.Join(root, "evil.txt")); err == nil {
		t.Fatal("tar.xz traversal wrote a file outside the destination directory")
	}
}

// writeTarXZ builds a .tar.xz at path from name->content, shelling out to xz for
// the compression layer (no stdlib xz writer).
func writeTarXZ(t *testing.T, path string, files map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("xz", "-z", "-c")
	cmd.Stdin = &buf
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("xz compress: %v", err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveListingHasUnsafeType(t *testing.T) {
	safe := "-rw-r--r-- u/g 11 2026-01-01 file.txt\ndrwxr-xr-x u/g 0 2026-01-01 dir/\n"
	if unsafe, _ := archiveListingHasUnsafeType(safe); unsafe {
		t.Error("a regular-files-and-dirs listing must be safe")
	}
	symlink := "-rw-r--r-- u/g 11 2026-01-01 ok.txt\nlrwxrwxrwx u/g 0 2026-01-01 x -> /etc/cron.d\n"
	if unsafe, line := archiveListingHasUnsafeType(symlink); !unsafe {
		t.Error("a symlink member must be flagged unsafe")
	} else if !strings.Contains(line, "->") {
		t.Errorf("flagged the wrong line: %q", line)
	}
	if unsafe, _ := archiveListingHasUnsafeType("hrw-r--r-- u/g 0 2026-01-01 hl link to target\n"); !unsafe {
		t.Error("a hardlink member must be flagged unsafe")
	}
	withHeader := "Archive:  x.zip\n-rw-r--r--  3.0 unx 11 tx defN file.txt\n1 file, 11 bytes\n"
	if unsafe, _ := archiveListingHasUnsafeType(withHeader); unsafe {
		t.Error("zipinfo header/footer lines must not be flagged")
	}
}

func TestExtractZipNativeRejectsIntermediateSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	archivePath := filepath.Join(dest, "members.zip")
	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("sub/payload.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("pwned")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := extractZipNative(archivePath, dest); err == nil {
		t.Fatal("extraction should refuse an intermediate symlink escaping the root")
	}
	if _, err := os.Stat(filepath.Join(outside, "payload.txt")); !os.IsNotExist(err) {
		t.Fatalf("archive escaped through intermediate symlink: %v", err)
	}
}

func TestRemoteChecksumPortableAndWindowsChmodUnsupported(t *testing.T) {
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	remotePath := filepath.Join(t.TempDir(), "payload.bin")
	content := []byte("portable checksum through file RPC")
	if err := os.WriteFile(remotePath, content, 0o644); err != nil {
		t.Fatal(err)
	}
	record, err := rig.app.GetServer("loopback")
	if err != nil {
		t.Fatal(err)
	}
	record.Observed.OS = "windows"
	record.FileTransfer.RemoteDir = `C:\Temp`
	if err := rig.app.SaveServer(record); err != nil {
		t.Fatal(err)
	}

	got, err := rig.app.ChecksumPath("loopback", remotePath)
	if err != nil {
		t.Fatalf("ChecksumPath: %v", err)
	}
	wantBytes := sha256.Sum256(content)
	want := hex.EncodeToString(wantBytes[:])
	if got != want {
		t.Fatalf("ChecksumPath = %q, want %q", got, want)
	}
	if err := rig.app.ChmodPath("loopback", remotePath, "600"); err == nil || !strings.Contains(err.Error(), "unsupported on Windows") {
		t.Fatalf("Windows chmod error = %v, want clear unsupported error", err)
	}
}

func TestCompressPathsRemoteRelay(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	remoteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(remoteDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(remoteDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remoteDir, "sub", "b.txt"), []byte("bravo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remoteDir, "sub", ".hidden"), []byte("hidden"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(remoteDir, "sub", "empty", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rig.app.CompressPaths("loopback", remoteDir, []string{"a.txt", "sub"}, "bundle.tar", "tar"); err != nil {
		t.Fatalf("CompressPaths remote relay: %v", err)
	}
	archivePath := filepath.Join(remoteDir, "bundle.tar")
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	members := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		members[strings.TrimSuffix(strings.TrimPrefix(hdr.Name, "./"), "/")] = true
	}
	for _, want := range []string{"a.txt", "sub/b.txt", "sub/.hidden", "sub/empty/nested"} {
		if !members[want] {
			t.Fatalf("relay archive missing %q; members=%v", want, members)
		}
	}
}

func TestCompressPathsRemoteRelayRefusesSymlink(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	remoteDir := t.TempDir()
	target := filepath.Join(remoteDir, "target.txt")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(remoteDir, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := rig.app.CompressPaths("loopback", remoteDir, []string{"link"}, "bundle.tar", "tar"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("CompressPaths symlink error = %v", err)
	}
}

func TestValidateArchiveNamespaceRejectsWindowsCollisionsBeforeExtraction(t *testing.T) {
	t.Parallel()
	archivePath := filepath.Join(t.TempDir(), "collision.zip")
	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for _, name := range []string{"README", "Readme", "CON", "x:stream"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := validateArchiveNamespace(archivePath, TargetPathWindows); err == nil {
		t.Fatal("Windows archive namespace accepted case-colliding or invalid members")
	}
	if err := validateArchiveNamespace(archivePath, TargetPathPOSIX); err != nil {
		t.Fatalf("POSIX archive namespace rejected valid case-distinct members: %v", err)
	}
	localDest := t.TempDir()
	caseInsensitive, err := LocalPathCaseInsensitive(localDest)
	if err != nil {
		t.Fatal(err)
	}
	localErr := validateArchiveNamespaceForLocal(archivePath, localDest)
	if caseInsensitive && localErr == nil {
		t.Fatal("case-insensitive local archive destination accepted colliding members")
	}
	if !caseInsensitive && localErr != nil {
		t.Fatalf("case-sensitive local archive destination rejected POSIX members: %v", localErr)
	}
}

func TestValidateArchiveNamespaceRejectsFileAncestorConflict(t *testing.T) {
	t.Parallel()
	archivePath := filepath.Join(t.TempDir(), "conflict.tar")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, member := range []struct {
		name string
		body string
	}{{"node", "file"}, {"node/child", "child"}} {
		if err := tw.WriteHeader(&tar.Header{Name: member.name, Mode: 0o600, Size: int64(len(member.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(member.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := validateArchiveNamespace(archivePath, TargetPathPOSIX); err == nil {
		t.Fatal("archive file/ancestor conflict was accepted")
	}
}

func TestArchiveNeutralStagingExtensions(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"CON.ZIP":    ".zip",
		"aux.tar.gz": ".tar.gz",
		"x.tar.bz2":  ".tar.bz2",
		"x.tar.xz":   ".tar.xz",
		"plain.tar":  ".tar",
	} {
		if got := archiveNameExtension(name); got != want {
			t.Errorf("archiveNameExtension(%q) = %q, want %q", name, got, want)
		}
	}
	for format, want := range map[string]string{
		"zip": ".zip", "tar.gz": ".tar.gz", "tar.bz2": ".tar.bz2", "tar.xz": ".tar.xz", "tar": ".tar",
	} {
		if got := archiveFormatExtension(format); got != want {
			t.Errorf("archiveFormatExtension(%q) = %q, want %q", format, got, want)
		}
	}
}

// A file that isn't the archive its name claims is reported as such, naming the
// operator's path, instead of "read archive manifest: archive/tar: invalid tar
// header".
func TestExtractNonArchiveReportsFriendlyError(t *testing.T) {
	app := &App{}
	dir := t.TempDir()
	text := strings.Repeat("just some text, not an archive\n", 40)
	cases := map[string]string{
		"notes.zip":    "is not a valid zip archive",
		"notes.tar.gz": "is not a valid tar.gz archive",
		"notes.tar":    "is not a valid tar archive",
		"notes.txt":    "is not an archive fleet can extract",
	}
	for name, want := range cases {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		err := app.ExtractArchive("", p)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: err = %v, want %q naming the path", name, err, want)
		}
	}
}

// assertNoCompressStaging fails if a compress left its private staging
// directory behind in dir.
func assertNoCompressStaging(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".fleet-compress-") {
			t.Fatalf("staging directory %s left behind in %s", e.Name(), dir)
		}
	}
}

// Compressing a single selected archive under its own name (the name the TUI
// used to suggest) deleted the original with zip ("Nothing to do!") and
// truncated it to an empty archive with tar. It must be refused, leaving the
// original untouched.
func TestCompressPathsLocalRefusesSelectedItemAsArchive(t *testing.T) {
	app := newTransferRig(t).app
	original := []byte("important backup contents")
	original = append(original, '\n') // 26 bytes, as reproduced
	for _, tc := range []struct{ name, format, tool string }{
		{"backup.zip", "zip", "zip"},
		{"x.tar", "tar", "tar"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			if _, err := exec.LookPath(tc.tool); err != nil {
				t.Skipf("%s not available", tc.tool)
			}
			dir := t.TempDir()
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, original, 0o644); err != nil {
				t.Fatal(err)
			}
			for _, overwrite := range []bool{false, true} {
				err := app.CompressPathsWithOptions("", dir, []string{tc.name}, tc.name, tc.format, CompressOptions{Overwrite: overwrite})
				got, rerr := os.ReadFile(p)
				if rerr != nil {
					t.Fatalf("overwrite=%v (compress err = %v): original is gone: %v", overwrite, err, rerr)
				}
				if !bytes.Equal(got, original) {
					t.Fatalf("overwrite=%v (compress err = %v): original %d bytes changed to %d bytes", overwrite, err, len(original), len(got))
				}
				if err == nil || !strings.Contains(err.Error(), "one of the selected items") {
					t.Fatalf("overwrite=%v: err = %v, want selected-item refusal", overwrite, err)
				}
			}
			assertNoCompressStaging(t, dir)

			// The suggested default no longer collides and archives the original.
			suggested := SuggestArchiveName([]string{tc.name}, tc.format)
			if suggested == tc.name {
				t.Fatalf("SuggestArchiveName suggested the selected name %q", suggested)
			}
			if err := app.CompressPaths("", dir, []string{tc.name}, suggested, tc.format); err != nil {
				t.Fatalf("CompressPaths(%s): %v", suggested, err)
			}
			if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("original after compress = %q, %v", got, err)
			}
			if fi, err := os.Stat(filepath.Join(dir, suggested)); err != nil || fi.Size() == 0 {
				t.Fatalf("archive %s: %v", suggested, err)
			}
			assertNoCompressStaging(t, dir)
		})
	}
}

// An unrelated file already holding the archive's name is not replaced unless
// overwrite is requested.
func TestCompressPathsLocalRefusesExistingArchive(t *testing.T) {
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip not available")
	}
	app := newTransferRig(t).app
	dir := t.TempDir()
	for name, body := range map[string]string{"a.txt": "alpha", "b.txt": "bravo", "archive.zip": "unrelated"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join(dir, "archive.zip")
	err := app.CompressPaths("", dir, []string{"a.txt", "b.txt"}, "archive.zip", "zip")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want already-exists refusal", err)
	}
	if got, _ := os.ReadFile(existing); string(got) != "unrelated" {
		t.Fatalf("existing archive.zip changed to %q", got)
	}
	// A dangling symlink holding the name counts as existing too.
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "dangling.zip")); err == nil {
		if err := app.CompressPaths("", dir, []string{"a.txt"}, "dangling.zip", "zip"); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("dangling link err = %v, want already-exists refusal", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
			t.Fatalf("compress wrote through a dangling link: %v", err)
		}
	}
	assertNoCompressStaging(t, dir)

	if err := app.CompressPathsWithOptions("", dir, []string{"a.txt", "b.txt"}, "archive.zip", "zip", CompressOptions{Overwrite: true}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	zr, err := zip.OpenReader(existing)
	if err != nil {
		t.Fatalf("overwritten archive is not a zip: %v", err)
	}
	defer zr.Close()
	members := map[string]bool{}
	for _, f := range zr.File {
		members[strings.TrimPrefix(f.Name, "./")] = true
	}
	if !members["a.txt"] || !members["b.txt"] {
		t.Fatalf("overwritten archive members = %v", members)
	}
	assertNoCompressStaging(t, dir)
}

// The archive gets exactly the requested name: zip used to append ".zip" to an
// extensionless output name.
func TestCompressPathsLocalUsesExactArchiveName(t *testing.T) {
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip not available")
	}
	app := newTransferRig(t).app
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.CompressPaths("", dir, []string{"a.txt"}, "bundle", "zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := zip.OpenReader(filepath.Join(dir, "bundle")); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "bundle.zip")); !os.IsNotExist(err) {
		t.Fatalf("bundle.zip created instead of bundle: %v", err)
	}
}

// Symlinks inside a local selection are stored as links, never followed out of
// the selection, by both zip and tar.
func TestCompressPathsLocalStoresSymlinksAsLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zip -y is not used on Windows; see TestRefuseLocalArchiveLinks")
	}
	app := newTransferRig(t).app
	outside := t.TempDir()
	secret := "TOP-SECRET-KEY-MATERIAL"
	if err := os.WriteFile(filepath.Join(outside, "id_key"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outside, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keys", "inner"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	proj := filepath.Join(dir, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "readme"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "id_key"), filepath.Join(proj, "k")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "keys"), filepath.Join(proj, "d")); err != nil {
		t.Fatal(err)
	}

	t.Run("zip", func(t *testing.T) {
		if _, err := exec.LookPath("zip"); err != nil {
			t.Skip("zip not available")
		}
		if err := app.CompressPaths("", dir, []string{"proj"}, "proj.zip", "zip"); err != nil {
			t.Fatal(err)
		}
		zr, err := zip.OpenReader(filepath.Join(dir, "proj.zip"))
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		seen := map[string]bool{}
		for _, f := range zr.File {
			name := strings.TrimSuffix(strings.TrimPrefix(f.Name, "./"), "/")
			seen[name] = true
			if name == "proj/k" || name == "proj/d" {
				if f.Mode()&os.ModeSymlink == 0 {
					t.Errorf("%s stored as %v, want a symlink", name, f.Mode())
				}
			}
			if strings.HasPrefix(name, "proj/d/") {
				t.Errorf("zip followed the directory link: %s", name)
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(rc)
			_ = rc.Close()
			if strings.Contains(string(body), secret) {
				t.Errorf("zip member %s carries the link target's contents", name)
			}
		}
		if !seen["proj/k"] || !seen["proj/d"] || !seen["proj/readme"] {
			t.Fatalf("zip members = %v", seen)
		}
	})

	t.Run("tar", func(t *testing.T) {
		if _, err := exec.LookPath("tar"); err != nil {
			t.Skip("tar not available")
		}
		if err := app.CompressPaths("", dir, []string{"proj"}, "proj.tar", "tar"); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(filepath.Join(dir, "proj.tar"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		tr := tar.NewReader(f)
		seen := map[string]bool{}
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			name := strings.TrimSuffix(strings.TrimPrefix(hdr.Name, "./"), "/")
			seen[name] = true
			if (name == "proj/k" || name == "proj/d") && hdr.Typeflag != tar.TypeSymlink {
				t.Errorf("%s stored as type %q, want a symlink", name, hdr.Typeflag)
			}
			if strings.HasPrefix(name, "proj/d/") {
				t.Errorf("tar followed the directory link: %s", name)
			}
			body, _ := io.ReadAll(tr)
			if strings.Contains(string(body), secret) {
				t.Errorf("tar member %s carries the link target's contents", name)
			}
		}
		if !seen["proj/k"] || !seen["proj/d"] {
			t.Fatalf("tar members = %v", seen)
		}
	})
}

func TestCompressArgvZipStoresSymlinks(t *testing.T) {
	tool, args, err := compressArgv([]string{"proj"}, "proj.zip", "zip")
	if err != nil {
		t.Fatal(err)
	}
	hasY := false
	for _, a := range args {
		if a == "-y" {
			hasY = true
		}
	}
	if tool != "zip" || hasY != zipStoresSymlinks {
		t.Fatalf("zip argv = %s %v, want -y present=%v", tool, args, zipStoresSymlinks)
	}
	for _, format := range []string{"tar", "tar.gz", "tar.bz2", "tar.xz"} {
		_, args, err := compressArgv([]string{"proj"}, "proj.tar", format)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range args {
			if a == "-h" || a == "-L" || a == "--dereference" {
				t.Fatalf("%s argv %v follows links", format, args)
			}
		}
	}
}

// Where zip cannot store links (-y), a selection containing one is refused.
func TestRefuseLocalArchiveLinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "clean", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clean", "sub", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := refuseLocalArchiveLinks(dir, []string{"clean"}); err != nil {
		t.Fatalf("clean tree refused: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dirty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "clean"), filepath.Join(dir, "dirty", "l")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := refuseLocalArchiveLinks(dir, []string{"clean", "dirty"}); err == nil {
		t.Fatal("tree with a link was not refused")
	}
	if err := refuseLocalArchiveLinks(dir, []string{"dirty/l"}); err == nil {
		t.Fatal("selected link was not refused")
	}
}

func TestSuggestArchiveNameAvoidsSelectionAndTaken(t *testing.T) {
	cases := []struct {
		names  []string
		format string
		taken  []string
		want   string
	}{
		{[]string{"backup.zip"}, "zip", nil, "backup-1.zip"},
		{[]string{"x.tar"}, "tar", nil, "x-1.tar"},
		{[]string{"Backup.ZIP"}, "zip", nil, "Backup-1.zip"},
		{[]string{"site"}, "tar.gz", nil, "site.tar.gz"},
		{[]string{"a.txt"}, "zip", nil, "a.zip"},
		{[]string{"a", "b"}, "zip", []string{"archive.zip", "ARCHIVE-1.zip"}, "archive-2.zip"},
		{[]string{"archive.tar", "b"}, "tar", nil, "archive-1.tar"},
	}
	for _, c := range cases {
		if got := SuggestArchiveName(c.names, c.format, c.taken...); got != c.want {
			t.Errorf("SuggestArchiveName(%v, %q, %v) = %q, want %q", c.names, c.format, c.taken, got, c.want)
		}
	}
}

// A remote member named like the controller's staging output used to be
// deleted (zip) or truncated (tar) while building and left out of the archive.
func TestCompressPathsRemoteRelayKeepsMemberNamedLikeStagingOutput(t *testing.T) {
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	for _, format := range []string{"tar", "zip"} {
		t.Run(format, func(t *testing.T) {
			if _, err := exec.LookPath(format); err != nil {
				t.Skipf("%s not available", format)
			}
			remoteDir := t.TempDir()
			staged := "fleet-archive" + archiveFormatExtension(format)
			memberBody := "member that shares the staging name"
			if err := os.WriteFile(filepath.Join(remoteDir, staged), []byte(memberBody), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(remoteDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
				t.Fatal(err)
			}
			out := "out" + archiveFormatExtension(format)
			if err := rig.app.CompressPaths("loopback", remoteDir, []string{staged, "a.txt"}, out, format); err != nil {
				t.Fatalf("CompressPaths: %v", err)
			}
			got := map[string]string{}
			archivePath := filepath.Join(remoteDir, out)
			if format == "zip" {
				zr, err := zip.OpenReader(archivePath)
				if err != nil {
					t.Fatal(err)
				}
				defer zr.Close()
				for _, f := range zr.File {
					rc, err := f.Open()
					if err != nil {
						t.Fatal(err)
					}
					body, _ := io.ReadAll(rc)
					_ = rc.Close()
					got[strings.TrimPrefix(f.Name, "./")] = string(body)
				}
			} else {
				f, err := os.Open(archivePath)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				tr := tar.NewReader(f)
				for {
					hdr, err := tr.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					body, _ := io.ReadAll(tr)
					got[strings.TrimPrefix(hdr.Name, "./")] = string(body)
				}
			}
			if got[staged] != memberBody || got["a.txt"] != "alpha" {
				t.Fatalf("archive members = %q", got)
			}
			if b, _ := os.ReadFile(filepath.Join(remoteDir, staged)); string(b) != memberBody {
				t.Fatalf("remote member changed to %q", b)
			}
		})
	}
}

// A remote archive name that already exists, or is a selected item, is refused
// before anything is staged; Overwrite replaces an unrelated existing file only.
func TestCompressPathsRemoteRefusesExistingArchive(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	rig := newTransferRig(t)
	go func() {
		for range rig.errCh {
		}
	}()
	remoteDir := t.TempDir()
	for name, body := range map[string]string{"a.txt": "alpha", "bundle.tar": "unrelated"} {
		if err := os.WriteFile(filepath.Join(remoteDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join(remoteDir, "bundle.tar")
	if err := rig.app.CompressPaths("loopback", remoteDir, []string{"a.txt"}, "bundle.tar", "tar"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want already-exists refusal", err)
	}
	if b, _ := os.ReadFile(existing); string(b) != "unrelated" {
		t.Fatalf("existing remote archive changed to %q", b)
	}
	if err := rig.app.CompressPathsWithOptions("loopback", remoteDir, []string{"bundle.tar"}, "bundle.tar", "tar", CompressOptions{Overwrite: true}); err == nil || !strings.Contains(err.Error(), "one of the selected items") {
		t.Fatalf("err = %v, want selected-item refusal", err)
	}
	if err := rig.app.CompressPathsWithOptions("loopback", remoteDir, []string{"a.txt"}, "bundle.tar", "tar", CompressOptions{Overwrite: true}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	f, err := os.Open(existing)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hdr, err := tar.NewReader(f).Next()
	if err != nil || strings.TrimPrefix(hdr.Name, "./") != "a.txt" {
		t.Fatalf("overwritten archive first member = %v, %v", hdr, err)
	}
}

// Where zip runs without -y (Windows), compress refuses a selection holding a
// link before zip can follow it; tar of the same tree is unaffected.
func TestCompressPathsLocalZipWithoutSymlinkSupportRefusesLinks(t *testing.T) {
	for _, tool := range []string{"zip", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	old := zipStoresSymlinks
	zipStoresSymlinks = false
	t.Cleanup(func() { zipStoresSymlinks = old })
	app := newTransferRig(t).app
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "proj", "k")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := app.CompressPaths("", dir, []string{"proj"}, "proj.zip", "zip"); err == nil || !strings.Contains(err.Error(), "links and special files") {
		t.Fatalf("err = %v, want link refusal", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "proj.zip")); !os.IsNotExist(err) {
		t.Fatalf("proj.zip created despite refusal: %v", err)
	}
	assertNoCompressStaging(t, dir)
	if err := app.CompressPaths("", dir, []string{"proj"}, "proj.tar", "tar"); err != nil {
		t.Fatalf("tar of the same tree: %v", err)
	}
}

// On a case-insensitive filesystem an archive name that differs from a
// selected item only in case is that item, and is refused even with Overwrite.
func TestCompressPathsLocalRefusesCaseOnlyCollisionWithSelection(t *testing.T) {
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip not available")
	}
	app := newTransferRig(t).app
	dir := t.TempDir()
	p := filepath.Join(dir, "backup.zip")
	if err := os.WriteFile(p, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "BACKUP.ZIP")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	err := app.CompressPathsWithOptions("", dir, []string{"backup.zip"}, "BACKUP.ZIP", "zip", CompressOptions{Overwrite: true})
	if err == nil || !strings.Contains(err.Error(), "one of the selected items") {
		t.Fatalf("err = %v, want selected-item refusal", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "original" {
		t.Fatalf("original = %q, %v", b, err)
	}
	assertNoCompressStaging(t, dir)
}

// writeXZ compresses the file at src to dst with the xz tool.
func writeXZ(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("xz", "-z", "-c")
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("xz: %v", err)
	}
	if err := os.WriteFile(dst, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func needTarXZ(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"xz", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
}

// An archive of directories takes disk space and inodes like one of files, so
// directories, named or implied by a long path, have a limit too.
func TestArchiveDirectoriesAreLimited(t *testing.T) {
	lim := newExtractLimiterFor(extractCaps{members: 3, fileBytes: 1, totalBytes: 1})
	for _, dir := range []string{"a/b/c", "a/b", "a", "a/b/c"} {
		if err := lim.dir(dir); err != nil {
			t.Fatalf("%s is within the limit: %v", dir, err)
		}
	}
	if err := lim.dir("d"); !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("a fourth directory = %v, want the budget error", err)
	}
	if err := lim.memberAt("e/f"); !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("a file in a fourth directory = %v, want the budget error", err)
	}

	// 60 names that each imply 2001 directories.
	deep := strings.Repeat("d/", 2000)
	var headers []*tar.Header
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range 60 {
		name := fmt.Sprintf("%d/%s", i, deep)
		headers = append(headers, &tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755})
		if _, err := zw.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	src, dest := t.TempDir(), t.TempDir()
	deepTar, deepZip := filepath.Join(src, "deep.tar"), filepath.Join(src, "deep.zip")
	writeTarBytes(t, deepTar, headers)
	if err := os.WriteFile(deepZip, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, archive := range []string{deepTar, deepZip} {
		if _, err := archiveNamespaceEntries(archive); !errors.Is(err, errExtractBudgetExceeded) {
			t.Errorf("reading the members of %s = %v, want the budget error", filepath.Base(archive), err)
		}
	}
	longName := filepath.Join(src, "long.tar")
	writeTarBytes(t, longName, []*tar.Header{{Typeflag: tar.TypeDir, Name: strings.Repeat("d/", maxMemberNameBytes), Mode: 0o755}})
	if _, err := archiveNamespaceEntries(longName); err == nil || !strings.Contains(err.Error(), "bytes long") {
		t.Errorf("a member name of %d bytes = %v, want it refused", 2*maxMemberNameBytes, err)
	}

	if _, err := exec.LookPath("xz"); err != nil {
		return
	}
	dirs := filepath.Join(src, "dirs.tar")
	writeTarBytes(t, dirs, []*tar.Header{
		{Typeflag: tar.TypeDir, Name: "a/", Mode: 0o755}, {Typeflag: tar.TypeDir, Name: "b/", Mode: 0o755}, {Typeflag: tar.TypeDir, Name: "c/", Mode: 0o755},
	})
	writeXZ(t, dirs, dirs+".xz")
	if err := extractTarXZBounded(dirs+".xz", dest, extractCaps{members: 2, fileBytes: 10, totalBytes: 10}); !errors.Is(err, errExtractBudgetExceeded) {
		t.Errorf("three directories in a tar.xz limited to two = %v, want the budget error", err)
	}
}

// A member that declares more than may be extracted is refused from its
// header, before its content is decompressed to reach the next one.
func TestArchiveDeclaredSizeIsLimited(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "huge.bin", Mode: 0o600, Size: maxExtractedFileBytes + 1}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "huge.tar")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := archiveNamespaceEntries(archive); !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("a member declaring %d bytes = %v, want the budget error", maxExtractedFileBytes+1, err)
	}
}

func TestUnescapeTarName(t *testing.T) {
	for shown, want := range map[string]string{
		"plain/name.txt":      "plain/name.txt",
		`\303\251.txt`:        "\u00e9.txt",
		`a\\b`:                `a\b`,
		`a\\n`:                `a\n`,
		`tab\tnew\nline`:      "tab\tnew\nline",
		`\033[31mred\a\b\f\v`: "\x1b[31mred\a\b\f\v",
		`\177`:                "\x7f",
	} {
		if got, err := unescapeTarName(shown); err != nil || got != want {
			t.Errorf("unescapeTarName(%q) = %q, %v; want %q", shown, got, err, want)
		}
	}
	for _, shown := range []string{`end\`, `\q`, `\30`, `\400`, `\389`} {
		if got, err := unescapeTarName(shown); err == nil {
			t.Errorf("unescapeTarName(%q) = %q, want an error", shown, got)
		}
	}
}

// The names in a tar.xz are checked as tar writes them, not as it lists them.
// Not parallel: it changes the environment tar runs in.
func TestTarXZNamesAreCheckedUnescaped(t *testing.T) {
	needTarXZ(t)
	pack := func(name string) string {
		t.Helper()
		dir := t.TempDir()
		writeTarBytes(t, filepath.Join(dir, "m.tar"), []*tar.Header{{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Format: tar.FormatGNU}})
		writeXZ(t, filepath.Join(dir, "m.tar"), filepath.Join(dir, "m.tar.xz"))
		return filepath.Join(dir, "m.tar.xz")
	}
	for _, options := range []string{"", "--quoting-style=literal"} {
		t.Setenv("TAR_OPTIONS", options)
		for _, name := range []string{"red\x1b[31m.txt", "two\nlines.txt", "bell\a.txt"} {
			archive, dest := pack(name), t.TempDir()
			if _, err := archiveNamespaceEntries(archive); err == nil || !strings.Contains(err.Error(), "escapes the destination") {
				t.Errorf("TAR_OPTIONS=%q: members of an archive holding %q = %v, want it refused", options, name, err)
			}
			if err := extractTarXZBounded(archive, dest, defaultExtractCaps); err == nil {
				t.Errorf("TAR_OPTIONS=%q: a member named %q was extracted", options, name)
			}
			if entries, _ := os.ReadDir(dest); len(entries) != 0 {
				t.Errorf("TAR_OPTIONS=%q: %q left %d entries", options, name, len(entries))
			}
		}
	}
	if runtime.GOOS == "windows" {
		return // its tar takes no locale from LC_ALL, and lists names in the ANSI code page
	}
	t.Setenv("TAR_OPTIONS", "")
	t.Setenv("LC_ALL", "C") // tar lists every non-ASCII byte escaped
	archive, dest := pack("caf\u00e9.txt"), t.TempDir()
	if err := extractTarXZBounded(archive, dest, defaultExtractCaps); err != nil {
		t.Fatalf("a non-ASCII name in the C locale: %v", err)
	}
	syncAssertFile(t, filepath.Join(dest, "caf\u00e9.txt"), "caf\u00e9.txt")
}

// What tar wrote is checked too, whatever its listing said.
func TestCheckExtractedTreeChecksNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow such names")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if entries, err := checkExtractedTree(dir, defaultExtractCaps); err != nil || len(entries) != 1 {
		t.Fatalf("an ordinary tree = %v, %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "red\x1b[31m"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkExtractedTree(dir, defaultExtractCaps); err == nil {
		t.Fatal("a file name with a control character was accepted")
	}
}

// A read-only directory in a tar.xz must neither stop the merge nor keep the
// temporary copy from being removed. Not parallel: it sets TMPDIR.
func TestExtractTarXZWithAReadOnlyDirectory(t *testing.T) {
	needTarXZ(t)
	if runtime.GOOS == "windows" {
		t.Skip("directory modes are POSIX")
	}
	dir := t.TempDir()
	writeTarBytes(t, filepath.Join(dir, "ro.tar"), []*tar.Header{
		{Typeflag: tar.TypeDir, Name: "ro/", Mode: 0o555},
		{Typeflag: tar.TypeDir, Name: "ro/none/", Mode: 0},
		{Typeflag: tar.TypeReg, Name: "ro/none/f.txt", Mode: 0o600},
	})
	archive := filepath.Join(dir, "ro.tar.xz")
	writeXZ(t, filepath.Join(dir, "ro.tar"), archive)
	tmp, dest := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if err := extractTarXZBounded(archive, dest, defaultExtractCaps); err != nil {
		t.Fatalf("extract: %v", err)
	}
	syncAssertFile(t, filepath.Join(dest, "ro", "none", "f.txt"), "ro/none/f.txt")
	// Refused after tar ran: the temporary copy must go all the same.
	if err := extractTarXZBounded(archive, t.TempDir(), extractCaps{members: 10, fileBytes: 1, totalBytes: 100}); !errors.Is(err, errExtractBudgetExceeded) {
		t.Fatalf("a member over the size limit = %v, want the budget error", err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Fatalf("extraction left %v in the temporary directory (%v)", left, err)
	}
}

// An archive of files on a server records their real modes, not the ones a
// download would be saved with.
func TestCompressRemoteRecordsTheRealModes(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if runtime.GOOS == "windows" {
		t.Skip("file modes are POSIX")
	}
	rig := quietRig(t)
	dir := t.TempDir()
	want := map[string]os.FileMode{"top.sh": 0o775, "sub/shared.txt": 0o666, "sub/secret.txt": 0o600}
	for rel, mode := range want {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		syncWrite(t, p, "x")
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.app.CompressPaths("loopback", dir, []string{"top.sh", "sub"}, "bundle.tar", "tar"); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "bundle.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	seen := 0
	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		mode, ok := want[strings.TrimPrefix(hdr.Name, "./")]
		if !ok {
			continue
		}
		seen++
		if got := hdr.FileInfo().Mode().Perm(); got != mode {
			t.Errorf("%s is recorded with mode %o, want %o", hdr.Name, got, mode)
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d of %d members", seen, len(want))
	}
}

// Checksum and chmod must keep working through links on an agent whose
// file.stat reports a link instead of what it leads to.
func TestChecksumAndChmodOnAnAgentThatReportsLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote chmod runs chmod(1)")
	}
	rig := quietRig(t)
	rig.fileMgr.FileManager = &hookedFileManager{FileManager: agent.NewFileManager(), stat: statOfTheLinkItself}
	dir := t.TempDir()
	file := filepath.Join(dir, "real", "f.txt")
	syncWrite(t, file, "content")
	if err := os.Symlink("real", filepath.Join(dir, "linkdir")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if sum, err := rig.app.ChecksumPath("loopback", link); err != nil || sum != hexSum([]byte("content")) {
		t.Fatalf("checksum through a link = %q, %v", sum, err)
	}
	if err := rig.app.ChmodPath("loopback", link, "777"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("chmod of a link = %v, want it refused", err)
	}
	if err := rig.app.ChmodPath("loopback", filepath.Join(dir, "linkdir", "f.txt"), "640"); err != nil {
		t.Fatalf("chmod of a file in a linked directory: %v", err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode after chmod = %v, %v; want 0640", info, err)
	}
}
