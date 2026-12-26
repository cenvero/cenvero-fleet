// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/cenvero/fleet/internal/core"
)

// Changes to the controller's own files.
//
// cleanLocal and its variants approve a path, and what a path leads to can
// change right after: another request, or another user of a shared folder, can
// put a link into a protected location in place of one of its folders. So no
// change acts on the approved path. The folder the entry is in is opened first,
// the folder that was opened is checked by what it is rather than by its name,
// and the change is then made through that handle with the entry's name alone.

// openLocalParent opens the folder of an approved path for a change to the
// entry name in it. Links in the folder's path are followed, as the system
// does; what they led to is checked. tree also refuses an entry that contains a
// protected location, for changes to a whole tree. The caller closes root.
func (s *Server) openLocalParent(clean string, tree bool) (root *os.Root, name string, err error) {
	return s.openLocalEntry(clean, tree, func(_ localGuard, dir string) (*os.Root, error) {
		return openFolderRoot(dir)
	})
}

// openLocalTarget is openLocalParent for an entry that is read or written as a
// whole file. As everywhere in core, a folder that is a link must belong to this
// user or the system then. create makes missing folders.
func (s *Server) openLocalTarget(clean string, tree, create bool) (root *os.Root, name string, err error) {
	return s.openLocalEntry(clean, tree, func(g localGuard, dir string) (*os.Root, error) {
		return g.openFolder(dir, 0o750, create)
	})
}

func (s *Server) openLocalEntry(clean string, tree bool, open func(g localGuard, dir string) (*os.Root, error)) (*os.Root, string, error) {
	if localOpenHook != nil {
		localOpenHook(clean)
	}
	g := s.pathGuard()
	if g.unavailable != nil {
		return nil, "", g.unavailable
	}
	dir, name := filepath.Dir(clean), filepath.Base(clean)
	if dir == clean {
		return nil, "", fmt.Errorf("refusing to change %s: it is not inside a folder", clean)
	}
	root, err := open(g, dir)
	if err != nil {
		return nil, "", err
	}
	if err := g.checkOpened(root, name, tree); err != nil {
		_ = root.Close()
		return nil, "", err
	}
	return root, name, nil
}

// openLocalTree opens an approved folder whose whole content is copied or
// written to. Another user's link is refused; create makes the folder, with
// perm, and the folders above it.
func (s *Server) openLocalTree(clean string, perm os.FileMode, create bool) (*os.Root, error) {
	if localOpenHook != nil {
		localOpenHook(clean)
	}
	g := s.pathGuard()
	if g.unavailable != nil {
		return nil, g.unavailable
	}
	root, err := g.openFolder(clean, perm, create)
	if err != nil {
		return nil, err
	}
	if err := g.checkOpened(root, "", true); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// openFolderRoot opens the folder dir, following links.
func openFolderRoot(dir string) (*os.Root, error) {
	// Only a folder is opened: opening a FIFO would wait for a writer.
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal before this, and the opened folder is checked again
	info, err := os.Stat(dir) // #nosec G703 -- operator-selected local path approved by cleanLocal
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOTDIR}
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal before this, and the opened folder is checked again
	return os.OpenRoot(dir) // #nosec G703 -- operator-selected local path approved by cleanLocal; what was opened is checked by the caller
}

// openFolder opens the folder dir (see core.OpenLocalFolderIn). With create
// a missing folder is made with perm, and missing ones above it too. Each is
// made through the handle of the folder it goes in, once that was checked. The
// caller checks the folder returned.
func (g localGuard) openFolder(dir string, perm os.FileMode, create bool) (*os.Root, error) {
	above, name := filepath.Dir(dir), filepath.Base(dir)
	if above == dir {
		return openFolderRoot(dir)
	}
	parent, err := openFolderRoot(above)
	if create && errors.Is(err, fs.ErrNotExist) {
		parent, err = g.openFolder(above, perm, true)
	}
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if err := g.checkOpened(parent, name, false); err != nil {
		return nil, err
	}
	if !create {
		if _, err := parent.Lstat(name); err != nil {
			return nil, core.LocalPathError("open", dir, err)
		}
	}
	return core.OpenLocalFolderIn(parent, name, dir, perm)
}

// checkOpened refuses a change to the entry name of the opened folder dir (to
// the folder itself when name is empty) when dir is a protected location or
// inside one, or the entry is one. With tree set the entry must not contain a
// protected location either.
func (g localGuard) checkOpened(dir *os.Root, name string, tree bool) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if len(g.roots) == 0 {
		return nil
	}
	// checkEntry knows the folders inside a protected location from a snapshot
	// (see identitySet). Where dir is now also covers one made since.
	inside, err := g.openedInside(dir)
	if err != nil {
		return err
	}
	if inside {
		return errProtectedPath
	}
	return g.checkEntry(dir, name, tree)
}

// checkEntry is checkOpened by the identities of the folder and the entry
// alone, for the entries of a folder that checkOpened already passed.
func (g localGuard) checkEntry(dir *os.Root, name string, tree bool) error {
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	links := []pathLink{{info: info}}
	if name != "" {
		links[0].rest = []string{name}
		if entry, err := dir.Lstat(name); err == nil {
			links = append(links, pathLink{info: entry})
		}
	}
	if g.matchesLinks(links, false) {
		return errProtectedPath
	}
	if tree && g.matchesLinks(links, true) {
		return errContainsProtected
	}
	return nil
}

// entryCheck is the guard for core's tree operations.
func (g localGuard) entryCheck(tree bool) core.LocalEntryCheck {
	return func(dir *os.Root, name string) error {
		if name == "" {
			return g.checkOpened(dir, "", tree)
		}
		return g.checkEntry(dir, name, tree)
	}
}

// checkFile refuses an opened or listed file that is a protected one.
func (g localGuard) checkFile(info os.FileInfo) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if g.protectsIdentity(info) {
		return errProtectedPath
	}
	return nil
}

// mkdirLocal makes the folder clean.
func (s *Server) mkdirLocal(clean string) error {
	dir, name, err := s.openLocalParent(clean, false)
	if err != nil {
		return core.LocalPathError("mkdir", clean, err)
	}
	defer dir.Close()
	return core.LocalPathError("mkdir", clean, dir.Mkdir(name, 0o750))
}

// createLocal makes the empty file clean. An existing entry, a link included,
// is refused.
func (s *Server) createLocal(clean string) error {
	dir, name, err := s.openLocalParent(clean, false)
	if err != nil {
		return core.LocalPathError("open", clean, err)
	}
	defer dir.Close()
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return core.LocalPathError("open", clean, err)
	}
	return f.Close()
}

// chmodLocal sets the mode of the entry clean, never through a link.
func (s *Server) chmodLocal(clean, mode string) error {
	dir, name, err := s.openLocalParent(clean, true)
	if err != nil {
		return core.LocalPathError("lstat", clean, err)
	}
	defer dir.Close()
	return s.app.ChmodLocalEntry(dir, name, clean, mode, s.pathGuard().checkFile)
}

// localAccess opens the Local side of a transfer with a server the same way.
type localAccess struct{ s *Server }

func (a localAccess) OpenParent(path string) (*os.Root, error) {
	root, _, err := a.s.openLocalTarget(path, true, true)
	return root, err
}

func (a localAccess) OpenTree(path string, perm os.FileMode) (*os.Root, error) {
	return a.s.openLocalTree(path, perm, true)
}

func (a localAccess) CheckSource(info os.FileInfo) error { return a.s.pathGuard().checkFile(info) }

// copyLocal copies a file or a folder on the controller. Both paths were
// approved by cleanLocalTree.
func (s *Server) copyLocal(src, dst string) error {
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; both paths were approved by cleanLocalTree
	info, err := os.Lstat(src) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
	if err != nil {
		return err
	}
	if info.IsDir() {
		return s.copyLocalTree(src, dst)
	}
	return s.copyLocalFile(src, dst)
}

// copyLocalFile copies a single regular file, preserving permission bits.
func (s *Server) copyLocalFile(src, dst string) error {
	from, name, err := s.openLocalTarget(src, true, false)
	if err != nil {
		return err
	}
	defer from.Close()
	in, info, err := core.OpenLocalRegularIn(from, name, src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := s.pathGuard().checkFile(info); err != nil {
		return err
	}
	to, name, err := s.openLocalTarget(dst, true, true)
	if err != nil {
		return err
	}
	defer to.Close()
	return core.CopyLocalFileIn(in, info.Mode().Perm(), to, name)
}

// copyLocalTree recursively copies a directory tree on the controller.
func (s *Server) copyLocalTree(src, dst string) error {
	from, err := s.openLocalTree(src, 0, false)
	if err != nil {
		return err
	}
	defer from.Close()
	info, err := from.Stat(".")
	if err != nil {
		return err
	}
	to, err := s.openLocalTree(dst, info.Mode().Perm(), true)
	if err != nil {
		return err
	}
	defer to.Close()
	g := s.pathGuard()
	return core.CopyLocalTreeIn(from, to, g.entryCheck(true), g.entryCheck(true))
}

// renameLocal renames or moves an entry on the controller. Both paths were
// approved by cleanLocalTree. An existing destination is refused, unless it is
// the source itself.
func (s *Server) renameLocal(src, dst string) (err error) {
	defer func() {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			err = &os.LinkError{Op: "rename", Old: src, New: dst, Err: errno}
		}
	}()
	from, fromName, err := s.openLocalParent(src, true)
	if err != nil {
		return err
	}
	defer from.Close()
	to, toName, err := s.openLocalParent(dst, true)
	if err != nil {
		return err
	}
	defer to.Close()
	// The rename below would replace what is there.
	if there, err := to.Lstat(toName); err == nil {
		if cur, err := from.Lstat(fromName); err != nil || !os.SameFile(cur, there) {
			return errLocalExists(dst)
		}
	}
	return renameBetween(from, fromName, src, to, toName, dst)
}

// removeLocal deletes an entry on the controller, with everything below it when
// recursive is set. The path was approved by cleanLocalTree.
func (s *Server) removeLocal(clean string, recursive bool) error {
	dir, name, err := s.openLocalParent(clean, true)
	if err != nil {
		if recursive && errors.Is(err, fs.ErrNotExist) {
			return nil // as when the entry itself is already gone
		}
		return core.LocalPathError("remove", clean, err)
	}
	defer dir.Close()
	if recursive {
		// Handles both files and non-empty trees, and enters every folder below
		// through the handle of the one it is in, never through a link.
		return core.LocalPathError("unlinkat", clean, dir.RemoveAll(name))
	}
	return core.LocalPathError("remove", clean, dir.Remove(name))
}

// compressLocal packs entries of an approved folder. The archive is built and
// put in place through the opened folder, and the entries are checked again in
// that folder.
func (s *Server) compressLocal(dir string, names []string, archive, format string, overwrite bool) error {
	root, _, err := s.openLocalParent(filepath.Join(dir, filepath.Base(archive)), false)
	if isProtectedErr(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("prepare archive staging directory: %w", err)
	}
	defer root.Close()
	g := s.pathGuard()
	for _, name := range names {
		if err := g.checkOpened(root, filepath.Base(name), true); err != nil {
			return err
		}
	}
	return s.app.CompressLocalFolder(root, dir, names, archive, format, core.CompressOptions{Overwrite: overwrite})
}

// moveLocalSource runs transfer (which copies src elsewhere) and then removes
// from src only what transfer copied unchanged. src was approved by
// cleanLocalTree. Its folder is held open from before the copy to the removal.
func (s *Server) moveLocalSource(src string, recursive bool, transfer func() error) error {
	dir, name, err := s.openLocalParent(src, true)
	if err != nil {
		return core.LocalPathError("lstat", src, err)
	}
	defer dir.Close()
	before, err := dir.Lstat(name)
	if err != nil {
		return core.LocalPathError("lstat", src, err)
	}
	if !recursive || !before.IsDir() {
		if err := transfer(); err != nil {
			return err
		}
		after, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !sameLocalVersion(before, after) {
			return errMoveKept([]string{name}, 1)
		}
		return core.LocalPathError("remove", src, dir.Remove(name))
	}
	root, err := core.OpenLocalDirIn(dir, name, src, 0)
	if err != nil {
		return err
	}
	defer root.Close()
	listed := map[string]os.FileInfo{}
	if err := walkLocalRoot(root, ".", func(rel string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if pathDepth(rel) > maxMoveSnapshotDepth+1 {
			return fmt.Errorf("%s is nested too deeply to move", src)
		}
		listed[rel] = info
		return nil
	}); err != nil {
		return err
	}
	if err := transfer(); err != nil {
		return err
	}
	return removeLocalSnapshot(dir, name, root, listed)
}

// walkLocalRoot calls fn for the entry rel of root and everything below it, a
// folder before what is in it, without following links. fn also gets the error
// of an entry that cannot be read, and decides whether the walk goes on.
func walkLocalRoot(root *os.Root, rel string, fn func(rel string, info os.FileInfo, err error) error) error {
	info, err := root.Lstat(rel)
	if err != nil {
		return fn(rel, nil, err)
	}
	if err := fn(rel, info, nil); err != nil || !info.IsDir() {
		return err
	}
	f, err := root.Open(rel)
	if err != nil {
		return fn(rel, info, err)
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return fn(rel, info, err)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := walkLocalRoot(root, filepath.Join(rel, name), fn); err != nil {
			return err
		}
	}
	return nil
}

// removeLocalSnapshot removes the regular files listed in before that are
// unchanged, then the folders listed there that are left empty, deepest first.
// root is the opened source folder, the entry name of dir; it is closed.
func removeLocalSnapshot(dir *os.Root, name string, root *os.Root, before map[string]os.FileInfo) error {
	var dirs []string
	for rel, info := range before {
		if info.IsDir() {
			if rel != "." {
				dirs = append(dirs, rel)
			}
			continue
		}
		cur, err := root.Lstat(rel)
		if err != nil || !sameLocalVersion(info, cur) {
			continue // gone, changed or not a regular file: kept (reported below)
		}
		_ = root.Remove(rel)
	}
	sort.Slice(dirs, func(i, j int) bool { return pathDepth(dirs[i]) > pathDepth(dirs[j]) })
	for _, rel := range dirs {
		cur, err := root.Lstat(rel)
		if err != nil || !cur.IsDir() || !os.SameFile(before[rel], cur) {
			continue
		}
		_ = root.Remove(rel) // only succeeds on an empty folder
	}
	var kept []string
	total := 0
	_ = walkLocalRoot(root, ".", func(rel string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		total++
		if len(kept) < 3 {
			kept = append(kept, filepath.ToSlash(rel))
		}
		return nil
	})
	_ = root.Close() // Windows keeps a folder that is still open
	if cur, err := dir.Lstat(name); err == nil && cur.IsDir() && os.SameFile(before["."], cur) {
		_ = dir.Remove(name) // only succeeds on an empty folder
	}
	if _, err := dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if total == 0 {
		return fmt.Errorf("copied, but the source folder %s could not be removed", name)
	}
	return errMoveKept(kept, total)
}
