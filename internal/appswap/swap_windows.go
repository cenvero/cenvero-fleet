// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appswap puts a new version of the desktop app in the place of the
// running one.
package appswap

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"golang.org/x/sys/windows"
)

const (
	program     = "FleetApp.exe" // fleet.exe is the command line program
	versionFile = "version.txt"  // what the archive says it is, like Info.plist on a Mac
	recordFile  = "prepared.json"
	maxUnpacked = 2 << 30
)

// Windows cannot replace a folder while a program in it runs. So Replace puts
// the new version beside the app, and Finish, run by a copy of the helper
// outside the app's folder, lets the two change places once the app has ended.
func nextFolder(app string) string { return app + ".next" }
func oldFolder(app string) string  { return app + ".old" }

// record says what Replace has put beside the app. It is in the user's private
// folder: others may be allowed to make folders beside the app, and one of
// theirs must never take its place.
type record struct {
	App     string `json:"app"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

var errNotOurs = errors.New("the update beside the app is not the one that was checked, it has to be fetched again")

// Replace unpacks archive, a zip with the content of the app's folder, beside
// app. The archive was verified by the caller; here it must hold the app, of
// the version that was announced. What was in it is noted in state, a private
// folder of the user. An app with a code signature is only replaced by one of
// the same publisher.
func Replace(ctx context.Context, app string, archive []byte, version, state string) error {
	if state == "" {
		return errors.New("a private folder for the record of the update is needed")
	}
	if info, err := os.Lstat(filepath.Join(app, program)); err != nil || !info.Mode().IsRegular() {
		return errors.Join(fmt.Errorf("%s is not the app's folder", app), err)
	}
	next, note := nextFolder(app), filepath.Join(state, recordFile)
	if err := os.Remove(note); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("forget an earlier update: %w", err)
	}
	if err := os.RemoveAll(next); err != nil {
		return fmt.Errorf("remove an earlier update: %w", err)
	}
	// Under another name until it is complete.
	work, err := os.MkdirTemp(filepath.Dir(app), ".fleet-update-*")
	if err != nil {
		return fmt.Errorf("you may not change the folder %s: %w", filepath.Dir(app), err)
	}
	defer os.RemoveAll(work) // empty after the rename
	fresh := filepath.Join(work, "app")
	holds, err := unpack(ctx, archive, fresh)
	if err != nil {
		return fmt.Errorf("unpack the update: %w", err)
	}
	if info, err := os.Lstat(filepath.Join(fresh, program)); err != nil || !info.Mode().IsRegular() {
		return errors.New("the update holds no app")
	}
	got, err := os.ReadFile(filepath.Join(fresh, versionFile)) // #nosec G304 -- inside the folder made above
	if err != nil {
		return fmt.Errorf("the update does not say its version: %w", err)
	}
	if strings.TrimSpace(string(got)) != strings.TrimPrefix(version, "v") {
		return fmt.Errorf("the update holds version %q, not %s", strings.TrimSpace(string(got)), version)
	}
	if err := samePublisher(app, fresh); err != nil {
		return err
	}
	data, err := json.Marshal(record{App: app, Version: strings.TrimPrefix(version, "v"), Digest: holds.digest()})
	if err != nil {
		return err
	}
	if err := fsx.Rename(fresh, next); err != nil {
		return err
	}
	// Last, so that there is never a record of something that is not there.
	if err := fsx.WritePrivate(note, data); err != nil {
		return errors.Join(fmt.Errorf("note what the update holds: %w", err), os.RemoveAll(next))
	}
	return nil
}

// Prepared returns the version that waits beside app, or "" when none does. It
// is an error when what waits there is not exactly what Replace has put there.
func Prepared(app, state string) (string, error) {
	next := nextFolder(app)
	if _, err := os.Lstat(next); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	data, err := os.ReadFile(filepath.Join(state, recordFile)) // #nosec G304 -- the user's own folder
	if err != nil {
		return "", errors.Join(errNotOurs, err)
	}
	var noted record
	if err := json.Unmarshal(data, &noted); err != nil {
		return "", errors.Join(errNotOurs, err)
	}
	if !sameFolder(noted.App, app) {
		return "", errNotOurs // another copy of the app has the record
	}
	holds, err := look(next)
	if err != nil {
		return "", errors.Join(errNotOurs, err)
	}
	if noted.Version == "" || holds.digest() != noted.Digest {
		return "", errNotOurs
	}
	return noted.Version, nil
}

func sameFolder(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// contents lists what is in a folder: a line for every file, with its path,
// its size and the SHA-256 of what it holds, and one for every folder in it.
type contents map[string]struct{}

func (c contents) file(name string, size int64, sum []byte) {
	c[fmt.Sprintf("%s\t%d\t%x\n", plain(name), size, sum)] = struct{}{}
}

func (c contents) folder(name string) { c[plain(name)+"/\n"] = struct{}{} }

// plain is a path as Windows compares it.
func plain(name string) string { return strings.ToLower(filepath.ToSlash(filepath.Clean(name))) }

// digest is the SHA-256 of all lines in order.
func (c contents) digest() string {
	lines := make([]string, 0, len(c))
	for line := range c {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, ""))))
}

// look lists what is in dir now. Links are refused: what they lead to can
// change at any time.
func look(dir string) (contents, error) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.Join(fmt.Errorf("%s is not a folder", dir), err)
	}
	holds := contents{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			holds.folder(name)
			return nil
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a file", path)
		}
		file, err := os.Open(path) // #nosec G304 G122 -- only read, to compare it
		if err != nil {
			return err
		}
		defer file.Close()
		sum := sha256.New()
		size, err := io.Copy(sum, file)
		if err != nil {
			return err
		}
		holds.file(name, size, sum.Sum(nil))
		return nil
	})
	return holds, err
}

// unpack returns what the archive holds, not what is in dir afterwards.
func unpack(ctx context.Context, archive []byte, dir string) (contents, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir) // nothing in the archive can get out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	holds := contents{}
	left := int64(maxUnpacked)
	for _, file := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := filepath.FromSlash(strings.ReplaceAll(file.Name, `\`, "/"))
		if !filepath.IsLocal(name) {
			return nil, fmt.Errorf("unexpected name %q", file.Name)
		}
		folder := filepath.Dir(name)
		if file.FileInfo().IsDir() {
			folder = filepath.Clean(name)
		} else if !file.Mode().IsRegular() {
			return nil, fmt.Errorf("%q is not a file", file.Name)
		}
		if err := root.MkdirAll(folder, 0o700); err != nil {
			return nil, err
		}
		for ; folder != "."; folder = filepath.Dir(folder) {
			holds.folder(folder)
		}
		if file.FileInfo().IsDir() {
			continue
		}
		written, sum, err := unpackFile(root, name, file, left)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.Name, err)
		}
		holds.file(name, written, sum)
		left -= written
	}
	return holds, nil
}

func unpackFile(root *os.Root, name string, file *zip.File, limit int64) (int64, []byte, error) {
	in, err := file.Open()
	if err != nil {
		return 0, nil, err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, nil, err
	}
	sum := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, sum), io.LimitReader(in, limit+1))
	if err == nil && written > limit {
		err = errors.New("the update is too large")
	}
	return written, sum.Sum(nil), errors.Join(err, out.Close())
}

// Finish waits until process pid, the app, has ended and then lets the version
// Replace prepared and the old one change places. Without a prepared version
// it does nothing. If the new one cannot be put in place, or is not what
// Replace noted in state, the old one stays.
func Finish(ctx context.Context, app, state string, pid int) error {
	if err := waitFor(ctx, pid); err != nil {
		return err
	}
	version, err := Prepared(app, state)
	if err != nil || version == "" {
		return err
	}
	next, old := nextFolder(app), oldFolder(app)
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("remove the version before the last: %w", err)
	}
	// Something may hold a file of a program that just ended for a moment.
	if err := fsx.Replace(app, old); err != nil {
		return fmt.Errorf("the app's folder is in use: %w", err)
	}
	if err := fsx.Replace(next, app); err != nil {
		return errors.Join(fmt.Errorf("put the update in place: %w", err), fsx.Replace(old, app))
	}
	_ = os.Remove(filepath.Join(state, recordFile))
	_ = os.RemoveAll(old) // the next update tries again
	return noteInstalled(entry, app, version)
}

func waitFor(ctx context.Context, pid int) error {
	if pid <= 0 {
		return nil
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) // #nosec G115 -- checked above
	if err != nil {
		return nil // it has ended already
	}
	defer windows.CloseHandle(process) //nolint:errcheck // nothing to do about it
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		event, err := windows.WaitForSingleObject(process, uint32((200 * time.Millisecond).Milliseconds())) // #nosec G115 -- a constant
		if err != nil {
			return err
		}
		if event == windows.WAIT_OBJECT_0 {
			return nil
		}
	}
}
