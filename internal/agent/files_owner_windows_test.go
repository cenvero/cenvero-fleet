// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/pkg/proto"
)

// setAccess replaces who may do what with path: SYSTEM and the agent's account
// everything, and everybody what everyone says (0: nothing).
func setAccess(t *testing.T, path string, everyone windows.ACCESS_MASK) {
	t.Helper()
	me, err := agentSID()
	if err != nil {
		t.Fatal(err)
	}
	world, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	grant := func(sid *windows.SID, mask windows.ACCESS_MASK) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: mask, AccessMode: windows.GRANT_ACCESS,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
		}
	}
	entries := []windows.EXPLICIT_ACCESS{grant(me, windows.GENERIC_ALL)}
	if everyone != 0 {
		entries = append(entries, grant(world, everyone))
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// openToOthers lets every user change path, so that it is not the agent's alone.
func openToOthers(t *testing.T, path string) {
	t.Helper()
	setAccess(t, path, windows.GENERIC_READ|windows.GENERIC_WRITE)
}

// After an agent restart an upload goes on in the temp file the last agent
// left, unless somebody else can change that file.
func TestWindowsAgentResumesOnlyItsOwnUpload(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		everyone windows.ACCESS_MASK
		resumed  bool
	}{
		"nobody else":        {0, true},
		"others may read":    {windows.GENERIC_READ, true},
		"others may write":   {windows.GENERIC_READ | windows.GENERIC_WRITE, false},
		"others may take it": {windows.WRITE_OWNER, false},
	} {
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(testutil.CanonicalTempDir(t), "out.bin")
			const id = "tid-restart"
			left := dest + ".fleet-" + id + ".part"
			if err := os.WriteFile(left, []byte("012345"), 0o600); err != nil {
				t.Fatal(err)
			}
			setAccess(t, left, c.everyone)
			ow, err := NewFileManager().OpenWrite(context.Background(), proto.FileOpenWritePayload{Path: dest, TotalSize: 12, TransferID: id})
			if err != nil {
				t.Fatal(err)
			}
			if resumed := ow.TempPath == left && ow.ResumeOffset == 6; resumed != c.resumed {
				t.Fatalf("resumed = %v, want %v: %+v", resumed, c.resumed, ow)
			}
		})
	}
}

// The disk the tests run on is NTFS, where another file under a known name is
// told apart, and an old temp file of the agent is still cleaned up.
func TestWindowsAgentTellsFilesApart(t *testing.T) {
	t.Parallel()
	dir := testutil.CanonicalTempDir(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if !lastingFileIDs(root) {
		t.Fatalf("%s: the volume is taken for one without lasting file IDs", dir)
	}
	const old, other = "a.bin.fleet-old.part", "a.bin.fleet-linked.part"
	for _, name := range []string{old, other} {
		if err := root.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, errA := root.Lstat(old)
	b, errB := root.Lstat(other)
	if errA != nil || errB != nil || sameInode(root, a, b) || !sameInode(root, a, a) {
		t.Fatalf("identity: %v %v", errA, errB)
	}
	if err := root.Link(other, "second name"); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-2 * stalePartMaxAge)
	for _, name := range []string{old, other} {
		if err := root.Chtimes(name, when, when); err != nil {
			t.Fatal(err)
		}
	}
	reapStalePartsRoot(root, ".", "", time.Now())
	if _, err := root.Lstat(old); !os.IsNotExist(err) {
		t.Fatalf("the agent's old temp file is still there: %v", err)
	}
	if _, err := root.Lstat(other); err != nil {
		t.Fatalf("a file with a second name was removed: %v", err)
	}
}
