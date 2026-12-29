// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package userpath

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/userfile"
)

// everywhere are the folders that every terminal looks into anyway.
var everywhere = []string{"/usr/local/bin", "/usr/bin", "/bin"}

// Add has new terminals find the programs in dir. It returns the file it has
// added a line to, or "" when there was nothing to do.
func Add(dir string) (string, error) {
	dir = filepath.Clean(dir)
	if err := check(dir); err != nil {
		return "", err
	}
	if slices.Contains(everywhere, dir) {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	file, fish := profile(runtime.GOOS, home)
	added, err := userfile.AppendOnce(file, marker(dir), block(dir, home, fish))
	if err != nil || !added {
		return "", err
	}
	return file, nil
}

// Remove takes back what Add has written for dir. It returns the file, or "" when
// there was nothing, and the copy that is kept of the file as it was.
func Remove(dir string) (file, backup string, err error) {
	dir = filepath.Clean(dir)
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	file, fish := profile(runtime.GOOS, home)
	data, exists, err := userfile.Read(file)
	if err != nil || !exists {
		return "", "", err
	}
	before, after, found := strings.Cut(string(data), "\n"+block(dir, home, fish))
	if !found {
		return "", "", nil
	}
	backup, err = userfile.Rewrite(file, data, []byte(before+after))
	return file, backup, err
}

// profile is the file that a new terminal reads. Terminals on a Mac start login
// shells, the ones on Linux do not.
func profile(goos, home string) (file string, fish bool) {
	mac := goos == "darwin"
	shell := filepath.Base(os.Getenv("SHELL"))
	if shell == "." && mac {
		shell = "zsh"
	}
	switch shell {
	case "zsh":
		folder := home
		if own := os.Getenv("ZDOTDIR"); filepath.IsAbs(own) {
			folder = own
		}
		if mac {
			return filepath.Join(folder, ".zprofile"), false
		}
		return filepath.Join(folder, ".zshrc"), false
	case "bash":
		if !mac {
			return filepath.Join(home, ".bashrc"), false
		}
		// Bash reads the first of these that is there, and no other.
		for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
			if _, err := os.Stat(filepath.Join(home, name)); err == nil {
				return filepath.Join(home, name), false
			}
		}
		return filepath.Join(home, ".bash_profile"), false
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish"), true
	}
	return filepath.Join(home, ".profile"), false
}

func marker(dir string) string { return "cenvero-fleet:path " + dir }

// block is what Add writes. The folder goes to the end of PATH, so that nothing in
// it takes the place of a program of the system.
func block(dir, home string, fish bool) string {
	place := inQuotes(dir, fish)
	if rest, ok := strings.CutPrefix(dir, home+"/"); ok {
		place = "$HOME/" + inQuotes(rest, fish)
	}
	line := `case ":$PATH:" in *":` + place + `:"*) ;; *) export PATH="$PATH:` + place + `" ;; esac`
	if fish {
		line = `contains -- "` + place + `" $PATH; or set -gx PATH $PATH "` + place + `"`
	}
	m := marker(dir)
	return "# >>> " + m + " >>>\n" + line + "\n# <<< " + m + " <<<\n"
}

// inQuotes is text for between double quotes, where a shell still looks for these.
func inQuotes(text string, fish bool) string {
	text = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`).Replace(text)
	if fish { // a backtick is nothing special there
		return text
	}
	return strings.ReplaceAll(text, "`", "\\`")
}
