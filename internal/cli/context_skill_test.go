// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/helpers"
)

func runFleet(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRootCommand()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	// Pin an isolated, uninitialized config dir so these tests never depend on
	// (or pollute) the machine's real ~/.cenvero-fleet — and so they verify that
	// context/skill work pre-init.
	root.SetArgs(append([]string{"--config-dir", t.TempDir()}, args...))
	err := root.Execute()
	return buf.String(), err
}

func TestContextMarkdownIncludesCommandsAndConcepts(t *testing.T) {
	out, err := runFleet(t, "context")
	if err != nil {
		t.Fatalf("context: %v", err)
	}
	for _, want := range []string{
		"# Cenvero Fleet — Agent Context",
		"## Concepts",
		"### `fleet file`",
		"### `fleet server`",
		"`fleet context`",
		"fleet file ui",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("context output missing %q", want)
		}
	}
}

func TestContextJSONIsValidAndHasFileGroup(t *testing.T) {
	out, err := runFleet(t, "context", "--json")
	if err != nil {
		t.Fatalf("context --json: %v", err)
	}
	var doc struct {
		Binary   string `json:"binary"`
		Commands []struct {
			Path string `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if doc.Binary == "" || len(doc.Commands) == 0 {
		t.Fatalf("unexpected context JSON: %+v", doc)
	}
	found := false
	for _, c := range doc.Commands {
		if c.Path == "fleet file" {
			found = true
		}
	}
	if !found {
		t.Fatalf("context JSON missing the file group")
	}
}

// #99: the whole reference is too long for one tool call of common AI agents.
// The summary has to stay within about 8 KB as commands are added, and still
// name every one of them.
func TestContextSummary(t *testing.T) {
	out, err := runFleet(t, "context", "--summary")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 8*1024 {
		t.Errorf("the summary is %d bytes, more than 8 KB: shorten its texts", len(out))
	}
	for _, want := range []string{"## Concepts", "## Safety rules", "--section <group>", "`server remove`"} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary lacks %q", want)
		}
	}
	jout, err := runFleet(t, "context", "--summary", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Concepts []string `json:"concepts"`
		Rules    []string `json:"safety_rules"`
		Commands []struct {
			Path        string   `json:"path"`
			Short       string   `json:"short"`
			Subcommands []string `json:"subcommands"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(jout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Concepts) == 0 || len(doc.Rules) == 0 {
		t.Errorf("summary JSON without concepts or rules:\n%s", jout)
	}
	cmds := visibleSubcommands(NewRootCommand())
	if len(doc.Commands) != len(cmds) {
		t.Fatalf("summary JSON has %d commands, want %d", len(doc.Commands), len(cmds))
	}
	for i, c := range cmds {
		line := "\n- " + c.Name() + ": " + c.Short
		if subs := commandNames(visibleSubcommands(c)); len(subs) > 0 {
			line += " [" + strings.Join(subs, " ") + "]"
		}
		if !strings.Contains(out, line+"\n") {
			t.Errorf("the summary lacks the line %q", line)
		}
		if got := doc.Commands[i]; got.Path != c.CommandPath() || got.Short != c.Short {
			t.Errorf("summary JSON has %+v for %s", got, c.CommandPath())
		}
	}
}

func TestContextSections(t *testing.T) {
	out, err := runFleet(t, "context", "--section", "file", "--section", "drift", "--section", "file")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## `fleet file`", "### `fleet file upload`", "`--sha-only`", "## `fleet drift`"} {
		if strings.Count(out, want) != 1 {
			t.Errorf("%q appears %d times, want once", want, strings.Count(out, want))
		}
	}
	if strings.Contains(out, "`fleet server`") || strings.Contains(out, "## Concepts") {
		t.Error("the sections contain more than was asked for")
	}
	jout, err := runFleet(t, "context", "--section", "file", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Commands []struct {
			Path        string            `json:"path"`
			Subcommands []json.RawMessage `json:"subcommands"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(jout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Commands) != 1 || doc.Commands[0].Path != "fleet file" || len(doc.Commands[0].Subcommands) == 0 {
		t.Errorf("section JSON: %+v", doc)
	}
	for _, args := range [][]string{{"--section", "nope"}, {"--section", ""}, {"--section="}, {"--section", "file upload"}} {
		_, err := runFleet(t, append([]string{"context"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "exec, file,") {
			t.Errorf("context %q: err = %v, want the list of sections", args, err)
		}
	}
	if _, err := runFleet(t, "context", "--summary", "--section", "file"); err == nil {
		t.Error("--summary with --section was accepted")
	}

	// The full reference tells an agent about both before it gets long.
	full, err := runFleet(t, "context")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`fleet context --summary`", "`fleet context --section <group>`"} {
		if i := strings.Index(full, want); i < 0 || i > 1000 {
			t.Errorf("%s is at byte %d of the full reference, want it near the top", want, i)
		}
	}
}

func TestAICommandPerCommandHelp(t *testing.T) {
	// Markdown for a single command includes its usage, full Long help, and flags.
	out, err := runFleet(t, "ai", "file", "upload")
	if err != nil {
		t.Fatalf("ai file upload: %v", err)
	}
	for _, want := range []string{"`fleet file upload`", "Usage:", "resumable", "--parallel"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ai file upload missing %q", want)
		}
	}

	// JSON for a single command node.
	jout, err := runFleet(t, "ai", "sync", "--json")
	if err != nil {
		t.Fatalf("ai sync --json: %v", err)
	}
	var node struct {
		Path  string `json:"path"`
		Usage string `json:"usage"`
		Long  string `json:"long"`
	}
	if err := json.Unmarshal([]byte(jout), &node); err != nil {
		t.Fatalf("ai sync --json invalid: %v", err)
	}
	if node.Path != "fleet sync" || node.Long == "" {
		t.Fatalf("unexpected ai node: %+v", node)
	}

	// Unknown command errors.
	if _, err := runFleet(t, "ai", "definitely-not-a-command"); err == nil {
		t.Fatalf("expected error for unknown command")
	}
}

func TestSkillClaudeInstall(t *testing.T) {
	dir := t.TempDir()
	if _, err := runFleet(t, "skill", "claude", "--dir", dir); err != nil {
		t.Fatalf("skill claude: %v", err)
	}
	skill, err := os.ReadFile(filepath.Join(dir, "skills", "cenvero-fleet", "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	s := string(skill)
	if !strings.HasPrefix(s, "---\nname: cenvero-fleet\n") {
		t.Fatalf("SKILL.md missing frontmatter: %q", s[:min(40, len(s))])
	}
	if !strings.Contains(s, "fleet context") {
		t.Fatalf("SKILL.md should tell the agent to run fleet context")
	}
	cmdMD, err := os.ReadFile(filepath.Join(dir, "commands", "fleet.md"))
	if err != nil {
		t.Fatalf("slash command not written: %v", err)
	}
	if !strings.Contains(string(cmdMD), "fleet context") || !strings.Contains(string(cmdMD), "$ARGUMENTS") {
		t.Fatalf("/fleet command should run fleet context and accept arguments")
	}

	// Re-installing just overrides the existing files (idempotent, no --force).
	out, err := runFleet(t, "skill", "claude", "--dir", dir)
	if err != nil {
		t.Fatalf("re-install should succeed by overriding: %v", err)
	}
	if !strings.Contains(out, "/fleet") {
		t.Fatalf("re-install should print the /fleet install message, got: %q", out)
	}
}

func TestSkillAgentsAppendIdempotent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(target, []byte("# Existing\n\nnotes\n"), 0o644); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}
	if _, err := runFleet(t, "skill", "agents", "--dir", dir); err != nil {
		t.Fatalf("skill agents: %v", err)
	}
	first, _ := os.ReadFile(target)
	if !strings.Contains(string(first), "# Existing") || !strings.Contains(string(first), "Cenvero Fleet") {
		t.Fatalf("append did not preserve existing + add fleet section")
	}
	// Second run must not duplicate the section.
	if _, err := runFleet(t, "skill", "agents", "--dir", dir); err != nil {
		t.Fatalf("skill agents (2nd): %v", err)
	}
	second, _ := os.ReadFile(target)
	if strings.Count(string(second), helpers.AgentsMarker) != 1 {
		t.Fatalf("fleet section duplicated on second run")
	}
}

func TestSkillInstallDoesNotWriteThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(dir, "skills", "cenvero-fleet")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(targetDir, "SKILL.md")
	if err := os.Symlink(victim, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := runFleet(t, "skill", "claude", "--dir", dir); err != nil {
		t.Fatalf("skill claude: %v", err)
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
		t.Fatal("skill target remained a symlink")
	}
}

func TestSyncAgentHelpDescribesWindowsActivation(t *testing.T) {
	out, err := runFleet(t, "sync-agent", "--help")
	if err != nil {
		t.Fatalf("sync-agent --help: %v", err)
	}
	for _, want := range []string{
		"On Linux managed nodes, it schedules a systemd service restart automatically.",
		"On Windows managed nodes, Fleet delivers and replaces the executable",
		"restart or reverify the live Windows service automatically",
		"Windows tooling, reconnect, and verify the live agent version",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("sync-agent help missing %q", want)
		}
	}
	if strings.Contains(out, "the agent service is restarted automatically") {
		t.Fatal("sync-agent help contains an unconditional restart promise")
	}
}
