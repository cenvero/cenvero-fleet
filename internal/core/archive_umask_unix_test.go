// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// withUmask runs fn under mask and restores the previous umask. Callers must
// not be parallel: the umask is process-wide.
func withUmask(t *testing.T, mask int, fn func()) {
	t.Helper()
	old := syscall.Umask(mask)
	defer syscall.Umask(old)
	fn()
}

func permOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// FND-0377: an extracted member's mode is the archive's mode filtered by the
// umask, as tar and unzip do for an ordinary user; the archive cannot hand out
// group- or world-writable files the umask would not allow.
func TestExtractedModesHonourTheUmask(t *testing.T) {
	withUmask(t, 0o022, func() {
		dir := t.TempDir()
		tarPath := filepath.Join(dir, "m.tar")
		writeTarBytes(t, tarPath, []*tar.Header{
			{Typeflag: tar.TypeReg, Name: "open", Mode: 0o777},
			{Typeflag: tar.TypeReg, Name: "shared", Mode: 0o666},
			{Typeflag: tar.TypeReg, Name: "private", Mode: 0o600},
		})
		if err := extractTarNative(tarPath, dir); err != nil {
			t.Fatalf("extract tar: %v", err)
		}
		for name, want := range map[string]os.FileMode{"open": 0o755, "shared": 0o644, "private": 0o600} {
			if got := permOf(t, filepath.Join(dir, name)); got != want {
				t.Errorf("tar member %s mode = %#o, want %#o", name, got, want)
			}
		}

		zipDir := t.TempDir()
		zipPath := filepath.Join(zipDir, "m.zip")
		writeZipMembers(t, zipPath, func(zw *zip.Writer) {
			h := &zip.FileHeader{Name: "unix-tool", Method: zip.Deflate}
			h.SetMode(0o777)
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte("x"))
		})
		if err := extractZipNative(zipPath, zipDir); err != nil {
			t.Fatalf("extract zip: %v", err)
		}
		if got := permOf(t, filepath.Join(zipDir, "unix-tool")); got != 0o755 {
			t.Errorf("unix zip member mode = %#o, want 0755", got)
		}
	})
}

// FND-0377: a zip made on Windows (FAT/NTFS/VFAT creator) carries no Unix
// mode, and archive/zip reports 0666 for it. Its files get 0644 (0444 when
// marked read-only), never group-writable, even under a permissive umask.
func TestExtractedDOSZipMembersAreNotGroupWritable(t *testing.T) {
	withUmask(t, 0o002, func() {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "win.zip")
		writeZipMembers(t, zipPath, func(zw *zip.Writer) {
			// CreatorVersion's high byte 0 is FAT, as zip.Writer.Create sets.
			w, err := zw.Create("doc.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte("doc"))
			ro := &zip.FileHeader{Name: "ro.txt", Method: zip.Deflate, CreatorVersion: 11 << 8, ExternalAttrs: 0x01}
			w, err = zw.CreateHeader(ro)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte("ro"))
		})
		if err := extractZipNative(zipPath, dir); err != nil {
			t.Fatalf("extract zip: %v", err)
		}
		if got := permOf(t, filepath.Join(dir, "doc.txt")); got != 0o644 {
			t.Errorf("FAT zip member mode = %#o, want 0644", got)
		}
		if got := permOf(t, filepath.Join(dir, "ro.txt")); got != 0o444 {
			t.Errorf("read-only NTFS zip member mode = %#o, want 0444", got)
		}
	})
}

// FND-0377 on the tar.xz path: system tar runs with --no-same-permissions,
// so the staged modes the merge re-applies are already umask-filtered.
func TestExtractedTarXZModesHonourTheUmask(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz not available")
	}
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	withUmask(t, 0o022, func() {
		dir := t.TempDir()
		tarPath := filepath.Join(t.TempDir(), "m.tar")
		writeTarBytes(t, tarPath, []*tar.Header{
			{Typeflag: tar.TypeReg, Name: "shared", Mode: 0o666},
			{Typeflag: tar.TypeReg, Name: "open", Mode: 0o777},
		})
		raw, err := os.ReadFile(tarPath)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("xz", "-z", "-c")
		cmd.Stdin = bytes.NewReader(raw)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("xz: %v", err)
		}
		xzPath := filepath.Join(dir, "m.tar.xz")
		if err := os.WriteFile(xzPath, out, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := extractTarXZBounded(xzPath, dir, defaultExtractCaps); err != nil {
			t.Fatalf("extract tar.xz: %v", err)
		}
		for name, want := range map[string]os.FileMode{"shared": 0o644, "open": 0o755} {
			if got := permOf(t, filepath.Join(dir, name)); got != want {
				t.Errorf("tar.xz member %s mode = %#o, want %#o", name, got, want)
			}
		}
	})
}

func writeZipMembers(t *testing.T, path string, fill func(*zip.Writer)) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	fill(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
