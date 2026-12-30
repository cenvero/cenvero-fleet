// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

// A token is looked at when a command starts. Some commands go on for hours, and a
// token that is revoked, or whose time is over, must end those too.
var endsWithItsToken = map[string]bool{
	"tunnel": true, "sync": true, "ssh": true, "top": true,
	"logs": true, "service logs": true, "journal": true, "job logs": true,
	"dashboard": true, "files": true, "filemanager": true,
}

var (
	// tokenPoll is how often the token is looked at again, and tokenEndGrace how
	// long a command has to end by itself. Variables, so that tests can shorten them.
	tokenPoll     = 2 * time.Second
	tokenEndGrace = 10 * time.Second
	// maxTokenProblems is how often in a row the tokens may be unreadable, which can
	// be a file that is just being replaced, before that ends the command as well.
	maxTokenProblems = 5
)

// tokenEndedError ends a command whose token no longer counts.
type tokenEndedError struct{ text string }

func (e *tokenEndedError) Error() string { return e.text }

// tokenCheck returns a function that looks at the token of this run again: over
// says that it no longer counts, and err alone that nobody can tell. It is nil
// without a token.
func tokenCheck(cmd *cobra.Command, configDir string) func() (over bool, err error) {
	id := resolveTokenID(cmd)
	if id == "" {
		return nil
	}
	store := core.NewTokenStore(configDir)
	return func() (bool, error) {
		_, err := store.Get(id)
		if core.TokenOver(err) {
			return true, &tokenEndedError{core.TokenRefusal(err)}
		}
		return false, err
	}
}

// followToken ends a command of endsWithItsToken, by its context, once its token no
// longer counts, and has it return why.
func followToken(cmd *cobra.Command, configDir string) {
	check := tokenCheck(cmd, configDir)
	if check == nil || !endsWithItsToken[commandSecurityPath(cmd)] {
		return
	}
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, end := context.WithCancelCause(parent)
	cmd.SetContext(ctx)
	returned := make(chan struct{})
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			defer close(returned)
			err := run(cmd, args)
			end(nil) // which changes nothing when the token has ended it
			return endedByToken(ctx, err)
		}
	}
	errOut := cmd.ErrOrStderr()
	poll, grace, force := tokenPoll, tokenEndGrace, endByForce
	go func() {
		tick := time.NewTicker(poll)
		defer tick.Stop()
		for problems := 0; ; {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			over, err := check()
			if err == nil {
				problems = 0
				continue
			}
			if problems++; !over && problems < maxTokenProblems {
				continue
			}
			if !over {
				err = &tokenEndedError{"denied: the tokens cannot be read: " + err.Error()}
			}
			end(err)
			select {
			case <-returned:
			case <-time.After(grace):
				force(errOut, err)
			}
			return
		}
	}()
}

// endByForce ends a process that does not do so by itself.
var endByForce = func(errOut io.Writer, err error) {
	fmt.Fprintln(errOut, err)
	os.Exit(1)
}

// endedByToken returns why ctx was ended when that was a token, and err otherwise.
func endedByToken(ctx context.Context, err error) error {
	var ended *tokenEndedError
	if errors.As(context.Cause(ctx), &ended) {
		return ended
	}
	return err
}
