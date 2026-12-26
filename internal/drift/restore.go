// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package drift

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
)

var (
	// ErrPartial: the baseline has only a part of the file, as it is large or not
	// UTF-8 text.
	ErrPartial = errors.New("only a part of this file is known, so it cannot be written back")
	// ErrUnreadable: the file is there, and the agent may not read it.
	ErrUnreadable = errors.New("the agent may not read this file, so it is left alone")
)

// keepDir is where the version that was replaced stays on the server for two
// days, so that the change can go back without fleet.
const keepDir = "/var/lib/cenvero-fleet-agent/replaced"

// Restore writes a file as it was captured. The change goes back by itself
// unless somebody keeps it. There is no item when the file was so already.
func Restore(ctx context.Context, app *core.App, k *guards.Keeper, server, path string, entry core.BaselineEntry, after time.Duration) (*guards.Item, error) {
	if !Exact(entry.Content) || core.HashContent(entry.Content) != entry.SHA256 {
		return nil, ErrPartial
	}
	now, err := Look(ctx, app, server, path, entry)
	if err != nil || now.State == Unchanged {
		return nil, err
	}
	request := guards.Request{Server: server, Title: "Restored " + path, Command: "write " + path + " as it was captured", After: after}
	return k.Around(ctx, request, func(before func(undo string) error) error {
		// Whatever is there when it goes back is kept as well: somebody may have
		// changed the file meanwhile.
		file, kept := core.ShellQuote(path), keepDir+"/"+strings.ToLower(rand.Text())
		prepare := "umask 077; mkdir -p " + keepDir + " && find " + keepDir + " -type f -mtime +2 -exec rm -f {} +; "
		undo := undoCreation(path, kept)
		if now.State == Missing {
			prepare += "if [ -e " + file + " ] || [ -L " + file + " ]; then exit 9; fi; [ -w " + keepDir + " ]"
		} else {
			prepare += "cp -- " + file + " " + kept
			undo = undoChange(path, kept)
		}
		result, err := app.ExecCommandContext(ctx, server, prepare)
		switch {
		case err != nil:
			return err
		case result.ExitCode == 9:
			return ErrUnreadable
		case result.ExitCode != 0:
			return &guards.NotMadeError{Reason: "the version from before could not be kept", Details: strings.TrimSpace(result.Stderr)}
		}
		if err := before(undo); err != nil {
			return err
		}
		edit := core.EditRequest{Path: path, Replace: true, Content: []byte(entry.Content), BaseSHA256: now.Sum, AuditAs: "drift.restore"}
		if now.State == Missing {
			edit.Create, edit.Mode, edit.BaseSHA256 = true, 0o644, ""
		}
		if _, err := app.EditRemoteFile(server, edit); err != nil {
			return fmt.Errorf("%s was not written: %w", path, err)
		}
		return nil
	})
}

// undoCreation is the command that takes a file away that was not there, and
// undoChange the one that writes the version from before into it, which leaves
// its owner and its rights alone.
func undoCreation(path, kept string) string {
	return "mv -f -- " + core.ShellQuote(path) + " " + core.ShellQuote(kept)
}

func undoChange(path, kept string) string {
	file, before := core.ShellQuote(path), core.ShellQuote(kept)
	return "cp -- " + file + " " + core.ShellQuote(kept+".later") + "; cat -- " + before + " > " + file
}
