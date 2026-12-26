// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appsock

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// primaryFolder has a folder of its own for the socket: the access list has to
// be in place before the socket exists, and data/ holds other files too.
func primaryFolder(configDir string) folder {
	return folder{dir: filepath.Join(configDir, "data", "app"), name: "app.sock", ours: true}
}

func userTag() string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "user"
	}
	return user.User.Sid.String()
}

// prepareFolder makes the socket's folder and gives it an access list that
// admits the user, SYSTEM and the administrators. The socket inherits it, and
// Windows requires write access to a socket's file to connect to it. A disk
// without access lists cannot hold the socket.
func prepareFolder(place folder) error {
	if err := os.MkdirAll(place.dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(place.dir)
	if err != nil {
		return err
	}
	if info.Mode().Type() != os.ModeDir {
		return fmt.Errorf("%s is not a folder", place.dir)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("look up the current user: %w", err)
	}
	// The owner of a folder can always change its access list, so a folder
	// someone else made first will not do.
	current, err := windows.GetNamedSecurityInfo(place.dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read who owns %s: %w", place.dir, err)
	}
	owner, _, err := current.Owner()
	if err != nil {
		return fmt.Errorf("read who owns %s: %w", place.dir, err)
	}
	if !owner.Equals(user.User.Sid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !owner.IsWellKnown(windows.WinLocalSystemSid) {
		return fmt.Errorf("%s belongs to another user", place.dir)
	}
	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return fmt.Errorf("build access list: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("build access list: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(place.dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("restrict access to %s: %w", place.dir, err)
	}
	return nil
}

// restrictSocket has nothing to do: the socket has the access list of its
// folder.
func restrictSocket(string) error { return nil }

// checkPeer has nothing to do either: Windows checked the access list when the
// peer connected.
func checkPeer(*net.UnixConn) error { return nil }
