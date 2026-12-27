// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/cenvero/fleet/pkg/proto"
)

var procReplaceFileW = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReplaceFileW")

func init() { fileLinkCount = windowsLinkCount }

// linkCount is not in an os.FileInfo on Windows; editExisting asks the open
// file instead (windowsLinkCount).
func linkCount(os.FileInfo) uint64 { return 1 }

// windowsLinkCount reads how many names the open file has. NTFS hard links
// are refused like Unix ones: an in-place write would change the file under
// its other names, which the edit's checks never saw, and a replacement
// (which takes the new file's identity) would split them apart.
func windowsLinkCount(f *os.File) (uint64, error) {
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &d); err != nil {
		return 0, err
	}
	return uint64(d.NumberOfLinks), nil
}

// checkEditWritable relies on ReplaceFileW, which fails without write access
// to the original.
func checkEditWritable(*os.Root, string) *RPCError { return nil }

// preserveMetadata has nothing to do before the install on Windows:
// ReplaceFileW is asked to carry the original's ACL and attributes over, and
// installEditedTemp reports only what it reads back afterwards.
func preserveMetadata(_, _ *os.File, _ os.FileInfo, _ newAttributes) ([]string, *RPCError) {
	return nil, nil
}

// replaceBlockedReason: ReplaceFileW has no failure that writing the file in
// place would reliably avoid.
func replaceBlockedReason(error) string { return "" }

// installEditedTemp swaps the temp file in with ReplaceFileW, which keeps the
// replaced file's DACL, attributes and alternate data streams; without
// REPLACEFILE_IGNORE_MERGE_ERRORS a failure to carry those over fails the
// call. Its documented list does not include the owner, which may come out as
// the agent's account. So the original's owner, DACL and attributes are read
// before the swap and the installed file's after it, and only those that
// match are reported as preserved.
//
// ReplaceFileW takes paths, which Windows resolves again from the volume
// root, following any junction or symlink on the way, outside the os.Root the
// edit was checked through. So every directory from the volume root down to
// the file's own is held open, without FILE_SHARE_DELETE, for the whole
// install: none of them can be renamed, deleted or replaced by a junction
// meanwhile. Each must be a real directory (not a link), and the deepest
// must be the directory the root opens. The temp file must still be the one
// that was written (tempInfo).
//
// The original's content is kept under a backup name until the swap is done:
// if ReplaceFileW fails after the original has left its name (it reports
// ERROR_UNABLE_TO_MOVE_REPLACEMENT or _2), the original is moved back from
// the backup, and the temp file is removed only once the original is back at
// its name.
func installEditedTemp(root *os.Root, tempRel, finalRel string, tempInfo os.FileInfo) ([]string, *RPCError) {
	replaced := filepath.Join(root.Name(), finalRel)
	replacement := filepath.Join(root.Name(), tempRel)
	// Removed through the root, and only while it is still the temp file:
	// never by a path that a swapped junction could redirect.
	removeTemp := func() { removeIfSame(root, tempRel, tempInfo) }
	unpin, rerr := pinEditDirectory(root, filepath.Dir(finalRel))
	if rerr != nil {
		removeTemp()
		return nil, rerr
	}
	defer unpin()
	if cur, err := root.Lstat(tempRel); err != nil || !os.SameFile(cur, tempInfo) {
		return nil, &RPCError{Code: "temp_replaced", Message: "the edit's temp file was replaced before it could be installed; nothing was changed"}
	}
	id, err := randomTempID()
	if err != nil {
		removeTemp()
		return nil, &RPCError{Code: "internal_error", Message: err.Error()}
	}
	// Named like a temp file, so one left behind by a failure the original
	// could not be moved back from is still swept up in a day, and kept
	// within the longest file name for a file whose own name is long.
	backup := filepath.Join(root.Name(), uploadTempRel(finalRel, id))
	before := readWindowsMetadata(root, finalRel)
	rp, err1 := windows.UTF16PtrFromString(replaced)
	np, err2 := windows.UTF16PtrFromString(replacement)
	bp, err3 := windows.UTF16PtrFromString(backup)
	if err := errors.Join(err1, err2, err3); err != nil {
		removeTemp()
		return nil, &RPCError{Code: "rename_failed", Message: err.Error()}
	}
	r1, _, callErr := procReplaceFileW.Call(uintptr(unsafe.Pointer(rp)), uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(bp)), 0, 0, 0) // #nosec G103 -- NUL-terminated strings kept alive by the call
	if r1 != 0 {
		_ = os.Remove(backup) // the original's old content; best effort
		after := readWindowsMetadata(root, finalRel)
		var kept []string
		for _, k := range []string{"owner", "acl", "attributes"} {
			if v, ok := before[k]; ok && after[k] == v {
				kept = append(kept, k)
			}
		}
		return kept, nil
	}
	return nil, recoverFailedReplace(replaced, replacement, backup, callErr, removeTemp)
}

// recoverFailedReplace puts the original back after a failed ReplaceFileW and
// reports the failure. ReplaceFileW with a backup name leaves the original
// either at its own name (ERROR_UNABLE_TO_REMOVE_REPLACED, _MOVE_REPLACEMENT
// and any failure before it started) or at the backup name
// (_MOVE_REPLACEMENT_2). The new content stays in the temp file until the
// original is back at its name, and is never deleted otherwise.
func recoverFailedReplace(replaced, replacement, backup string, callErr error, removeTemp func()) *RPCError {
	_, replacedErr := os.Lstat(replaced)
	if errors.Is(replacedErr, os.ErrNotExist) {
		if _, err := os.Lstat(backup); err == nil {
			from, err1 := windows.UTF16PtrFromString(backup)
			to, err2 := windows.UTF16PtrFromString(replaced)
			if err1 == nil && err2 == nil && windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH) == nil {
				replacedErr = nil
			}
		}
	}
	if replacedErr == nil {
		removeTemp()
		return &RPCError{Code: "rename_failed", Message: fmt.Sprintf("ReplaceFileW: %v; the file was left as it was", callErr), cause: callErr}
	}
	// The original is not at its name and could not be put back: keep
	// everything there is and say where it is.
	return &RPCError{
		Code:    "rename_failed",
		Message: fmt.Sprintf("ReplaceFileW: %v; the file is no longer at %s and could not be moved back: its new content is in %s and its previous content, if any, in %s. Move one of them into place", callErr, replaced, replacement, backup),
		cause:   callErr,
	}
}

// keptFileAttributes are the attributes an edit should carry over; others
// (archive, temporary, sparse, ...) describe the file's storage or history.
const keptFileAttributes = windows.FILE_ATTRIBUTE_READONLY | windows.FILE_ATTRIBUTE_HIDDEN |
	windows.FILE_ATTRIBUTE_SYSTEM | windows.FILE_ATTRIBUTE_COMPRESSED |
	windows.FILE_ATTRIBUTE_ENCRYPTED | windows.FILE_ATTRIBUTE_NOT_CONTENT_INDEXED

// readWindowsMetadata reads the owner and DACL (as SDDL) and the kept
// attributes of rel through root. Anything that cannot be read is left out,
// so it is never reported as preserved.
func readWindowsMetadata(root *os.Root, rel string) map[string]string {
	out := map[string]string{}
	f, err := root.Open(rel)
	if err != nil {
		return out
	}
	defer f.Close()
	h := windows.Handle(f.Fd())
	if sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION); err == nil {
		out["owner"] = sd.String()
	}
	if sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION); err == nil {
		out["acl"] = sd.String()
	}
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &d); err == nil {
		out["attributes"] = fmt.Sprintf("%#x", d.FileAttributes&keptFileAttributes)
	}
	return out
}

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// reparseTagNameSurrogate marks reparse points that name another file or
// directory (symlinks, junctions), as opposed to ones that only change how a
// file is stored (deduplication, cloud placeholders).
const reparseTagNameSurrogate = 0x20000000

// pinEditDirectory opens every directory from the volume root down to
// root.Name()/dir without FILE_SHARE_DELETE, so that none can be renamed or
// removed (or swapped for a junction) until the returned function closes
// them. A directory on the way that is a symlink or junction is refused, and
// the deepest one must be the directory dir that root opens.
func pinEditDirectory(root *os.Root, dir string) (func(), *RPCError) {
	full := filepath.Join(root.Name(), dir)
	vol := filepath.VolumeName(full)
	var handles []windows.Handle
	unpin := func() {
		for _, h := range handles {
			_ = windows.CloseHandle(h)
		}
	}
	fail := func(format string, args ...any) (func(), *RPCError) {
		unpin()
		return nil, &RPCError{Code: "invalid_path", Message: fmt.Sprintf(format, args...) + "; nothing was changed"}
	}
	path := vol + string(filepath.Separator)
	for _, c := range splitPathComponents(full[len(vol):]) {
		path = filepath.Join(path, c)
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return fail("%s: %v", path, err)
		}
		// FILE_LIST_DIRECTORY is data access, so this open's share mode
		// binds later opens: one asking for DELETE (a rename) is refused.
		h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return fail("cannot hold %s open while the file is replaced (%v)", path, err)
		}
		handles = append(handles, h)
		var tag fileAttributeTagInfo
		if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil { // #nosec G103 -- a fixed-size struct the call fills
			return fail("cannot read %s (%v)", path, err)
		}
		if tag.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return fail("%s is not a directory", path)
		}
		if tag.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && tag.ReparseTag&reparseTagNameSurrogate != 0 {
			return fail("%s is a symlink or junction; give the real path instead", path)
		}
	}
	if len(handles) == 0 {
		return unpin, nil // the volume root itself cannot be renamed
	}
	want, err := root.Open(dir)
	if err != nil {
		return fail("cannot open %s (%v)", full, err)
	}
	defer want.Close()
	var a, b windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(want.Fd()), &a); err != nil {
		return fail("cannot read %s (%v)", full, err)
	}
	if err := windows.GetFileInformationByHandle(handles[len(handles)-1], &b); err != nil {
		return fail("cannot read %s (%v)", full, err)
	}
	if a.VolumeSerialNumber != b.VolumeSerialNumber || a.FileIndexHigh != b.FileIndexHigh || a.FileIndexLow != b.FileIndexLow {
		return fail("%s changed while the edit was being installed", full)
	}
	return unpin, nil
}

// describeFile fills in the mode reported for an edit. Owner and group are
// left empty: Windows describes access with ACLs.
func describeFile(res *proto.FileEditResult, info os.FileInfo) {
	res.Mode = unixModeBits(info.Mode())
}
