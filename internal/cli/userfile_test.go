// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/helpers"
	"github.com/cenvero/fleet/internal/userfile"
)

const legacyCompletionRC = "export A=1\n\n# cenvero-fleet:completion\nsource <(fleet completion bash)\nalias ll='ls -l'\n"

// backupsOf returns the content of each backup kept beside path.
func backupsOf(t *testing.T, path string) []string {
	t.Helper()
	names, err := filepath.Glob(path + ".fleet-backup-*")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(data))
	}
	return out
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func skipUnlessModesApply(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not stop this user")
	}
}

// FND-0582: rewriting an rc file keeps a copy, its mode and its symlink.
func TestRewriteUserFileKeepsACopyTheModeAndTheSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "bashrc")
	mustWrite(t, real, legacyCompletionRC, 0o640)
	rc := filepath.Join(dir, ".bashrc")
	if err := os.Symlink(real, rc); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	backup, err := removeMarkedBlock(rc, "cenvero-fleet:completion")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(rc); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced: %v, %v", info, err)
	}
	if got := mustRead(t, real); got != "export A=1\nalias ll='ls -l'\n" {
		t.Fatalf("rc = %q", got)
	}
	if filepath.Dir(backup) != dir || mustRead(t, backup) != legacyCompletionRC {
		t.Fatalf("backup %q does not hold the file as it was", backup)
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{real, backup} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
				t.Fatalf("%s has mode %v, %v; want 0640", path, info.Mode(), err)
			}
		}
	}
	// A second rewrite in the same second does not replace the first copy.
	if _, err := userfile.Rewrite(rc, []byte(mustRead(t, rc)), []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if kept := backupsOf(t, rc); len(kept) != 2 || mustRead(t, backup) != legacyCompletionRC {
		t.Fatalf("backups = %q", kept)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "dotfiles", ".*")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

// A file saved by its editor after Fleet read it is not overwritten.
func TestRewriteUserFileLeavesAChangedFileAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".zshrc")
	mustWrite(t, path, "newer\n", 0o600)
	if _, err := userfile.Rewrite(path, []byte("older\n"), []byte("ours\n")); err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("err = %v", err)
	}
	if got := mustRead(t, path); got != "newer\n" {
		t.Fatalf("file = %q", got)
	}
	if kept := backupsOf(t, path); len(kept) != 0 {
		t.Fatalf("a backup was left for a file that did not change: %q", kept)
	}
}

// FND-0582: an rc file that cannot be rewritten is an error, not "removed".
func TestAutocompleteInstallReportsAFailedRewrite(t *testing.T) {
	skipUnlessModesApply(t)
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			home := useTempHome(t)
			// A writable completions folder, so zsh does not look at the
			// machine's own.
			brew := t.TempDir()
			if err := os.MkdirAll(filepath.Join(brew, "share", "zsh", "site-functions"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOMEBREW_PREFIX", brew)
			locked := filepath.Join(t.TempDir(), "locked")
			real := filepath.Join(locked, "rc")
			mustWrite(t, real, legacyCompletionRC, 0o600)
			rc := filepath.Join(home, "."+shell+"rc")
			if err := os.Symlink(real, rc); err != nil {
				t.Skip(err)
			}
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) // #nosec G302 -- a folder, for the test's own cleanup
			out, err := runFleet(t, "autocomplete", "install", "--shell", shell)
			if err == nil || strings.Contains(out, "removed the old") {
				t.Fatalf("err = %v, output:\n%s", err, out)
			}
			if got := mustRead(t, real); got != legacyCompletionRC {
				t.Fatalf("rc changed: %q", got)
			}
		})
	}
}

func TestAutocompleteInstallNamesTheBackup(t *testing.T) {
	home := useTempHome(t)
	rc := filepath.Join(home, ".bashrc")
	mustWrite(t, rc, legacyCompletionRC, 0o600)
	out, err := runFleet(t, "autocomplete", "install", "--shell", "bash")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if kept := backupsOf(t, rc); len(kept) != 1 || kept[0] != legacyCompletionRC || !strings.Contains(out, rc+".fleet-backup-") {
		t.Fatalf("backups = %q, output:\n%s", kept, out)
	}
	if got := mustRead(t, rc); strings.Contains(got, "source <(fleet") || !strings.Contains(got, "# cenvero-fleet:completion-file\n") {
		t.Fatalf("rc = %q", got)
	}
}

// FND-0584: an AGENTS.md that cannot be read is not "no AGENTS.md".
func TestSkillAgentsLeavesAnUnreadableFileAlone(t *testing.T) {
	skipUnlessModesApply(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "AGENTS.md")
	mustWrite(t, target, "# Team rules\n", 0o200)
	if out, err := runFleet(t, "skill", "agents", "--dir", dir); err == nil {
		t.Fatalf("replaced a file it could not read:\n%s", out)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, target); got != "# Team rules\n" {
		t.Fatalf("AGENTS.md = %q", got)
	}
}

func TestSkillAgentsKeepsACopyModeAndSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "docs", "rules.md")
	mustWrite(t, real, "# Team rules\n", 0o644)
	target := filepath.Join(dir, "AGENTS.md")
	if err := os.Symlink(filepath.Join("docs", "rules.md"), target); err != nil {
		t.Skip(err)
	}
	if out, err := runFleet(t, "skill", "agents", "--dir", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	info, err := os.Stat(real)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o644) {
		t.Fatalf("mode %v, %v; want 0644", info.Mode(), err)
	}
	if got := mustRead(t, real); !strings.HasPrefix(got, "# Team rules\n\n"+helpers.AgentsMarker) {
		t.Fatalf("rules.md = %q", got)
	}
	if kept := backupsOf(t, target); len(kept) != 1 || kept[0] != "# Team rules\n" {
		t.Fatalf("backups = %q", kept)
	}

	dangling := t.TempDir()
	if err := os.Symlink("nowhere.md", filepath.Join(dangling, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if out, err := runFleet(t, "skill", "agents", "--dir", dangling); err == nil {
		t.Fatalf("replaced a symlink to a file that is not there now:\n%s", out)
	}
}

// FND-0585: a /fleet command that is not the current one is kept as a copy.
func TestSkillInstallKeepsAnExistingFleetCommand(t *testing.T) {
	for target, name := range map[string]string{"claude": "commands", "codex": "prompts"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name, "fleet.md")
			const mine = "Track the delivery vans.\n"
			mustWrite(t, path, mine, 0o644)
			out, err := runFleet(t, "skill", target, "--dir", dir)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if kept := backupsOf(t, path); len(kept) != 1 || kept[0] != mine || !strings.Contains(out, path+".fleet-backup-") {
				t.Fatalf("backups = %q, output:\n%s", kept, out)
			}
			if !strings.Contains(mustRead(t, path), "fleet context") {
				t.Fatal("the command was not installed")
			}
			// The file is now Fleet's: nothing to keep.
			if out, err := runFleet(t, "skill", target, "--dir", dir); err != nil || strings.Contains(out, "previous version") {
				t.Fatalf("%v\n%s", err, out)
			}
			if kept := backupsOf(t, path); len(kept) != 1 {
				t.Fatalf("a reinstall made another copy: %q", kept)
			}
		})
	}
}

// FND-0588: a loader for "web2" is not a loader for "web".
func TestShellInitInstallsANameThatIsAPrefixOfAnother(t *testing.T) {
	home := useTempHome(t)
	rc := filepath.Join(home, ".bashrc")
	for _, name := range []string{"web2", "web.prod", "web-x", "web"} {
		if out := runShellInit(t, "bash", name, "--install"); !strings.Contains(out, "added") {
			t.Fatalf("%s: %s", name, out)
		}
	}
	before := mustRead(t, rc)
	if n := strings.Count(before, "fleet automation get web 2>"); n != 1 {
		t.Fatalf("loader for web is there %d times:\n%s", n, before)
	}
	if out := runShellInit(t, "bash", "web", "--install"); !strings.Contains(out, "already present") || mustRead(t, rc) != before {
		t.Fatalf("second install: %s", out)
	}
}
