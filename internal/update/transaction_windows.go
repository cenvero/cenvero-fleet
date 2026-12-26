// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package update

import "os"

func openUpdateLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed name under the config dir
}

// checkTrustedOwner has no Windows equivalent here: file ownership and ACLs
// are not inspected, so Windows relies on the path, symlink and SHA-256 checks.
func checkTrustedOwner(string, os.FileInfo) error { return nil }

// preserveOwner is a no-op on Windows; the replacement inherits the ACL of the
// directory it is created in.
func preserveOwner(string, os.FileInfo) {}

// pathOwnerUID has no Windows equivalent; Windows runs never move the update
// state out of the config dir.
func pathOwnerUID(path string) (int, bool, error) {
	_, err := os.Stat(path)
	return 0, false, err
}

// checkTrustedAncestor is not used on Windows (see pathOwnerUID).
func checkTrustedAncestor(string, os.FileInfo) error { return nil }
