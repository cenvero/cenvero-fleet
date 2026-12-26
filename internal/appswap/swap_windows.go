// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appswap puts a new version of the desktop app in the place of the
// running one.
package appswap

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"golang.org/x/sys/windows"
)

const (
	program     = "FleetApp.exe" // fleet.exe is the command line program
	versionFile = "version.txt"  // what the archive says it is, like Info.plist on a Mac
	maxUnpacked = 2 << 30
)

// Windows cannot replace a folder while a program in it runs. So Replace puts
// the new version beside the app, and Finish, run by a copy of the helper
// outside the app's folder, lets the two change places once the app has ended.
func nextFolder(app string) string { return app + ".next" }
func oldFolder(app string) string  { return app + ".old" }

// Replace unpacks archive, a zip with the content of the app's folder, beside
// app. The archive was verified by the caller; here it must hold the app, of
// the version that was announced.
func Replace(ctx context.Context, app string, archive []byte, version string) error {
	if info, err := os.Lstat(filepath.Join(app, program)); err != nil || !info.Mode().IsRegular() {
		return errors.Join(fmt.Errorf("%s is not the app's folder", app), err)
	}
	next := nextFolder(app)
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
	if err := unpack(ctx, archive, fresh); err != nil {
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
	return fsx.Rename(fresh, next)
}

func unpack(ctx context.Context, archive []byte, dir string) error {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir) // nothing in the archive can get out of it
	if err != nil {
		return err
	}
	defer root.Close()
	left := int64(maxUnpacked)
	for _, file := range reader.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := filepath.FromSlash(strings.ReplaceAll(file.Name, `\`, "/"))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("unexpected name %q", file.Name)
		}
		if file.FileInfo().IsDir() {
			if err := root.MkdirAll(name, 0o700); err != nil {
				return err
			}
			continue
		}
		if !file.Mode().IsRegular() {
			return fmt.Errorf("%q is not a file", file.Name)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		written, err := unpackFile(root, name, file, left)
		if err != nil {
			return fmt.Errorf("%s: %w", file.Name, err)
		}
		left -= written
	}
	return nil
}

func unpackFile(root *os.Root, name string, file *zip.File, limit int64) (int64, error) {
	in, err := file.Open()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(out, io.LimitReader(in, limit+1))
	if err == nil && written > limit {
		err = errors.New("the update is too large")
	}
	return written, errors.Join(err, out.Close())
}

// Finish waits until process pid, the app, has ended and then lets the version
// Replace prepared and the old one change places. Without a prepared version
// it does nothing. If the new one cannot be put in place the old one stays.
func Finish(ctx context.Context, app string, pid int) error {
	if err := waitFor(ctx, pid); err != nil {
		return err
	}
	next, old := nextFolder(app), oldFolder(app)
	if _, err := os.Lstat(next); errors.Is(err, os.ErrNotExist) {
		return nil
	}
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
	_ = os.RemoveAll(old) // the next update tries again
	return nil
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
