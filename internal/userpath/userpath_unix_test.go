// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package userpath

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A folder is added once, to the file of the user's shell. What was in the file
// stays, and comes back when the line is removed.
func TestAddAndRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	file, dir := filepath.Join(home, ".profile"), filepath.Join(home, ".local", "bin")
	const own = "export EDITOR=vi" // without a line end
	if err := os.WriteFile(file, []byte(own), 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := Add(dir); err != nil || got != file {
		t.Fatalf("Add = %q, %v; want %q", got, err, file)
	}
	if got, err := Add(dir); err != nil || got != "" {
		t.Errorf("the second time: %q, %v", got, err)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(data), own+"\n") || strings.Count(string(data), "export PATH") != 1 || strings.Contains(string(data), home+"/.local/bin:") {
		t.Errorf("%v\n%s", err, data)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	got, backup, err := Remove(dir)
	if err != nil || got != file || backup == "" {
		t.Errorf("Remove = %q, %q, %v", got, backup, err)
	}
	if data, _ := os.ReadFile(file); string(data) != own {
		t.Errorf("after removing it: %q", data)
	}
	if got, _, err := Remove(dir); err != nil || got != "" {
		t.Errorf("Remove, the second time: %q, %v", got, err)
	}
}

// Every shell that is here understands the line, with folders of every kind, and
// then finds the program after those of the system.
func TestShellsFindTheProgram(t *testing.T) {
	for _, shell := range []string{"sh", "bash", "zsh", "fish"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		for _, name := range []string{".local/bin", "it's $HOME `id` \"x\" \\ y"} {
			home := t.TempDir()
			dir := filepath.Join(home, name)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, program := range []string{"fleet-test-program", "ls"} {
				if err := os.WriteFile(filepath.Join(dir, program), []byte("#!/bin/sh\necho ours\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(home, "rc")
			text := block(dir, home, shell == "fish")
			if err := os.WriteFile(file, []byte(text+text), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path, "-c", ". '"+file+"'; fleet-test-program; ls / | head -1; echo $PATH")
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), "ours\n") || strings.Count(string(out), "ours") != 1 || strings.Count(string(out), dir) != 1 {
				t.Errorf("%s with %q: %v\n%s", shell, name, err, out)
			}
		}
	}
}

func TestWhichFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ZDOTDIR", "")
	for _, c := range []struct{ goos, shell, there, want string }{
		{"darwin", "/bin/zsh", "", ".zprofile"},
		{"darwin", "", "", ".zprofile"},
		{"darwin", "/bin/bash", "", ".bash_profile"},
		{"darwin", "/bin/bash", ".profile", ".profile"},
		{"darwin", "/opt/homebrew/bin/fish", "", ".config/fish/config.fish"},
		{"linux", "/usr/bin/zsh", "", ".zshrc"},
		{"linux", "/bin/bash", ".profile", ".bashrc"},
		{"linux", "", "", ".profile"},
	} {
		t.Setenv("SHELL", c.shell)
		if c.there != "" {
			if err := os.WriteFile(filepath.Join(home, c.there), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		file, fish := profile(c.goos, home)
		if file != filepath.Join(home, c.want) || fish != strings.HasSuffix(c.shell, "fish") {
			t.Errorf("%+v: %q, %v", c, file, fish)
		}
		if c.there != "" {
			_ = os.Remove(filepath.Join(home, c.there))
		}
	}
}

func TestNothingToDoOrNotPossible(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	if got, err := Add("/usr/local/bin"); err != nil || got != "" {
		t.Errorf("a folder that is always looked into: %q, %v", got, err)
	}
	for _, dir := range []string{"bin", "/a:b", "/a\nb"} {
		if got, err := Add(dir); err == nil {
			t.Errorf("%q was taken: %q", dir, got)
		}
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("files were written: %v", left)
	}
}
