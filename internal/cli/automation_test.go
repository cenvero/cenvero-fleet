// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidAutomationName(t *testing.T) {
	bad := []string{
		// path separators / traversal
		"", "a/b", "..", "../x", `a\b`, "x/../y",
		// leading '.' or '-' (hidden files, option-injection)
		".hidden", "-foo", "--version",
		// shell metacharacters — the name is interpolated unescaped into the
		// shell-init rc snippet, so any of these would inject into the rc file.
		"a;reboot", "$(id)", "a`id`b", "a b", "a&b", "a|b", "a>b",
		"a(b)", "a'b", `a"b`, "a$b", "a*b", "a\nb",
	}
	for _, n := range bad {
		if err := validAutomationName(n); err == nil {
			t.Errorf("expected %q to be rejected", n)
		}
	}
	for _, n := range []string{"default", "deploy", "my-script_1", "a.b.c", "A1_2-3"} {
		if err := validAutomationName(n); err != nil {
			t.Errorf("expected %q valid, got %v", n, err)
		}
	}
}

func TestAutomationPathConfined(t *testing.T) {
	store := filepath.Join("/cfg", "automations")
	got, err := automationPath("/cfg", "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(store, "deploy.sh"); got != want {
		t.Fatalf("path=%q want %q", got, want)
	}
	if !strings.HasPrefix(got, store) {
		t.Fatalf("path escaped the store dir: %q", got)
	}
	if _, err := automationPath("/cfg", "../escape"); err == nil {
		t.Fatal("traversal name must be rejected")
	}
}

func TestShellInitSnippetEvalsAutomation(t *testing.T) {
	s := shellInitSnippet("deploy")
	if !strings.Contains(s, "fleet automation get deploy") {
		t.Fatalf("snippet should load the named automation: %s", s)
	}
	if !strings.Contains(s, shellInitMarker("deploy")) {
		t.Fatalf("snippet should carry an idempotency marker: %s", s)
	}
}

func TestCompletionLine(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		if _, ok := completionLine(sh); !ok {
			t.Errorf("%s should be supported", sh)
		}
	}
	if _, ok := completionLine("nonsense"); ok {
		t.Error("unknown shell should be unsupported")
	}
}

func TestAutomationSetDoesNotWriteThroughSymlink(t *testing.T) {
	configDir := t.TempDir()
	dir := automationDir(configDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "deploy.sh")
	if err := os.Symlink(victim, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cmd := newAutomationSetCommand(&configDir)
	cmd.SetArgs([]string{"deploy"})
	cmd.SetIn(bytes.NewBufferString("echo safe\n"))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("automation set: %v", err)
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "unchanged" {
		t.Fatalf("symlink target was clobbered: %q", got)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("automation target remained a symlink")
	}
}

// FND-0591: the script new shells run cannot change without a record, and the
// record does not hold the script.
func TestAutomationChangesAreAudited(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	const script = "export API_KEY=s3cr3t\n"
	set := func() {
		t.Helper()
		if _, _, _, err := runRoot(t, configDir, script, "automation", "set", "deploy"); err != nil {
			t.Fatal(err)
		}
	}
	set()
	set()
	if _, _, _, err := runRoot(t, configDir, "", "automation", "rm", "deploy"); err != nil {
		t.Fatal(err)
	}
	sets, rms := auditEntriesFor(t, configDir, "automation.set"), auditEntriesFor(t, configDir, "automation.remove")
	if len(sets) != 2 || len(rms) != 1 || rms[0].Target != "deploy" {
		t.Fatalf("audit: set %+v, rm %+v", sets, rms)
	}
	want := fmt.Sprintf("bytes=%d sha256=%x replaced=", len(script), sha256.Sum256([]byte(script)))
	if sets[0].Details != want+"false" || sets[1].Details != want+"true" || sets[0].Target != "deploy" || sets[0].Operator == "" {
		t.Fatalf("audit entries %+v", sets)
	}
}

// FND-0592: nothing on stdin does not erase the stored script.
func TestAutomationSetRefusesAnEmptyScript(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	const script = "alias k=kubectl\n"
	if _, _, _, err := runRoot(t, configDir, script, "automation", "set", "default"); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty.sh")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		stdin string
		args  []string
	}{{"", nil}, {"\n \n", nil}, {"", []string{"--file", "-"}}, {script, []string{"--file", empty}}} {
		_, _, _, err := runRoot(t, configDir, c.stdin, append([]string{"automation", "set", "default"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("%q %v: err = %v", c.stdin, c.args, err)
		}
	}
	if out, _, _, err := runRoot(t, configDir, "", "automation", "get", "default"); err != nil || out != script {
		t.Fatalf("stored script = %q, %v", out, err)
	}
}
