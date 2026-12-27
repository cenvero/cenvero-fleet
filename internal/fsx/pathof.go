// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"errors"
	"fmt"
	"os"
)

// PathOf returns where the open folder dir really is, without links, whatever
// the path it was opened by leads to by now.
func PathOf(dir *os.Root) (string, error) {
	f, err := dir.Open(".")
	if err != nil {
		return "", err
	}
	defer f.Close()
	path, err := openedPath(f)
	if err == nil {
		var opened, there os.FileInfo
		if opened, err = f.Stat(); err == nil {
			if there, err = os.Lstat(path); err == nil && !os.SameFile(opened, there) {
				err = errors.New("it was moved meanwhile")
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("find out where the folder %s is: %w", dir.Name(), err)
	}
	return path, nil
}
