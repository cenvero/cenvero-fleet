// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package drift

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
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

// NotRestoredError says why only a person can put a file right.
type NotRestoredError struct{ Reason string }

func (e *NotRestoredError) Error() string { return e.Reason }

// Restore writes a file as it was captured, with its owner and permissions if
// these were captured. The change goes back by itself unless somebody keeps it.
// There is no item when the file was so already.
//
// A link is neither made nor taken away: a file is written where one was
// captured and still is, or into the one that the same link leads to.
func Restore(ctx context.Context, app *core.App, k *guards.Keeper, server, path string, entry core.BaselineEntry, after time.Duration) (*guards.Item, error) {
	if !Exact(entry.Content) || core.HashContent(entry.Content) != entry.SHA256 {
		return nil, ErrPartial
	}
	now, err := Look(ctx, app, server, path, entry)
	if err != nil || now.State == Unchanged {
		return nil, err
	}
	switch {
	case now.State == Unknown:
		return nil, &NotRestoredError{"nothing was written: " + now.Why}
	case now.State == Missing && entry.Link != "":
		return nil, &NotRestoredError{"it was a link to " + entry.Link + ", which has to be put right by hand"}
	case now.State == Changed && entry.Whole() && now.Link != entry.Link:
		if entry.Link == "" {
			return nil, &NotRestoredError{"there is a link to " + now.Link + " in its place now, which has to be taken away by hand"}
		}
		return nil, &NotRestoredError{"it was a link to " + entry.Link + ", which has to be put right by hand"}
	}
	edit := core.EditRequest{Path: path, Replace: true, Content: []byte(entry.Content), BaseSHA256: now.Sum, UndoID: strings.ToLower(rand.Text()), AuditAs: "drift.restore"}
	if now.State == Missing {
		edit.Create, edit.Mode, edit.BaseSHA256 = true, 0o644, ""
	}
	if entry.Whole() {
		mode, err := strconv.ParseUint(entry.Mode, 8, 16)
		if err != nil {
			return nil, &NotRestoredError{"its permissions were not recorded properly; capture it again"}
		}
		edit.Owner, edit.Group, edit.Mode, edit.SetMode = entry.Owner, entry.Group, uint32(mode), true
	}
	request := guards.Request{Server: server, Title: "Restored " + path, Command: "write " + path + " as it was captured", After: after}
	return k.Around(ctx, request, func(before func(undo string) error) error {
		// The agent keeps what is there when it writes the file, and brings it back
		// itself when the timer of the server says so. Until it has kept something
		// that command does nothing.
		look := edit
		look.DryRun = true
		would, err := app.EditRemoteFile(server, look)
		switch {
		case core.EditErrorCode(err) == "exists":
			return ErrUnreadable
		case errors.Is(err, core.ErrEditUndoUnsupported), errors.Is(err, core.ErrEditAttributesUnsupported), errors.Is(err, core.ErrEditUnsupported):
			return &guards.NotMadeError{Reason: "Fleet's agent on the server is too old to take it back by itself; update the agent first", Details: err.Error()}
		case core.EditErrorCode(err) == "cannot_keep":
			return &guards.NotMadeError{Reason: "the version from before could not be kept", Details: err.Error()}
		case err != nil:
			return fmt.Errorf("%s was not written: %w", path, err)
		}
		if err := before(would.UndoCommand()); err != nil {
			return err
		}
		if _, err := app.EditRemoteFile(server, edit); err != nil {
			return fmt.Errorf("%s was not written: %w", path, err)
		}
		return nil
	})
}
