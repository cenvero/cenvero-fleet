// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

func TestLongCommandsEndWithTheirToken(t *testing.T) {
	poll, grace, force := tokenPoll, tokenEndGrace, endByForce
	forced := make(chan error, 1)
	tokenPoll, tokenEndGrace, endByForce = 10*time.Millisecond, 200*time.Millisecond, func(_ io.Writer, err error) { forced <- err }
	t.Cleanup(func() { tokenPoll, tokenEndGrace, endByForce = poll, grace, force })
	dir := newServerCommandTestConfig(t)
	store := core.NewTokenStore(dir)
	start := func(use string, token core.Token) (*cobra.Command, core.Token) {
		t.Helper()
		token, err := store.Create(token)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("FLEET_TOKEN", token.ID)
		// As long as nobody ends it, and then with an error of its own.
		root, cmd := &cobra.Command{Use: "fleet"}, &cobra.Command{Use: use, RunE: func(cmd *cobra.Command, _ []string) error {
			<-cmd.Context().Done()
			return cmd.Context().Err()
		}}
		root.AddCommand(cmd)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		cmd.SetContext(ctx)
		followToken(cmd, dir)
		return cmd, token
	}
	ended := func(cmd *cobra.Command, within time.Duration) error {
		out := make(chan error, 1)
		go func() { out <- cmd.RunE(cmd, nil) }()
		select {
		case err := <-out:
			return err
		case <-time.After(within):
			return nil
		}
	}

	cmd, _ := start("tunnel", core.Token{Name: "good", DestructiveAllowed: true})
	if err := ended(cmd, 100*time.Millisecond); err != nil {
		t.Fatalf("ended while the token counts: %v", err)
	}
	cmd, token := start("tunnel", core.Token{Name: "revoked", DestructiveAllowed: true})
	if _, err := store.RevokeRef(token.Name); err != nil {
		t.Fatal(err)
	}
	if err := ended(cmd, 10*time.Second); err == nil || err.Error() != "denied: unknown or revoked token" {
		t.Errorf("after it was revoked: %v", err)
	}

	cmd, _ = start("sync", core.Token{Name: "short", Expires: time.Now().Add(300 * time.Millisecond)})
	if err := ended(cmd, 10*time.Second); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("after its time was over: %v", err)
	}

	cmd, token = start("exec", core.Token{Name: "one command"})
	if _, err := store.RevokeRef(token.Name); err != nil {
		t.Fatal(err)
	}
	if err := ended(cmd, 100*time.Millisecond); err != nil {
		t.Errorf("a command that runs once was cut off: %v", err)
	}

	select {
	case err := <-forced:
		t.Errorf("a command that had ended was ended by force: %v", err)
	case <-time.After(2 * tokenEndGrace):
	}
	cmd, token = start("logs", core.Token{Name: "stuck"})
	if _, err := store.RevokeRef(token.Name); err != nil { // and nobody lets it return
		t.Fatal(err)
	}
	select {
	case <-forced:
	case <-time.After(10 * time.Second):
		t.Error("a command that does not end is left alone")
	}

	cmd, _ = start("journal", core.Token{Name: "unreadable"})
	if err := os.WriteFile(core.TokensPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ended(cmd, 10*time.Second); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("with tokens that cannot be read: %v", err)
	}
}

func TestEndsWithItsTokenNamesCommands(t *testing.T) {
	known := map[string]bool{}
	walkRunnable(NewRootCommand(), func(c *cobra.Command) { known[commandSecurityPath(c)] = true })
	for path := range endsWithItsToken {
		if !known[path] {
			t.Errorf("there is no command %q", path)
		}
	}
}
