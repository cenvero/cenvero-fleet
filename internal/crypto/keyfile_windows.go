// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package crypto

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// restrictToOwner replaces the access list path inherited from its folder with
// one that admits only the current user, SYSTEM and the Administrators group.
// Go's 0600 does not limit who can read a file on Windows. The list belongs to
// the file, so it stays with it through a hard link or a rename.
func restrictToOwner(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("look up the current user: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return fmt.Errorf("build access list: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("build access list: %w", err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return nil // a volume without access lists (FAT, some network shares)
	}
	return err
}

// checkKeyOwner is not implemented here: os.FileInfo carries no owner.
func checkKeyOwner(string, os.FileInfo) error { return nil }
