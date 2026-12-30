// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// AtomicLocalFile is a file being assembled under an opened destination root.
// Commit atomically replaces the destination directory entry, so a symlink
// planted at the final path is replaced rather than followed.
type AtomicLocalFile struct {
	root     *os.Root
	file     *os.File
	tempRel  string
	finalRel string
	ownsRoot bool
	closed   bool
	// dir is the directory the sidecar was created in, when that is below
	// root, so the sidecar can be removed even after a directory on the way
	// to it was replaced.
	dir *os.Root
	// scratch marks a sidecar under a random name, used because something
	// that is not ours holds the resumable name. Nothing can find it again,
	// so CloseKeep removes it instead of leaving it behind.
	scratch bool
	// kept is set once CloseKeep left the sidecar on disk.
	kept bool
}

// File returns the descriptor used to assemble the destination.
func (f *AtomicLocalFile) File() *os.File { return f.file }

// Commit syncs and closes the sidecar, then atomically installs it at the final
// name. os.Root.Rename acts on the destination entry and never opens it. When
// any step fails the sidecar is removed: it is a complete hidden copy that
// nothing would look for again.
func (f *AtomicLocalFile) Commit() error {
	if f == nil || f.closed {
		return fmt.Errorf("atomic destination is already closed")
	}
	err := f.file.Sync()
	if err == nil {
		err = f.file.Close()
		f.file = nil
	}
	if err == nil {
		err = f.root.Rename(f.tempRel, f.finalRel)
	}
	if err != nil {
		_ = f.close(true)
		return err
	}
	return f.close(false)
}

// CloseKeep closes an incomplete sidecar but leaves it available for a resumed
// download. It always joins descriptor lifetime before returning. A sidecar no
// later run could find (see scratch) is removed instead.
func (f *AtomicLocalFile) CloseKeep() error {
	if f == nil {
		return nil
	}
	if !f.closed && !f.scratch {
		f.kept = true
	}
	return f.close(f.scratch)
}

// KeptPartial returns the name of the sidecar CloseKeep left beside the
// destination for a later run to resume, or "" when none is left.
func (f *AtomicLocalFile) KeptPartial() string {
	if f == nil || !f.kept {
		return ""
	}
	return filepath.Base(f.tempRel)
}

// staleSidecarAge is how long the sidecar of an interrupted download is kept
// for a later run to resume. Its name includes the remote file's size and
// mtime, so once that file changes nothing would ever look for it again.
const staleSidecarAge = 7 * 24 * time.Hour

const (
	sidecarReapInterval   = 5 * time.Minute
	maxSidecarReapDirs    = 1024
	maxSidecarReapEntries = 20000
)

var (
	sidecarReapMu   sync.Mutex
	sidecarReapLast = map[string]time.Time{}
)

// reapStaleSidecars removes sidecars nothing has written to for
// staleSidecarAge from f's directory. It only ever removes a regular file with
// a sidecar's exact name shape that this user owns and that has no other name,
// looks at a directory at most once per sidecarReapInterval, and ignores
// failures: tidying up must not stop a download.
func (f *AtomicLocalFile) reapStaleSidecars(now time.Time) {
	dir := filepath.Dir(f.tempRel)
	key := filepath.Join(f.root.Name(), dir)
	sidecarReapMu.Lock()
	last, seen := sidecarReapLast[key]
	if seen && now.Sub(last) < sidecarReapInterval && !now.Before(last) {
		sidecarReapMu.Unlock()
		return
	}
	if len(sidecarReapLast) >= maxSidecarReapDirs {
		clear(sidecarReapLast)
	}
	sidecarReapLast[key] = now
	sidecarReapMu.Unlock()

	d, err := f.root.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	for read := 0; read < maxSidecarReapEntries; {
		names, err := d.Readdirnames(1000)
		read += len(names)
		for _, name := range names {
			if !isSidecarName(name) || name == filepath.Base(f.tempRel) {
				continue
			}
			rel := filepath.Join(dir, name)
			info, err := f.root.Lstat(rel)
			if err != nil || !info.Mode().IsRegular() || !ownedWithOneLink(info) || now.Sub(info.ModTime()) < staleSidecarAge {
				continue
			}
			_ = f.root.Remove(rel)
		}
		if err != nil || len(names) == 0 {
			return
		}
	}
}

// isSidecarName reports whether name has the shape of a sidecar made for a
// generated transfer id: ".<name>.fleet-<32 hex digits>.part".
func isSidecarName(name string) bool {
	rest, ok := strings.CutSuffix(name, ".part")
	if !ok || !strings.HasPrefix(rest, ".") {
		return false
	}
	i := strings.LastIndex(rest, ".fleet-")
	if i < 1 {
		return false
	}
	id := rest[i+len(".fleet-"):]
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 16 && id == strings.ToLower(id)
}

// Abort closes and removes an incomplete sidecar. It is used for non-resumable
// local copy/archive writes so failed operations do not leave debris.
func (f *AtomicLocalFile) Abort() error { return f.close(true) }

func (f *AtomicLocalFile) close(remove bool) error {
	if f == nil || f.closed {
		return nil
	}
	f.closed = true
	var first error
	if f.file != nil {
		if err := f.file.Close(); err != nil {
			first = err
		}
		f.file = nil
	}
	if remove {
		root, name := f.root, f.tempRel
		if f.dir != nil {
			root, name = f.dir, filepath.Base(f.tempRel)
		}
		if err := root.Remove(name); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	if f.dir != nil {
		_ = f.dir.Close()
	}
	if f.ownsRoot {
		if err := f.root.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// SafeTransferID reports whether id is a bounded, single ASCII component. IDs
// are used in resumable sidecar names and must never contribute path syntax.
func SafeTransferID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func randomLocalTransferID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// openVerifiedLocalDir opens path as a descriptor-backed root and verifies that
// the entry opened is the same directory that was inspected. This closes the
// final-component lstat/open race for destination roots. For a link see
// OpenLocalFolderIn.
func openVerifiedLocalDir(path string, perm os.FileMode) (*os.Root, error) {
	clean := filepath.Clean(path)
	parent, base := filepath.Dir(clean), filepath.Base(clean)
	// The parent of "/", a Windows drive ("C:\") or a share is itself.
	if clean == parent || base == "." {
		return os.OpenRoot(clean)
	}
	// Security: path is a destination the caller already chose and validated
	// (operator input, a web UI path vetted by the protected-path guard, or a
	// private staging directory); this helper only confines what happens
	// beneath it.
	// codeql[go/path-injection] operator-chosen or private staging directory; everything beneath it is opened through os.Root and symlinks are refused
	if err := os.MkdirAll(parent, perm); err != nil {
		return nil, err
	}
	pr, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	return OpenLocalFolderIn(pr, base, clean, perm)
}

// OpenLocalRoot opens the folder dir, following links.
func OpenLocalRoot(dir string) (*os.Root, error) {
	// Only a folder is opened: opening a FIFO would wait for a writer.
	// codeql[go/path-injection] operator-chosen folder; where protected locations are refused, the path was checked before this, and the opened folder is checked again
	info, err := os.Stat(dir) // #nosec G703 -- operator-selected local path
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOTDIR}
	}
	// codeql[go/path-injection] as above
	return os.OpenRoot(dir) // #nosec G703 -- operator-selected local path; what was opened is checked by the caller
}

// OpenLocalFolder opens the folder dir (see OpenLocalFolderIn). With create a
// missing folder is made with perm, and missing ones above it too. Each is made
// through the handle of the folder it goes in, once check let it pass. The
// caller checks the folder returned.
func OpenLocalFolder(dir string, perm os.FileMode, create bool, check LocalEntryCheck) (*os.Root, error) {
	above, name := filepath.Dir(dir), filepath.Base(dir)
	if above == dir {
		return OpenLocalRoot(dir)
	}
	parent, err := OpenLocalRoot(above)
	if create && errors.Is(err, fs.ErrNotExist) {
		parent, err = OpenLocalFolder(above, perm, true, check)
	}
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if err := check(parent, name); err != nil {
		return nil, err
	}
	if !create {
		if _, err := parent.Lstat(name); err != nil {
			return nil, LocalPathError("open", dir, err)
		}
	}
	return OpenLocalFolderIn(parent, name, dir, perm)
}

// OpenLocalFolderIn is OpenLocalDirIn for a folder the operator named, which is
// often a link: /tmp on macOS, or one to a project on another disk. The link is
// followed, as cp and scp do, when it belongs to this user or to the system.
// One of another user, in a shared folder, could lead anywhere and is refused.
func OpenLocalFolderIn(parent *os.Root, name, path string, perm os.FileMode) (*os.Root, error) {
	link, err := parent.Lstat(name)
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		return OpenLocalDirIn(parent, name, path, perm)
	}
	if !ownLink(link) {
		return nil, fmt.Errorf("refusing to follow the link %q: it belongs to another user", path)
	}
	// codeql[go/path-injection] operator-chosen folder; the link belongs to the operator or the system, and everything beneath it is opened through os.Root
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%q does not lead to a folder", path)
	}
	// codeql[go/path-injection] as above
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if now, err := parent.Lstat(name); err != nil || !os.SameFile(link, now) {
		_ = root.Close()
		return nil, fmt.Errorf("the link %q changed while it was opened", path)
	}
	return root, nil
}

// OpenLocalDirIn opens the folder name of the opened folder parent as a root of
// its own, creating it with perm when it is missing. A symlink is refused, and
// so is an entry that was replaced while it was being opened. path is what
// errors call the folder.
func OpenLocalDirIn(parent *os.Root, name, path string, perm os.FileMode) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if os.IsNotExist(err) {
		if err := parent.Mkdir(name, perm); err != nil && !os.IsExist(err) {
			return nil, err
		}
		info, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("refusing non-directory or symlink destination root %q", path)
	}
	r, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := r.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("destination root changed while opening %q", path)
	}
	return r, nil
}

// LocalPathError gives an error of an operation on an opened folder the
// operation and full path it was about: os.Root only knows the entry's name.
func LocalPathError(op, path string, err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return &os.PathError{Op: op, Path: path, Err: pe.Err}
	}
	return err
}

// OpenAtomicLocalFile opens a resumable atomic sidecar beside path.
func OpenAtomicLocalFile(path, transferID string, perm os.FileMode) (*AtomicLocalFile, error) {
	clean := filepath.Clean(path)
	root, err := openVerifiedLocalDir(filepath.Dir(clean), 0o750)
	if err != nil {
		return nil, err
	}
	f, err := openAtomicLocalFileInRoot(root, filepath.Base(clean), transferID, perm, true)
	if err != nil {
		_ = root.Close()
	}
	return f, err
}

// openAtomicLocalFileInRoot opens a resumable atomic sidecar at rel beneath root.
// Every intermediate lookup is performed by os.Root, which rejects symlink
// traversal outside it even if entries are swapped concurrently.
func openAtomicLocalFileInRoot(root *os.Root, rel, transferID string, perm os.FileMode, ownsRoot bool) (*AtomicLocalFile, error) {
	if !safeRel(rel) || !SafeTransferID(transferID) {
		return nil, fmt.Errorf("invalid atomic destination or transfer id")
	}
	rel = filepath.Clean(rel)
	dir, base := filepath.Dir(rel), filepath.Base(rel)
	if !SafeComponent(base) {
		return nil, fmt.Errorf("invalid destination component %q", base)
	}
	if dir != "." {
		if err := root.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create destination directory: %w", err)
		}
	}
	tempBase := sidecarName(base, transferID)
	if !SafeComponent(tempBase) {
		return nil, fmt.Errorf("invalid composed transfer path")
	}
	tempRel := filepath.Join(dir, tempBase)
	file, err := openOwnSidecar(root, tempRel, perm)
	scratch := false
	if errors.Is(err, errForeignSidecar) || errors.Is(err, os.ErrExist) {
		// The resumable name is taken by something this user did not create
		// for this transfer (another user's file, a hard link, a symlink...)
		// or was taken just now. Never write into it: assemble under a fresh
		// random name instead, which cannot be resumed.
		id, rerr := randomLocalTransferID()
		if rerr != nil {
			return nil, rerr
		}
		tempRel = filepath.Join(dir, sidecarName(base, id))
		file, err = root.OpenFile(tempRel, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
		scratch = true
	}
	if err != nil {
		return nil, fmt.Errorf("open atomic sidecar: %w", err)
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("atomic sidecar is not a regular file")
	}
	f := &AtomicLocalFile{root: root, file: file, tempRel: tempRel, finalRel: rel, ownsRoot: ownsRoot, scratch: scratch}
	if dir != "." {
		if held, err := root.OpenRoot(dir); err == nil {
			if entry, err := held.Lstat(filepath.Base(tempRel)); err == nil && os.SameFile(entry, info) {
				f.dir = held
			} else {
				_ = held.Close()
			}
		}
	}
	return f, nil
}

// maxNameBytes is the longest file name common filesystems accept.
const maxNameBytes = 255

// sidecarName is the name of the hidden file a transfer to base is assembled
// in. A name too long to carry the additions is replaced by a hash of it, so
// the result still depends only on base and id and can be resumed.
func sidecarName(base, id string) string {
	name := "." + base + ".fleet-" + id + ".part"
	if len(name) <= maxNameBytes {
		return name
	}
	sum := sha256.Sum256([]byte(base))
	return "." + hex.EncodeToString(sum[:16]) + ".fleet-" + id + ".part"
}

// errForeignSidecar reports that the sidecar name holds a file that must not be
// reused.
var errForeignSidecar = errors.New("the resumable sidecar name holds a file this transfer must not reuse")

// openOwnSidecar opens the sidecar at tempRel: a new one, created exclusively,
// or one an earlier run of the same transfer left behind. Sidecar names are
// predictable (they are derived from the transfer so that a later run can
// resume), so anyone who can write the directory can create one first. An
// existing file is reused only when the descriptor opened is the regular file
// that was inspected, this user owns it, nobody else can read or write it and
// it has no other name (a planted hard link to another of this user's files
// would otherwise be overwritten). Anything else is errForeignSidecar.
func openOwnSidecar(root *os.Root, tempRel string, perm os.FileMode) (*os.File, error) {
	before, err := root.Lstat(tempRel)
	if os.IsNotExist(err) {
		return root.OpenFile(tempRel, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
	}
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, errForeignSidecar
	}
	// Non-blocking: a FIFO swapped in after the Lstat must not hang the open.
	file, err := root.OpenFile(tempRel, os.O_RDWR|oNoFollow|nonBlockingOpenFlag(), 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errForeignSidecar
		}
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) ||
		!privateToOwner(after) || !ownedWithOneLink(after) {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errForeignSidecar
	}
	return file, nil
}

// privateToOwner reports whether no permission bit grants group or others
// access. Windows reports every writable file as 0666 and has no such bits to
// check, so there it reports true.
func privateToOwner(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0o077 == 0
}

// ownedWithOneLink reports whether info is owned by this process's effective
// user and has exactly one name. It reads the platform stat structure by field
// name because this file is built for every platform. Windows reports neither
// owner nor link count there and returns true; elsewhere a structure without
// them returns false, so nothing is reused unchecked.
func ownedWithOneLink(info os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	v := reflect.ValueOf(info.Sys())
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return false
	}
	uid, nlink := v.FieldByName("Uid"), v.FieldByName("Nlink")
	if !uid.IsValid() || !nlink.IsValid() || !uid.CanUint() || !nlink.CanUint() {
		return false
	}
	euid := os.Geteuid()
	return euid >= 0 && uid.Uint() == uint64(euid) && nlink.Uint() == 1
}

// nonBlockingOpenFlag is O_NONBLOCK where it keeps open(2) of a FIFO or
// device from waiting (it changes nothing for a regular file), and 0 on
// Windows, which has no such flag.
func nonBlockingOpenFlag() int {
	if runtime.GOOS == "windows" {
		return 0
	}
	return syscall.O_NONBLOCK
}

// localUmask is the controller process's file-creation mask, learned once.
// Chmod, unlike creating a file, ignores the umask, so a mode taken from
// elsewhere (a download keeps the remote file's permissions) is filtered
// through it, as cp does. A variable so tests can pin it.
var localUmask = sync.OnceValue(readProcessUmask)

// readProcessUmask reads the umask without changing it (umask(2) can only be
// read by setting it, which would race every concurrent file creation). Linux
// reports it in /proc; elsewhere a file created asking for every permission
// shows what the mask removes. It returns 0 on Windows, where only the
// owner-write bit of a mode has any effect, and the strict 077 if it cannot
// tell.
func readProcessUmask() os.FileMode {
	if runtime.GOOS == "windows" {
		return 0
	}
	if runtime.GOOS == "linux" {
		if data, err := fsx.ReadFile("/proc/self/status"); err == nil {
			for line := range strings.SplitSeq(string(data), "\n") {
				if v, ok := strings.CutPrefix(line, "Umask:"); ok {
					if m, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32); err == nil {
						return os.FileMode(m) & os.ModePerm
					}
				}
			}
		}
	}
	const strict = os.FileMode(0o077)
	dir, err := os.MkdirTemp("", "fleet-umask-")
	if err != nil {
		return strict
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return strict
	}
	defer root.Close()
	// An empty file in a private directory, asking for every permission bit to
	// see which ones the umask takes away.
	f, err := root.OpenFile("probe", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o777)
	if err != nil {
		return strict
	}
	info, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return strict
	}
	return 0o777 &^ info.Mode().Perm()
}

// openLocalRegular opens path through a verified parent descriptor, refuses
// symlinks and special files, and verifies the entry did not change between
// inspection and open.
func openLocalRegular(path string) (*os.File, os.FileInfo, error) {
	clean := filepath.Clean(path)
	root, err := openVerifiedLocalDir(filepath.Dir(clean), 0o750)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return OpenLocalRegularIn(root, filepath.Base(clean), path)
}

// OpenLocalRegularIn opens the regular file name of the opened folder dir for
// reading. Symlinks and special files are refused, and so is an entry that was
// replaced while it was being opened. path is what errors call the file.
func OpenLocalRegularIn(dir *os.Root, name, path string) (*os.File, os.FileInfo, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("refusing to copy non-regular or symlink source %q", path)
	}
	// Non-blocking: a FIFO swapped in after the Lstat must not hang the open.
	file, err := dir.OpenFile(name, os.O_RDONLY|oNoFollow|nonBlockingOpenFlag(), 0)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		_ = file.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("source changed while opening %q", path)
	}
	return file, after, nil
}

// CopyLocalFileAtomic copies a regular file and atomically replaces dst. Source
// symlinks are refused and the source is held by descriptor for the whole copy.
func CopyLocalFileAtomic(src, dst string, mode os.FileMode) error {
	in, info, err := openLocalRegular(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := CreateAtomicLocalFile(dst, mode.Perm())
	if err != nil {
		return err
	}
	return out.installCopy(in, info.Mode().Perm())
}

// CopyLocalFileIn is CopyLocalFileAtomic for an opened regular file and the
// opened folder dir the copy is placed in as name.
func CopyLocalFileIn(in *os.File, perm os.FileMode, dir *os.Root, name string) error {
	out, err := CreateAtomicLocalFileIn(dir, name, perm.Perm())
	if err != nil {
		return err
	}
	return out.installCopy(in, perm.Perm())
}

// installCopy fills f from in, gives it perm and installs it, or removes it.
func (f *AtomicLocalFile) installCopy(in *os.File, perm os.FileMode) error {
	defer f.Abort()
	if _, err := io.Copy(f.File(), in); err != nil {
		return err
	}
	fsx.CarryMark(in, f.File())
	if err := f.File().Chmod(perm); err != nil {
		return err
	}
	return f.Commit()
}

// CopyLocalTreeAtomic recursively merges src into dst. Both source and
// destination traversal are rooted at verified directory descriptors and every
// destination file is installed atomically.
func CopyLocalTreeAtomic(src, dst string) error {
	// Security: src and dst are operator-chosen controller paths (web UI
	// callers vet both with cleanLocalTree and the protected-path guard);
	// everything beneath them is walked through os.Root and symlinks are
	// refused.
	// codeql[go/path-injection] operator-chosen or private staging directory; everything beneath it is opened through os.Root and symlinks are refused
	srcInfo, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 || !srcInfo.IsDir() {
		return fmt.Errorf("refusing non-directory or symlink source %q", src)
	}
	if err := refuseCopyIntoItself(src, dst, srcInfo); err != nil {
		return err
	}
	srcRoot, err := openVerifiedLocalDir(src, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}
	defer srcRoot.Close()
	dstRoot, err := openVerifiedLocalDir(dst, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}
	defer dstRoot.Close()
	return CopyLocalTreeIn(srcRoot, dstRoot, nil, nil)
}

// LocalEntryCheck decides whether an operation on a tree may go on. It is given
// each folder once it is open, with an empty name, and then the name of each
// entry of that folder before the operation touches it.
type LocalEntryCheck func(dir *os.Root, name string) error

// CopyLocalTreeIn is CopyLocalTreeAtomic for two opened folders. Every folder
// on the way is worked on through its own handle; checkSrc and checkDst (nil:
// no check) see the source and destination ones.
func CopyLocalTreeIn(src, dst *os.Root, checkSrc, checkDst LocalEntryCheck) error {
	pass := func(*os.Root, string) error { return nil }
	c := localTreeCopy{src: src, dst: dst, checkSrc: checkSrc, checkDst: checkDst}
	if c.checkSrc == nil {
		c.checkSrc = pass
	}
	if c.checkDst == nil {
		c.checkDst = pass
	}
	var err error
	if c.dstInfo, err = dst.Stat("."); err != nil {
		return err
	}
	srcInfo, err := src.Stat(".")
	if err != nil {
		return err
	}
	return c.folder(".", srcInfo)
}

type localTreeCopy struct {
	src, dst           *os.Root
	dstInfo            os.FileInfo
	checkSrc, checkDst LocalEntryCheck
}

// refuseCopyIntoItself refuses a destination that is the source directory or
// lies below it: the copy would find its own output and nest it again until
// the names get too long. Directories are compared by identity, so a link or
// another spelling of the path makes no difference. Nothing is created first.
func refuseCopyIntoItself(src, dst string, srcInfo os.FileInfo) error {
	dir, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	// The destination may not exist yet: start at its closest existing parent.
	for {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
	for {
		// codeql[go/path-injection] operator-chosen or private staging directory; only its identity is compared
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, srcInfo) {
			return fmt.Errorf("cannot copy %q into itself (%q)", src, dst)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// folder copies the source folder rel, which was listed as want, into the
// folder of the same name below the destination. Both are resolved from the
// roots, so a link inside the destination tree is followed there as before, but
// everything after that goes through the two folders that were opened. They are
// closed again before the subfolders are copied: a deep tree must not run out
// of descriptors.
func (c *localTreeCopy) folder(rel string, want os.FileInfo) error {
	if os.SameFile(want, c.dstInfo) {
		return fmt.Errorf("cannot copy %q into itself (%q)", c.src.Name(), c.dst.Name())
	}
	dirs, err := c.files(rel, want)
	if err != nil {
		return err
	}
	for _, info := range dirs {
		if err := c.folder(filepath.Join(rel, info.Name()), info); err != nil {
			return err
		}
	}
	return nil
}

// files copies the files of one folder, creates its subfolders and returns
// those.
func (c *localTreeCopy) files(rel string, want os.FileInfo) ([]os.FileInfo, error) {
	from, err := c.src.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	defer from.Close()
	if got, err := from.Stat("."); err != nil {
		return nil, err
	} else if !os.SameFile(want, got) {
		return nil, fmt.Errorf("source changed while opening %q", rel)
	}
	if err := c.checkSrc(from, ""); err != nil {
		return nil, err
	}
	to, err := c.dst.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	defer to.Close()
	if err := c.checkDst(to, ""); err != nil {
		return nil, err
	}
	list, err := from.Open(".")
	if err != nil {
		return nil, err
	}
	names, err := list.Readdirnames(-1)
	closeErr := list.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	var dirs []os.FileInfo
	for _, name := range names {
		entry := filepath.Join(rel, name)
		info, err := from.Lstat(name)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing symlink in local copy tree: %s", entry)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("refusing non-regular file in local copy tree: %s", entry)
		}
		if err := c.checkSrc(from, name); err != nil {
			return nil, err
		}
		if err := c.checkDst(to, name); err != nil {
			return nil, err
		}
		if info.IsDir() {
			// One that is there already is merged into; files refuses, on
			// opening it, whatever is not a folder.
			if err := to.Mkdir(name, info.Mode().Perm()); err != nil && !os.IsExist(err) {
				return nil, err
			} else if err == nil {
				carryFolderMark(from, to, name)
			}
			dirs = append(dirs, info)
			continue
		}
		if err := copyLocalEntry(from, to, name, entry); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}

// carryFolderMark is fsx.CarryMark for the folder name, which was just made in to.
func carryFolderMark(from, to *os.Root, name string) {
	dir, err := from.Open(name)
	if err != nil {
		return
	}
	defer dir.Close()
	if fsx.IsForeign(dir) {
		markFolder(to, name)
	}
}

func copyLocalEntry(from, to *os.Root, name, path string) error {
	in, info, err := OpenLocalRegularIn(from, name, path)
	if err != nil {
		return err
	}
	defer in.Close()
	return CopyLocalFileIn(in, info.Mode().Perm(), to, name)
}

// CreateAtomicLocalFile opens a one-shot atomic destination with a random
// sidecar identifier. Callers should Commit on success or Abort on failure.
func CreateAtomicLocalFile(path string, perm os.FileMode) (*AtomicLocalFile, error) {
	id, err := randomLocalTransferID()
	if err != nil {
		return nil, err
	}
	return OpenAtomicLocalFile(path, id, perm)
}

// CreateAtomicLocalFileIn is CreateAtomicLocalFile for the file name of the
// opened folder dir, which stays the caller's to close after the file.
func CreateAtomicLocalFileIn(dir *os.Root, name string, perm os.FileMode) (*AtomicLocalFile, error) {
	id, err := randomLocalTransferID()
	if err != nil {
		return nil, err
	}
	return openAtomicLocalFileInRoot(dir, name, id, perm, false)
}
