// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/spf13/cobra"
)

// runConfigEdit is `fleet config edit`. The editor works on a private draft
// next to config.toml; the draft replaces config.toml (atomically, by rename)
// only once it parses and validates. A config that no longer loads would make
// every later fleet command fail, so a broken edit is never saved: on a
// terminal the editor is offered again, otherwise the draft is kept for the
// operator and the command fails.
func runConfigEdit(cmd *cobra.Command, configDir string) error {
	path := core.ConfigPath(configDir)
	original, err := fsx.ReadFile(path) // the controller's own config file
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	draft, err := os.CreateTemp(filepath.Dir(path), ".config.edit-*.toml")
	if err != nil {
		return fmt.Errorf("create config draft: %w", err)
	}
	draftPath := draft.Name()
	keepDraft := false
	defer func() {
		if !keepDraft {
			_ = os.Remove(draftPath)
		}
	}()
	if err := draft.Chmod(0o600); err != nil {
		_ = draft.Close()
		return fmt.Errorf("set draft permissions: %w", err)
	}
	if _, err := draft.Write(original); err != nil {
		_ = draft.Close()
		return fmt.Errorf("write config draft: %w", err)
	}
	if err := draft.Close(); err != nil {
		return fmt.Errorf("write config draft: %w", err)
	}

	interactive := stdinIsTerminal()
	in := bufio.NewReader(cmd.InOrStdin())
	for {
		editorErr := openInEditor(cmd, configDir, draftPath)
		edited, err := os.ReadFile(draftPath) // #nosec G304 -- draft created above
		if editorErr != nil {
			// The editor may have saved before it failed.
			if err == nil && !bytes.Equal(edited, original) {
				keepDraft = true
				return fmt.Errorf("%w; config.toml was not changed; your edit is in %s", editorErr, draftPath)
			}
			return editorErr
		}
		if err != nil {
			return fmt.Errorf("read config draft: %w", err)
		}
		if bytes.Equal(edited, original) {
			fmt.Fprintln(cmd.OutOrStdout(), "config unchanged")
			return nil
		}
		verr := validateConfigDraft(draftPath)
		if verr == nil {
			if now, err := fsx.ReadFile(path); err != nil || !bytes.Equal(now, original) { // the controller's own config file
				// Another command (or person) saved it meanwhile; replacing it
				// would silently undo that.
				keepDraft = true
				return fmt.Errorf("config.toml changed while you were editing, so your version was not saved over it; your edit is in %s", draftPath)
			}
			// Never remove the draft from here on: it is in place, or the
			// rename failed and it holds the operator's work.
			keepDraft = true
			if err := renameConfigDraft(draftPath, path); err != nil {
				return fmt.Errorf("replace config file: %w; config.toml was not changed; your edit is valid and is in %s", err, draftPath)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved %s\n", path)
			return nil
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "The edited config is not valid: %v\n", verr)
		if !interactive {
			keepDraft = true
			return fmt.Errorf("config.toml was not changed; your edit is in %s", draftPath)
		}
		if !askReopenEditor(cmd.ErrOrStderr(), in) {
			return fmt.Errorf("config.toml was not changed; edit discarded")
		}
	}
}

// renameConfigDraft is replaceable in tests.
var renameConfigDraft = os.Rename

// validateConfigDraft loads the draft as fleet would load config.toml, but
// also refuses what an ordinary load only warns about: a misspelled setting or
// an unknown update policy.
func validateConfigDraft(path string) error {
	_, err := core.LoadConfigStrict(path)
	return err
}

func askReopenEditor(out io.Writer, in *bufio.Reader) bool {
	fmt.Fprint(out, "Re-open the editor to fix it? [Y/n] ")
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "y", "yes":
		return true
	}
	return false
}
