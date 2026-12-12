// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// FND-0180: reserving the whole range of a sparse file allocates its holes
// (where the filesystem has fallocate), without changing its size.
func TestReserveFileSpaceFillsHoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sparse")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 1 << 20
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := reserveFileSpace(f, 0, size); err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != size {
		t.Fatalf("size = %d, want %d", fi.Size(), size)
	}
	if blocks := fi.Sys().(*syscall.Stat_t).Blocks * 512; blocks < size {
		var sfs unix.Statfs_t
		_ = unix.Statfs(path, &sfs)
		t.Skipf("%d of %d bytes allocated; this filesystem (type %#x) may not support fallocate", blocks, size, sfs.Type)
	}
	if err := reserveFileSpace(f, 0, 0); err != nil {
		t.Fatalf("an empty range: %v", err)
	}
}

func TestCopyOnWriteFSTypes(t *testing.T) {
	for typ, want := range map[uint32]bool{unix.BTRFS_SUPER_MAGIC: true, zfsSuperMagic: true, bcachefsSuperMagic: true, unix.EXT4_SUPER_MAGIC: false, unix.XFS_SUPER_MAGIC: false, unix.TMPFS_MAGIC: false} {
		if got := copyOnWriteFS(typ); got != want {
			t.Errorf("copyOnWriteFS(%#x) = %v, want %v", typ, got, want)
		}
	}
}

// FND-0157: Linux removes a file's capability set on every write, even by
// root. An in-place edit puts it back and says so only when it reads it back.
func TestEditInPlaceKeepsFileCapability(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (CAP_SETFCAP) to set a file capability")
	}
	path := filepath.Join(t.TempDir(), "tool")
	writeTestFile(t, path, "#!/bin/sh\necho a\n", 0o755)
	// VFS_CAP_REVISION_2 with the effective flag: cap_net_bind_service=ep.
	caps := []byte{0x01, 0x00, 0x00, 0x02, 0x00, 0x04, 0x00, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if err := unix.Setxattr(path, capabilityXattr, caps, 0); err != nil {
		t.Skipf("this filesystem does not take a file capability: %v", err)
	}
	res, err := runEdit(inPlace(editReplace(path, "echo a", "echo b")))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := unix.Getxattr(path, capabilityXattr, buf)
	if err != nil || string(buf[:n]) != string(caps) {
		t.Fatalf("capability after the edit: %x, %v; want %x", buf[:max(n, 0)], err, caps)
	}
	if len(res.Preserved) != 1 || res.Preserved[0] != "all metadata (same file)" {
		t.Fatalf("preserved = %v", res.Preserved)
	}
}
