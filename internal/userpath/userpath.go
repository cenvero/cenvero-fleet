// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package userpath makes a folder with programs known to the terminals of the
// user. The apps install fleet without administrator rights, so into a folder
// that no terminal looks into by itself.
package userpath

import (
	"fmt"
	"path/filepath"
	"strings"
)

// check refuses a folder that can't be an entry of PATH, or would change what
// the line means that it is written into.
func check(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the folder must be an absolute path, not %q", dir)
	}
	if i := strings.IndexFunc(dir, func(r rune) bool { return r < ' ' || r == 0x7f || r == filepath.ListSeparator }); i >= 0 {
		return fmt.Errorf("%q can't be in PATH", dir)
	}
	return nil
}
