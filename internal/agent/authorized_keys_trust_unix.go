// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// authorizedKeysTrust looks for a way another local user could add a key to
// path, as sshd's StrictModes does: whoever can write the file, or a directory
// above it, decides who controls this agent.
//
// refuse is set when any user on the host can (the file or a directory is
// world-writable); no key is accepted then. Where only some particular user or
// group can, warnings say so: that may be how the operator wants it, and an
// agent that already runs that way must stay reachable. A path that cannot be
// examined yields nothing here; reading it reports the problem.
func authorizedKeysTrust(path string) (refuse error, warnings []string) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, nil
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, nil
	}
	euid := uint32(os.Geteuid()) // #nosec G115 -- a uid
	check := func(what, name string) {
		info, err := os.Stat(name)
		if err != nil {
			return
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return
		}
		if st.Uid != 0 && st.Uid != euid {
			warnings = append(warnings, fmt.Sprintf("%s %s belongs to uid %d, who can use it to add a key for this agent", what, name, st.Uid))
		}
		if info.IsDir() && info.Mode()&os.ModeSticky != 0 {
			return // others can add names here but not replace this one
		}
		switch mode := info.Mode().Perm(); {
		case mode&0o002 != 0:
			if refuse == nil {
				refuse = fmt.Errorf("%s %s can be written by every local user (mode %#o), who could add a key for this agent; run `chmod o-w %s`", what, name, mode, name)
			}
		case mode&0o020 != 0 && st.Gid != 0 && st.Gid != st.Uid:
			// A group with its owner's number is that user's private group.
			warnings = append(warnings, fmt.Sprintf("%s %s can be written by group %d (mode %#o), whose members could add a key for this agent", what, name, st.Gid, mode))
		}
	}
	check("authorized keys file", real)
	seen := make(map[string]bool)
	for _, dir := range []string{filepath.Dir(real), filepath.Dir(path)} {
		for ; !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			check("directory", dir)
		}
	}
	return refuse, warnings
}
