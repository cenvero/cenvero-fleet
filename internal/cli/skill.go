// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/helpers"
	"github.com/cenvero/fleet/internal/userfile"
	"github.com/spf13/cobra"
)

// newSkillCommand installs agent integrations that teach an AI coding agent how
// to drive Cenvero Fleet. Each integration is thin: it tells the agent to run
// `fleet context` to load the full, always-current reference, then operate.
func newSkillCommand(configDir *string) *cobra.Command {
	skillCmd := &cobra.Command{
		Use:   "skill",
		Short: "Install agent integrations (Claude, Codex, AGENTS.md) for driving fleet",
		Long: "Install a global skill / slash-command that teaches an AI coding agent to operate\n" +
			"Cenvero Fleet. The installed skill instructs the agent to run `fleet context` first,\n" +
			"which prints the complete, up-to-date command reference and concepts.",
	}

	skillCmd.AddCommand(newSkillTargetCommand(configDir,
		"claude", []string{"cloud"},
		"Install a global Claude Code skill + /fleet slash command",
		installClaudeSkill,
	))
	skillCmd.AddCommand(newSkillTargetCommand(configDir,
		"codex", nil,
		"Install a global Codex /fleet prompt",
		installCodexSkill,
	))
	skillCmd.AddCommand(newSkillTargetCommand(configDir,
		"agents", nil,
		"Write a portable AGENTS.md (defaults to the current directory)",
		installAgentsFile,
	))

	skillCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List available skill targets and where they install",
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, "Available skill targets:")
			fmt.Fprintln(out, "  claude  -> ~/.claude/skills/cenvero-fleet/SKILL.md + ~/.claude/commands/fleet.md")
			fmt.Fprintln(out, "  codex   -> ~/.codex/prompts/fleet.md")
			fmt.Fprintln(out, "  agents  -> ./AGENTS.md  (override with --dir)")
			fmt.Fprintln(out, "\nEach skill instructs the agent to run `fleet context` first.")
			return nil
		},
	})

	return skillCmd
}

func newSkillTargetCommand(configDir *string, name string, aliases []string, short string, install func(opts skillInstallOptions) (skillResult, error)) *cobra.Command {
	var dir string
	var printOnly bool
	cmd := &cobra.Command{
		Use:     name,
		Aliases: aliases,
		Short:   short,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			res, err := install(skillInstallOptions{dir: dir, printOnly: printOnly, out: cmd.OutOrStdout(), configDir: skillConfigDir(*configDir)})
			if err != nil {
				return err
			}
			if printOnly {
				return nil
			}
			out := cmd.OutOrStdout()
			if res.message != "" {
				fmt.Fprintln(out, res.message)
				return nil
			}
			for _, p := range res.paths {
				fmt.Fprintf(out, "installed %s\n", p)
			}
			if res.backup != "" {
				fmt.Fprintf(out, "the previous version is in %s\n", res.backup)
			}
			fmt.Fprintln(out, "\nThe agent can now run `fleet context` to load the full reference.")
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "override the install base directory")
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the content instead of writing files")
	return cmd
}

// skillConfigDir is the controller that remembers what was written, or "".
func skillConfigDir(configDir string) string {
	if configDir == "" {
		configDir = core.DefaultConfigDir("")
	}
	if !core.IsInitialized(configDir) {
		return ""
	}
	return configDir
}

type skillInstallOptions struct {
	configDir string
	dir       string
	printOnly bool
	out       interface{ Write([]byte) (int, error) }
}

// skillResult is what an installer returns: the files written and an optional
// tailored completion message (used instead of the default per-path output).
type skillResult struct {
	paths   []string
	backup  string // copy of the user's file as it was, "" when none was changed
	message string
}

// installProgram writes the files of a coding agent. Those that are not Fleet's
// are replaced too, and a copy is kept.
func installProgram(id string, opts skillInstallOptions) (files []helpers.File, copies []string, err error) {
	program, _ := helpers.Find(id)
	if files, err = program.Files(opts.dir); err != nil {
		return nil, nil, err
	}
	if opts.printOnly {
		for i, file := range slices.Backward(files) {
			fmt.Fprintf(opts.out, "# %s\n\n%s", file.Path, file.Text)
			if i > 0 {
				fmt.Fprintln(opts.out)
			}
		}
		return files, nil, nil
	}
	_, copies, err = program.Install(opts.configDir, opts.dir, true)
	return files, copies, err
}

func installClaudeSkill(opts skillInstallOptions) (skillResult, error) {
	files, copies, err := installProgram("claude", opts)
	if err != nil || opts.printOnly {
		return skillResult{}, err
	}
	cmdPath, skillPath := files[0].Path, files[1].Path
	msg := "✓ /fleet slash command added:\n    " + cmdPath +
		"\n  Cenvero Fleet skill added:\n    " + skillPath + replacedNote(copies) +
		"\n\nRestart Claude — or launch `claude` — then type /fleet to load the full" +
		"\nCenvero Fleet CLI and manage your servers for the rest of the session."
	return skillResult{paths: []string{cmdPath, skillPath}, message: msg}, nil
}

func installCodexSkill(opts skillInstallOptions) (skillResult, error) {
	files, copies, err := installProgram("codex", opts)
	if err != nil || opts.printOnly {
		return skillResult{}, err
	}
	promptPath := files[0].Path
	msg := "✓ /fleet prompt added:\n    " + promptPath + replacedNote(copies) +
		"\n\nRestart Codex, then run /fleet to load the Cenvero Fleet CLI for the session."
	return skillResult{paths: []string{promptPath}, message: msg}, nil
}

func installAgentsFile(opts skillInstallOptions) (skillResult, error) {
	dir := opts.dir
	if dir == "" {
		dir = "."
	}
	target := filepath.Join(dir, "AGENTS.md")
	content := helpers.AgentsText()
	if opts.printOnly {
		fmt.Fprintf(opts.out, "# %s\n\n%s", target, content)
		return skillResult{}, nil
	}
	// AGENTS.md is commonly shared — append our section idempotently rather than
	// clobbering an existing file.
	existing, exists, err := userfile.Read(target)
	if err != nil {
		return skillResult{}, fmt.Errorf("%s was left unchanged: %w", target, err)
	}
	if exists {
		if strings.Contains(string(existing), helpers.AgentsMarker) {
			return skillResult{message: fmt.Sprintf("%s already contains the Cenvero Fleet section; nothing to do", target)}, nil
		}
		merged := strings.TrimRight(string(existing), "\n") + "\n\n" + content
		backup, err := userfile.Rewrite(target, existing, []byte(merged))
		if err != nil {
			return skillResult{}, err
		}
		return skillResult{paths: []string{target}, backup: backup}, nil
	}
	if err := userfile.Write(target, []byte(content)); err != nil {
		return skillResult{}, err
	}
	return skillResult{paths: []string{target}}, nil
}

// replacedNote tells the user that a file held something else before.
func replacedNote(copies []string) string {
	note := ""
	for _, kept := range copies {
		name, _, _ := strings.Cut(filepath.Base(kept), ".fleet-backup-")
		note += "\n\n" + name + " already existed with other content. The previous version is in\n    " + kept
	}
	return note
}
