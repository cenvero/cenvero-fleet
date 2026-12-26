// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const oNonBlock = 0

// An os.FileInfo has no owner, link count or permissions on Windows. What it
// has is enough to rule a file out; privateFile, exclusiveFile and staleTempOurs
// then ask the open file.
func privateToAgent(info os.FileInfo) bool   { return info.Mode().IsRegular() }
func exclusivelyOwned(info os.FileInfo) bool { return info.Mode().IsRegular() }

// privateFile reports whether the open file f is one only this agent can have
// written: owned by its account, with no second name, and writable by nobody
// but that account, SYSTEM and the administrators. In a folder where other users
// may change files, new files inherit that, so an upload there starts afresh
// after an agent restart instead of being resumed.
func privateFile(f *os.File, info os.FileInfo) bool {
	return exclusiveFile(f, info) && ownedByAgent(f, true)
}

// exclusiveFile is the check made just before an upload is installed: the temp
// file, which this process created or vetted, has no second name. The owner is
// not compared: a file server may put a file under another account than the one
// that created it.
func exclusiveFile(f *os.File, info os.FileInfo) bool {
	links, err := windowsLinkCount(f)
	return err == nil && links == 1 && info.Mode().IsRegular()
}

// staleTempOurs reports whether rel, an old temp file, is the agent's to delete.
func staleTempOurs(root *os.Root, rel string) bool {
	f, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && exclusiveFile(f, info) && ownedByAgent(f, false)
}

// sameInode reports whether two stats of names or files beneath root describe
// the same file. Not every file system gives a file an identity that lasts: on
// FAT and exFAT it can change with a rename, and a network share may report
// another one, or none, in a folder listing. There, two stats that differ are
// not held against the file; see lastingFileIDs.
func sameInode(root *os.Root, a, b os.FileInfo) bool {
	return os.SameFile(a, b) || !lastingFileIDs(root)
}

// lastingFileIDs reports whether root is on a local volume whose files keep
// their identity (NTFS and ReFS do).
func lastingFileIDs(root *os.Root) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	h := windows.Handle(dir.Fd())
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil || flags&windows.FILE_SUPPORTS_OPEN_BY_FILE_ID == 0 {
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0) // #nosec G115 -- a constant size
	return err == nil && int(n) < len(buf) && !strings.HasPrefix(windows.UTF16ToString(buf[:n]), `\\?\UNC\`)
}

// agentSID is the account the agent runs as.
var agentSID = sync.OnceValues(func() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid.Copy()
})

// changesFile are the rights with which an account can change a file's content
// or give itself the right to.
const changesFile = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// ownedByAgent reports whether f belongs to the agent's account. Windows gives
// the files of an elevated administrator, and of SYSTEM, to the administrators
// group, so that counts when the agent is one. With alone set, nobody else may
// be able to change the file. Anything that cannot be read counts as a no.
func ownedByAgent(f *os.File, alone bool) bool {
	me, err := agentSID()
	if err != nil {
		return false
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	if !owner.Equals(me) && (!owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) || !windows.GetCurrentProcessToken().IsElevated()) {
		return false
	}
	if !alone {
		return true
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil { // no list at all lets everyone in
		return false
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false // a conditional entry: do not guess
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) // #nosec G103 -- an allowed entry ends with its SID
		if ace.Mask&changesFile != 0 && !sid.Equals(me) && !sid.IsWellKnown(windows.WinLocalSystemSid) &&
			!sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !sid.IsWellKnown(windows.WinCreatorOwnerRightsSid) {
			return false
		}
	}
	return true
}

// sameOwnerAndChangeTime has no owner, group or status-change time in an
// os.FileInfo to compare here (Windows keeps the owner in the security
// descriptor), so only what originalUnchanged compares besides it (identity,
// size, modification time and mode) is checked.
func sameOwnerAndChangeTime(os.FileInfo, os.FileInfo) bool { return true }

// fileVersion cannot tell here: an os.FileInfo has no file ID or change time.
func fileVersion(os.FileInfo) string { return "" }
