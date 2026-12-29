// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package userpath

import (
	"errors"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Add puts dir into the user's PATH, as public/install.ps1 does, and tells the
// programs that run. It returns what it has changed, or "" when there was nothing
// to do.
func Add(dir string) (string, error) {
	dir = filepath.Clean(dir)
	if err := check(dir); err != nil {
		return "", err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	added, err := addTo(key, dir)
	if err != nil || !added {
		return "", err
	}
	announce()
	return "PATH", nil
}

// Remove does nothing: other programs of the user may be in the same folder, and
// PATH does not say who has added it.
func Remove(string) (file, backup string, err error) { return "", "", nil }

// addTo adds dir to the value Path of key. The value usually has references such as
// %USERPROFILE%, which have to stay as they are, and so does its type.
func addTo(key registry.Key, dir string) (bool, error) {
	raw, kind, err := key.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		kind = registry.EXPAND_SZ
	} else if err != nil {
		return false, err
	}
	for entry := range strings.SplitSeq(raw, ";") {
		entry = strings.Trim(strings.TrimSpace(entry), `"`)
		if full, err := registry.ExpandString(entry); err == nil {
			entry = full
		}
		if entry != "" && strings.EqualFold(filepath.Clean(entry), dir) {
			return false, nil
		}
	}
	if rest := strings.TrimRight(raw, ";"); strings.TrimSpace(rest) != "" {
		dir = rest + ";" + dir
	}
	if kind == registry.SZ {
		return true, key.SetStringValue("Path", dir)
	}
	return true, key.SetExpandStringValue("Path", dir)
}

// announce tells the programs that run, above all the desktop, which starts new
// terminals, that the environment has changed. Who does not listen learns it at the
// next sign-in.
func announce() {
	const (
		broadcast     = 0xffff
		settingChange = 0x1a
		abortIfHung   = 2
		milliseconds  = 5000
	)
	what, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	send := windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")
	if send.Find() != nil {
		return
	}
	_, _, _ = send.Call(broadcast, settingChange, 0, uintptr(unsafe.Pointer(what)), abortIfHung, milliseconds, uintptr(unsafe.Pointer(&result))) // #nosec G103 -- the pointers live until the call returns
}
