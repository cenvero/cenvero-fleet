// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package crypto

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// restrictToOwner has nothing to add to the file mode here.
func restrictToOwner(string) error { return nil }

// checkKeyOwner refuses a private key that belongs to another local user (see
// keyOwnerTrusted). The directory is that of the file itself, not of a symlink
// leading to it.
func checkKeyOwner(path string, info os.FileInfo) error {
	file, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	dirUID := int64(-1)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		if dir, err := os.Stat(filepath.Dir(real)); err == nil {
			if st, ok := dir.Sys().(*syscall.Stat_t); ok {
				dirUID = int64(st.Uid)
			}
		}
	}
	euid := int64(os.Geteuid())
	if keyOwnerTrusted(int64(file.Uid), dirUID, euid) {
		return nil
	}
	return fmt.Errorf("private key %s belongs to another user (uid %d, running as uid %d), who may hold a copy of it; "+
		"if the key is yours, run `chown %d %s`", path, file.Uid, euid, euid, path)
}
