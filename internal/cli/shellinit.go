// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
				replaced, err := replaceShellInitBlock(rc, name, snippet)
				if err != nil {
					return err
				}
				if replaced {
					fmt.Fprintf(cmd.OutOrStdout(), "replaced the Fleet automation loader %q in %s with fish syntax\nOpen a new shell or run: source %s\n", name, rc, rc)
					return nil
				}
			}
			added, err := appendOnce(rc, shellInitMarker(name), snippet)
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
// snippet when the file has one that differs, and reports whether it did. The
// file is rewritten through a temp file in its directory (a symlinked rc file
// is followed, not replaced) and keeps its permissions.
func replaceShellInitBlock(path, name, snippet string) (bool, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	data, err := os.ReadFile(resolved) // #nosec G304 -- the operator's own shell rc file
	if err != nil {
		return false, err
	}
	m := shellInitMarker(name)
	begin, end := "# >>> "+m+" >>>\n", "# <<< "+m+" <<<\n"
	text := string(data)
	i := strings.Index(text, begin)
	if i < 0 {
		return false, nil
	}
	j := strings.Index(text[i:], end)
	if j < 0 {
		return false, nil
	}
	j += i + len(end)
	if text[i:j] == snippet {
		return false, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(resolved), "."+filepath.Base(resolved)+".fleet-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text[:i] + snippet + text[j:]); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), resolved); err != nil {
		return false, err
	}
	return true, nil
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

// appendOnce appends content to path if marker isn't already present. Returns
// whether it added anything.
func appendOnce(path, marker, content string) (bool, error) {
	existing, err := os.ReadFile(path) // #nosec G304 -- the operator's own shell rc file
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if strings.Contains(string(existing), marker) {
		return false, nil
	}
	// Create any missing parent directory owner-only (0700): it may sit under the
	// controller's config tree and hold automation data. The rc file itself is
	// only appended to, never created with broadened perms.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- the operator's own shell rc file
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.WriteString("\n" + content)
	return err == nil, err
}
