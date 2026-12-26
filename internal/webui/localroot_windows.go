// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/cenvero/fleet/internal/fsx"
)

// openedInside reports whether the opened folder dir is a protected location or
// lies below one, by the path Windows gives for the open handle.
func (g localGuard) openedInside(dir *os.Root) (bool, error) {
	f, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0) // #nosec G115 -- a small buffer
		if err != nil {
			// Some virtual drives have no such path. The identities of the
			// folder and the entry are still compared (see checkOpened).
			return false, nil
		}
		if int(n) < len(buf) {
			break
		}
		buf = make([]uint16, n+1)
	}
	p := windows.UTF16ToString(buf)
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		p = `\\` + rest
	} else {
		p = strings.TrimPrefix(p, `\\?\`)
	}
	return g.matches(p, false), nil
}

// renameBetween renames the entry fromName of from to toName in to. Within one
// folder that goes through its handle. Neither the standard library nor x/sys
// can rename between two open folders on Windows, so there it takes the paths,
// after checking right before that they still lead to those folders.
func renameBetween(from *os.Root, fromName, src string, to *os.Root, toName, dst string) error {
	fromInfo, err := from.Stat(".")
	if err != nil {
		return err
	}
	toInfo, err := to.Stat(".")
	if err != nil {
		return err
	}
	if os.SameFile(fromInfo, toInfo) {
		return fsx.RenameIn(from, fromName, toName)
	}
	for _, end := range []struct {
		path   string
		opened os.FileInfo
	}{{src, fromInfo}, {dst, toInfo}} {
		dir := filepath.Dir(end.path)
		if now, err := os.Stat(dir); err != nil || !os.SameFile(now, end.opened) { // #nosec G703 -- operator-selected local path approved by cleanLocalTree
			return fmt.Errorf("the folder %s was replaced meanwhile; try again", dir)
		}
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; both paths were approved by cleanLocalTree and their folders checked again above
	return fsx.Rename(src, dst) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
}
