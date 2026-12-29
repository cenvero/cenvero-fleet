// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package userpath

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// The folder is added once. What is in the value and its type stay as they are.
func TestAddToThePath(t *testing.T) {
	name := fmt.Sprintf(`Software\CenveroFleetTest-%d`, os.Getpid())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, name, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = key.Close(); _ = registry.DeleteKey(registry.CURRENT_USER, name) }()
	home := os.Getenv("USERPROFILE")
	dir := filepath.Join(home, ".local", "bin")
	for _, c := range []struct {
		before string
		kind   uint32
		want   string // "" when it is there already
	}{
		{"", 0, dir},
		{`%USERPROFILE%\go\bin;`, registry.EXPAND_SZ, `%USERPROFILE%\go\bin;` + dir},
		{`C:\Tools`, registry.SZ, `C:\Tools;` + dir},
		{`C:\Tools;%userprofile%\.LOCAL\bin\`, registry.EXPAND_SZ, ""},
		{`"` + dir + `";C:\Tools`, registry.SZ, ""},
	} {
		_ = key.DeleteValue("Path")
		kind := c.kind
		switch c.kind {
		case registry.SZ:
			err = key.SetStringValue("Path", c.before)
		case registry.EXPAND_SZ:
			err = key.SetExpandStringValue("Path", c.before)
		default:
			kind = registry.EXPAND_SZ
		}
		if err != nil {
			t.Fatal(err)
		}
		want := c.want
		if want == "" {
			want = c.before
		}
		for range 2 {
			if _, err := addTo(key, dir); err != nil {
				t.Fatal(err)
			}
		}
		if got, is, err := key.GetStringValue("Path"); err != nil || got != want || is != kind {
			t.Errorf("%q became %q (type %d), %v; want %q (type %d)", c.before, got, is, err, want, kind)
		}
	}
}
