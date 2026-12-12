// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAllowedFileRootsSandbox(t *testing.T) {
	root := t.TempDir()
	SetAllowedFileRoots([]string{root})
	defer SetAllowedFileRoots(nil)

	inside := filepath.Join(root, "sub", "f.txt")
	if err := os.MkdirAll(filepath.Dir(inside), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, rerr := validateTransferPath(inside); rerr != nil {
		t.Fatalf("path within an allowed root should be permitted, got %v", rerr)
	}

	outside := filepath.Join(t.TempDir(), "g.txt")
	if err := os.WriteFile(outside, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, rerr := validateTransferPath(outside); rerr == nil {
		t.Fatalf("path outside the allowed roots should be rejected")
	}
	// A write target outside the roots is rejected too.
	if _, rerr := validateWriteTarget(filepath.Join(t.TempDir(), "new.txt")); rerr == nil {
		t.Fatalf("write target outside the allowed roots should be rejected")
	}
}

// FND-0151: on a case-insensitive volume /DEV is /dev; the block list must
// refuse it for reads, entry operations and write targets alike.
func TestBlockListMatchesCaseVariantsOfTheSameDirectory(t *testing.T) {
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetAllowedFileRoots(nil) })
	ran := 0
	for _, tc := range []struct{ alias, blocked, child string }{
		{"/DEV", "/dev", "null"},
		{"/Dev", "/dev", "null"},
		{"/PROC", "/proc", "self"},
		{"/Sys", "/sys", "kernel"},
	} {
		want, err1 := os.Lstat(tc.blocked)
		got, err2 := os.Lstat(tc.alias)
		if err1 != nil || err2 != nil || !os.SameFile(want, got) {
			continue // a distinct (or missing) directory on this volume
		}
		ran++
		p := tc.alias + "/" + tc.child
		if _, rerr := validateTransferPath(p); rerr == nil {
			t.Errorf("validateTransferPath(%q) accepted a path into %s", p, tc.blocked)
		}
		if _, rerr := validateTransferEntryPath(p); rerr == nil {
			t.Errorf("validateTransferEntryPath(%q) accepted a path into %s", p, tc.blocked)
		}
		if _, rerr := validateWriteTarget(p + "/fleet-new"); rerr == nil {
			t.Errorf("validateWriteTarget(%q) accepted a path into %s", p+"/fleet-new", tc.blocked)
		}
		if rerr := checkBlockedTransferPath(tc.alias); rerr == nil {
			t.Errorf("checkBlockedTransferPath(%q) accepted %s itself", tc.alias, tc.blocked)
		}
	}
	if ran == 0 {
		t.Skip("the root volume is case-sensitive here; no case variant names a blocked directory")
	}
}

// A distinct directory whose name only differs in case from a blocked one is
// not refused on a case-sensitive volume.
func TestBlockedAliasLeavesMissingCaseVariantsAlone(t *testing.T) {
	if _, err := os.Lstat("/DEV"); err == nil {
		t.Skip("/DEV exists on this host")
	}
	if blockedAlias("/DEV/x", "/dev/") {
		t.Fatal("a /DEV that does not exist was treated as /dev")
	}
}

func TestReapStaleParts(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "a.txt.fleet-OLD.part")
	keep := filepath.Join(dir, "c.txt.fleet-KEEP.part")
	fresh := filepath.Join(dir, "b.txt.fleet-NEW.part")
	regular := filepath.Join(dir, "regular.txt")
	for _, p := range []string{old, keep, fresh, regular} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	twoDaysAgo := now.Add(-48 * time.Hour)
	if err := os.Chtimes(old, twoDaysAgo, twoDaysAgo); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keep, twoDaysAgo, twoDaysAgo); err != nil { // old, but excluded
		t.Fatal(err)
	}

	reapStaleParts(dir, filepath.Base(keep), now)

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stale .part should have been reaped")
	}
	for _, p := range []string{keep, fresh, regular} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should remain: %v", filepath.Base(p), err)
		}
	}
}

func TestPathWithinFileRootIncludesNativeRootDescendants(t *testing.T) {
	t.Parallel()
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	descendant := filepath.Join(root, "tmp", "fleet", "file.txt")
	if !pathWithinFileRoot(root, descendant) {
		t.Fatalf("native root %q did not contain descendant %q", root, descendant)
	}
	if pathWithinFileRoot(filepath.Join(root, "allowed"), filepath.Join(root, "outside", "file.txt")) {
		t.Fatal("unrelated path was accepted beneath allowed root")
	}
}
