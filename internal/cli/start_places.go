// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Where a file is started by its name, or by the system itself. Whoever may only
// copy files must not put any there: it would run as the user of the controller,
// or as root.

// startPlace reports whether local is, lies in or, with tree set, contains such a
// place.
func startPlace(local string, tree bool) bool {
	if slices.ContainsFunc(startFolders(runtime.GOOS), func(dir string) bool {
		return pathWithin(dir, local) || tree && pathWithin(local, dir)
	}) {
		return true
	}
	return slices.ContainsFunc(controllerHomes(), func(home string) bool {
		return homePath(home, local, tree, func(rel string) bool { return homeStartRel(runtime.GOOS, rel, tree) })
	})
}

// startFolders are the folders in PATH, and those from which the system starts
// programs or reads what to start.
func startFolders(goos string) []string {
	var out []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir = strings.Trim(dir, `"`); dir != "" {
			out = append(out, dir)
		}
	}
	switch goos {
	case "windows":
		for _, place := range [][2]string{{"SystemRoot", ""}, {"ProgramFiles", ""}, {"ProgramFiles(x86)", ""}, {"ProgramData", `Microsoft\Windows\Start Menu`}} {
			if dir := os.Getenv(place[0]); dir != "" {
				out = append(out, filepath.Join(dir, place[1]))
			}
		}
		return out
	case "darwin":
		out = append(out, "/Library", "/System", "/Applications", "/private/var/at")
	default:
		out = append(out, "/lib/systemd", "/usr/lib/systemd", "/run/systemd", "/var/spool/cron", "/var/spool/anacron")
	}
	return append(out, "/etc", "/usr/local/etc", "/usr/local/bin", "/usr/local/sbin")
}

// homeStartRel is startPlace for rel, a path relative to the home folder of a user
// on goos. What homeSettingsRel names is refused anyway.
func homeStartRel(goos, rel string, tree bool) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	is := func(names ...string) bool {
		for i, name := range names {
			if i == len(parts) {
				return tree // the folder it would be in
			}
			if parts[i] != name && (goos != "windows" && goos != "darwin" || !strings.EqualFold(parts[i], name)) {
				return false
			}
		}
		return true
	}
	switch {
	case rel == ".":
		return tree
	case is("bin"), is("sbin"), is("go", "bin"):
		return true
	case goos == "darwin":
		return is("Applications")
	}
	return goos == "windows" && is("scoop")
}

// processPlace reports whether local leads to what the system shows of running
// programs: their environment and their open files can hold secrets.
func processPlace(local string) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	there := func(p string) bool {
		for _, dir := range []string{"/proc", "/dev/fd"} {
			if _, ok := relWithin(dir, p); ok {
				return true
			}
		}
		return false
	}
	// Every folder on the way counts: what is in there are links themselves, which lead
	// out again to wherever the opened file is.
	abs, err := filepath.Abs(local)
	if err != nil {
		return true
	}
	for {
		if slices.ContainsFunc(localPathForms(abs), there) {
			return true
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return false
		}
		abs = parent
	}
}
