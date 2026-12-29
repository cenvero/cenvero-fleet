// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/userfile"
	"github.com/spf13/cobra"
)

func newShellInitCommand() *cobra.Command {
	var install bool
	cmd := &cobra.Command{
		Use:   "shell-init [name]",
		Short: "Print/install a shell snippet that loads the latest automation in every new shell",
		Long: "Emit a snippet for your shell rc that runs 'fleet automation get <name>' and evals\n" +
			"it, so every new terminal loads the latest stored automation (update it with\n" +
			"'fleet automation set'). With --install, append it to your rc idempotently.\n" +
			"Default name: 'default'.\n\n" +
			"The snippet is written for the shell in $SHELL: fish gets fish syntax in\n" +
			"~/.config/fish/config.fish, other shells POSIX sh syntax.\n\n" +
			"  fleet shell-init             # print the snippet\n" +
			"  fleet shell-init --install   # add it to your shell rc\n" +
			"  eval \"$(fleet shell-init deploy)\"   # load it into the current shell now\n" +
			"  fleet shell-init deploy | source     # the same in fish",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := "default"
			if len(args) == 1 {
				name = args[0]
			}
			if err := validAutomationName(name); err != nil {
				return err
			}
			shell := currentShellName()
			snippet := shellInitSnippetFor(shell, name)
			if !install {
				fmt.Fprint(cmd.OutOrStdout(), snippet)
				return nil
			}
			rc, err := shellRCPathFor(shell)
			if err != nil {
				return err
			}
			if shell == "fish" {
				// An older fleet wrote the POSIX block into config.fish,
				// which fish cannot parse; swap it for the fish one.
				backup, err := replaceShellInitBlock(rc, name, snippet)
				if err != nil {
					return err
				}
				if backup != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "replaced the Fleet automation loader %q in %s with fish syntax; the previous version is in %s\nOpen a new shell or run: source %s\n", name, rc, backup, rc)
					return nil
				}
			}
			added, err := userfile.AppendOnce(rc, shellInitMarker(name), snippet)
			if err != nil {
				return err
			}
			if added {
				fmt.Fprintf(cmd.OutOrStdout(), "added Fleet automation loader %q to %s\nOpen a new shell or run: source %s\n", name, rc, rc)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Fleet automation loader %q already present in %s\n", name, rc)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&install, "install", false, "append the snippet to your shell rc file")
	return cmd
}

func shellInitMarker(name string) string { return "cenvero-fleet:automation:" + name }

func shellInitSnippet(name string) string {
	m := shellInitMarker(name)
	return fmt.Sprintf(`# >>> %s >>>
if command -v fleet >/dev/null 2>&1; then
  eval "$(fleet automation get %s 2>/dev/null)"
fi
# <<< %s <<<
`, m, name, m)
}

// shellInitSnippetFor is the loader in the syntax of shell sh (a $SHELL base
// name). fish cannot parse POSIX if/then/fi or $(...) (before 3.4), and one
// parse error makes it skip the whole config.fish, so fish gets its own
// if/end block that pipes the automation into `source`. The markers are the
// same, so --install still finds a loader it added before.
func shellInitSnippetFor(sh, name string) string {
	if sh != "fish" {
		return shellInitSnippet(name)
	}
	m := shellInitMarker(name)
	return fmt.Sprintf(`# >>> %s >>>
if type -q fleet
  fleet automation get %s 2>/dev/null | source
end
# <<< %s <<<
`, m, name, m)
}

// replaceShellInitBlock replaces the loader block for name in path with
// snippet when the file has one that differs. It then returns the name of the
// copy kept of the file as it was (see userfile.Rewrite).
func replaceShellInitBlock(path, name, snippet string) (backup string, err error) {
	data, exists, err := userfile.Read(path)
	if err != nil || !exists {
		return "", err
	}
	m := shellInitMarker(name)
	begin, end := "# >>> "+m+" >>>\n", "# <<< "+m+" <<<\n"
	text := string(data)
	i := strings.Index(text, begin)
	if i < 0 {
		return "", nil
	}
	j := strings.Index(text[i:], end)
	if j < 0 {
		return "", nil
	}
	j += i + len(end)
	if text[i:j] == snippet {
		return "", nil
	}
	return userfile.Rewrite(path, data, []byte(text[:i]+snippet+text[j:]))
}

// ---- shared shell helpers (also used by autocomplete) ----

func currentShellName() string { return filepath.Base(os.Getenv("SHELL")) }

// shellRCPathFor returns the rc file path for a shell name.
func shellRCPathFor(sh string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch sh {
	case "zsh":
		return filepath.Join(home, ".zshrc"), nil
	case "bash":
		return filepath.Join(home, ".bashrc"), nil
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish"), nil
	default:
		return filepath.Join(home, ".profile"), nil
	}
}
