// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// editsSetOwner: an edit can give a file to somebody, and can be taken back
// without a controller.
const editsSetOwner = true

// chownFile gives the open file f to a user and a group; a variable so that a
// test that is not root can see what it is asked for and when.
var chownFile = func(f *os.File, uid, gid int64) error { return f.Chown(int(uid), int(gid)) }

// ownedAs reports whether a file belongs to the user and the group want asks
// for.
func ownedAs(info os.FileInfo, want newAttributes) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (want.uid < 0 || want.uid == int64(st.Uid)) && (want.gid < 0 || want.gid == int64(st.Gid))
}

func cannotGive(err error) *RPCError {
	return &RPCError{Code: "cannot_set_owner", Message: fmt.Sprintf("the agent (uid %d) cannot give the file away (%v); nothing was changed", os.Geteuid(), err)}
}

// giveNewFile gives tf, the finished temp file of a new file rel, to whom want
// says and then the permissions want says: until then only the agent can read
// it, and between the two only its owner.
//
// The owner of a folder can have every new file in it get an ACL. That lets
// somebody else in, whatever the permissions say, so an ACL from a folder of
// anybody but root, the agent's user and the file's new owner is taken away.
func giveNewFile(root *os.Root, rel string, tf *os.File, want newAttributes) *RPCError {
	created, err := tf.Stat()
	if err != nil {
		return &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	st, ok := created.Sys().(*syscall.Stat_t)
	if !ok {
		return &RPCError{Code: "stat_failed", Message: "cannot read the new file's owner"}
	}
	uid, gid := int64(st.Uid), int64(st.Gid)
	if want.uid >= 0 {
		uid = want.uid
	}
	if want.gid >= 0 {
		gid = want.gid
	}
	if !ownedAs(created, want) {
		if err := chownFile(tf, uid, gid); err != nil {
			return cannotGive(err)
		}
	}
	folder, err := root.Stat(filepath.Dir(rel))
	if err != nil {
		return &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	if !linkOwnerTrusted(folder) && !ownedAs(folder, newAttributes{uid: uid, gid: -1}) {
		if err := dropACL(tf); err != nil {
			return &RPCError{Code: "chmod_failed", Message: fmt.Sprintf("cannot give the new file its permissions (%v); nothing was changed", err)}
		}
	}
	if err := tf.Chmod(want.mode); err != nil {
		return &RPCError{Code: "chmod_failed", Message: err.Error()}
	}
	return checkGiven(tf, uid, gid, want.mode)
}

// lookupUser and lookupGroup return the number of a user or a group given by
// name or number. As with chown, a name that consists of digits comes first.
func lookupUser(name string) (int64, *RPCError) {
	return lookupID(name, "user", "passwd", func() (string, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return "", err
		}
		return u.Uid, nil
	})
}

func lookupGroup(name string) (int64, *RPCError) {
	return lookupID(name, "group", "group", func() (string, error) {
		g, err := user.LookupGroup(name)
		if err != nil {
			return "", err
		}
		return g.Gid, nil
	})
}

func lookupID(name, kind, database string, lookup func() (string, error)) (int64, *RPCError) {
	unknown := &RPCError{Code: "unknown_" + kind, Message: fmt.Sprintf("there is no %s %s on this server; nothing was changed", kind, quotedPath(name))}
	if strings.HasPrefix(name, "-") || strings.ContainsAny(name, ":\n\x00") {
		return 0, unknown
	}
	if id, err := lookup(); err == nil {
		if n, ok := parseID(id); ok {
			return n, nil
		}
		return 0, unknown
	}
	if strings.Trim(name, "0123456789") == "" {
		if n, ok := parseID(name); ok {
			return n, nil
		}
		return 0, unknown
	}
	// A release of the agent is built without the C library, and then knows
	// only /etc/passwd and /etc/group. Users of a directory service are found
	// by the system's own program.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "getent", database, name).Output() // #nosec G204 -- a fixed program; name cannot be an option
	if fields := strings.Split(strings.TrimSpace(string(out)), ":"); err == nil && len(fields) > 2 {
		if n, ok := parseID(fields[2]); ok {
			return n, nil
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, &RPCError{Code: "lookup_failed", Message: fmt.Sprintf("the server did not find out in time whether there is a %s %s; nothing was changed", kind, quotedPath(name))}
	}
	return 0, unknown
}

// parseID reads the number of a user or a group. The highest means "leave it as
// it is" to chown.
func parseID(text string) (int64, bool) {
	n, err := strconv.ParseUint(text, 10, 32)
	return int64(n), err == nil && n != math.MaxUint32 // #nosec G115 -- at most 32 bits
}
