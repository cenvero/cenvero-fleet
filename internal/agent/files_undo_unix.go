// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/cenvero/fleet/pkg/proto"
)

// An edit with an UndoID can be taken back on this host alone, by a timer, long
// after the agent has answered and when no controller gets through any more.
// That is the program `fleet-agent undo-edit`, and what it needs is in a folder
// that only the agent's user can look into and change:
//
//	<folder>/<id>/edit.json  which file it was, by its real path
//	<folder>/<id>/before     the file as it was, with its owner, permissions and
//	                         extended attributes
//	<folder>/<id>/later      what the file had in it when it was taken back
//
// Meanwhile the file's name can come to mean anything to whoever may change its
// folder. So nothing is written through the name: the way to the folder is
// opened without following a link, what has the name is read only if it is a
// file, and what was kept goes into a new file beside it that takes the name
// once it is complete. It gets the owner and the permissions it was kept with, so
// nobody can read it who could not read it before, whoever's file has the name by
// then.

// keptEditsFolder is where the agent keeps files for an undo.
const keptEditsFolder = "/var/lib/cenvero-fleet-agent/replaced"

const (
	keptRecord = "edit.json"
	keptBefore = "before"
	keptLater  = "later"
	// keptUndone is what the record is called once the edit was taken back.
	keptUndone = "undone.json"

	// keptFor is how long a kept file stays at least. A change goes back after a
	// day at the latest.
	keptFor = 48 * time.Hour

	undoAttempts = 5
)

// undoPause is the time between two attempts; tests shorten it.
var undoPause = 200 * time.Millisecond

// testHookBeforeUndoRemove, when set by a test, runs before the undo takes a new
// file away. Production code never sets it.
var testHookBeforeUndoRemove func()

// keptEdit is the record of an edit. Paths are bytes, as they need not be UTF-8.
type keptEdit struct {
	Path []byte `json:"path"`
	// Roots are those of --file-root when the edit was made, which hold for the
	// undo too.
	Roots [][]byte `json:"roots,omitempty"`
	// Created: there was no file. SHA256 is of the content otherwise.
	Created bool   `json:"created,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// openKeptEdits opens the folder with the kept files, and makes it first when
// create says so.
func openKeptEdits(folder string, create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			return nil, err
		}
	}
	real, rerr := resolveStrictly(folder)
	if rerr != nil {
		return nil, rerr
	}
	root, missing, rerr := openDirNoFollow(real)
	if rerr != nil {
		return nil, rerr
	}
	info, err := root.Stat(".")
	switch {
	case missing != "":
		err = fs.ErrNotExist
	case err == nil && (!linkOwnerTrusted(info) || info.Mode()&0o022 != 0):
		err = fmt.Errorf("other users can change the folder %s, so nothing in it is relied on", folder)
	}
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// undoCommand returns the command that takes the edit id back, once it is sure
// that something can be kept for it.
func (m *fileManager) undoCommand(id string) ([]string, *RPCError) {
	program, err := os.Executable()
	if err == nil {
		var folder *os.Root
		if folder, err = openKeptEdits(m.kept, true); err == nil {
			err = folder.Close()
		}
	}
	if err != nil {
		return nil, cannotKeep(err)
	}
	return []string{program, undoEditName, "--kept", m.kept, id}, nil
}

func cannotKeep(err error) *RPCError {
	return &RPCError{Code: "cannot_keep", Message: fmt.Sprintf("the file cannot be kept for an undo (%v); nothing was changed", err)}
}

// keepEdit keeps what the edit p is about to replace: the open file orig, which
// info describes and which has content in it, or, without orig, that there is no
// file. When the edit is not made after all, forgetEdit follows.
func (m *fileManager) keepEdit(p proto.FileEditPayload, real string, orig *os.File, info os.FileInfo, content []byte) *RPCError {
	folder, err := openKeptEdits(m.kept, true)
	if err != nil {
		return cannotKeep(err)
	}
	defer folder.Close()
	sweepKeptEdits(folder, m.clock())
	if err := folder.Mkdir(p.UndoID, 0o700); err != nil {
		return cannotKeep(err)
	}
	record := keptEdit{Path: []byte(real), Created: orig == nil}
	for _, root := range allowedFileRoots {
		record.Roots = append(record.Roots, []byte(root))
	}
	var rerr *RPCError
	if orig != nil {
		record.SHA256 = sha256Hex(content)
		rerr = keepFile(folder, filepath.Join(p.UndoID, keptBefore), content, func(f *os.File) *RPCError {
			_, rerr := preserveMetadata(f, orig, info, newAttributes{uid: -1, gid: -1})
			return rerr
		})
	}
	data, err := json.Marshal(record)
	if err != nil {
		rerr = cannotKeep(err)
	}
	if rerr == nil {
		rerr = keepFile(folder, filepath.Join(p.UndoID, keptRecord), data, nil)
	}
	if rerr != nil {
		_ = folder.RemoveAll(p.UndoID)
		return rerr
	}
	syncParentDir(folder, filepath.Join(p.UndoID, keptRecord))
	syncParentDir(folder, p.UndoID)
	return nil
}

// forgetEdit deletes what was kept for an edit that was not made.
func (m *fileManager) forgetEdit(id string) {
	if folder, err := openKeptEdits(m.kept, false); err == nil {
		_ = folder.RemoveAll(id)
		_ = folder.Close()
	}
}

// keepFile writes a new file of the folder with the kept files. finish may
// complete it before it is on the disk.
func keepFile(folder *os.Root, name string, data []byte, finish func(*os.File) *RPCError) *RPCError {
	f, err := folder.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return cannotKeep(err)
	}
	if _, err = f.Write(data); err == nil && finish != nil {
		if rerr := finish(f); rerr != nil {
			err = rerr
		}
	}
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return cannotKeep(err)
	}
	return nil
}

// sweepKeptEdits deletes what has been kept long enough.
func sweepKeptEdits(folder *os.Root, now time.Time) {
	dir, err := folder.Open(".")
	if err != nil {
		return
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(-1)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > keptFor {
			_ = folder.RemoveAll(entry.Name())
		}
	}
}

// ---- taking it back ----

const undoEditName = "undo-edit"

// newUndoEditCommand is what a timer on this host runs. It is no command for
// people: they decide with `fleet confirm` and `fleet revert`.
func newUndoEditCommand() *cobra.Command {
	kept := ""
	cmd := &cobra.Command{
		Use:    undoEditName + " ID",
		Short:  "Bring back a file that an edit has replaced",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			done, err := undoEdit(kept, args[0])
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), done)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&kept, "kept", keptEditsFolder, "the folder with the files that were kept")
	return cmd
}

// undoEdit takes the edit id back and says what it did.
func undoEdit(kept, id string) (string, error) {
	const nothing = "There is nothing to take back: the file was not changed"
	if !validTransferID(id) {
		return "", errors.New("this is not the name of an edit")
	}
	folder, err := openKeptEdits(kept, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nothing, nil
	} else if err != nil {
		return "", err
	}
	defer folder.Close()
	if _, err := folder.Lstat(filepath.Join(id, keptUndone)); err == nil {
		return "The file was brought back already", nil
	}
	data, _, err := readKept(folder, filepath.Join(id, keptRecord))
	if errors.Is(err, fs.ErrNotExist) {
		return nothing, nil
	} else if err != nil {
		return "", err
	}
	var record keptEdit
	if err := json.Unmarshal(data, &record); err != nil {
		return "", fmt.Errorf("read what was kept: %w", err)
	}
	u := undoing{record: record, save: func(content []byte) error { return saveLater(folder, filepath.Join(id, keptLater), content) }}
	if !record.Created {
		if u.content, u.before, err = readKept(folder, filepath.Join(id, keptBefore)); err != nil {
			return "", fmt.Errorf("read the file from before: %w", err)
		}
		defer u.before.Close()
		if u.info, err = u.before.Stat(); err != nil {
			return "", err
		}
		if sha256Hex(u.content) != record.SHA256 {
			return "", errors.New("the file from before is damaged, so nothing was changed")
		}
	}
	done, err := u.do()
	if err == nil {
		_ = folder.Rename(filepath.Join(id, keptRecord), filepath.Join(id, keptUndone))
	}
	return done, err
}

// readKept reads a kept file. For before the file stays open.
func readKept(folder *os.Root, name string) ([]byte, *os.File, error) {
	f, info, err := openNonBlocking(folder, name, nil, false)
	if err != nil {
		return nil, nil, err
	}
	var data []byte
	if info.Size() > proto.MaxEditFileBytes {
		err = errors.New("it is larger than anything that is kept")
	} else {
		data, err = io.ReadAll(io.LimitReader(f, proto.MaxEditFileBytes))
	}
	if err != nil || filepath.Base(name) != keptBefore {
		_ = f.Close()
		f = nil
	}
	return data, f, err
}

// saveLater keeps what is replaced by the undo: somebody may have changed the
// file since.
func saveLater(folder *os.Root, name string, content []byte) error {
	f, err := folder.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Sync(), f.Close())
}

// undoing is an undo on its way.
type undoing struct {
	record  keptEdit
	content []byte   // of the file from before
	before  *os.File // whose owner, permissions and attributes it had
	info    os.FileInfo
	save    func(content []byte) error
}

var errChangedMeanwhile = errors.New("the file was being changed by something else all the time, so it was left alone")

func (u undoing) do() (string, error) {
	path := string(u.record.Path)
	defer func(roots []string) { allowedFileRoots = roots }(allowedFileRoots)
	allowedFileRoots = nil
	for _, root := range u.record.Roots {
		allowedFileRoots = append(allowedFileRoots, string(root))
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return "", errors.New("what was kept names no file")
	}
	if rerr := checkBlockedTransferPath(path); rerr != nil {
		return "", rerr
	}
	// The path was resolved when the file was kept, so a link anywhere in it is
	// new and is not followed.
	root, missing, rerr := openDirNoFollow(filepath.Dir(path))
	if rerr != nil {
		return "", rerr
	}
	defer root.Close()
	switch {
	case missing != "" && u.record.Created:
		return path + " is gone already", nil
	case missing != "":
		return "", fmt.Errorf("the folder of %s is gone", path)
	}
	for range undoAttempts {
		done, err := u.once(root, filepath.Base(path), path)
		if !errors.Is(err, errChangedMeanwhile) {
			return done, err
		}
		time.Sleep(undoPause)
	}
	return "", errChangedMeanwhile
}

// once makes one attempt. It fails with errChangedMeanwhile, having changed
// nothing, when the file is not what it was a moment before.
func (u undoing) once(root *os.Root, rel, path string) (string, error) {
	named, err := root.Lstat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist) && u.record.Created:
		return path + " is gone already", nil
	case errors.Is(err, fs.ErrNotExist):
		return u.done(path, putBack(root, rel, u))
	case err != nil:
		return "", err
	case !named.Mode().IsRegular():
		return "", fmt.Errorf("there is something else than a file at %s now, so it was left alone", path)
	}
	now, info, err := openNonBlocking(root, rel, named, false)
	if err != nil {
		return "", errors.Join(errChangedMeanwhile, err)
	}
	defer now.Close()
	content, err := io.ReadAll(io.LimitReader(now, proto.MaxEditFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(content) > proto.MaxEditFileBytes {
		return "", fmt.Errorf("%s has become too large to be kept, so it was left alone", path)
	}
	sum := sha256Hex(content)
	if !u.record.Created && sum == u.record.SHA256 && sameOwnerAndMode(info, u.info) {
		return path + " is as it was", nil
	}
	if err := u.save(content); err != nil {
		return "", fmt.Errorf("keep what %s has in it now: %w", path, err)
	}
	if !u.record.Created {
		_, rerr := installEdit(root, rel, now, info, sum, replacement{data: u.content, sum: u.record.SHA256, like: u.before, likeInfo: u.info, want: newAttributes{uid: -1, gid: -1}})
		return u.done(path, rerr)
	}
	if testHookBeforeUndoRemove != nil {
		testHookBeforeUndoRemove()
	}
	// Whatever is put at the name after this check is an entry of the same
	// folder, which goes without anything behind it being touched.
	if cur, err := root.Lstat(rel); err != nil || !originalUnchanged(cur, info) || !contentUnchanged(now, info.Size(), sum) {
		return "", errChangedMeanwhile
	}
	if err := root.Remove(rel); err != nil {
		return "", err
	}
	syncParentDir(root, rel)
	return "Took " + path + " away again, which was not there before", nil
}

func (u undoing) done(path string, rerr *RPCError) (string, error) {
	switch {
	case rerr == nil:
		return "Brought " + path + " back as it was", nil
	case rerr.Code == "edit_conflict", rerr.Code == "exists", rerr.Code == "temp_replaced":
		return "", errors.Join(errChangedMeanwhile, rerr)
	}
	return "", rerr
}

// putBack makes the file from before where there is none any more.
func putBack(root *os.Root, rel string, u undoing) *RPCError {
	tf, tempRel, created, rerr := writeVerifiedTemp(root, rel, u.content, u.record.SHA256)
	if rerr != nil {
		return rerr
	}
	_, rerr = preserveMetadata(tf, u.before, u.info, newAttributes{uid: -1, gid: -1})
	if err := errors.Join(tf.Sync(), tf.Close()); err != nil && rerr == nil {
		rerr = &RPCError{Code: "close_failed", Message: err.Error()}
	}
	if rerr != nil {
		removeIfSame(root, tempRel, created)
		return rerr
	}
	return linkNewFile(root, tempRel, rel, created)
}

func sameOwnerAndMode(a, b os.FileInfo) bool {
	st, ok := b.Sys().(*syscall.Stat_t)
	return ok && ownedAs(a, newAttributes{uid: int64(st.Uid), gid: int64(st.Gid)}) && a.Mode()&editModeBits == b.Mode()&editModeBits
}
