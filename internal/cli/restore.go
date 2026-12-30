// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"io"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
)

// printRestored says what a restore has done, and what the user has to look at: a
// backup can be from another computer, or from somebody else.
func printRestored(w io.Writer, archive string, r core.RestoreResult) {
	fmt.Fprintf(w, "Restored %s from %s\n", r.ConfigDir, archive)
	if r.MadeFor != "" {
		fmt.Fprintf(w, "The backup was made of %s; its paths lead to the new place now.\n", safetext.Terminal(r.MadeFor, false))
	}
	if r.PreviousDir != "" {
		fmt.Fprintf(w, "The configuration it replaced is kept in %s (it holds the previous keys and secrets; delete it once the restore is verified).\n", r.PreviousDir)
	}
	list := func(title string, items []core.RestoredItem) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", title)
		for _, item := range items {
			fmt.Fprintf(w, "  - %s\n", safetext.Terminal(item.Line(), false))
		}
	}
	list("Paused, because nothing here shows that this backup is of the controller on this computer. Look at each, and turn on again what is yours:", r.Paused)
	list("These lead out of the configuration, or are run by other programs. Check that you know them, above all when the backup is not your own:", r.Outside)
}
