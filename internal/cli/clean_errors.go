// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"github.com/spf13/cobra"

	"github.com/cenvero/fleet/internal/safetext"
)

// cleanError is an error with text that would drive a terminal. It is shown with that
// text made visible, and is the same error otherwise.
type cleanError struct{ err error }

func (e cleanError) Error() string { return safetext.Terminal(e.err.Error(), true) }
func (e cleanError) Unwrap() error { return e.err }

// cleanErrors has every command end with an error that can be printed. An error can
// quote what a server has said, and cobra prints it as it is.
func cleanErrors(cmd *cobra.Command) {
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			err := run(cmd, args)
			if err != nil && safetext.Terminal(err.Error(), true) != err.Error() {
				return cleanError{err}
			}
			return err
		}
	}
	for _, sub := range cmd.Commands() {
		cleanErrors(sub)
	}
}
