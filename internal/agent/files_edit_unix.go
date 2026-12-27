// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"reflect"
	"strconv"
	"syscall"

	"github.com/cenvero/fleet/pkg/proto"
)

// linkCount returns how many directory entries name the file.
func linkCount(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink) // #nosec G115 -- a link count is never negative
	}
	return 1
}

// checkEditWritable refuses an edit the agent could not make with an ordinary
// write. The new content is installed by renaming a temp file over the
// original, which needs only write access to the directory — so without this
// check an agent could replace a file it has no permission to write. Opening
// the file for writing proves the permission and changes nothing (no
// O_TRUNC). ETXTBSY (a running executable) is only reported after the
// permission check passed, and renaming over a running program is safe. The
// probe never follows a symlink put at the name since it was read
// (openEditFile).
func checkEditWritable(root *os.Root, rel string) *RPCError {
	w, _, err := openEditFile(root, rel, os.O_WRONLY)
	if err == nil {
		_ = w.Close()
		return nil
	}
	var re *RPCError
	if errors.As(err, &re) {
		return re
	}
	if errors.Is(err, syscall.ETXTBSY) {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		return &RPCError{Code: "permission_denied", Message: fmt.Sprintf("the agent (uid %d) may not write this file; nothing was changed", os.Geteuid())}
	}
	return &RPCError{Code: "open_failed", Message: err.Error()}
}

// preserveMetadata gives the temp file tf the owner, group, extended
// attributes and permission bits of the original, or what want asks for
// instead. The order matters: nobody but the agent may read tf until it belongs
// to the right user, and chown clears set-id bits and file capabilities, so
// it runs first; extended attributes (ACLs, SELinux labels, capabilities)
// next; and the exact mode last. Anything that cannot be carried over makes the
// edit fail rather than install a file with different permissions.
//
// What another owner or group does to a file is what chown does: set-id bits
// and file capabilities are for the user the file had, and go. So does an ACL
// that the former owner may have set to keep access.
func preserveMetadata(tf, orig *os.File, origInfo os.FileInfo, want newAttributes) ([]string, *RPCError) {
	st, ok := origInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, &RPCError{Code: "stat_failed", Message: "cannot read the file's owner"}
	}
	uid, gid := int64(st.Uid), int64(st.Gid)
	mode := origInfo.Mode() & editModeBits
	given := !ownedAs(origInfo, want)
	newOwner := want.uid >= 0 && want.uid != uid
	if given {
		mode &^= editSetIDBits
		if want.uid >= 0 {
			uid = want.uid
		}
		if want.gid >= 0 {
			gid = want.gid
		}
	}
	if want.setMode {
		mode = want.mode
	}
	// Compared with the temp file as created, not with the agent's own ids:
	// a new file takes its group from the folder on darwin and the BSDs, and
	// from a set-gid folder on Linux.
	tinfo, err := tf.Stat()
	if err != nil {
		return nil, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	if !ownedAs(tinfo, newAttributes{uid: uid, gid: gid}) {
		if err := chownFile(tf, uid, gid); err != nil {
			if given {
				return nil, cannotGive(err)
			}
			return nil, &RPCError{Code: "cannot_preserve_owner", Message: fmt.Sprintf("cannot give the new file the original owner %d:%d (%v); nothing was changed", uid, gid, err)}
		}
	}
	keepACL := !newOwner || linkOwnerTrusted(origInfo)
	xattrKinds, rerr := copyXattrs(tf, orig, mode, func(kind string) bool {
		return !(given && kind == "capabilities") && (keepACL || kind != "acl")
	})
	if rerr != nil {
		return nil, rerr
	}
	if err := tf.Chmod(mode); err != nil {
		return nil, &RPCError{Code: "cannot_preserve_mode", Message: fmt.Sprintf("cannot give the new file the mode %04o (%v); nothing was changed", unixModeBits(mode), err)}
	}
	if rerr := checkGiven(tf, uid, gid, mode); rerr != nil {
		return nil, rerr
	}
	var kept []string
	if !given {
		kept = append(kept, "owner")
	}
	if kept = append(kept, xattrKinds...); mode == origInfo.Mode()&editModeBits {
		kept = append(kept, "mode")
	}
	return kept, nil
}

// checkGiven looks at what came of giving tf an owner and a mode instead of
// trusting the calls. A second name would be one through which somebody else
// could still reach it.
func checkGiven(tf *os.File, uid, gid int64, mode os.FileMode) *RPCError {
	got, err := tf.Stat()
	if err != nil {
		return &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	if !ownedAs(got, newAttributes{uid: uid, gid: gid}) || got.Mode()&editModeBits != mode || linkCount(got) != 1 {
		return &RPCError{Code: "cannot_preserve_mode", Message: "the new file's owner or mode did not come out as it should; nothing was changed"}
	}
	return nil
}

// sameOwnerAndChangeTime reports whether a and b (stats of one file) have the
// same owner, group, raw mode and status-change time (ctime). The ctime moves
// on every write, chmod, chown, link count and extended attribute (ACL,
// label, capability) change, so this sees the metadata changes a mode or size
// comparison cannot.
func sameOwnerAndChangeTime(a, b os.FileInfo) bool {
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false
	}
	ca, okA := statChangeTime(sa)
	cb, okB := statChangeTime(sb)
	return sa.Uid == sb.Uid && sa.Gid == sb.Gid && sa.Mode == sb.Mode && okA && okB && ca == cb
}

// fileVersion names the state of a file: which file it is and when it was last
// changed in any way. Unlike the modification time, the change time can't be
// set back.
func fileVersion(info os.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	changed, ok := statChangeTime(st)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x.%x.%x.%x", st.Dev, st.Ino, changed[0], changed[1])
}

// statChangeTime returns st's ctime as seconds and nanoseconds. The field is
// Ctim on most systems and Ctimespec on darwin and NetBSD; it is found by name
// so one function serves every Unix.
func statChangeTime(st *syscall.Stat_t) ([2]int64, bool) {
	v := reflect.ValueOf(st).Elem()
	for _, name := range []string{"Ctim", "Ctimespec"} {
		f := v.FieldByName(name)
		if !f.IsValid() || f.Kind() != reflect.Struct {
			continue
		}
		sec, nsec := f.FieldByName("Sec"), f.FieldByName("Nsec")
		if !sec.IsValid() || !nsec.IsValid() || !sec.CanInt() || !nsec.CanInt() {
			return [2]int64{}, false
		}
		return [2]int64{sec.Int(), nsec.Int()}, true
	}
	return [2]int64{}, false
}

// replaceBlockedReason explains a failed rename of the finished temp file
// over the original that writing the file in place would avoid, or returns "".
func replaceBlockedReason(err error) string {
	switch {
	case errors.Is(err, syscall.EBUSY):
		return "the file is a mount point (for example a file bind-mounted into a container), which cannot be replaced by a new file"
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return fmt.Sprintf("the agent may not replace the file (%v); in a sticky folder such as /tmp only the file's owner can", err)
	}
	return ""
}

// installEditedTemp renames the finished temp file over the original.
func installEditedTemp(root *os.Root, tempRel, finalRel string, tempInfo os.FileInfo) ([]string, *RPCError) {
	return nil, installTemp(root, tempRel, finalRel, tempInfo)
}

// describeFile fills in the mode, owner and group reported for an edit.
func describeFile(res *proto.FileEditResult, info os.FileInfo) {
	res.Mode = unixModeBits(info.Mode())
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	uid := strconv.FormatUint(uint64(st.Uid), 10)
	gid := strconv.FormatUint(uint64(st.Gid), 10)
	res.Owner, res.Group = uid, gid
	if u, err := user.LookupId(uid); err == nil {
		res.Owner = u.Username
	}
	if g, err := user.LookupGroupId(gid); err == nil {
		res.Group = g.Name
	}
}
