// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build linux

package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const aclUser = 0x02

// acl builds an access or default ACL that names one user besides the owner.
func acl(owner, named, group, mask, other uint16) []byte {
	const undefined = 0xffffffff
	b := binary.LittleEndian.AppendUint32(nil, aclVersion)
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{aclUserObj, owner, undefined}, {aclUser, named, 54321}, {aclGroupObj, group, undefined}, {aclMask, mask, undefined}, {aclOther, other, undefined}} {
		b = binary.LittleEndian.AppendUint16(b, e.tag)
		b = binary.LittleEndian.AppendUint16(b, e.perm)
		b = binary.LittleEndian.AppendUint32(b, e.id)
	}
	return b
}

func setACL(t *testing.T, path, name string, value []byte) {
	t.Helper()
	if err := unix.Setxattr(path, name, value, 0); err != nil {
		if errors.Is(err, unix.ENOTSUP) {
			t.Skipf("no ACLs here: %v", err)
		}
		t.Fatal(err)
	}
}

func readACL(path string) string {
	buf := make([]byte, 256)
	n, err := unix.Getxattr(path, aclAccessXattr, buf)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", buf[:n])
}

func TestACLWithMode(t *testing.T) {
	got, err := aclWithMode(acl(6, 7, 6, 7, 4), 0o640)
	if err != nil || fmt.Sprintf("%x", got) != fmt.Sprintf("%x", acl(6, 7, 6, 4, 0)) {
		t.Errorf("%x, %v", got, err)
	}
	for _, bad := range [][]byte{nil, {2, 0, 0, 0}, {3, 0, 0, 0}, acl(6, 7, 6, 7, 4)[:15]} {
		if _, err := aclWithMode(bad, 0o640); err == nil {
			t.Errorf("%x was taken for an ACL", bad)
		}
	}
}

// Narrower permissions are in force from the first moment, though the file's
// ACL is carried over: setting an ACL sets the permissions as well.
func TestEditNarrowsTheACLWithTheMode(t *testing.T) {
	path := filepath.Join(realTempDir(t), "app.conf")
	writeTestFile(t, path, "public", 0o644)
	setACL(t, path, aclAccessXattr, acl(6, 6, 4, 6, 4))
	saved := testHookBeforeEditInstall
	t.Cleanup(func() { testHookBeforeEditInstall = saved })
	if _, err := runEdit(editGive(path, "secret", "", "", 0o600)); err != nil {
		t.Fatal(err)
	}
	fileIs(t, path, "secret", fmt.Sprint(os.Getegid()), 0o600)
	if got, want := readACL(path), fmt.Sprintf("%x", acl(6, 6, 4, 0, 0)); got != want {
		t.Errorf("the ACL is %s, want %s", got, want)
	}

	// The same file by itself: what the copy sets is never wider.
	orig, temp := filepath.Join(filepath.Dir(path), "orig"), filepath.Join(filepath.Dir(path), "temp")
	writeTestFile(t, orig, "x", 0o644)
	writeTestFile(t, temp, "x", 0o600)
	setACL(t, orig, aclAccessXattr, acl(6, 6, 4, 6, 4))
	copyTo := func(keep func(string) bool) {
		t.Helper()
		src, err1 := os.Open(orig)
		dst, err2 := os.OpenFile(temp, os.O_RDWR, 0)
		if err := errors.Join(err1, err2); err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		defer dst.Close()
		if _, rerr := copyXattrs(dst, src, 0o600, keep); rerr != nil {
			t.Fatal(rerr)
		}
	}
	copyTo(func(string) bool { return true })
	if info, err := os.Stat(temp); err != nil || info.Mode().Perm() != 0o600 || readACL(temp) == "" {
		t.Errorf("after the copy the mode is %v (%v), the ACL %q", info.Mode(), err, readACL(temp))
	}
	// One the former owner may have set is not carried over, and one from the
	// folder does not stay in its place.
	copyTo(func(kind string) bool { return kind != "acl" })
	if got := readACL(temp); got != "" {
		t.Errorf("the ACL %s is still there", got)
	}
}

// A folder can give every new file in it an ACL, which lets somebody in whom the
// permissions leave out.
func TestDropACLOfANewFile(t *testing.T) {
	dir := realTempDir(t)
	setACL(t, dir, "system.posix_acl_default", acl(7, 7, 5, 7, 5))
	path := filepath.Join(dir, "new")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if readACL(path) == "" {
		t.Fatal("the new file has no ACL from its folder")
	}
	if err := errors.Join(dropACL(f), dropACL(f), f.Chmod(0o640)); err != nil {
		t.Fatal(err)
	}
	if got := readACL(path); got != "" {
		t.Errorf("the ACL %s is still there", got)
	}
	// The folder is the agent's own here, so its ACL is what was wanted.
	create := editGive(filepath.Join(dir, "created"), "x", "", "", 0o640)
	create.Create = true
	if _, err := runEdit(create); err != nil || readACL(create.Path) == "" {
		t.Errorf("%v, the ACL is %q", err, readACL(create.Path))
	}
}
