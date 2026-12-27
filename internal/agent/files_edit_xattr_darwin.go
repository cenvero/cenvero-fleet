// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build darwin

package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

// copyXattrs gives dst, the new file an edit is about to install, what the
// original src carries besides its owner and mode on macOS: its extended
// attributes (quarantine, Finder info, resource fork, user attributes...) and
// its harmless file flags. A file's access control list is not among the
// extended attributes these calls see, and the agent (built without cgo) can
// detect one but not copy it, so an edit fails, with the in-place hint, when
// the original has an ACL or when the new file would get one from its folder
// that the original does not have. So do flags a replacement cannot keep
// (immutable, append-only, restricted). Nothing that changes who can use the
// file is dropped in silence. It returns which kinds of metadata were carried
// over. No kind that keep could refuse is among them.
func copyXattrs(dst, src *os.File, _ os.FileMode, _ func(kind string) bool) ([]string, *RPCError) {
	var kinds []string
	var rerr *RPCError
	fail := func(format string, args ...any) {
		rerr = &RPCError{Code: "cannot_preserve_xattrs", Message: fmt.Sprintf(format, args...) + "; nothing was changed"}
	}
	err := withFds(src, dst, func(srcFd, dstFd int) {
		srcACL, err := fdHasACL(srcFd)
		if err != nil {
			fail("cannot check the file for an access control list (%v)", err)
			return
		}
		if srcACL {
			fail("the file has an access control list (ACL), which the agent cannot give a new file on macOS")
			return
		}
		if dstACL, err := fdHasACL(dstFd); err != nil || dstACL {
			fail("the new file would get an access control list (ACL) from its folder that the original does not have")
			return
		}
		names, err := listXattrs(srcFd)
		if err != nil && !errors.Is(err, unix.ENOTSUP) {
			fail("cannot list the file's extended attributes (%v)", err)
			return
		}
		for _, name := range names {
			val, err := getXattr(srcFd, name)
			if errors.Is(err, unix.ENOATTR) {
				continue // removed since it was listed
			}
			if err != nil {
				fail("cannot read extended attribute %s (%v)", name, err)
				return
			}
			if cur, err := getXattr(dstFd, name); err != nil || !bytes.Equal(cur, val) {
				if err := unix.Fsetxattr(dstFd, name, val, 0); err != nil {
					fail("cannot copy extended attribute %s to the new file (%v)", name, err)
					return
				}
			}
			if !slices.Contains(kinds, "xattrs") {
				kinds = append(kinds, "xattrs")
			}
		}
		var st unix.Stat_t
		if err := unix.Fstat(srcFd, &st); err != nil {
			fail("cannot read the file's flags (%v)", err)
			return
		}
		if blocked := st.Flags & darwinKeepOutFlags; blocked != 0 {
			fail("the file has flags (%#x: immutable, append-only or restricted) that a new file cannot be given", blocked)
			return
		}
		if keep := st.Flags & darwinCopiedFlags; keep != 0 {
			if err := unix.Fchflags(dstFd, int(keep)); err != nil {
				fail("cannot give the new file the original's flags %#x (%v)", keep, err)
				return
			}
			kinds = append(kinds, "flags")
		}
	})
	if err != nil {
		return nil, &RPCError{Code: "cannot_preserve_xattrs", Message: err.Error()}
	}
	return kinds, rerr
}

// dropACL refuses a new file that got an access control list from its folder:
// the agent cannot take it away.
func dropACL(f *os.File) error {
	var err error
	var has bool
	if cerr := withFds(f, f, func(fd, _ int) { has, err = fdHasACL(fd) }); cerr != nil {
		return cerr
	}
	if err == nil && has {
		err = errors.New("the new file would get an access control list (ACL) from its folder")
	}
	return err
}

// File flags (chflags) a replacement is given: hiding it and excluding it
// from dumps. Compression and document tracking are the filesystem's own and
// do not change who can use the file.
const darwinCopiedFlags = unix.UF_NODUMP | unix.UF_HIDDEN

// File flags that make an edit by replacement refuse: a new file given them
// before it is renamed into place could not be renamed, and dropping them
// would lift a protection.
const darwinKeepOutFlags = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.UF_DATAVAULT |
	unix.SF_IMMUTABLE | unix.SF_APPEND | unix.SF_RESTRICTED | unix.SF_NOUNLINK

// fdHasACL reports whether the open file has an access control list, with
// fgetattrlist(ATTR_CMN_EXTENDED_SECURITY), which x/sys/unix does not wrap.
func fdHasACL(fd int) (bool, error) {
	al := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_EXTENDED_SECURITY,
	}
	// u_int32_t length; attribute_set_t returned (five u_int32_t); then the
	// ACL as an attrreference_t and its data, which is not read.
	buf := make([]byte, 64<<10)
	//lint:ignore SA1019 x/sys/unix has no wrapper for fgetattrlist
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, uintptr(fd), uintptr(unsafe.Pointer(&al)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0) // #nosec G103 -- both buffers outlive the call
	if errno != 0 {
		return false, errno
	}
	returned := binary.NativeEndian.Uint32(buf[4:])
	return returned&unix.ATTR_CMN_EXTENDED_SECURITY != 0, nil
}

// withFds runs fn with the raw descriptors of a and b.
func withFds(a, b *os.File, fn func(aFd, bFd int)) error {
	ac, err := a.SyscallConn()
	if err != nil {
		return err
	}
	bc, err := b.SyscallConn()
	if err != nil {
		return err
	}
	var inner error
	if err := ac.Control(func(aFd uintptr) {
		inner = bc.Control(func(bFd uintptr) { fn(int(aFd), int(bFd)) }) // #nosec G115 -- file descriptors fit in int
	}); err != nil {
		return err
	}
	return inner
}

func listXattrs(fd int) ([]string, error) {
	for range 4 {
		size, err := unix.Flistxattr(fd, nil)
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return nil, nil
		}
		buf := make([]byte, size)
		n, err := unix.Flistxattr(fd, buf)
		if errors.Is(err, unix.ERANGE) {
			continue // grew between the two calls
		}
		if err != nil {
			return nil, err
		}
		var names []string
		for _, name := range bytes.Split(buf[:n], []byte{0}) {
			if len(name) > 0 {
				names = append(names, string(name))
			}
		}
		return names, nil
	}
	return nil, unix.ERANGE
}

func getXattr(fd int, name string) ([]byte, error) {
	for range 4 {
		size, err := unix.Fgetxattr(fd, name, nil)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, size)
		if size == 0 {
			return buf, nil
		}
		n, err := unix.Fgetxattr(fd, name, buf)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
	return nil, unix.ERANGE
}
