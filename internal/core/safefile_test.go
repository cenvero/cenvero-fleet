// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAtomicLocalFileFinalSymlinkSwapDoesNotClobberTarget(t *testing.T) {
	base := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(base, "out.txt")
	out, err := OpenAtomicLocalFile(dst, "race-safe-id", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Abort()
	if _, err := out.File().Write([]byte("result")); err != nil {
		t.Fatal(err)
	}
	// Swap the final component after the sidecar is open but before commit.
	if err := os.Symlink(victim, dst); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := out.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "original" {
		t.Fatalf("final symlink target was clobbered: %q", got)
	}
	if got, _ := os.ReadFile(dst); string(got) != "result" {
		t.Fatalf("installed content mismatch: %q", got)
	}
}

func TestAtomicLocalFileIntermediateSymlinkSwapFailsClosed(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	out, err := openAtomicLocalFileInRoot(root, filepath.Join("sub", "out.txt"), "race-safe-id", 0o600, true)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Abort()
	if _, err := out.File().Write([]byte("result")); err != nil {
		t.Fatal(err)
	}
	// Replace an intermediate directory after the descriptor/sidecar is open.
	held := filepath.Join(base, "held")
	if err := os.Rename(sub, held); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not rename a folder with an open file in it, so nobody can swap it")
		}
		t.Fatal(err)
	}
	if err := os.Symlink(outside, sub); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := out.Commit(); err == nil {
		t.Fatal("commit should fail closed after an intermediate symlink escapes the root")
	}
	if _, err := os.Stat(filepath.Join(outside, "out.txt")); !os.IsNotExist(err) {
		t.Fatalf("atomic write escaped through swapped intermediate symlink: %v", err)
	}
	// The sidecar is in the directory it was created in, wherever that is now.
	if err := out.Abort(); err != nil {
		t.Fatalf("Abort after a failed commit: %v", err)
	}
	assertNoTempFiles(t, held)
	assertNoTempFiles(t, outside)
}

// A failed install must not leave the complete hidden copy behind: nothing
// would ever look for it again.
func TestFailedCommitRemovesTheSidecar(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dst := filepath.Join(base, "taken")
	if err := os.MkdirAll(filepath.Join(dst, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := OpenAtomicLocalFile(dst, "race-safe-id", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Abort()
	if _, err := out.File().WriteString("result"); err != nil {
		t.Fatal(err)
	}
	if err := out.Commit(); err == nil {
		t.Fatal("a file was installed over a directory")
	}
	assertNoTempFiles(t, base)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyLocalFileAtomic(src, dst, 0o600); err == nil {
		t.Fatal("a file was copied over a directory")
	}
	assertNoTempFiles(t, base)

	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "taken"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyLocalTreeAtomic(tree, base); err == nil {
		t.Fatal("a tree copy replaced a directory with a file")
	}
	assertNoTempFiles(t, base)
}

// A name the filesystem accepts must not become too long through the sidecar's
// additions, and its sidecar must still be found again for a resume.
func TestAtomicLocalFileWithALongName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dst := filepath.Join(dir, strings.Repeat("n", 250))
	id := strings.Repeat("ab", 16)
	for i, part := range []string{"first ", "second"} {
		out, err := OpenAtomicLocalFile(dst, id, 0o600)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if _, err := out.File().Seek(0, io.SeekEnd); err != nil {
			t.Fatal(err)
		}
		if _, err := out.File().WriteString(part); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := out.CloseKeep(); err != nil {
				t.Fatal(err)
			}
			if name := out.KeptPartial(); !isSidecarName(name) || len(name) > maxNameBytes {
				t.Fatalf("kept sidecar is called %q", name)
			}
			continue
		}
		if err := out.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "first second" {
		t.Fatalf("installed %q, %v; want both parts", got, err)
	}
	if a, b := sidecarName(strings.Repeat("n", 250), id), sidecarName(strings.Repeat("m", 250), id); a == b {
		t.Fatal("two long names share a sidecar")
	}
	if got := sidecarName("app.conf", id); got != ".app.conf.fleet-"+id+".part" {
		t.Fatalf("ordinary sidecar name = %q", got)
	}
}

// The root of a volume ("/", or "C:\\" on Windows) has no parent to open it
// from.
func TestOpenVerifiedLocalDirAcceptsAVolumeRoot(t *testing.T) {
	t.Parallel()
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	r, err := openVerifiedLocalDir(root, 0o750)
	if err != nil {
		t.Fatalf("open %s: %v", root, err)
	}
	defer r.Close()
	if _, err := r.Stat("."); err != nil {
		t.Fatal(err)
	}
}

func TestCopyLocalTreeRefusesItsOwnInside(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dests := []string{src, filepath.Join(src, "copy"), filepath.Join(src, "sub", "deep", "copy")}
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(src, "sub"), link); err == nil {
		dests = append(dests, filepath.Join(link, "copy"))
	}
	for _, dst := range dests {
		if err := CopyLocalTreeAtomic(src, dst); err == nil || !strings.Contains(err.Error(), "into itself") {
			t.Fatalf("copy to %s = %v, want it refused", dst, err)
		}
	}
	entries, err := os.ReadDir(src)
	if err != nil || len(entries) != 2 {
		t.Fatalf("source now holds %v (%v), want it unchanged", entries, err)
	}
	// A sibling whose name starts the same is not inside the source.
	if err := CopyLocalTreeAtomic(src, src+"-copy"); err != nil {
		t.Fatalf("copy beside the source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src+"-copy", "f")); err != nil {
		t.Fatal(err)
	}
}

func TestCopyLocalSourcesRejectSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := CopyLocalFileAtomic(link, filepath.Join(dir, "copy"), 0o600); err == nil {
		t.Fatal("CopyLocalFileAtomic accepted a symlink source")
	}

	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(tree, "escape")); err != nil {
		t.Skipf("symlinks unavailable in tree: %v", err)
	}
	if err := CopyLocalTreeAtomic(tree, filepath.Join(dir, "tree-copy")); err == nil {
		t.Fatal("CopyLocalTreeAtomic accepted a symlink member")
	}
}
